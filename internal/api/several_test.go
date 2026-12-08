package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

const severalSources = `sources:
  - name: london-vc
    kind: vcenter
    url: https://vc.example/sdk
    thumbprint: AA:BB
    default: true
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: "12:34"
  - name: vbr-a
    kind: vbr
    url: https://vbr-a.example:9419
    insecureTls: true
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    insecureTls: true
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    insecureTls: true
  - name: ocp-b
    kind: ocpv
    url: https://api.b.example:6443
    insecureTls: true
`

// severalSeen are the settings each source call was made with.
type severalSeen struct {
	vcenters []nfc.VCenterConfig
	vbrs     []vbr.Config
	hvs      []hyperv.Config
	ocps     []ocpv.Config
}

// withSeveralSources puts a set of sources with only a sources file in force and records each connection's settings.
func (e *env) withSeveralSources(t *testing.T) *severalSeen {
	t.Helper()
	env := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range []string{"london-vc", "paris-vc", "vbr-a", "hv-a"} {
		env[sources.LoginVar(n, sources.UsernamePart)] = "user-" + n
		env[sources.LoginVar(n, sources.PasswordPart)] = "pw-" + n
	}
	for _, n := range []string{"ocp-a", "ocp-b"} {
		env[sources.LoginVar(n, sources.TokenPart)] = "token-" + n
	}
	set, err := sources.Load(func(k string) string { return env[k] }, func(string) ([]byte, error) { return []byte(severalSources), nil })
	if err != nil {
		t.Fatal(err)
	}
	e.held.Swap(set)
	seen := &severalSeen{}
	m := &e.deps.Moves
	m.ListVMs = func(_ context.Context, cfg nfc.VCenterConfig, _ string) ([]vsphere.VM, error) {
		seen.vcenters = append(seen.vcenters, cfg)
		return nil, nil
	}
	m.NewBackup = func(cfg vbr.Config) (engine.Backup, error) {
		seen.vbrs = append(seen.vbrs, cfg)
		return nil, errors.New("no VBR in this test")
	}
	m.NewHyperV = func(cfg hyperv.Config) (moves.HyperV, error) {
		seen.hvs = append(seen.hvs, cfg)
		return e.hv, nil
	}
	m.NewOCPV = func(cfg ocpv.Config) (moves.OCPV, error) {
		seen.ocps = append(seen.ocps, cfg)
		return e.oc, nil
	}
	e.h = New(e.deps)
	return seen
}

func TestTheVMListingsTakeTheSourceToList(t *testing.T) {
	e := newEnv(t, 0)
	seen := e.withSeveralSources(t)
	for _, path := range []string{"/vsphere/vms?source=paris-vc", "/hyperv/vms?source=hv-a", "/ocpv/vms?namespace=apps&source=ocp-b"} {
		if rec := get(e.h, path); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	_ = get(e.h, "/vbr/vms?source=vbr-a")
	_ = get(e.h, "/vbr/vms/web01/restore-points?source=vbr-a")
	if len(seen.vcenters) != 1 || seen.vcenters[0].User != "user-paris-vc" {
		t.Errorf("vCenter: %+v", seen.vcenters)
	}
	if len(seen.hvs) != 1 || seen.hvs[0].Username != "user-hv-a" {
		t.Errorf("Hyper-V: %+v", seen.hvs)
	}
	if len(seen.ocps) != 1 || seen.ocps[0].Token != "token-ocp-b" {
		t.Errorf("OpenShift: %+v", seen.ocps)
	}
	if len(seen.vbrs) != 2 || seen.vbrs[0].Username != "user-vbr-a" || seen.vbrs[1].Username != "user-vbr-a" {
		t.Errorf("VBR: %+v", seen.vbrs)
	}
}

func TestAListingThatNamesNoUsableSourceIsTheCallersToFix(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	for path, code := range map[string]string{
		"/ocpv/vms?namespace=apps":         "source-name-required",
		"/vsphere/vms?source=rome-vc":      "source-unknown",
		"/hyperv/vms?source=paris-vc":      "source-kind-mismatch",
		"/vbr/vms?source=ocp-a":            "source-kind-mismatch",
		"/ocpv/vms?namespace=a&source=x-1": "source-unknown",
	} {
		rec := get(e.h, path)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
			continue
		}
		wantErrorCode(t, decodeError(t, rec), code)
	}
}

