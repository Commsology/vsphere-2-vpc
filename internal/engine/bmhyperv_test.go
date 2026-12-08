package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// bmHyperVWorker is a worker that reaches a bare metal server's drives and reads a Hyper-V VM's disks over SMB, as the
// real session does.
type bmHyperVWorker struct {
	*fakeBMWorker
	hw *fakeHyperVWorker
}

func (b *bmHyperVWorker) StartHyperVFetch(ctx context.Context, f worker.HyperVFetch) error {
	return b.hw.StartHyperVFetch(ctx, f)
}
func (b *bmHyperVWorker) HyperVStatus(ctx context.Context) (worker.HyperVStatus, error) {
	return b.hw.HyperVStatus(ctx)
}
func (b *bmHyperVWorker) RemoveHyperVFetch(ctx context.Context) error {
	return b.hw.RemoveHyperVFetch(ctx)
}

// bmHyperVPlan is the Hyper-V test plan moved onto a bare metal server: the boot disk on the boot drive and the data disk
// on a secondary drive, mapped by disk name.
func bmHyperVPlan() plan.Plan {
	p := hvTestPlan()
	p.Guest = plan.Guest{Family: "linux", OS: "Ubuntu", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"}
	p.Target.Kind = plan.TargetBareMetal
	p.Target.Profile = "mx3d-metal-24x192"
	p.Target.StockImage = bmStockImage
	p.Target.BareMetal = &plan.BareMetalTarget{Disks: []plan.BareMetalDisk{{Disk: "web01.vhdx", Drive: 0, DriveGB: 480}, {Disk: "data.vhd", Drive: 1, DriveGB: 7680}}}
	return p
}

// newBMHyperVWorld is a bare metal world whose engine has no vCenter, so any call to a source would panic, a Hyper-V host
// whose VM runs, and a worker that can also read the VM's disks.
func newBMHyperVWorld(t *testing.T) (*bmWorld, *fakeHyperVWorker, *fakeHyperVHost, *Engine) {
	t.Helper()
	w, e := newBMWorld(t)
	hw := &fakeHyperVWorker{fakeWorker: w.bw.fakeWorker}
	host := &fakeHyperVHost{w: w.world, vm: hyperv.VM{Name: "web01", State: "Running", Generation: 2,
		Disks: []hyperv.Disk{{Path: `D:\VMs\web01\Virtual Hard Disks\web01.vhdx`}, {Path: `D:\VMs\web01\Virtual Hard Disks\data.vhd`}}}}
	bw := &bmHyperVWorker{fakeBMWorker: w.bw, hw: hw}
	e.d.Source = nil
	e.d.HyperV = &HyperVSource{Host: host, Share: `\\hv.example\VMShare\VMs`, Username: `HV\admin`, Password: hvTestPassword}
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return bw }
	e.d.Timeouts.SourceStop = 5 * time.Minute
	return w, hw, host, e
}

const bmHyperVStepNames = "1-plan-check 2-bm-order 3-bm-ram 4-stop-source 5-fetch 7-bm-check 8-bm-convert 9-bm-restart 10-bm-confirm 11-bm-finish"

