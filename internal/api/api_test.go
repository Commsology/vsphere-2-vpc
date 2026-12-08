// Copied from veeam-vpc-restore@14e0e58 internal/api/api_test.go; changed: the module path; a test environment with the real runner and a fake mover in place of the VBR fakes; the login test covers every route; the no-secret test.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const (
	secretPW  = "s3cr3t-vc-password"
	secretKey = "s3cr3t-ibm-api-key"
	gib       = int64(1) << 30
)

var testEnv = map[string]string{
	"IC_API_KEY": secretKey, "GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": secretPW, "GOVC_THUMBPRINT": "AA:BB",
	"HYPERV_URL": "https://hv.example:5986/wsman", "HYPERV_USERNAME": "Administrator", "HYPERV_PASSWORD": hvTestPassword, "HYPERV_SHARE": `\\hv.example\VMShare`,
	"OCPV_API_URL": "https://api.sno.example:6443", "OCPV_TOKEN": ocTestToken,
}

// fakeAuth lets "Bearer tok" in, refuses a missing header with 401 and "Bearer outsider" with 403, as the real
// authorizer does.
type fakeAuth struct{ err error }

func (f *fakeAuth) Authorize(_ context.Context, header string) (auth.Identity, error) {
	switch {
	case f.err != nil:
		return auth.Identity{}, f.err
	case header == "":
		return auth.Identity{}, &auth.Error{Status: 401, Message: help.Text("auth-header-missing"), Next: "sign in", Code: "auth-header-missing", Help: help.Link("auth-header-missing")}
	case header == "Bearer outsider":
		return auth.Identity{}, &auth.Error{Status: 403, Message: help.Text("not-in-access-group", "ag-1"), Next: "ask for access", Code: "not-in-access-group", Help: help.Link("not-in-access-group")}
	}
	return auth.Identity{IAMID: "IBMid-1", Email: "neil@example.com", AccountID: "acct"}, nil
}

type fakeSource struct {
	source.Source
	findErr error
}

func (f *fakeSource) FindVM(_ context.Context, n string) (string, error) {
	if f.findErr != nil {
		return "", f.findErr
	}
	if n == "app01" || n == "vm-9" {
		return "vm-9", nil
	}
	return "", errors.New("not found")
}

func (f *fakeSource) Describe(context.Context, string) (source.VMInfo, error) {
	return source.VMInfo{VM: vsphere.VM{Moref: "vm-9", Name: "App 01", PowerState: "poweredOff", Firmware: "efi", GuestID: "ubuntu64Guest",
		GuestOS: "Ubuntu Linux (64-bit)", NumCPU: 3, MemoryMB: 8192,
		Disks: []vsphere.Disk{
			{Key: 2000, Label: "Hard disk 1", CapacityBytes: 300 * gib, Datastore: "ds1", DatastoreType: "VMFS"},
			{Key: 2001, Label: "Hard disk 2", CapacityBytes: 20*gib + 1, Datastore: "ds2", DatastoreType: "NFS"},
		}}, ToolsGuestName: "Ubuntu 24.04.3 LTS"}, nil
}

type fakeVPC struct {
	vpc.Client
	subnet vpc.SubnetDetail
	// the serial console: the text and error SerialConsole answers, and the server ids it was asked for
	console    string
	consoleErr error
	consoled   []string
	consoleMax int
	consoleOpt vpc.ConsoleRead
	// the bare metal console: the text and error BareMetalConsoleTail answers, and the server ids it was asked for
	bmConsole    string
	bmConsoleErr error
	bmConsoled   []string
}

func (f *fakeVPC) BareMetalConsoleTail(_ context.Context, id string, _ time.Duration, _ int) (string, error) {
	f.bmConsoled = append(f.bmConsoled, id)
	return f.bmConsole, f.bmConsoleErr
}

