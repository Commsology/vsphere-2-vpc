package runner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// veeamTestPlan is a cold Veeam plan that moves machine, making server name, with one disk.
func veeamTestPlan(name, machine string) plan.Plan {
	return plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold, VM: plan.Source{Name: machine},
		Backup: &plan.Backup{Machine: machine, RestorePoint: plan.RestorePoint{ID: "rp-" + machine}},
		Target: plan.Target{Region: "eu-de", VPC: "vpc-1", Subnet: "sn-1", Name: name},
		Disks:  []plan.Disk{{Role: plan.RoleBoot}}}
}

func TestStartSkipsNFCCountForVeeam(t *testing.T) {
	h := setup(t, 0)
	// a vSphere move that holds all 48 NFC connections one vCenter allows
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 6), ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	if _, err := h.r.Start(plan.ModeCold, testPlan("app02", "vm-2", "", 1), ""); help.CodeOf(err) != "nfc-connections-over-limit" {
		t.Fatalf("setup: a second vSphere move: %v", err)
	}
	// a Veeam move reads no NFC, so it starts, and so does a second with many disks
	big := veeamTestPlan("web01-new", "web01")
	big.Disks = append(big.Disks, make([]plan.Disk, 8)...)
	if _, err := h.r.Start(plan.ModeCold, big, ""); err != nil {
		t.Fatalf("a Veeam move was held back by NFC connections: %v", err)
	}
	expectStarted(t, h.fm, "m2")
	// and Veeam moves count for nothing against a vSphere one: free the vSphere move and start another
	h.fm.release("m1")
	waitEnded(t, h.r, "m1")
	if _, err := h.r.Start(plan.ModeCold, testPlan("app03", "vm-3", "", 6), ""); err != nil {
		t.Fatalf("a running Veeam move counted against the NFC connections: %v", err)
	}
}

func TestStartPreparesOnlyThePlansSource(t *testing.T) {
	h := setup(t, 0)
	var mu sync.Mutex
	veeam := 0
	h.veeamEngine = func(engine.Backup, vpc.Client, *store.FileStore) moves.Mover {
		mu.Lock()
		veeam++
		mu.Unlock()
		return h.fm
	}
	if _, err := h.r.Start(plan.ModeCold, veeamTestPlan("web01-new", "web01"), ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	mu.Lock()
	defer mu.Unlock()
	if veeam != 1 {
		t.Fatalf("the Veeam engine was built %d times", veeam)
	}
}

func TestStartRefusesThirdVeeamMove(t *testing.T) {
	h := setup(t, 0)
	// a vSphere move is no part of the count
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 1), ""); err != nil {
		t.Fatal(err)
	}
	for i, m := range []string{"web01", "web02"} {
		if _, err := h.r.Start(plan.ModeCold, veeamTestPlan(m+"-new", m), ""); err != nil {
			t.Fatalf("Veeam move %d: %v", i+1, err)
		}
	}
	expectStarted(t, h.fm, "m1", "m2", "m3")
	_, err := h.r.Start(plan.ModeCold, veeamTestPlan("web03-new", "web03"), "")
	if help.CodeOf(err) != "vbr-moves-at-limit" || !strings.Contains(err.Error(), "2 Veeam moves are running") {
		t.Fatalf("third Veeam move: %v", err)
	}
	recs, _ := h.st.ListRecords()
	if len(recs) != 3 {
		t.Fatalf("a refused move saved a record: %d records", len(recs))
	}
	if h.r.Running("m4") {
		t.Fatal("a refused move was queued")
	}
	// a vSphere move is still allowed beside them
	if _, err := h.r.Start(plan.ModeCold, testPlan("app02", "vm-2", "", 1), ""); err != nil {
		t.Fatalf("a vSphere move beside two Veeam moves: %v", err)
	}
	// and one that ends makes room
	h.fm.release("m2")
	waitEnded(t, h.r, "m2")
	if _, err := h.r.Start(plan.ModeCold, veeamTestPlan("web03-new", "web03"), ""); err != nil {
		t.Fatalf("after one ended: %v", err)
	}
}

