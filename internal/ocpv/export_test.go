package ocpv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const exportToken = "export-tok-AbC123xyz"
const exportBase = "/apis/export.kubevirt.io/v1beta1/namespaces/v2v-b17/virtualmachineexports"

// cluster is a stateful API server for the stop, start and export calls: it keeps the VM's run fields, whether the instance
// is still there, the exports by name, and the requests it was sent.
type cluster struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	vm          map[string]any // spec of the VM
	vmiGoneAt   int            // the instance is gone after this many reads of it
	vmiReads    int
	exports     map[string]map[string]any
	exportReady int // reads of the export before it is Ready
	exportReads int
	phase       string
	external    string // the status.links.external JSON; empty for none
	statusRef   string
	log         []string
	bodies      []string
	secret      map[string]string
}

func newCluster(t *testing.T) *cluster {
	c := &cluster{t: t, vm: map[string]any{"runStrategy": "Always"}, exports: map[string]map[string]any{}, phase: "Ready",
		statusRef: "export-token-x", secret: map[string]string{"export-token-x": exportToken}}
	c.external = `{"cert":"-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n","volumes":[` +
		`{"name":"web01-root","formats":[{"format":"raw","url":"https://exp.example/v/root.img"},{"format":"gzip","url":"https://exp.example/v/root.img.gz"}]},` +
		`{"name":"web01-data","formats":[{"format":"raw","url":"https://exp.example/v/data.img"}]}]}`
	c.srv = httptest.NewTLSServer(http.HandlerFunc(c.handle))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *cluster) handle(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	c.log = append(c.log, r.Method+" "+r.URL.Path)
	c.bodies = append(c.bodies, string(body))
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(401)
		return
	}
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == vmPath && r.Method == http.MethodPatch:
		if r.Header.Get("Content-Type") != "application/merge-patch+json" {
			reply(415, map[string]string{"message": "wrong patch type"})
			return
		}
		var p struct{ Spec map[string]any }
		_ = json.Unmarshal(body, &p)
		for k, v := range p.Spec {
			c.vm[k] = v
		}
		reply(200, map[string]any{"spec": c.vm})
	case r.URL.Path == vmiPath:
		c.vmiReads++
		if c.vmiReads > c.vmiGoneAt {
			reply(404, map[string]string{"reason": "NotFound"})
			return
		}
		reply(200, map[string]any{"status": map[string]any{}})
	case r.URL.Path == exportBase && r.Method == http.MethodPost:
		var o map[string]any
		_ = json.Unmarshal(body, &o)
		name := o["metadata"].(map[string]any)["name"].(string)
		if _, ok := c.exports[name]; ok {
			reply(409, map[string]string{"reason": "AlreadyExists"})
			return
		}
		c.exports[name] = o
		reply(201, o)
	case strings.HasPrefix(r.URL.Path, exportBase+"/"):
		name := strings.TrimPrefix(r.URL.Path, exportBase+"/")
		o, ok := c.exports[name]
		if !ok {
			reply(404, map[string]string{"reason": "NotFound"})
			return
		}
		if r.Method == http.MethodDelete {
			delete(c.exports, name)
			reply(200, map[string]string{"status": "Success"})
			return
		}
		c.exportReads++
		st := map[string]any{"phase": "Pending"}
		if c.exportReads > c.exportReady {
			st["phase"] = c.phase
			if c.statusRef != "" {
				st["tokenSecretRef"] = c.statusRef
			}
			if c.external != "" {
				var ext any
				_ = json.Unmarshal([]byte(c.external), &ext)
				st["links"] = map[string]any{"external": ext, "internal": map[string]any{"volumes": []any{map[string]any{"name": "web01-root", "formats": []any{map[string]any{"format": "raw", "url": "https://virt-export.svc/root.img"}}}}}}
			}
		}
		out := map[string]any{"metadata": o["metadata"], "spec": o["spec"], "status": st}
		reply(200, out)
	case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/v2v-b17/secrets/"):
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/v2v-b17/secrets/")
		tok, ok := c.secret[name]
		if !ok {
			reply(404, map[string]string{"reason": "NotFound"})
			return
		}
		reply(200, map[string]any{"data": map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(tok))}})
	default:
		reply(404, map[string]string{"reason": "NotFound"})
	}
}

