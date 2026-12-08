package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const twoVCenters = `sources:
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example.com/sdk
    thumbprint: AB:CD
    default: true
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: "12:34"
`

func (h *harness) holdTwoVCenters(t *testing.T) {
	t.Helper()
	e := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range []string{"london-vc", "paris-vc"} {
		e[sources.LoginVar(n, sources.UsernamePart)] = "user-" + n
		e[sources.LoginVar(n, sources.PasswordPart)] = "pw-" + n
	}
	set, err := sources.Load(func(k string) string { return e[k] }, func(string) ([]byte, error) { return []byte(twoVCenters), nil })
	if err != nil {
		t.Fatal(err)
	}
	h.sources.Swap(set)
}

func TestAStartedMoveKeepsItsSourceInItsRecordFromTheFirstSave(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	p := testPlan("app01", "vm-12", "", 1)
	p.VM.VCenter = "https://vc-paris.example.com/sdk"
	rec, err := h.r.Start(plan.ModeCold, p, "")
	if err != nil {
		t.Fatal(err)
	}
	want := store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	if rec.Source == nil || *rec.Source != want {
		t.Fatalf("record source = %+v", rec.Source)
	}
	expectStarted(t, h.fm, "m1")
	h.fm.mu.Lock()
	o := h.fm.opts["m1"]
	h.fm.mu.Unlock()
	if o.Source == nil || *o.Source != want {
		t.Fatalf("the engine was given source %+v", o.Source)
	}
	h.fm.release("m1")
	waitStatus(t, h.st, "m1", store.StatusSucceeded)
}

func TestAResumeOfAMoveWhoseSourceIsGoneIsRefusedAtOnce(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	rec := store.Record{ID: "r1", Plan: testPlan("app01", "vm-12", "", 1), Outcome: store.Outcome{Status: store.StatusRunning},
		Source: &store.SourceRef{Name: "rome-vc", Kind: "vcenter", Address: "https://vc-rome.example.com"}}
	if err := h.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := h.r.Resume("r1"); help.CodeOf(err) != "source-removed" {
		t.Fatalf("resume: %v", err)
	}
	if h.r.Running("r1") {
		t.Fatal("the move was resumed")
	}
}

// holdSecondVCenter puts in force the legacy vCenter of testEnv and a second vCenter, vc-two, at https://vc2/sdk.
func (h *harness) holdSecondVCenter(t *testing.T) {
	t.Helper()
	e := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml",
		sources.LoginVar("vc-two", sources.UsernamePart): "u", sources.LoginVar("vc-two", sources.PasswordPart): "p"}
	for k, v := range testEnv {
		e[k] = v
	}
	body := "sources:\n  - name: vc-two\n    kind: vcenter\n    url: https://vc2/sdk\n    thumbprint: CC:DD\n"
	set, err := sources.Load(func(k string) string { return e[k] }, func(string) ([]byte, error) { return []byte(body), nil })
	if err != nil {
		t.Fatal(err)
	}
	h.sources.Swap(set)
}