func (f *fakeVPC) SerialConsoleTail(_ context.Context, id string, _ time.Duration, opt vpc.ConsoleRead) (string, error) {
	f.consoled, f.consoleMax, f.consoleOpt = append(f.consoled, id), opt.Max, opt
	return f.console, f.consoleErr
}

func (f *fakeVPC) ImageMinimumGB(context.Context, string) (int, error) { return 10, nil }
func (f *fakeVPC) Profiles(context.Context) ([]vpc.Profile, error) {
	return []vpc.Profile{{Name: "bx2-4x16", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}, {Name: "bx3d-2x10", Family: "balanced"}}, nil
}
func (f *fakeVPC) Images(context.Context) ([]vpc.Image, error) {
	return []vpc.Image{{Name: "ibm-ubuntu-24-04-3-minimal-amd64-2", OS: "Ubuntu Linux ubuntu-24-04-amd64"}}, nil
}
func (f *fakeVPC) SubnetByID(context.Context, string) (vpc.SubnetDetail, error) { return f.subnet, nil }
func (f *fakeVPC) RegionSubnets(context.Context) ([]vpc.Subnet, error) {
	return []vpc.Subnet{{ID: f.subnet.ID, Name: f.subnet.Name, VPC: f.subnet.VPC}}, nil
}
func (f *fakeVPC) SubnetAddresses(context.Context, string, string) (vpc.SubnetAddresses, error) {
	return vpc.SubnetAddresses{Name: f.subnet.Name, CIDR: f.subnet.CIDR}, nil
}

// fakeMover saves records as the engine does and holds each move until its context ends or the test releases it.
type fakeMover struct {
	moves.Mover
	st *store.FileStore

	mu        sync.Mutex
	gates     map[string]chan struct{}
	closedBy  string // who the last ClosePublish call named
	keptHours int    // the hours of the last KeepFailed call
}

func (f *fakeMover) gate(id string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gates[id] == nil {
		f.gates[id] = make(chan struct{})
	}
	return f.gates[id]
}

func (f *fakeMover) run(ctx context.Context, rec store.Record, o engine.Options) (store.Record, error) {
	_ = f.st.SaveRecord(rec)
	select {
	case <-ctx.Done():
		rec.Outcome.Status, rec.Outcome.ErrorCode = store.StatusFailed, "move-cancelled"
	case <-f.gate(o.ID):
		rec.Outcome.Status = store.StatusSucceeded
	}
	_ = f.st.SaveRecord(rec)
	return rec, nil
}

func (f *fakeMover) Move(ctx context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	return f.run(ctx, store.Record{ID: o.ID, StartedBy: o.StartedBy, Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}, o)
}

func (f *fakeMover) MoveWarm(ctx context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	return f.run(ctx, store.Record{ID: o.ID, StartedBy: o.StartedBy, Plan: p, Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}}, o)
}

func (f *fakeMover) ClosePublish(_ context.Context, id, by string) error {
	f.closedBy = by
	return help.Errorf("release-move-no-publish", id)
}

func (f *fakeMover) Release(_ context.Context, id string) error {
	return help.Errorf("release-move-succeeded", id)
}

type env struct {
	hv    *fakeHyperVHost
	oc    *fakeOCPVCluster
	dir   string
	st    *store.FileStore
	fm    *fakeMover
	src   *fakeSource
	run   *runner.Runner
	h     http.Handler
	deps  Deps
	cloud *fakeVPC
	// held is the set of sources in force; it holds none until a test puts one in
	held    *sources.Holder
	mu      sync.Mutex
	signals []int
}

