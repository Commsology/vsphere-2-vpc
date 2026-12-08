package ocpv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The calls that stop a VM, start it again and export its disks (plan 2026-11-27-openshift-virt-source, Task 2). A VM can
// be exported only while it is stopped, and starting it ends the export, so the engine deletes the export before it
// starts the VM again.

func (c *Client) pollEvery() time.Duration {
	if c.poll > 0 {
		return c.poll
	}
	return 2 * time.Second
}

// wait calls done every poll until it says true, returns its error, or the limit passes (the result of onTimeout).
func (c *Client) wait(ctx context.Context, limit time.Duration, done func() (bool, error), onTimeout func() error) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := done()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return onTimeout()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.pollEvery()):
		}
	}
}

func checkNames(namespace, name string) error {
	if err := ValidName("namespace", namespace); err != nil {
		return err
	}
	return ValidName("VM", name)
}

const mergePatch = "application/merge-patch+json"

func (c *Client) patchRun(ctx context.Context, namespace, name string, spec map[string]any) error {
	body, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		return err
	}
	err = c.do(ctx, "PATCH", kubevirtPath(namespace, "virtualmachines", name), mergePatch, body, nil)
	if errors.Is(err, errNotFound) {
		return help.Errorf("ocpv-vm-not-found", name, namespace)
	}
	return err
}

// Stop tells the cluster to stop the VM: its run strategy becomes Halted, or its older spec.running becomes false when
// legacy says the VM uses that. It returns once the cluster has accepted the change; WaitStopped waits for the instance.
func (c *Client) Stop(ctx context.Context, namespace, name string, legacy bool) error {
	if err := checkNames(namespace, name); err != nil {
		return err
	}
	if legacy {
		return c.patchRun(ctx, namespace, name, map[string]any{"running": false})
	}
	return c.patchRun(ctx, namespace, name, map[string]any{"runStrategy": "Halted"})
}

// Start gives the VM back the run state it had before Stop: the run strategy strategy, or spec.running true when legacy.
func (c *Client) Start(ctx context.Context, namespace, name, strategy string, legacy bool) error {
	if err := checkNames(namespace, name); err != nil {
		return err
	}
	if legacy {
		return c.patchRun(ctx, namespace, name, map[string]any{"running": true})
	}
	if strategy == "" || !dns1123Label.MatchString(strings.ToLower(strategy)) {
		return help.Errorf("ocpv-name-invalid", "run strategy", strategy)
	}
	return c.patchRun(ctx, namespace, name, map[string]any{"runStrategy": strategy})
}

// WaitStopped waits until the VM has no running instance, for at most limit.
func (c *Client) WaitStopped(ctx context.Context, namespace, name string, limit time.Duration) error {
	if err := checkNames(namespace, name); err != nil {
		return err
	}
	return c.wait(ctx, limit, func() (bool, error) {
		var vmi struct{}
		err := c.get(ctx, kubevirtPath(namespace, "virtualmachineinstances", name), &vmi)
		if errors.Is(err, errNotFound) {
			return true, nil
		}
		return false, err
	}, func() error { return help.Errorf("ocpv-stop-timeout", name, namespace, limit) })
}

func exportPath(namespace, name string) string {
	return "/apis/export.kubevirt.io/v1beta1/namespaces/" + url.PathEscape(namespace) + "/virtualmachineexports/" + url.PathEscape(name)
}

// CreateExport asks the cluster to export the VM's disks under the export name. The export makes its own token secret. An
// export of that name that exists already is kept, so a resumed move asks again without harm.
func (c *Client) CreateExport(ctx context.Context, namespace, name, vm string) error {
	if err := checkNames(namespace, vm); err != nil {
		return err
	}
	if err := ValidName("export", name); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"apiVersion": "export.kubevirt.io/v1beta1", "kind": "VirtualMachineExport",
		"metadata": map[string]any{"name": name, "namespace": namespace, "labels": map[string]string{"app.kubernetes.io/managed-by": "v2v"}},
		"spec":     map[string]any{"source": map[string]any{"apiGroup": "kubevirt.io", "kind": "VirtualMachine", "name": vm}},
	})
	if err != nil {
		return err
	}
	err = c.do(ctx, "POST", "/apis/export.kubevirt.io/v1beta1/namespaces/"+url.PathEscape(namespace)+"/virtualmachineexports", "application/json", body, nil)
	if errors.Is(err, errConflict) {
		return nil
	}
	return err
}

type rawLink struct {
	Cert    string
	Volumes []struct {
		Name    string
		Formats []struct{ Format, URL string }
	}
}