const twoHostsTwoClusters = `sources:
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    insecureTls: true
    default: true
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    insecureTls: true
    default: true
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

func loadBody(t *testing.T, body string, names ...string) *sources.Set {
	t.Helper()
	e := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range names {
		for _, part := range []string{sources.UsernamePart, sources.PasswordPart, sources.TokenPart} {
			e[sources.LoginVar(n, part)] = "login-" + n
		}
	}
	set, err := sources.Load(func(k string) string { return e[k] }, func(string) ([]byte, error) { return []byte(body), nil })
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// A batch entry checked against the default Hyper-V host or OpenShift cluster starts there in its wave, or not at all:
// never on another host or cluster that has become the default meanwhile and may hold a VM of the same name.
func TestABatchEntryStartsOnTheSourceItWasCheckedAgainst(t *testing.T) {
	for _, c := range []struct{ kind, was string }{{plan.SourceHyperV, "hv-a"}, {plan.SourceOCPV, "ocp-a"}} {
		h := setup(t, 0)
		h.sources.Swap(loadBody(t, onlyTheBs, "hv-b", "ocp-b"))
		p := testPlan("web01", "", "", 1)
		p.Kind, p.VM = c.kind, plan.Source{Name: "web01"}
		id, err := h.r.StartBatch([]batch.Checked{{Entry: batch.Entry{VM: "web01", Wave: 1}, Plan: p, SourceName: c.was}}, "")
		if err != nil {
			t.Fatal(err)
		}
		var v View
		for i := 0; i < 200; i++ {
			if v, err = h.r.Batch(id); err == nil && v.Entries[0].State != store.BatchWaiting {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if v.Entries[0].State != store.BatchFailed || !strings.Contains(v.Entries[0].Reason, c.was) {
			t.Errorf("%s: entry %+v", c.kind, v.Entries[0])
		}
	}
}

// A start uses the one set of sources it is given from its check to its login, even when a reload swaps the set in
// force meanwhile.
func TestAStartUsesTheSetItWasCheckedAgainst(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	checked := h.sources.Current()
	h.sources.Swap(loadBody(t, "sources:\n  - name: london-vc\n    kind: vcenter\n    url: https://vc-london.example.com/sdk\n    thumbprint: AB:CD\n", "london-vc"))
	p := testPlan("app01", "vm-12", "", 1)
	p.VM.VCenter = "https://vc-paris.example.com/sdk"
	rec, err := h.r.StartWith(plan.ModeCold, p, "", StartOptions{Sources: checked})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Source == nil || rec.Source.Name != "paris-vc" {
		t.Fatalf("source %+v", rec.Source)
	}
	expectStarted(t, h.fm, "m1")
	h.fm.release("m1")
	waitStatus(t, h.st, "m1", store.StatusSucceeded)
}

// The total of V2V_MAX_MOVES holds whatever the source: five moves on each of two vCenters fill ten, and an 11th is
// refused on either vCenter though each has NFC connections to spare.
func TestTheEleventhMoveIsRefusedWhateverTheSource(t *testing.T) {
	h := setup(t, 10)
	h.holdSecondVCenter(t)
	for i := 1; i <= 10; i++ {
		p := testPlan(fmt.Sprintf("s%d", i), fmt.Sprintf("vm-%d", i), "", 1)
		if i > 5 {
			p.VM.VCenter = "https://vc2/sdk"
		}
		if _, err := h.r.Start(plan.ModeCold, p, ""); err != nil {
			t.Fatalf("move %d: %v", i, err)
		}
	}
	for _, vc := range []string{"https://vc.example/sdk", "https://vc2/sdk"} {
		p := testPlan("eleven", "vm-11", "", 1)
		p.VM.VCenter = vc
		if _, err := h.r.Start(plan.ModeCold, p, ""); help.CodeOf(err) != "move-limit-reached" {
			t.Fatalf("on %s: code %q (%v)", vc, help.CodeOf(err), err)
		}
	}
}

// holdSecondVBR puts in force a set with the VBR of testEnv (the default, named vbr) and a second VBR, vbr-b.
func (h *harness) holdSecondVBR(t *testing.T) {
	t.Helper()
	e := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml",
		sources.LoginVar("vbr-b", sources.UsernamePart): "u", sources.LoginVar("vbr-b", sources.PasswordPart): "p"}
	for k, v := range testEnv {
		e[k] = v
	}
	body := "sources:\n  - name: vbr-b\n    kind: vbr\n    url: https://vbr-b.example:9419\n    insecureTls: true\n"
	set, err := sources.Load(func(k string) string { return e[k] }, func(string) ([]byte, error) { return []byte(body), nil })
	if err != nil {
		t.Fatal(err)
	}
	h.sources.Swap(set)
}

// A batch entry waits only for room on its own source: with the default VBR feeding its two moves, a Veeam entry on the
// second VBR starts at once.
func TestABatchEntryOnASecondVBRStartsWhileTheDefaultIsFull(t *testing.T) {
	h := setup(t, 0)
	h.holdSecondVBR(t)
	for _, m := range []string{"x", "y"} {
		if _, err := h.r.Start(plan.ModeCold, veeamTestPlan(m+"-new", m), ""); err != nil {
			t.Fatalf("on the default VBR: %v", err)
		}
	}
	expectStarted(t, h.fm, "m1", "m2")
	c := chk(1, veeamTestPlan("z-new", "z"))
	c.SourceName = "vbr-b"
	id, err := h.r.StartBatch([]batch.Checked{c}, "")
	if err != nil {
		t.Fatal(err)
	}
	waitEntry(t, h.r, id, 1, store.BatchStarted)
}

func TestTheStartLineNamesTheSourceTheMoveStartedOn(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	p := testPlan("app01", "vm-12", "", 1)
	p.VM.VCenter = "https://vc-paris.example.com/sdk"
	rec, err := h.r.Start(plan.ModeCold, p, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.logLines(rec.ID, "started"); len(got) != 1 || !strings.Contains(got[0], "source=paris-vc") || strings.Contains(got[0], "pw-") {
		t.Fatalf("lines %q", got)
	}
	expectStarted(t, h.fm, rec.ID)
	h.fm.release(rec.ID)
	waitStatus(t, h.st, rec.ID, store.StatusSucceeded)
}