func newEnv(t *testing.T, limit int) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{dir: dir, st: store.NewFileStore(dir), src: &fakeSource{}, held: sources.NewHolder(nil)}
	e.fm = &fakeMover{st: e.st, gates: map[string]chan struct{}{}}
	e.hv = &fakeHyperVHost{vm: hvTestVM("Off")}
	e.oc = &fakeOCPVCluster{vm: ocTestVM("Stopped")}
	cloud := &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}}
	e.cloud = cloud
	d := moves.Deps{
		Store:     e.st,
		Sources:   e.held,
		Getenv:    func(k string) string { return testEnv[k] },
		NewSource: func(context.Context, nfc.VCenterConfig) (moves.VMSource, error) { return e.src, nil },
		NewVPC:    func(string, string) (moves.VPC, error) { return cloud, nil },
		// every vCenter listing fails with a text that quotes the login, as vCenter's errors can
		ListVMs: func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
			return nil, errors.New("login to https://admin:" + secretPW + "@vc.example/sdk failed (key " + secretKey + ")")
		},
		NewEngine:       func(source.Source, vpc.Client, *store.FileStore) moves.Mover { return e.fm },
		NewOVAEngine:    func(vpc.Client, *store.FileStore) moves.Mover { return e.fm },
		NewHyperV:       func(hyperv.Config) (moves.HyperV, error) { return e.hv, nil },
		NewHyperVEngine: func(*engine.HyperVSource, vpc.Client, *store.FileStore) moves.Mover { return e.fm },
		NewOCPV:         func(ocpv.Config) (moves.OCPV, error) { return e.oc, nil },
		Reader:          func() []byte { return append([]byte("\x7fELF"), make([]byte, 64)...) },
		Locks: moves.Locks{Lock: moves.LockPid, Held: moves.PidFileHeld, Pid: os.Getpid,
			Signal: func(pid int) error { e.mu.Lock(); defer e.mu.Unlock(); e.signals = append(e.signals, pid); return nil }},
	}
	n := 0
	var idMu sync.Mutex
	e.run = runner.New(context.Background(), runner.Config{Moves: d, DataDir: dir, Limit: limit,
		NewID: func() string { idMu.Lock(); defer idMu.Unlock(); n++; return fmt.Sprintf("m%d", n) }})
	t.Cleanup(func() { e.run.Terminate(); e.run.Wait() })
	e.deps = Deps{Auth: &fakeAuth{}, Moves: d, Runner: e.run}
	e.h = New(e.deps)
	return e
}

func call(h http.Handler, method, path, body, authz string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, Prefix+path, strings.NewReader(body))
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	return call(h, "GET", path, "", "Bearer tok")
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	return call(h, "POST", path, body, "Bearer tok")
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON of the wanted shape: %v: %s", err, rec.Body)
	}
	return v
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorBody {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q, body %s", ct, rec.Body)
	}
	e := decode[errorBody](t, rec)
	if e.Error == "" || e.Next == "" {
		t.Fatalf("error and next must both be set: %+v", e)
	}
	return e
}

const proposeBody = `{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20"}`

// proposed makes a plan through the API, as a caller does.
func (e *env) proposed(t *testing.T, body string) store.SavedPlan {
	t.Helper()
	rec := post(e.h, "/plans", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("propose status %d: %s", rec.Code, rec.Body)
	}
	return decode[store.SavedPlan](t, rec)
}

// planJSON is a proposed plan as an inline plan body, made a different move by name and VM.
func (e *env) planJSON(t *testing.T, mode, name, moref string) string {
	t.Helper()
	p := e.proposed(t, proposeBody).Plan
	p.Mode, p.Target.Name, p.VM.MoRef, p.Target.IP = mode, name, moref, ""
	if mode == plan.ModeWarm {
		w := plan.WarmSettings{}.WithDefaults()
		p.Warm = &w
	}
	b, _ := json.Marshal(map[string]any{"mode": mode, "plan": p})
	return string(b)
}