func TestAPlanAnswerNamesItsSourceAndThePlanOnlyANonDefaultOne(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	rec := post(e.h, "/plans", proposeBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	sp := decode[store.SavedPlan](t, rec)
	if sp.SourceName != "london-vc" || sp.Plan.SourceName != "" {
		t.Fatalf("default: answer %q, plan %q", sp.SourceName, sp.Plan.SourceName)
	}
	rec = post(e.h, "/plans", `{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20","sourceName":"paris-vc"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	sp = decode[store.SavedPlan](t, rec)
	if sp.SourceName != "paris-vc" || sp.Plan.SourceName != "paris-vc" || sp.Plan.VM.VCenter != "https://vc-paris.example.com/sdk" {
		t.Fatalf("named: answer %q, plan %q, vcenter %q", sp.SourceName, sp.Plan.SourceName, sp.Plan.VM.VCenter)
	}
}

func TestTheMoveListFiltersBySource(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	london := &store.SourceRef{Name: "london-vc", Kind: "vcenter", Address: "https://vc.example"}
	paris := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	for _, rec := range []store.Record{
		{ID: "a1", Source: london, Outcome: store.Outcome{Status: store.StatusSucceeded}},
		{ID: "b2", Source: paris, Outcome: store.Outcome{Status: store.StatusSucceeded}},
		// made before sources were named: its plan's vCenter is London's
		{ID: "c3", Plan: plan.Plan{VM: plan.Source{VCenter: "https://vc.example/sdk"}}, Outcome: store.Outcome{Status: store.StatusSucceeded}},
	} {
		if err := e.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(path string) []string {
		var out []string
		for _, r := range decode[[]store.Record](t, get(e.h, path)) {
			out = append(out, r.ID)
		}
		return out
	}
	if got := ids("/moves?source=paris-vc"); len(got) != 1 || got[0] != "b2" {
		t.Errorf("paris: %v", got)
	}
	if got := ids("/moves?source=london-vc"); len(got) != 2 || got[0] != "a1" || got[1] != "c3" {
		t.Errorf("london: %v", got)
	}
	if got := ids("/moves"); len(got) != 3 {
		t.Errorf("all: %v", got)
	}
}

func TestAPlanForASourceThatCannotBeChosenIsRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	for body, code := range map[string]string{
		`{"vm":"app01","subnet":"sn-1","sourceName":"rome-vc"}`:                              "source-unknown",
		`{"vm":"db","subnet":"sn-1","source":"ocpv","namespace":"apps","profile":"bx2-2x8"}`: "source-name-required",
	} {
		rec := post(e.h, "/plans", body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), code) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestAResumeOfAMoveWhoseSourceIsGoneIsAConflict(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	rec := store.Record{ID: "r1", Outcome: store.Outcome{Status: store.StatusRunning},
		Source: &store.SourceRef{Name: "rome-vc", Kind: "vcenter", Address: "https://vc-rome.example.com"}}
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	got := post(e.h, "/moves/r1/resume", "")
	if got.Code != http.StatusConflict {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	wantErrorCode(t, decodeError(t, got), "source-removed")
}

func TestMoveAnswersNameTheirSource(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	paris := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	if err := e.st.SaveRecord(store.Record{ID: "b2", Source: paris, Outcome: store.Outcome{Status: store.StatusSucceeded}}); err != nil {
		t.Fatal(err)
	}
	if v := decode[MoveView](t, get(e.h, "/moves/b2")); v.SourceName != "paris-vc" {
		t.Errorf("one move: %q", v.SourceName)
	}
	if list := decode[[]MoveItem](t, get(e.h, "/moves")); len(list) != 1 || list[0].SourceName != "paris-vc" || list[0].ID != "b2" {
		t.Errorf("list: %+v", list)
	}
}

func loadSources(t *testing.T, body string, names ...string) *sources.Set {
	t.Helper()
	env := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range names {
		env[sources.LoginVar(n, sources.UsernamePart)] = "user-" + n
		env[sources.LoginVar(n, sources.PasswordPart)] = "pw-" + n
		env[sources.LoginVar(n, sources.TokenPart)] = "token-" + n
	}
	set, err := sources.Load(func(k string) string { return env[k] }, func(string) ([]byte, error) { return []byte(body), nil })
	if err != nil {
		t.Fatal(err)
	}
	return set
}

const twoHostsTwoClusters = `sources:
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    insecureTls: true
    default: true
  - name: hv-b
    kind: hyperv
    url: https://hv-b.example:5986/wsman
    share: '\\hv-b\VMs'
    insecureTls: true
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    insecureTls: true
    default: true
  - name: ocp-b
    kind: ocpv
    url: https://api.b.example:6443
    insecureTls: true
`

const onlyTheBs = `sources:
  - name: hv-b
    kind: hyperv
    url: https://hv-b.example:5986/wsman
    share: '\\hv-b\VMs'
    insecureTls: true
  - name: ocp-b
    kind: ocpv
    url: https://api.b.example:6443
    insecureTls: true
`

// A saved plan for the default source names no source in its plan. If the default changes before it starts (the source
// is removed, or another is made the default), it must not start on the new default, which may hold another VM of the
// same name: it starts on the source it was proposed from, or not at all.
func TestASavedPlanStartsOnTheSourceItWasProposedFrom(t *testing.T) {
	for _, c := range []struct{ kind, body, was string }{
		{"hyperv", hvProposeBody + `}`, "hv-a"},
		{"ocpv", ocProposeBody + `}`, "ocp-a"},
	} {
		e := newEnv(t, 0)
		seen := e.withSeveralSources(t)
		e.held.Swap(loadSources(t, twoHostsTwoClusters, "hv-a", "hv-b", "ocp-a", "ocp-b"))
		rec := post(e.h, "/plans", c.body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: propose: %d %s", c.kind, rec.Code, rec.Body)
		}
		sp := decode[store.SavedPlan](t, rec)
		if sp.SourceName != c.was || sp.Plan.SourceName != "" {
			t.Fatalf("%s: saved %q, plan %q", c.kind, sp.SourceName, sp.Plan.SourceName)
		}
		e.held.Swap(loadSources(t, onlyTheBs, "hv-b", "ocp-b"))
		before := len(seen.hvs) + len(seen.ocps)
		got := post(e.h, "/moves", `{"mode":"cold","planId":"`+sp.ID+`"}`)
		if got.Code < 400 || got.Code >= 500 || !strings.Contains(got.Body.String(), "source-unknown") {
			t.Errorf("%s: start: %d %s", c.kind, got.Code, got.Body)
		}
		if n := len(seen.hvs) + len(seen.ocps); n != before {
			t.Errorf("%s: a source was connected to for a plan whose source is gone", c.kind)
		}
	}
}

func TestExportFiltersBySourceAndIdsStillWork(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	london := &store.SourceRef{Name: "london-vc", Kind: "vcenter", Address: "https://vc.example"}
	paris := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	for _, rec := range []store.Record{
		{ID: "a1", Source: london, Outcome: store.Outcome{Status: store.StatusSucceeded}},
		{ID: "b2", Source: paris, Outcome: store.Outcome{Status: store.StatusSucceeded}},
		{ID: "c3", Plan: plan.Plan{VM: plan.Source{VCenter: "https://vc.example/sdk"}}, Outcome: store.Outcome{Status: store.StatusSucceeded}},
	} {
		if err := e.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	rec := get(e.h, "/moves/export?source=london-vc")
	if rec.Code != 200 || rec.Header().Get(ExportCountHeader) != "2" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	files := untar(t, rec)
	if files["a1/record.json"] == "" || files["c3/record.json"] == "" || files["b2/record.json"] != "" {
		t.Errorf("files: %v", files)
	}
	if !strings.Contains(files["manifest.json"], `"source": "london-vc"`) {
		t.Errorf("manifest: %s", files["manifest.json"])
	}
	rec = get(e.h, "/moves/export?source=paris-vc&id=a1&id=b2")
	if n := rec.Header().Get(ExportCountHeader); n != "1" {
		t.Errorf("ids with source: count %s", n)
	}
	if rec = get(e.h, "/moves/export?id=nope&source=paris-vc"); rec.Code != 404 {
		t.Errorf("unknown id: %d", rec.Code)
	}
}
