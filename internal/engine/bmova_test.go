package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// bmOVAWorker is a worker that reaches a bare metal server's drives and fetches an OVA, as the real session does.
type bmOVAWorker struct {
	*fakeBMWorker
	ow *fakeOVAWorker
}

func (b *bmOVAWorker) StartOVAFetch(ctx context.Context, f worker.OVAFetch) error {
	return b.ow.StartOVAFetch(ctx, f)
}
func (b *bmOVAWorker) OVAStatus(ctx context.Context) (worker.OVAStatus, error) {
	return b.ow.OVAStatus(ctx)
}
func (b *bmOVAWorker) RemoveOVAScratch(ctx context.Context) error { return b.ow.RemoveOVAScratch(ctx) }

// bmOVAPlan is the OVA test plan moved onto a bare metal server: the boot disk on the boot drive and the data disk on
// a secondary drive, mapped by disk name.
func bmOVAPlan() plan.Plan {
	p := ovaTestPlan()
	p.Guest = plan.Guest{Family: "linux", OS: "Ubuntu Linux (64-bit)", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"}
	p.Target.Kind = plan.TargetBareMetal
	p.Target.Profile = "mx3d-metal-24x192"
	p.Target.StockImage = bmStockImage
	p.Target.BareMetal = &plan.BareMetalTarget{Disks: []plan.BareMetalDisk{{Disk: "web01-disk1.vmdk", Drive: 0, DriveGB: 480}, {Disk: "web01-disk2.vmdk", Drive: 1, DriveGB: 7680}}}
	return p
}

// newBMOVAWorld is a bare metal world whose engine has no vCenter, so any call to a source would panic, and whose worker
// can also fetch an OVA.
func newBMOVAWorld(t *testing.T) (*bmWorld, *fakeOVAWorker, *Engine) {
	t.Helper()
	w, e := newBMWorld(t)
	ow := &fakeOVAWorker{fakeWorker: w.bw.fakeWorker}
	bw := &bmOVAWorker{fakeBMWorker: w.bw, ow: ow}
	e.d.Source = nil
	e.d.ResolveOVA = func(ctx context.Context, rawURL string) (string, error) { return "93.184.216.34", nil }
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return bw }
	return w, ow, e
}

const bmOVAStepNames = "1-plan-check 2-bm-order 3-bm-ram 6-fetch 7-bm-check 8-bm-convert 9-bm-restart 10-bm-confirm 11-bm-finish"

