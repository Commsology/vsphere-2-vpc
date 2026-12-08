package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// An OpenShift Virtualization move (plan 2026-11-27-openshift-virt-source, Task 2) reads a VM that has a power state, like
// a Hyper-V move, and its disks come from the cluster's export of the VM, which the worker downloads over https. Its steps
// are the Hyper-V move's with a step that makes the export before the fetch: stop the VM if the plan says so, export,
// fetch each disk straight onto its target volume, then the shared conversion. The export holds the VM's volumes open, and
// starting the VM ends it, so the export is deleted when the fetch ends, on every way out, and before a fall-back starts
// the VM again.

// ocpvStopMargin is how long past the stop's own limit the engine lets the calls to the cluster take.
const ocpvStopMargin = time.Minute

const defaultOCPVWait = 10 * time.Minute

func (r *run) ocpvStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanOCPV}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepStopSource, r.stepStopOCPV}, {stepExport, r.stepExportOCPV}, {stepFetch, r.stepFetchOCPV}, {stepConvert, r.stepConvert},
		{stepDetach, r.stepDetach}, {stepVSI, r.stepVSI}, {stepConfirm, r.stepConfirmHook},
	}
}

func (r *run) ocpvStop() *store.OCPVStop {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.OCPVStop == nil {
		return nil
	}
	st := *r.rec.OCPVStop
	return &st
}

func (r *run) setOCPVStop(st store.OCPVStop) {
	r.mu.Lock()
	r.rec.OCPVStop = &st
	r.mu.Unlock()
	r.save()
}

// ocpvSource is the cluster of this engine, or the refusal that none is set.
func (r *run) ocpvSource() (*OCPVSource, error) {
	oc := r.e.d.OCPV
	if oc == nil || oc.Cluster == nil {
		return nil, help.Errorf("source-not-configured", "an OpenShift Virtualization plan", "OpenShift Virtualization", "OCPV_API_URL and OCPV_TOKEN")
	}
	return oc, nil
}

// exportName is the name of the move's export, made from the move's id so that a resumed or cancelled move finds what a
// process that died made.
func (r *run) exportName() string { return r.base + "-export" }