func TestAHyperVMoveOntoBareMetalOrdersTheServerThenStopsTheSourceThenFetchesOntoTheDrives(t *testing.T) {
	w, hw, host, e := newBMHyperVWorld(t)
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != bmHyperVStepNames {
		t.Fatalf("steps %q, want %q", got, bmHyperVStepNames)
	}
	// no vCenter, no reader, no volume and no virtual server; the VM stays off after a good move
	for _, c := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward", "CreateStockInstance", "CreateTarget", "AttachVolume", "HyperVStart"} {
		if w.count(c) != 0 {
			t.Errorf("a Hyper-V move onto bare metal called %s: %v", c, w.calls)
		}
	}
	// the user's VM runs until the server is up, its drives are attached and the stop step runs: billing starts at the
	// order, so the source is off only for the copy
	mustBefore(t, w.world, "CreateBareMetal", "HyperVStop")
	mustBefore(t, w.world, "StartServer", "HyperVStop")
	mustBefore(t, w.world, "AttachDrives", "HyperVStop")
	mustBefore(t, w.world, "HyperVStop", "StartHyperVFetch")
	mustBefore(t, w.world, "StartHyperVFetch", "BareMetalCheck")
	mustBefore(t, w.world, "BareMetalCheck", "WriteHead")
	mustBefore(t, w.world, "WriteHead", "StartInPlace")
	mustBefore(t, w.world, "StartInPlace", "RestartBareMetal")
	mustBefore(t, w.world, "RestartBareMetal", "Probe:10.0.0.50:22")
	if host.state() != "Off" {
		t.Fatalf("the VM is %s", host.state())
	}
	if rec.HyperVStop == nil || rec.HyperVStop.Method != "stopped" {
		t.Fatalf("the record does not say the tool stopped the VM: %+v", rec.HyperVStop)
	}
	// no scratch volume: a Hyper-V worker reads the share
	if got := w.vpc.workerSpec.ScratchGB; got != 0 {
		t.Errorf("scratch GB %d, want none", got)
	}
	// the fetch reads each disk below the share onto its own drive, boot disk first, and writes every byte of it
	f := hw.fetched()
	if len(f) != 1 || f[0].ShareHost != "hv.example" || len(f[0].Disks) != 2 ||
		f[0].Disks[0].Path != "VMs/web01/Virtual Hard Disks/web01.vhdx" || f[0].Disks[0].Device != "bmd0" ||
		f[0].Disks[1].Path != "VMs/web01/Virtual Hard Disks/data.vhd" || f[0].Disks[1].Device != "bmd1" {
		t.Fatalf("fetches %+v", f)
	}
	if !f[0].WholeDrive {
		t.Error("the fetch was not told to write the whole drive")
	}
	if got := w.bw.inPlaceDevs; len(got) != 2 || got[0] != "bmd0" || got[1] != "bmd1" {
		t.Errorf("the conversion read %v", got)
	}
	if w.count("DiscardPast") != 1 {
		t.Errorf("DiscardPast was called %d times", w.count("DiscardPast"))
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
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "web01.vhdx" {
		t.Errorf("passes %+v", rec.Passes)
	}
	if hw.cleanups == 0 {
		t.Error("the share was not cleaned up")
	}
}

// A move onto volumes writes sparse: only a bare metal drive, which holds the stock image, is written whole.
func TestAHyperVMoveOntoVolumesDoesNotAskForTheWholeDrive(t *testing.T) {
	_, hw, _, e := newHyperVWorld(t)
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"}); err != nil {
		t.Fatal(err)
	}
	if f := hw.fetched(); len(f) != 1 || f[0].WholeDrive {
		t.Fatalf("fetches %+v", f)
	}
}

// A failure after the VM was stopped and before the server restarts: the server never ran the guest, so it is deleted at
// once, and the VM the tool stopped is started again (spec 3.9, 15.2 item 8).
func TestAHyperVBareMetalMoveThatFailsItsFetchDeletesTheServerAndStartsTheVM(t *testing.T) {
	w, hw, host, e := newBMHyperVWorld(t)
	hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 3, Tail: "mount error(13): Permission denied"}}}
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "5-fetch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("DeleteBareMetal") != 1 || w.count("RestartBareMetal") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("the VM the tool stopped must run again: %v", w.calls)
	}
	mustBefore(t, w.world, "DeleteBareMetal", "HyperVStart")
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if w.count("WriteHead") != 0 || w.count("StartInPlace") != 0 {
		t.Fatalf("the drives were converted after a failed fetch: %v", w.calls)
	}
	if rec.BareMetal == nil || !rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("a server that never ran the guest has a deletion time: %+v", rec.BareMetal)
	}
	if hw.cleanups == 0 {
		t.Fatal("the share was not cleaned up")
	}
}