func TestAnOVAMoveOntoBareMetalRunsTheFetchOntoTheDrivesAndKeepsTheServer(t *testing.T) {
	w, ow, e := newBMOVAWorld(t)
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != bmOVAStepNames {
		t.Fatalf("steps %q, want %q", got, bmOVAStepNames)
	}
	// no source, no snapshot, no reader, no volume and no virtual server
	for _, c := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward", "CreateStockInstance", "CreateTarget", "AttachVolume"} {
		if w.count(c) != 0 {
			t.Errorf("an OVA move onto bare metal called %s: %v", c, w.calls)
		}
	}
	// the worker has the scratch volume the OVA is downloaded to: the flag comes from the source kind
	if got := w.vpc.workerSpec.ScratchGB; got != 100 {
		t.Errorf("scratch GB %d, want 100", got)
	}
	// the fetch writes each disk onto its own drive, boot disk first, and writes every byte of it
	f := ow.fetched()
	if len(f) != 1 || len(f[0].Disks) != 2 || f[0].Disks[0].File != "web01-disk1.vmdk" || f[0].Disks[0].Device != "bmd0" ||
		f[0].Disks[1].File != "web01-disk2.vmdk" || f[0].Disks[1].Device != "bmd1" {
		t.Fatalf("fetches %+v", f)
	}
	if !f[0].WholeDrive {
		t.Error("the fetch was not told to write the whole drive")
	}
	// the conversion reads the drives the fetch wrote; the gap past each disk is discarded while it runs
	if got := w.bw.inPlaceDevs; len(got) != 2 || got[0] != "bmd0" || got[1] != "bmd1" {
		t.Errorf("the conversion read %v", got)
	}
	if w.count("DiscardPast") != 1 {
		t.Errorf("DiscardPast was called %d times", w.count("DiscardPast"))
	}
	mustBefore(t, w.world, "StartServer", "AttachDrives")
	mustBefore(t, w.world, "AttachDrives", "StartOVAFetch")
	mustBefore(t, w.world, "StartOVAFetch", "BareMetalCheck")
	mustBefore(t, w.world, "BareMetalCheck", "WriteHead")
	mustBefore(t, w.world, "WriteHead", "StartInPlace")
	mustBefore(t, w.world, "StartInPlace", "RestartBareMetal")
	mustBefore(t, w.world, "RestartBareMetal", "Probe:10.0.0.50:22")
	if len(w.bw.fixes) != 1 || !w.bw.fixes[0].BareMetal {
		t.Errorf("guest fixes %+v, want the bare metal fixes", w.bw.fixes)
	}
	if got := w.bm.serverNames(); len(got) != 1 || got[0] != bmServerName {
		t.Errorf("servers left %v, want the moved server only", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if s := ledgerState(rec, store.LedgerBareMetalServer, bmServerName); s != store.EntryKept {
		t.Errorf("server ledger state %q, want kept", s)
	}
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "web01-disk1.vmdk" {
		t.Errorf("passes %+v", rec.Passes)
	}
	if ow.cleanups == 0 {
		t.Error("the scratch files were not removed")
	}
}

// A move onto volumes writes sparse: only a bare metal drive, which holds the stock image, is written whole.
func TestAnOVAMoveOntoVolumesDoesNotAskForTheWholeDrive(t *testing.T) {
	_, ow, e := newOVAWorld(t)
	if _, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	if f := ow.fetched(); len(f) != 1 || f[0].WholeDrive {
		t.Fatalf("fetches %+v", f)
	}
}

// The OVA has no source to put back. Before the restart the server is deleted at once with everything else.
func TestAnOVABareMetalMoveThatFailsBeforeTheRestartDeletesTheServer(t *testing.T) {
	w, ow, e := newBMOVAWorld(t)
	ow.statuses = []worker.OVAStatus{{Done: true, ExitCode: 6, Tail: "qemu-img could not write"}}
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "6-fetch" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("DeleteBareMetal") != 1 || w.count("RestartBareMetal") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if w.count("WriteHead") != 0 || w.count("StartInPlace") != 0 {
		t.Fatalf("the drives were converted after a failed fetch: %v", w.calls)
	}
	if rec.BareMetal == nil || !rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("a server that never ran the guest has a deletion time: %+v", rec.BareMetal)
	}
}

// A failure at the confirm step keeps the server stopped for keepFailedHours, as for a vSphere source; nothing is
// powered on, because there is no source.
func TestAnOVABareMetalMoveThatFailsItsConfirmKeepsTheServerStopped(t *testing.T) {
	w, _, e := newBMOVAWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	if w.count("StopBareMetal") == 0 || w.count("DeleteBareMetal") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if rec.BareMetal == nil || rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("no deletion time: %+v", rec.BareMetal)
	}
	if s := ledgerState(rec, store.LedgerBareMetalServer, bmServerName); s != store.EntryKept {
		t.Fatalf("server ledger state %q, want kept", s)
	}
}

func TestAnOVABareMetalMoveThatFailsItsRestartKeepsTheServerStopped(t *testing.T) {
	w, _, e := newBMOVAWorld(t)
	w.fail["RestartBareMetal"] = errors.New("the restart was refused")
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "9-bm-restart" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
}

func TestAnOVABareMetalMoveCancelledDuringTheFetchDeletesTheServer(t *testing.T) {
	w, ow, e := newBMOVAWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	ow.onStart = cancel
	rec, err := e.Move(ctx, bmOVAPlan(), Options{})
	if !errors.Is(err, context.Canceled) || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if ow.cleanups == 0 {
		t.Fatal("the scratch files were not removed")
	}
}