type rawExport struct {
	Spec struct {
		TokenSecretRef string `json:"tokenSecretRef"`
	}
	Status struct {
		Phase          string
		TokenSecretRef string `json:"tokenSecretRef"`
		Links          struct{ External, Internal *rawLink }
		Conditions     []struct{ Type, Status, Reason, Message string }
	}
}

func (c *Client) getExport(ctx context.Context, namespace, name string) (rawExport, error) {
	var e rawExport
	if err := ValidName("namespace", namespace); err != nil {
		return e, err
	}
	if err := ValidName("export", name); err != nil {
		return e, err
	}
	return e, c.get(ctx, exportPath(namespace, name), &e)
}

// WaitExportReady waits until the export serves its disks, for at most limit. An export with nothing to export (phase
// Skipped) or one that has ended is refused at once.
func (c *Client) WaitExportReady(ctx context.Context, namespace, name string, limit time.Duration) error {
	return c.wait(ctx, limit, func() (bool, error) {
		e, err := c.getExport(ctx, namespace, name)
		if errors.Is(err, errNotFound) {
			return false, help.Errorf("ocpv-export-gone", name, namespace)
		}
		if err != nil {
			return false, err
		}
		switch e.Status.Phase {
		case "Ready":
			return true, nil
		case "Skipped":
			return false, help.Errorf("ocpv-export-skipped", name)
		case "Terminated":
			return false, help.Errorf("ocpv-export-ended", name)
		}
		return false, nil
	}, func() error { return help.Errorf("ocpv-export-timeout", name, namespace, limit) })
}

// ExportVolume is one disk of the export: the claim's name as the export lists it, the format chosen for it (gzip when the
// export offers it, else raw) and the address that serves it.
type ExportVolume struct {
	Name, Format, URL string
}

// ExportLinks is what the worker needs to read the export: the CA certificate of its route (empty when the export gives
// none), the token the export asks for, and each volume.
type ExportLinks struct {
	Cert    string
	Token   string
	Volumes []ExportVolume
}

// ExportLinks reads a ready export: the external links, which the worker outside the cluster can reach (the internal ones
// are cluster addresses, so an export with only those is refused), and the export's token from its secret. Per volume the
// format is gzip when offered, else raw; a volume that offers neither (an archive of files) is refused.
func (c *Client) ExportLinks(ctx context.Context, namespace, name string) (ExportLinks, error) {
	e, err := c.getExport(ctx, namespace, name)
	if errors.Is(err, errNotFound) {
		return ExportLinks{}, help.Errorf("ocpv-export-gone", name, namespace)
	}
	if err != nil {
		return ExportLinks{}, err
	}
	ext := e.Status.Links.External
	if ext == nil || len(ext.Volumes) == 0 {
		return ExportLinks{}, help.Errorf("ocpv-export-no-external-link", name, namespace)
	}
	out := ExportLinks{Cert: ext.Cert}
	for _, v := range ext.Volumes {
		pick := ExportVolume{Name: v.Name}
		var formats []string
		for _, f := range v.Formats {
			formats = append(formats, f.Format)
			if f.Format == "gzip" || f.Format == "raw" && pick.Format != "gzip" {
				pick.Format, pick.URL = f.Format, f.URL
			}
		}
		if pick.Format == "" {
			return ExportLinks{}, help.Errorf("ocpv-export-format-unsupported", v.Name, strings.Join(formats, ", "))
		}
		out.Volumes = append(out.Volumes, pick)
	}
	ref := e.Status.TokenSecretRef
	if ref == "" {
		ref = e.Spec.TokenSecretRef
	}
	if ref == "" {
		ref = "export-token-" + name
	}
	if err := validClaim(ref); err != nil {
		return ExportLinks{}, err
	}
	var sec struct{ Data map[string]string }
	if err := c.get(ctx, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/secrets/"+url.PathEscape(ref), &sec); err != nil {
		if errors.Is(err, errNotFound) {
			return ExportLinks{}, help.Errorf("ocpv-export-token-unreadable", name, "the token secret is not there")
		}
		return ExportLinks{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(sec.Data["token"])
	if err != nil || len(raw) == 0 {
		return ExportLinks{}, help.Errorf("ocpv-export-token-unreadable", name, "the secret holds no token")
	}
	out.Token = strings.TrimSpace(string(raw))
	return out, nil
}

// DeleteExport deletes the export. The token secret the export generated is owned by it, so the cluster removes it with
// the export. An export that is already gone is done.
func (c *Client) DeleteExport(ctx context.Context, namespace, name string) error {
	if err := ValidName("namespace", namespace); err != nil {
		return err
	}
	if err := ValidName("export", name); err != nil {
		return err
	}
	err := c.do(ctx, "DELETE", exportPath(namespace, name), "", nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}