func waitOr(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// Step 1 of an OpenShift Virtualization move: the VM as the cluster reports it now against the plan, then the plan against
// spec section 9, the images, the names, the fixed address and the licence. A running VM is refused unless the plan lets the
// tool stop it, a VM in any other state is refused, and a VM whose disks are not the plan's is refused.
func (r *run) stepPlanOCPV(p plan.Plan) error {
	if err := r.checkOCPVVM(p); err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

// checkOCPVVM is the part of step 1 that reads the VM: the plan is cold and names the VM, and the cluster reports the VM in a
// state the move can take with the volumes the plan lists.
func (r *run) checkOCPVVM(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if p.OCPV == nil {
		return help.Errorf("plan-no-ocpv")
	}
	src, err := r.ocpvSource()
	if err != nil {
		return err
	}
	vm, err := src.Cluster.DescribeVM(r.ctx, p.OCPV.Namespace, p.OCPV.VM)
	if err != nil {
		return err
	}
	switch vm.Status {
	case "Stopped":
	case "Running":
		if !p.OCPV.StopSource {
			return help.Errorf("ocpv-vm-running", p.OCPV.VM)
		}
	default:
		return help.Errorf("ocpv-vm-state", p.OCPV.VM, vm.Status)
	}
	_, err = ocpvClaims(p, vm)
	return err
}

// ocpvClaims is the claim of each plan disk, by the disk's name (the volume's name). The VM must still have exactly the
// plan's disks: each on a claim, none hot-plugged, none larger than the plan says.
func ocpvClaims(p plan.Plan, vm ocpv.VM) (map[string]string, error) {
	carried := map[string]ocpv.Disk{}
	for _, dk := range vm.Disks {
		if dk.Kind == ocpv.KindOther {
			continue
		}
		carried[dk.Name] = dk
	}
	if len(carried) != len(p.Disks) {
		return nil, help.Errorf("plan-vm-changed", p.OCPV.VM, "it has volumes that the plan does not list or the plan lists volumes it no longer has")
	}
	claims := map[string]string{}
	for _, pd := range p.Disks {
		dk, ok := carried[pd.Name]
		switch {
		case !ok:
			return nil, help.Errorf("plan-vm-changed", p.OCPV.VM, "volume "+pd.Name+" is not on the VM any more")
		case dk.Kind != ocpv.KindPVC && dk.Kind != ocpv.KindDataVolume, dk.Hotplug:
			return nil, help.Errorf("plan-vm-changed", p.OCPV.VM, "volume "+pd.Name+" is not a permanent volume on a claim any more")
		case dk.SizeBytes > pd.SizeBytes && pd.SizeBytes > 0:
			return nil, help.Errorf("plan-vm-changed", p.OCPV.VM, "volume "+pd.Name+" has grown since the plan was made")
		}
		claims[pd.Name] = dk.Claim
	}
	return claims, nil
}

// Step 5 of an OpenShift Virtualization move: stop the VM when the plan says so and the VM runs. The beforeStop hook runs
// first, and its failure ends the move with the VM running and nothing recorded. The stop is saved as pending, with the run
// strategy the VM had, before the call and as stopped after the instance is gone, so a control process that dies in the
// call still has it on record that the tool may have stopped the VM, and how to give it back. A VM that is stopped is left
// stopped, and a VM that is running when the plan does not let the tool stop it is refused again, since it may have been
// started since step 1. A resumed move that finds the VM stopped after a pending stop records it as stopped.
func (r *run) stepStopOCPV(p plan.Plan) error {
	src, err := r.ocpvSource()
	if err != nil {
		return err
	}
	ns, name := p.OCPV.Namespace, p.OCPV.VM
	vm, err := src.Cluster.DescribeVM(r.ctx, ns, name)
	if err != nil {
		return err
	}
	recorded := r.ocpvStop()
	wait := waitOr(r.e.d.Timeouts.SourceStop, defaultOCPVWait)
	markStopped := func() {
		r.setOCPVStop(store.OCPVStop{Started: recorded.Started, Method: stopStopped, RunStrategy: recorded.RunStrategy, LegacyRunning: recorded.LegacyRunning})
		r.note(help.New("note-ocpv-source-stopped", name))
	}
	switch vm.Status {
	case "Stopped":
		switch {
		case recorded != nil && recorded.Method != stopStopped:
			// the first control process stopped the VM and ended before it wrote the answer
			markStopped()
		case recorded != nil:
		default:
			r.note(help.New("note-ocpv-already-stopped", name))
		}
		return nil
	case "Running":
	default:
		if recorded == nil {
			return help.Errorf("ocpv-vm-state", name, vm.Status)
		}
		// the first process asked for the stop and the instance is still going away
		ctx, cancel := context.WithTimeout(r.ctx, wait+ocpvStopMargin)
		defer cancel()
		if err := src.Cluster.WaitStopped(ctx, ns, name, wait); err != nil {
			return err
		}
		markStopped()
		return nil
	}
	if !p.OCPV.StopSource {
		return help.Errorf("ocpv-vm-running", name)
	}
	if err := r.hookBefore(p, pointBeforeStop); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	strategy, legacy := vm.RunStrategy, vm.LegacyRunning
	if recorded != nil {
		// a second try keeps what the VM had before the first
		strategy, legacy = recorded.RunStrategy, recorded.LegacyRunning
	}
	if strategy == "" {
		strategy = "Always"
	}
	started := r.e.d.Now().UTC()
	if recorded != nil {
		started = recorded.Started
	}
	recorded = &store.OCPVStop{Started: started, Method: stopPending, RunStrategy: strategy, LegacyRunning: legacy}
	r.setOCPVStop(*recorded)
	ctx, cancel := context.WithTimeout(r.ctx, wait+ocpvStopMargin)
	defer cancel()
	if err := src.Cluster.Stop(ctx, ns, name, legacy); err != nil {
		// the stop stays pending: it may have worked, and the fall-back starts the VM again
		return err
	}
	if err := src.Cluster.WaitStopped(ctx, ns, name, wait); err != nil {
		return err
	}
	markStopped()
	r.logf("move %s: the OpenShift VM %s was stopped", r.id, name)
	return nil
}

// ensureExport makes the move's export and waits until it is ready. An export that exists is used as it is, and one that is
// gone (it expired, or a process that died never made it) is made again.
func (r *run) ensureExport(p plan.Plan, src *OCPVSource) error {
	ns, name := p.OCPV.Namespace, r.exportName()
	wait := waitOr(r.e.d.Timeouts.Export, defaultOCPVWait)
	ctx, cancel := context.WithTimeout(r.ctx, wait+ocpvStopMargin)
	defer cancel()
	r.ocpvExportLive = true
	if err := src.Cluster.WaitExportReady(ctx, ns, name, wait); err == nil {
		return nil
	} else if help.CodeOf(err) != "ocpv-export-gone" {
		return err
	}
	if err := src.Cluster.CreateExport(ctx, ns, name, p.OCPV.VM); err != nil {
		return err
	}
	return src.Cluster.WaitExportReady(ctx, ns, name, wait)
}

// Step 6 of an OpenShift Virtualization move: make the VM's export and wait until it is ready. The VM is stopped by now.
// A resumed move makes it again.
func (r *run) stepExportOCPV(p plan.Plan) error {
	src, err := r.ocpvSource()
	if err != nil {
		return err
	}
	if err := ocpv.ValidName("export", r.exportName()); err != nil {
		return err
	}
	r.ocpvExportLive = true
	wait := waitOr(r.e.d.Timeouts.Export, defaultOCPVWait)
	ctx, cancel := context.WithTimeout(r.ctx, wait+ocpvStopMargin)
	defer cancel()
	if err := src.Cluster.CreateExport(ctx, p.OCPV.Namespace, r.exportName(), p.OCPV.VM); err != nil {
		return err
	}
	if err := src.Cluster.WaitExportReady(ctx, p.OCPV.Namespace, r.exportName(), wait); err != nil {
		return err
	}
	r.logf("move %s: the export of the OpenShift VM %s is ready", r.id, p.OCPV.VM)
	return nil
}

// ocpvFetch is what the worker is asked to read: for each plan disk, boot disk first, the export's volume of its claim,
// onto the device of its own volume. Every address is on one host, which is resolved here and checked, and the worker
// connects to that checked address only.
func (r *run) ocpvFetch(p plan.Plan, links ocpv.ExportLinks, claims map[string]string) (worker.OCPVFetch, []plan.Disk, error) {
	byName := map[string]ocpv.ExportVolume{}
	for _, v := range links.Volumes {
		byName[v.Name] = v
	}
	f := worker.OCPVFetch{Token: links.Token, CA: links.Cert}
	ordered := bootFirst(p)
	host := ""
	for _, dk := range ordered {
		v, ok := byName[claims[dk.Name]]
		if !ok {
			return f, nil, help.Errorf("ocpv-export-volume-missing", claims[dk.Name], dk.Name)
		}
		u, err := url.Parse(v.URL)
		if err != nil || u.Host == "" {
			return f, nil, help.Errorf("ocpv-export-address-refused", ova.SafeURL(v.URL), "it is not an address")
		}
		h := strings.ToLower(u.Host)
		if host != "" && h != host {
			return f, nil, help.Errorf("ocpv-export-address-refused", ova.SafeURL(v.URL), "the export's disks are not all on one host")
		}
		host = h
		f.Disks = append(f.Disks, worker.OCPVDisk{Device: r.targets[dk.Name].Name, Format: v.Format, URL: v.URL})
	}
	// the destination is checked now, hours after the plan: the worker is pinned to the address checked here
	ip, err := r.e.d.ResolveExport(r.ctx, f.Disks[0].URL)
	if err != nil {
		return f, nil, err
	}
	f.IP = ip
	return f, ordered, nil
}

// Step 7 of an OpenShift Virtualization move (named 6-fetch, as the other sources' fetch is): the worker downloads each
// disk image from the export and writes it onto its target volume. The fetch runs on the worker by itself and this step
// reads its status. A resumed move starts the export and the fetch again: every disk is written again, and the stop
// recorded by the first process stays on the record. The export is deleted, and the token file is removed from the worker,
// when the step ends, whatever the result.
func (r *run) stepFetchOCPV(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	return r.fetchOCPV(p)
}

// fetchOCPV is the fetch of stepFetchOCPV without its hook. The disks are written by dd as the bytes arrive, with no sparse
// option, so a fetch onto a bare metal server's drives writes every byte of each disk image, as the drive holds the stock
// image's data.
func (r *run) fetchOCPV(p plan.Plan) error {
	ow, ok := r.wk.(OCPVWorker)
	if !ok {
		return help.Errorf("worker-no-ocpv-support")
	}
	r.ocw = ow
	src, err := r.ocpvSource()
	if err != nil {
		return err
	}
	defer r.dropOCPVExport()
	if err := r.ensureExport(p, src); err != nil {
		return err
	}
	links, err := src.Cluster.ExportLinks(r.ctx, p.OCPV.Namespace, r.exportName())
	if err != nil {
		return err
	}
	// the export's token is known now, so it is hidden before anything else is logged
	r.hideSecrets(links.Token)
	vm, err := src.Cluster.DescribeVM(r.ctx, p.OCPV.Namespace, p.OCPV.VM)
	if err != nil {
		return err
	}
	claims, err := ocpvClaims(p, vm)
	if err != nil {
		return err
	}
	fetch, ordered, err := r.ocpvFetch(p, links, claims)
	if err != nil {
		return err
	}
	// the passes of an earlier try describe disks that are written again
	r.mu.Lock()
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	r.ocpvFetchLive = true
	defer r.dropOCPVFetch()
	start := r.e.d.Now()
	if err := ow.StartOCPVFetch(r.ctx, fetch); err != nil {
		return err
	}
	status := func(ctx context.Context) (worker.OVAStatus, error) {
		st, err := ow.OCPVStatus(ctx)
		return st.OVAStatus, err
	}
	failure := func(st worker.OVAStatus) error { return worker.OCPVStatus{OVAStatus: st}.Err() }
	return r.waitFetch(status, failure, "ocpv", ordered, start)
}

// dropOCPVFetch removes the export's token file from the worker. It does not stop when the move is cancelled, and it does
// nothing once the worker is gone or the file is removed. A failure is a warning, and the finish step tries again.
func (r *run) dropOCPVFetch() {
	if !r.ocpvFetchLive || r.wk == nil {
		return
	}
	ow, ok := r.wk.(OCPVWorker)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := ow.RemoveOCPVFetch(ctx); err != nil {
		r.warn(help.New("note-ocpv-fetch-not-removed", err))
		return
	}
	r.ocpvFetchLive = false
}

// dropOCPVExport deletes the move's export from the cluster. It does not stop when the move is cancelled, and it does
// nothing once the export is deleted. A failure is a warning, and the finish step tries again; the warning names the export
// because it holds the VM's volumes open.
func (r *run) dropOCPVExport() {
	p := r.rec.Plan
	if !r.ocpvExportLive || p.OCPV == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	src, err := r.ocpvSource()
	if err == nil {
		err = src.Cluster.DeleteExport(ctx, p.OCPV.Namespace, r.exportName())
	}
	if err != nil {
		r.warn(help.New("note-ocpv-export-not-deleted", r.exportName(), p.OCPV.Namespace, err))
		return
	}
	r.ocpvExportLive = false
}

// startOCPVSource is the fall-back's last part: the export is deleted, then the VM is given back the run state it had, only
// if the tool stopped it or started to (the stop is pending when the control process ended in the call). A VM that was
// already stopped stays stopped. A failure is a warning.
func (r *run) startOCPVSource(p plan.Plan) {
	st := r.ocpvStop()
	if st == nil || p.OCPV == nil {
		return
	}
	// starting the VM ends its export, and a volume the export still holds can keep the VM from starting
	r.dropOCPVExport()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	src, err := r.ocpvSource()
	if err != nil {
		r.warn(help.New("fallback-power-on-failed", p.OCPV.VM, "no OpenShift cluster is set in this control process"))
		return
	}
	strategy := st.RunStrategy
	if strategy == "" {
		strategy = "Always"
	}
	if err := src.Cluster.Start(ctx, p.OCPV.Namespace, p.OCPV.VM, strategy, st.LegacyRunning); err != nil {
		r.warn(help.New("fallback-power-on-failed", p.OCPV.VM, err))
		return
	}
	if strategy == "Manual" && !st.LegacyRunning {
		r.warn(help.New("note-ocpv-manual-not-started", p.OCPV.VM))
		return
	}
	r.note(help.New("note-fallback-source-powered-on", p.OCPV.VM, st.Method))
}

// hideOCPV makes the move's filter hide the cluster's token, and the base64 of it, wherever it is echoed: in a request
// error, a log of the conversion, a step's error. The export's token is added once it is read (hideSecrets).
func (r *run) hideOCPV(p plan.Plan) {
	if p.OCPV == nil || r.e.d.OCPV == nil {
		return
	}
	r.hideSecrets(r.e.d.OCPV.Token)
}

// hideSecrets adds values to what the move's filter hides, with the base64 of each. It may be called while the move runs.
func (r *run) hideSecrets(values ...string) {
	var secrets []string
	for _, v := range values {
		if v != "" {
			secrets = append(secrets, v, base64.StdEncoding.EncodeToString([]byte(v)))
		}
	}
	if len(secrets) == 0 {
		return
	}
	r.filterMu.Lock()
	defer r.filterMu.Unlock()
	prev := r.urlFilter
	r.urlFilter = func(text string) string {
		if prev != nil {
			text = prev(text)
		}
		for _, s := range secrets {
			text = strings.ReplaceAll(text, s, "****")
		}
		return text
	}
}

// resolveExport checks the host of an export's address as the OVA reader checks an OVA's, and refuses what it refuses:
// loopback, link-local (which holds the metadata address), unspecified, multicast and unique-local addresses. It returns
// the address the worker is pinned to.
func resolveExport(ctx context.Context, rawURL string) (string, error) {
	ip, err := ova.ResolveChecked(ctx, rawURL)
	if err != nil {
		why := "it points at an address the tool does not read from (loopback, link-local, unspecified, multicast or unique-local)"
		if help.CodeOf(err) == "ova-unreachable" {
			why = "the host name does not resolve"
		}
		return "", help.Errorf("ocpv-export-address-refused", ova.SafeURL(rawURL), errors.New(why))
	}
	return ip, nil
}