// A server the tool did not order is stopped, never deleted, whatever step fails (spec 16).
func TestAnOVABareMetalMoveOntoAReusedServerStopsItWhenTheFetchFails(t *testing.T) {
	w, ow, e := newBMOVAWorld(t)
	w.bm.seed(reusedName, "10.0.0.50", "stopped")
	w.vpc.mu.Lock()
	if w.vpc.rips == nil {
		w.vpc.rips = map[string]*frip{}
	}
	w.vpc.rips["rip-existing"] = &frip{id: "rip-existing", name: "v2v-old-ip", addr: "10.0.0.50", bound: reusedName}
	w.vpc.mu.Unlock()
	p := bmOVAPlan()
	p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ReuseServerID = reusedName, reusedID
	ow.statuses = []worker.OVAStatus{{Done: true, ExitCode: 6, Tail: "qemu-img could not write"}}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
}

// A cold bare metal move is not continued by a new control process, so an OVA one is not either: it is tidied, the
// server first, before its confirm step has passed.
func TestAnOVABareMetalMoveStoppedBeforeConfirmIsTidiedOnResume(t *testing.T) {
	w, _, e := newBMOVAWorld(t)
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	const steps = 6 // stopped in the convert step
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Steps = rec.Steps[:steps]
	rec.Step = rec.Steps[steps-1].Name
	rec.Steps[steps-1].End = time.Time{}
	for i := range rec.Ledger.Entries {
		rec.Ledger.Entries[i].State = store.EntryCreated
	}
	w.vpc.mu.Lock()
	w.vpc.insts["inst-worker"] = &finst{id: "inst-worker", name: "v2v-t-r1-worker", kind: "worker"}
	w.vpc.mu.Unlock()
	for i, en := range rec.Ledger.Entries {
		if en.Type == "instance" {
			rec.Ledger.Entries[i].ID = "inst-worker"
		}
	}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	got, err := e.Resume(context.Background(), rec.ID, Options{})
	if got.Outcome.ErrorCode != "bm-move-interrupted" || got.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, got.Outcome)
	}
	if servers := w.bm.serverNames(); len(servers) != 0 {
		t.Fatalf("servers left %v", servers)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The plan step reads no vCenter VM: it checks the OVA's address and the bare metal plan.
func TestAnOVABareMetalPlanThatIsNotColdIsRefusedAtStepOne(t *testing.T) {
	w, _, e := newBMOVAWorld(t)
	p := bmOVAPlan()
	p.Mode = plan.ModeWarm
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateBareMetal") != 0 || w.count("CreateWorker") != 0 {
		t.Fatalf("something was made: %v", w.calls)
	}
}

func TestAnOVABareMetalPlanWithAnUnsafeDiskNameIsRefusedBeforeAnythingIsMade(t *testing.T) {
	w, _, e := newBMOVAWorld(t)
	p := bmOVAPlan()
	p.Disks[0].Name = "../disk1.vmdk"
	p.Target.BareMetal.Disks[0].Disk = "../disk1.vmdk"
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateBareMetal") != 0 {
		t.Fatalf("something was made: %v", w.calls)
	}
}

// The step set that names a record's steps (restore, step ordering) is the OVA bare metal one.
func TestTheStepSetOfAnOVABareMetalRecordIsItsOwn(t *testing.T) {
	rec := store.Record{Plan: bmOVAPlan()}
	if got := stepSetOf(rec); got == bmColdSteps || got == ovaSteps || got.index(stepBMFetch) < 0 || got.index(stepBMCopy) >= 0 {
		t.Fatalf("step set %v", got.order)
	}
	if !stepSetOf(rec).fallback[stepBMRestart] || stepSetOf(rec).fallback[stepFetch] {
		t.Fatalf("fall-back steps %v", stepSetOf(rec).fallback)
	}
	if got := stepSetOf(store.Record{Plan: bmTestPlan()}); got != bmColdSteps {
		t.Fatalf("a vSphere record's step set changed: %v", got.order)
	}
}