func TestStartRefusesSameBackedUpMachine(t *testing.T) {
	h := setup(t, 0)
	if _, err := h.r.Start(plan.ModeCold, veeamTestPlan("web01-a", "web01"), ""); err != nil {
		t.Fatal(err)
	}
	_, err := h.r.Start(plan.ModeCold, veeamTestPlan("web01-b", "web01"), "")
	if help.CodeOf(err) != "move-vm-in-use" || !strings.Contains(err.Error(), "web01") || !strings.Contains(err.Error(), "m1") {
		t.Fatalf("same machine: %v", err)
	}
	// another machine is fine, and a vSphere VM whose name matches is a different thing
	if _, err := h.r.Start(plan.ModeCold, veeamTestPlan("web02-a", "web02"), ""); err != nil {
		t.Fatalf("another machine: %v", err)
	}
	if _, err := h.r.Start(plan.ModeCold, testPlan("web01-vs", "vm-1", "", 1), ""); err != nil {
		t.Fatalf("a vSphere VM beside a Veeam move: %v", err)
	}
	// two vSphere moves of the same VM are still refused
	if _, err := h.r.Start(plan.ModeCold, testPlan("web01-vs2", "vm-1", "", 1), ""); help.CodeOf(err) != "move-vm-in-use" {
		t.Fatalf("vSphere VM twice: %v", err)
	}
}

// fakeBackup records what the engine asks VBR to withdraw.
type fakeBackup struct {
	engine.Backup
	mu          sync.Mutex
	unpublished []string
}

func (f *fakeBackup) Unpublish(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unpublished = append(f.unpublished, id)
	return nil
}

func (f *fakeBackup) RestorePointDisks(context.Context, string) ([]vbr.Disk, error) {
	return nil, errors.New("not used")
}

func TestResumeAllEndsInterruptedVeeamMove(t *testing.T) {
	h := setup(t, 0)
	fb := &fakeBackup{}
	h.backup = fb
	prepared := make(chan engine.Backup, 1)
	// the real engine ends the move; the fake VPC would panic on any call, so a tidy-up that needs VPC fails the test
	h.veeamEngine = func(bk engine.Backup, v vpc.Client, st *store.FileStore) moves.Mover {
		prepared <- bk
		return engine.New(engine.Deps{Backup: bk, VPC: v, Store: st, Timeouts: engine.DefaultTimeouts()})
	}
	p := veeamTestPlan("web01-new", "web01")
	rec := store.Record{ID: "v1", Started: time.Now().UTC(), Plan: p, Step: "8-release", Outcome: store.Outcome{Status: store.StatusRunning},
		Ledger: store.Ledger{Entries: []store.Entry{{Type: "vbr-publish", Name: "v2v-v1-publish", ID: "mount-1", State: store.EntryCreated, Time: time.Now().UTC()}}}}
	if err := h.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if att := h.r.ResumeAll(); len(att) != 0 {
		t.Fatalf("attention at start: %+v", att)
	}
	got := waitStatus(t, h.st, "v1", store.StatusFailed)
	waitEnded(t, h.r, "v1")
	if got.Outcome.ErrorCode != "veeam-move-interrupted" {
		t.Fatalf("outcome %+v", got.Outcome)
	}
	if bk := <-prepared; bk != engine.Backup(fb) {
		t.Fatal("the resume was not given VBR")
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if len(fb.unpublished) != 1 || fb.unpublished[0] != "mount-1" {
		t.Fatalf("the publish was not withdrawn: %v", fb.unpublished)
	}
	if m, ok := h.r.Attention("v1"); ok {
		t.Fatalf("an ended Veeam move needs attention: %+v", m)
	}
	if again := h.r.ResumeAll(); len(again) != 0 {
		t.Fatalf("attention on the second pass: %+v", again)
	}
}

func TestRunnerRedactsVBRPassword(t *testing.T) {
	h := setup(t, 0)
	if got := h.r.redact("login failed for " + secretVBR); strings.Contains(got, secretVBR) {
		t.Fatalf("the log keeps the VBR password: %q", got)
	}
}

// Two Veeam records that say running but that no process runs (a resume that was refused, say) must not use up the
// limit; two that this runner runs still do (#119).
func TestVeeamLimitCountsOnlyMovesAProcessRuns(t *testing.T) {
	h := setup(t, 0)
	for i, m := range []string{"idle1", "idle2"} {
		rec := store.Record{ID: "idle" + string(rune('1'+i)), Plan: veeamTestPlan(m+"-new", m), Step: "6-copy-convert", Outcome: store.Outcome{Status: store.StatusRunning}}
		if err := h.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []string{"web01", "web02"} {
		if _, err := h.r.Start(plan.ModeCold, veeamTestPlan(m+"-new", m), ""); err != nil {
			t.Fatalf("Veeam move %d was refused beside records no process runs: %v", i+1, err)
		}
	}
	expectStarted(t, h.fm, "m1", "m2")
	if _, err := h.r.Start(plan.ModeCold, veeamTestPlan("web03-new", "web03"), ""); help.CodeOf(err) != "vbr-moves-at-limit" {
		t.Fatalf("a third move that runs: %v", err)
	}
}