func (e *env) runningRecord(t *testing.T, id string, warm bool) store.Record {
	t.Helper()
	rec := store.Record{ID: id, Plan: plan.Plan{Version: 1, Mode: plan.ModeCold, VM: plan.Source{VCenter: "vc1", MoRef: "vm-" + id, Name: id},
		Target: plan.Target{Region: "eu-de", VPC: "v2v-vpc", Subnet: "v2v-sn", Name: id}},
		Outcome: store.Outcome{Status: store.StatusRunning}}
	if warm {
		rec.Warm = &store.Warm{}
		rec.Plan.Mode = plan.ModeWarm
	}
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestHealthzNeedsNoLoginAndReportsTheVersion(t *testing.T) {
	old := version.Version
	version.Version = "v1.2.3"
	t.Cleanup(func() { version.Version = old })
	rec := call(New(Deps{}), "GET", "/healthz", "", "")
	var body struct{ Status, Version string }
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || body.Version != "v1.2.3" {
		t.Fatalf("%+v", body)
	}
}

func TestUnknownPathUsesTheErrorShape(t *testing.T) {
	rec := call(New(Deps{}), "GET", "/nope", "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	decodeError(t, rec)
}

func TestWrongMethodIs405WithTheErrorShape(t *testing.T) {
	rec := call(New(Deps{}), "POST", "/healthz", "", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("status %d Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	decodeError(t, rec)
}

// concretePath fills a route's path parameters with values.
func concretePath(path string) string {
	return strings.NewReplacer("{id}", "m1", "{code}", "plan-no-zone", "{name}", "web01").Replace(path)
}

// publicRoutes are the only calls that need no login: the health check, the fixed help table that the sign-in page links
// to, and the sign-in itself.
var publicRoutes = map[string]bool{"GET /healthz": true, "GET /help": true, "GET /help/{code}": true, "POST /session": true}

func TestOnlyTheFixedPublicCallsNeedNoLogin(t *testing.T) {
	e := newEnv(t, 0)
	for _, rt := range (&Server{}).routes() {
		path := concretePath(rt.path)
		if rt.public {
			if !publicRoutes[rt.method+" "+rt.path] {
				t.Errorf("%s %s is public; only %v may be", rt.method, rt.path, publicRoutes)
			}
			continue
		}
		if rec := call(e.h, rt.method, path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with no header: %d, want 401", rt.method, rt.path, rec.Code)
		}
		if rec := call(e.h, rt.method, path, "", "Bearer outsider"); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s for a caller outside the group: %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
}

// attnRunner reports a message that quotes the secrets as why a move was not resumed.
type attnRunner struct{ Runner }

func (attnRunner) Attention(string) (help.Message, bool) {
	return help.Message{Code: "resume-at-start-refused", Message: "login to https://admin:" + secretPW + "@vc/sdk failed with " + secretKey, Help: help.Link("resume-at-start-refused")}, true
}

func TestNoSecretInAnyAnswer(t *testing.T) {
	e := newEnv(t, 0)
	vbrFake := e.withVBR() // VBR_PASSWORD is set, and every VBR call fails with a text that quotes it
	vbrFake.err = errors.New("login to https://svc:" + secretVBR + "@vbr.example:9419 failed")
	quote := "login to https://admin:" + secretPW + "@vc.example/sdk failed (key " + secretKey + ")"
	e.cloud.console = "app01 login: " + quote
	// a finished move and a running warm move whose engine text quotes the secrets
	for id, status := range map[string]string{"m1": store.StatusFailed, "w1": store.StatusRunning} {
		rec := e.runningRecord(t, id, true)
		rec.Outcome.Status, rec.Outcome.Error = status, quote
		rec.Steps = []store.Step{{Name: "convert", Err: quote}}
		rec.Ledger.Entries = []store.Entry{{Type: "instance", Name: id, ID: "inst-" + id, State: store.EntryKept}}
		if err := e.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveKey(id, []byte("-----BEGIN KEY-----\nKEYFILESECRET\n")); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveToken(id, "TOKENFILESECRET"); err != nil {
			t.Fatal(err)
		}
		if err := e.st.AppendLog(id, "connecting to https://admin:"+secretPW+"@vc.example/sdk with "+secretKey); err != nil {
			t.Fatal(err)
		}
	}
	e.src.findErr = errors.New(quote)
	withAttention := e.deps
	withAttention.Runner = attnRunner{e.run}
	handlers := map[string]http.Handler{"real runner": e.h, "attention": New(withAttention)}
	secrets := []string{secretPW, secretKey, secretVBR, "KEYFILESECRET", "TOKENFILESECRET"}
	veeamBody := `{"source":"veeam","vm":"web01","subnet":"sn-1","profile":"bx2-2x8"}`
	bodies := map[string]string{"POST /plans": proposeBody, "POST /plans/check": `{}`, "POST /moves": `{"mode":"cold","plan":{}}`}
	check := func(what, body string) {
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("%s answered with %q: %s", what, s, body)
			}
		}
	}
	for hname, h := range handlers {
		for _, rt := range (&Server{}).routes() {
			for _, id := range []string{"m1", "w1"} {
				if id == "w1" && (strings.HasSuffix(rt.path, "/cancel") || strings.HasSuffix(rt.path, "/resume") || strings.HasSuffix(rt.path, "/release")) {
					continue // these would start the fake engine's unimplemented calls on a running record
				}
				path := strings.NewReplacer("{id}", id, "{code}", "plan-no-zone", "{name}", "web01").Replace(rt.path)
				if rt.path == "/moves/export" {
					path += "?id=" + id
				}
				req := httptest.NewRequest(rt.method, Prefix+path, strings.NewReader(bodies[rt.method+" "+rt.path]))
				req.Header.Set("Authorization", "Bearer tok")
				// a stream of a running move stays open; the client leaves after a moment
				ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req.WithContext(ctx))
				cancel()
				body := rec.Body.String()
				if rt.path == "/moves/export" { // the answer is an archive: check what is inside it
					for name, content := range untar(t, rec) {
						check(hname+" export "+name, content)
					}
				}
				check(hname+" "+rt.method+" "+path, body)
			}
		}
	}
	for hname, h := range handlers {
		check(hname+" POST /plans (Veeam)", post(h, "/plans", veeamBody).Body.String())
	}
	// the answers still say something, with the secrets hidden
	if body := get(e.h, "/moves/m1").Body.String(); !strings.Contains(body, "****") {
		t.Errorf("the record was not shown redacted: %s", body)
	}
	if body := get(New(withAttention), "/moves/m1").Body.String(); !strings.Contains(body, `"attention"`) {
		t.Errorf("no attention in the view: %s", body)
	}
	if rec := get(e.h, "/vsphere/vms"); !strings.Contains(rec.Body.String(), "****") {
		t.Errorf("the vCenter list error was not shown redacted: %s", rec.Body)
	}
	if rec := get(e.h, "/vbr/vms"); !strings.Contains(rec.Body.String(), "****") {
		t.Errorf("the VBR error was not shown redacted: %s", rec.Body)
	}
	if rec := post(e.h, "/plans", proposeBody); !strings.Contains(rec.Body.String(), "****") {
		t.Errorf("the vCenter error was not shown redacted: %s", rec.Body)
	}
	if logText := get(e.h, "/moves/m1/log").Body.String(); !strings.Contains(logText, "****") {
		t.Errorf("the log was not shown redacted: %s", logText)
	}
}

func TestAnErrorFromTheLoginCheckThatQuotesASecretIsRedacted(t *testing.T) {
	e := newEnv(t, 0)
	h := New(Deps{Auth: &fakeAuth{err: errors.New("iam said " + secretKey)}, Moves: moves.Deps{Getenv: func(k string) string { return testEnv[k] }}})
	_ = e
	rec := get(h, "/plans")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), secretKey) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestProposeThroughAPIReadsTheMappingName(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/plans", `{"vm":"app01","subnet":"sn-1","mapping":"nope"}`)
	if rec.Code == http.StatusCreated || !strings.Contains(rec.Body.String(), "mapping-not-found") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