func (c *cluster) client() *Client {
	cl, err := New(Config{URL: c.srv.URL, Token: testToken, InsecureTLS: true})
	if err != nil {
		c.t.Fatal(err)
	}
	cl.poll = 2 * time.Millisecond
	return cl
}

func (c *cluster) calls() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.log, "\n")
}

func TestStopPatchesTheRunStrategyHaltedAndWaitsForTheInstanceToGo(t *testing.T) {
	c := newCluster(t)
	c.vmiGoneAt = 3
	cl := c.client()
	ctx := context.Background()
	if err := cl.Stop(ctx, "v2v-b17", "web01", false); err != nil {
		t.Fatal(err)
	}
	if c.vm["runStrategy"] != "Halted" {
		t.Fatalf("vm %v", c.vm)
	}
	if err := cl.WaitStopped(ctx, "v2v-b17", "web01", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if c.vmiReads != 4 {
		t.Fatalf("the instance was read %d times", c.vmiReads)
	}
}

func TestStopOfAVMThatUsesTheOlderRunningFieldPatchesThatField(t *testing.T) {
	c := newCluster(t)
	c.vm = map[string]any{"running": true}
	if err := c.client().Stop(context.Background(), "v2v-b17", "web01", true); err != nil {
		t.Fatal(err)
	}
	if _, set := c.vm["runStrategy"]; set || c.vm["running"] != false {
		t.Fatalf("a VM may not set both fields: %v", c.vm)
	}
}

func TestWaitStoppedGivesUpAtItsLimit(t *testing.T) {
	c := newCluster(t)
	c.vmiGoneAt = 1 << 30
	err := c.client().WaitStopped(context.Background(), "v2v-b17", "web01", 30*time.Millisecond)
	if help.CodeOf(err) != "ocpv-stop-timeout" {
		t.Fatalf("err %v", err)
	}
}

func TestStartRestoresThePreviousRunStrategyOrTheOlderField(t *testing.T) {
	c := newCluster(t)
	c.vm = map[string]any{"runStrategy": "Halted"}
	if err := c.client().Start(context.Background(), "v2v-b17", "web01", "RerunOnFailure", false); err != nil {
		t.Fatal(err)
	}
	if c.vm["runStrategy"] != "RerunOnFailure" {
		t.Fatalf("vm %v", c.vm)
	}
	c.vm = map[string]any{"running": false}
	if err := c.client().Start(context.Background(), "v2v-b17", "web01", "Always", true); err != nil {
		t.Fatal(err)
	}
	if c.vm["running"] != true || c.vm["runStrategy"] != nil {
		t.Fatalf("vm %v", c.vm)
	}
}

func TestStopAndStartRefuseNamesThatAreNotLabels(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	for _, err := range []error{cl.Stop(context.Background(), "../x", "web01", false), cl.Start(context.Background(), "v2v-b17", "A/B", "Always", false),
		cl.CreateExport(context.Background(), "v2v-b17", "bad name", "web01"), cl.DeleteExport(context.Background(), "v2v-b17", "x/../y")} {
		if help.CodeOf(err) != "ocpv-name-invalid" {
			t.Fatalf("err %v", err)
		}
	}
	if len(c.log) != 0 {
		t.Fatalf("a request was made: %v", c.log)
	}
}

func TestCreateExportAsksForTheVMAndLetsTheExportMakeItsTokenSecret(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	if err := cl.CreateExport(context.Background(), "v2v-b17", "v2v-m1-export", "web01"); err != nil {
		t.Fatal(err)
	}
	o := c.exports["v2v-m1-export"]
	spec := o["spec"].(map[string]any)
	src := spec["source"].(map[string]any)
	if o["apiVersion"] != "export.kubevirt.io/v1beta1" || o["kind"] != "VirtualMachineExport" || src["kind"] != "VirtualMachine" || src["apiGroup"] != "kubevirt.io" || src["name"] != "web01" {
		t.Fatalf("export %v", o)
	}
	if _, set := spec["tokenSecretRef"]; set {
		t.Fatal("the export must generate its own token secret")
	}
	// the same export again is not an error: a resumed move asks again
	if err := cl.CreateExport(context.Background(), "v2v-b17", "v2v-m1-export", "web01"); err != nil {
		t.Fatalf("an export that exists is kept: %v", err)
	}
}

func TestWaitExportReadyPollsUntilReadyAndRefusesASkippedExport(t *testing.T) {
	c := newCluster(t)
	c.exportReady = 3
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	if err := cl.WaitExportReady(context.Background(), "v2v-b17", "e1", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if c.exportReads != 4 {
		t.Fatalf("reads %d", c.exportReads)
	}
	c.phase, c.exportReady, c.exportReads = "Skipped", 0, 0
	if err := cl.WaitExportReady(context.Background(), "v2v-b17", "e1", time.Second); help.CodeOf(err) != "ocpv-export-skipped" {
		t.Fatalf("err %v", err)
	}
	c.phase, c.exportReady, c.exportReads = "Pending", 1<<30, 0
	if err := cl.WaitExportReady(context.Background(), "v2v-b17", "e1", 30*time.Millisecond); help.CodeOf(err) != "ocpv-export-timeout" {
		t.Fatalf("err %v", err)
	}
}

func TestExportLinksPreferTheExternalLinksChooseGzipElseRawAndReadTheToken(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	l, err := cl.ExportLinks(context.Background(), "v2v-b17", "e1")
	if err != nil {
		t.Fatal(err)
	}
	if l.Token != exportToken || !strings.Contains(l.Cert, "BEGIN CERTIFICATE") {
		t.Fatalf("links %+v", l)
	}
	if len(l.Volumes) != 2 || l.Volumes[0] != (ExportVolume{Name: "web01-root", Format: "gzip", URL: "https://exp.example/v/root.img.gz"}) ||
		l.Volumes[1] != (ExportVolume{Name: "web01-data", Format: "raw", URL: "https://exp.example/v/data.img"}) {
		t.Fatalf("volumes %+v", l.Volumes)
	}
}

func TestExportLinksRefuseAnExportWithOnlyInternalLinksOrOnlyAnArchiveFormat(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	c.external = ""
	if _, err := cl.ExportLinks(context.Background(), "v2v-b17", "e1"); help.CodeOf(err) != "ocpv-export-no-external-link" {
		t.Fatalf("err %v", err)
	}
	c.external = `{"volumes":[{"name":"web01-root","formats":[{"format":"tar.gz","url":"https://exp.example/a.tar.gz"},{"format":"dir","url":"https://exp.example/d/"}]}]}`
	if _, err := cl.ExportLinks(context.Background(), "v2v-b17", "e1"); help.CodeOf(err) != "ocpv-export-format-unsupported" {
		t.Fatalf("err %v", err)
	}
}

func TestExportLinksFindTheTokenSecretByTheNameTheControllerGivesWhenStatusNamesNone(t *testing.T) {
	c := newCluster(t)
	c.statusRef = ""
	c.secret = map[string]string{"export-token-e1": exportToken}
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	l, err := cl.ExportLinks(context.Background(), "v2v-b17", "e1")
	if err != nil || l.Token != exportToken {
		t.Fatalf("%v %+v", err, l)
	}
}

func TestDeleteExportRemovesItAndAnExportThatIsGoneIsDone(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	if err := cl.DeleteExport(context.Background(), "v2v-b17", "e1"); err != nil {
		t.Fatal(err)
	}
	if len(c.exports) != 0 {
		t.Fatal("still there")
	}
	if err := cl.DeleteExport(context.Background(), "v2v-b17", "e1"); err != nil {
		t.Fatalf("a second delete: %v", err)
	}
}

func TestNoExportAnswerOrErrorShowsTheExportTokenOrTheClusterToken(t *testing.T) {
	c := newCluster(t)
	cl := c.client()
	_ = cl.CreateExport(context.Background(), "v2v-b17", "e1", "web01")
	c.mu.Lock()
	c.external = `{"volumes":[{"name":"v","formats":[{"format":"zip","url":"https://exp.example/` + exportToken + `"}]}]}`
	c.mu.Unlock()
	_, err := cl.ExportLinks(context.Background(), "v2v-b17", "e1")
	if err == nil || strings.Contains(err.Error(), exportToken) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err %v", err)
	}
}