// A guest installed on BIOS firmware (a Hyper-V generation 1 VM) is refused by the existing rule at the check step, after
// the copy; the server is deleted and the VM is started again.
func TestAHyperVGenerationOneGuestIsRefusedByTheBIOSRuleAndTheVMStartedAgain(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	w.bw.facts.EFI = "none"
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "7-bm-check" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if !strings.Contains(rec.Outcome.Error, "EFI system partition") {
		t.Fatalf("error %q does not say why", rec.Outcome.Error)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestAHyperVBareMetalMoveThatFailsItsConversionDeletesTheServerAndStartsTheVM(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	w.fail["WriteHead"] = errors.New("the write was refused")
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "8-bm-convert" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestAHyperVBareMetalMoveWhoseStopFailsDeletesTheServerAndStartsTheVMAgain(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	host.stopErr = help.Errorf("hyperv-stop-timeout", "web01", 10*time.Minute)
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "4-stop-source" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("HyperVStart") != 1 || w.count("StartHyperVFetch") != 0 {
		t.Fatalf("the stop may have worked on the guest, so the VM is started again, and no fetch runs: %v", w.calls)
	}
}

// A failure before the tool touched the VM changes nothing on the source: no stop and no start.
func TestAHyperVBareMetalMoveThatFailsBeforeTheStopNeverTouchesTheVM(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	w.fail["StartServer"] = errors.New("the server did not start")
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 || host.state() != "Running" {
		t.Fatalf("the VM was touched: %v", w.calls)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}

// A VM that was off before the move is never started by it, whichever step fails.
func TestAHyperVBareMetalMoveOfAVMThatWasOffNeverStartsIt(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	host.vm.State = "Off"
	w.bw.facts.EFI = "none"
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "7-bm-check" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 || host.state() != "Off" {
		t.Fatalf("calls %v", w.calls)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}

// After the restart the guest has run on the server. The server is hard stopped at once and kept stopped for
// keepFailedHours, and then the VM the tool stopped is started again (spec 3.9, D31): two copies never run, because the
// server is stopped first.
func TestAHyperVBareMetalMoveThatFailsItsConfirmKeepsTheServerStoppedAndStartsTheVM(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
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
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("the VM the tool stopped must run again: %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "HyperVStart")
	if joined := strings.Join(rec.Notes, "\n"); !strings.Contains(joined, "powered on again") || !strings.Contains(joined, "web01") {
		t.Fatalf("the record does not say the VM was started again: %v", rec.Notes)
	}
}

func TestAHyperVBareMetalMoveThatFailsItsRestartKeepsTheServerStoppedAndStartsTheVM(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	w.fail["RestartBareMetal"] = errors.New("the restart was refused")
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "9-bm-restart" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	if w.count("StopBareMetal") == 0 || w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "HyperVStart")
}

func TestAHyperVBareMetalMoveCancelledDuringTheFetchDeletesTheServerAndStartsTheVM(t *testing.T) {
	w, hw, host, e := newBMHyperVWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 1, Total: 100}}}
	hw.onStart = cancel
	rec, err := e.Move(ctx, bmHyperVPlan(), Options{})
	if !errors.Is(err, context.Canceled) || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if hw.cleanups == 0 {
		t.Fatal("the share was not cleaned up")
	}
}

func bmHyperVReusePlan() plan.Plan {
	p := bmHyperVPlan()
	p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ReuseServerID = reusedName, reusedID
	return p
}

func seedReused(w *bmWorld) {
	w.bm.seed(reusedName, "10.0.0.50", "stopped")
	w.vpc.mu.Lock()
	if w.vpc.rips == nil {
		w.vpc.rips = map[string]*frip{}
	}
	w.vpc.rips["rip-existing"] = &frip{id: "rip-existing", name: "v2v-old-ip", addr: "10.0.0.50", bound: reusedName}
	w.vpc.mu.Unlock()
}

// A server the tool did not order is stopped, never deleted, whatever step fails (spec 16); the VM is still started again
// when the failure is before the restart.
func TestAHyperVBareMetalMoveOntoAReusedServerStopsItAndStartsTheVMWhenTheFetchFails(t *testing.T) {
	w, hw, host, e := newBMHyperVWorld(t)
	seedReused(w)
	hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "qemu-img could not write"}}}
	rec, err := e.Move(context.Background(), bmHyperVReusePlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "5-fetch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	if w.count("CreateBareMetal") != 0 {
		t.Fatalf("a reused server was ordered: %v", w.calls)
	}
}

func TestAHyperVBareMetalMoveOntoAReusedServerThatFailsItsConfirmStopsItAndStartsTheVM(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	seedReused(w)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmHyperVReusePlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "HyperVStart")
}

// A cancel after the server passed its confirm step finishes the move: the server works, and the VM stays off.
func TestACancelOfAHyperVBareMetalMoveAfterItsConfirmPassedLeavesTheVMOff(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Steps = rec.Steps[:9] // stopped in the finish step, after the confirm step passed
	rec.Step = rec.Steps[8].Name
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := w.st.SetRequest(rec.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	got, _ := e.Resume(context.Background(), rec.ID, Options{})
	if got.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", got.Outcome)
	}
	if w.count("HyperVStart") != 0 || host.state() != "Off" {
		t.Fatalf("the VM was started beside a server that works: %v", w.calls)
	}
	if servers := w.bm.serverNames(); len(servers) != 1 {
		t.Fatalf("servers %v, want the working server kept", servers)
	}
}

func TestAHyperVBareMetalMoveOntoAReusedServerIsReinitializedNotOrdered(t *testing.T) {
	w, _, _, e := newBMHyperVWorld(t)
	seedReused(w)
	rec, err := e.Move(context.Background(), bmHyperVReusePlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v\n%v", err, rec.Outcome, w.calls)
	}
	if w.count("CreateBareMetal") != 0 || w.count("ReinitializeBareMetal") != 1 {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "ReinitializeBareMetal", "HyperVStop")
}

// A cold bare metal move is not continued by a new control process, so a Hyper-V one is not either, though a Hyper-V
// move onto volumes is: it is tidied, the server first, and the VM the first process stopped is started again.
func TestAHyperVBareMetalMoveStoppedBeforeConfirmIsTidiedOnResumeAndTheVMStarted(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	const steps = 7 // stopped in the convert step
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
	if got.Outcome.ErrorCode != "bm-move-interrupted" || got.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, got.Outcome)
	}
	if servers := w.bm.serverNames(); len(servers) != 0 {
		t.Fatalf("servers left %v", servers)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("the VM the first process stopped must run again: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// Step 1 reads the VM as the host reports it now, and the bare metal plan: a plan it refuses makes nothing and touches
// nothing on the source.
func TestAHyperVBareMetalPlanThatIsRefusedAtStepOneMakesAndStopsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*plan.Plan, *fakeHyperVHost)
		text   string
	}{
		"warm":        {func(p *plan.Plan, _ *fakeHyperVHost) { p.Mode = plan.ModeWarm }, ""},
		"no block":    {func(p *plan.Plan, _ *fakeHyperVHost) { p.HyperV = nil }, ""},
		"checkpoints": {func(_ *plan.Plan, h *fakeHyperVHost) { h.vm.HasCheckpoints = true }, "checkpoint"},
		"running":     {func(p *plan.Plan, _ *fakeHyperVHost) { p.HyperV.StopSource = false }, "running"},
		"paused":      {func(_ *plan.Plan, h *fakeHyperVHost) { h.vm.State = "Paused" }, "Paused"},
		"disk count":  {func(_ *plan.Plan, h *fakeHyperVHost) { h.vm.Disks = h.vm.Disks[:1] }, ""},
		"windows": {func(p *plan.Plan, _ *fakeHyperVHost) {
			p.Guest.Family, p.Guest.OSSystem, p.Guest.OSVersion = "windows", "windows-server", "2022"
		}, "Windows"},
		"guest not proved": {func(p *plan.Plan, _ *fakeHyperVHost) { p.Guest.OSSystem, p.Guest.OSVersion = "ubuntu", "18.04" }, "18.04"},
		"secure boot":      {func(p *plan.Plan, _ *fakeHyperVHost) { p.Target.SecureBoot = true }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, host, e := newBMHyperVWorld(t)
			p := bmHyperVPlan()
			tc.change(&p, host)
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || rec.Outcome.FailedStep != "1-plan-check" || rec.Outcome.Status != store.StatusFailed {
				t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
			}
			if !strings.Contains(strings.ToLower(rec.Outcome.Error), strings.ToLower(tc.text)) {
				t.Errorf("error %q does not mention %q", rec.Outcome.Error, tc.text)
			}
			for _, c := range []string{"CreateBareMetal", "CreateWorker", "HyperVStop", "HyperVStart", "StartHyperVFetch"} {
				if w.count(c) != 0 {
					t.Errorf("%s was called: %v", c, w.calls)
				}
			}
		})
	}
}

// A VM that is already off is fine: it is not stopped, and a good move leaves it off.
func TestAHyperVBareMetalMoveOfAVMThatIsAlreadyOffDoesNotStopIt(t *testing.T) {
	w, _, host, e := newBMHyperVWorld(t)
	host.vm.State = "Off"
	p := bmHyperVPlan()
	p.HyperV.StopSource = false
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

// The step set that names a record's steps (restore, step ordering) is the Hyper-V bare metal one; the others are not
// changed.
func TestTheStepSetOfAHyperVBareMetalRecordIsItsOwn(t *testing.T) {
	rec := store.Record{Plan: bmHyperVPlan()}
	got := stepSetOf(rec)
	if got == bmColdSteps || got == bmOVASteps || got == hypervSteps || got.index(stepBMStop) < 0 || got.index(stepBMFetchHyperV) < got.index(stepBMStop) || got.index(stepBMCopy) >= 0 {
		t.Fatalf("step set %v", got.order)
	}
	if !got.fallback[stepBMStop] || !got.fallback[stepBMFetchHyperV] || !got.fallback[stepBMRestart] || got.fallback[stepBMOrder] || got.fallback[stepBMRAM] {
		t.Fatalf("fall-back steps %v", got.fallback)
	}
	if got := stepSetOf(store.Record{Plan: bmOVAPlan()}); got != bmOVASteps {
		t.Fatalf("an OVA record's step set changed: %v", got.order)
	}
	if got := stepSetOf(store.Record{Plan: bmTestPlan()}); got != bmColdSteps {
		t.Fatalf("a vSphere record's step set changed: %v", got.order)
	}
	if got := stepSetOf(store.Record{Plan: hvTestPlan()}); got != hypervSteps {
		t.Fatalf("a Hyper-V record onto volumes changed its step set: %v", got.order)
	}
}
