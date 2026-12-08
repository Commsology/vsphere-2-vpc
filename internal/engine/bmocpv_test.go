package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// bmOCPVWorker is a worker that reaches a bare metal server's drives and fetches a VM's disks from an OpenShift export, as
// the real session does.
type bmOCPVWorker struct {
	*fakeBMWorker
	ow *fakeOCPVWorker
}

func (b *bmOCPVWorker) StartOCPVFetch(ctx context.Context, f worker.OCPVFetch) error {
	return b.ow.StartOCPVFetch(ctx, f)
}
func (b *bmOCPVWorker) OCPVStatus(ctx context.Context) (worker.OCPVStatus, error) {
	return b.ow.OCPVStatus(ctx)
}
func (b *bmOCPVWorker) RemoveOCPVFetch(ctx context.Context) error { return b.ow.RemoveOCPVFetch(ctx) }

// bmOCPVPlan is the OpenShift test plan moved onto a bare metal server: the boot disk on the boot drive and the data disk on
// a secondary drive, mapped by disk name.
func bmOCPVPlan() plan.Plan {
	p := ocpvTestPlan()
	p.Guest = plan.Guest{Family: "linux", OS: "Ubuntu", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"}
	p.Target.Kind = plan.TargetBareMetal
	p.Target.Profile = "mx3d-metal-24x192"
	p.Target.StockImage = bmStockImage
	p.Target.BareMetal = &plan.BareMetalTarget{Disks: []plan.BareMetalDisk{{Disk: "rootdisk", Drive: 0, DriveGB: 480}, {Disk: "datadisk", Drive: 1, DriveGB: 7680}}}
	return p
}

// newBMOCPVWorld is a bare metal world whose engine has no vCenter, so any call to a source would panic, a cluster whose VM
// runs, and a worker that can also fetch from an export.
func newBMOCPVWorld(t *testing.T) (*bmWorld, *fakeOCPVWorker, *fakeOCPVCluster, *Engine) {
	t.Helper()
	w, e := newBMWorld(t)
	ow := &fakeOCPVWorker{fakeWorker: w.bw.fakeWorker}
	cl := &fakeOCPVCluster{w: w.world, vm: ocpvTestVM(), exports: map[string]bool{}, links: ocpvTestLinks()}
	bw := &bmOCPVWorker{fakeBMWorker: w.bw, ow: ow}
	e.d.Source = nil
	e.d.OCPV = &OCPVSource{Cluster: cl, Token: ocpvTestToken}
	e.d.ResolveExport = func(ctx context.Context, rawURL string) (string, error) {
		_ = w.log("ResolveExport:" + rawURL)
		return "10.7.7.7", nil
	}
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return bw }
	e.d.Timeouts.SourceStop = 5 * time.Minute
	return w, ow, cl, e
}

const bmOCPVStepNames = "1-plan-check 2-bm-order 3-bm-ram 4-stop-source 5-export 6-fetch 7-bm-check 8-bm-convert 9-bm-restart 10-bm-confirm 11-bm-finish"

func TestAnOCPVMoveOntoBareMetalOrdersTheServerThenStopsTheVMThenExportsAndFetchesOntoTheDrives(t *testing.T) {
	w, ow, cl, e := newBMOCPVWorld(t)
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != bmOCPVStepNames {
		t.Fatalf("steps %q, want %q", got, bmOCPVStepNames)
	}
	// no vCenter, no reader, no volume and no virtual server; the VM stays off after a good move
	for _, c := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward", "CreateStockInstance", "CreateTarget", "AttachVolume", "OCPVStart"} {
		if w.count(c) != 0 {
			t.Errorf("an OpenShift move onto bare metal called %s: %v", c, w.calls)
		}
	}
	// the user's VM runs until the server is up, its drives are attached and the stop step runs: billing starts at the
	// order, so the source is off only for the copy
	mustBefore(t, w.world, "CreateBareMetal", "OCPVStop")
	mustBefore(t, w.world, "StartServer", "OCPVStop")
	mustBefore(t, w.world, "AttachDrives", "OCPVStop")
	mustBefore(t, w.world, "OCPVStop", "OCPVCreateExport")
	mustBefore(t, w.world, "OCPVCreateExport", "StartOCPVFetch")
	mustBefore(t, w.world, "StartOCPVFetch", "BareMetalCheck")
	mustBefore(t, w.world, "BareMetalCheck", "WriteHead")
	mustBefore(t, w.world, "WriteHead", "StartInPlace")
	mustBefore(t, w.world, "StartInPlace", "RestartBareMetal")
	mustBefore(t, w.world, "RestartBareMetal", "Probe:10.0.0.50:22")
	if cl.state() != "Stopped" {
		t.Fatalf("the VM is %s", cl.state())
	}
	if rec.OCPVStop == nil || rec.OCPVStop.Method != "stopped" {
		t.Fatalf("the record does not say the tool stopped the VM: %+v", rec.OCPVStop)
	}
	// the export is gone on every outcome, and no scratch volume was made: the worker streams each disk onto its drive
	if cl.exportNames() != 0 {
		t.Errorf("the export was left: %v", cl.exports)
	}
	if got := w.vpc.workerSpec.ScratchGB; got != 0 {
		t.Errorf("scratch GB %d, want none", got)
	}
	// the fetch reads each claim's volume onto its own drive, boot disk first
	f := ow.fetched()
	if len(f) != 1 || len(f[0].Disks) != 2 || f[0].IP != "10.7.7.7" ||
		f[0].Disks[0].Device != "bmd0" || f[0].Disks[0].Format != "gzip" || f[0].Disks[1].Device != "bmd1" || f[0].Disks[1].Format != "raw" {
		t.Fatalf("fetches %+v", f)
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
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "rootdisk" {
		t.Errorf("passes %+v", rec.Passes)
	}
	if ow.cleanups == 0 {
		t.Error("the export's token file was not removed from the worker")
	}
}

// A failure after the VM was stopped and before the server restarts: the server never ran the guest, so it is deleted at
// once, the export is deleted, and the VM the tool stopped is started again (spec 3.9, 15.2 item 8).
func TestAnOCPVBareMetalMoveThatFailsItsFetchDeletesTheServerAndTheExportAndStartsTheVM(t *testing.T) {
	w, ow, cl, e := newBMOCPVWorld(t)
	ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 4, Tail: "curl exit 22"}}}
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "6-fetch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("DeleteBareMetal") != 1 || w.count("RestartBareMetal") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if w.count("OCPVStart") != 1 || cl.state() != "Running" {
		t.Fatalf("the VM the tool stopped must run again: %v", w.calls)
	}
	// a volume the export still holds can keep the VM from starting
	mustBefore(t, w.world, "OCPVDeleteExport", "OCPVStart")
	mustBefore(t, w.world, "DeleteBareMetal", "OCPVStart")
	if cl.exportNames() != 0 || len(cl.exportAtStart) != 1 || cl.exportAtStart[0] {
		t.Fatalf("exports %v at start %v", cl.exports, cl.exportAtStart)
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
	if ow.cleanups == 0 {
		t.Fatal("the export's token file was not removed from the worker")
	}
}

func TestAnOCPVBareMetalMoveWhoseExportNeverGetsReadyDeletesTheServerAndTheExportAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	cl.waitErr = help.Errorf("ocpv-export-timeout", "x", "v2v-b17", time.Minute)
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if help.CodeOf(err) != "ocpv-export-timeout" || rec.Outcome.FailedStep != "5-export" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 || cl.exportNames() != 0 {
		t.Fatalf("servers left %v, exports %v", got, cl.exports)
	}
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || w.count("StartOCPVFetch") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "OCPVDeleteExport", "OCPVStart")
}

// The check step refuses a guest installed on BIOS firmware, after the copy; the server is deleted and the VM is started
// again.
func TestAnOCPVBIOSGuestIsRefusedByTheBIOSRuleAndTheVMStartedAgain(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	w.bw.facts.EFI = "none"
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "7-bm-check" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if !strings.Contains(rec.Outcome.Error, "EFI system partition") {
		t.Fatalf("error %q does not say why", rec.Outcome.Error)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestAnOCPVBareMetalMoveThatFailsItsConversionDeletesTheServerAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	w.fail["WriteHead"] = errors.New("the write was refused")
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "8-bm-convert" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestAnOCPVBareMetalMoveWhoseStopFailsDeletesTheServerAndStartsTheVMAgainAndMakesNoExport(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	cl.stopErr = help.Errorf("ocpv-stop-timeout", "web01", "v2v-b17", time.Minute)
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if help.CodeOf(err) != "ocpv-stop-timeout" || rec.Outcome.FailedStep != "4-stop-source" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("OCPVStart") != 1 || w.count("OCPVCreateExport") != 0 || w.count("StartOCPVFetch") != 0 {
		t.Fatalf("the stop may have worked on the guest, so the VM is started again, and no export or fetch runs: %v", w.calls)
	}
}

// A failure before the tool touched the VM changes nothing on the source: no stop and no start.
func TestAnOCPVBareMetalMoveThatFailsBeforeTheStopNeverTouchesTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	w.fail["StartServer"] = errors.New("the server did not start")
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVStart") != 0 || cl.state() != "Running" {
		t.Fatalf("the VM was touched: %v", w.calls)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}

// A VM that was stopped before the move is never started by it, whichever step fails.
func TestAnOCPVBareMetalMoveOfAVMThatWasStoppedNeverStartsIt(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	cl.vm.Status, cl.vm.HasInstance = "Stopped", false
	w.bw.facts.EFI = "none"
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "7-bm-check" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVStart") != 0 || cl.state() != "Stopped" || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}

// A VM that is already stopped is fine: it is not stopped again, and a good move leaves it stopped.
func TestAnOCPVBareMetalMoveOfAVMThatIsAlreadyStoppedDoesNotStopIt(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	cl.vm.Status, cl.vm.HasInstance = "Stopped", false
	p := bmOCPVPlan()
	p.OCPV.StopSource = false
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVStart") != 0 || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

// After the restart the guest has run on the server. The server is hard stopped at once and kept stopped for
// keepFailedHours, and then the VM the tool stopped is started again (spec 3.9, D31) with its run strategy: two copies never
// run, because the server is stopped first.
func TestAnOCPVBareMetalMoveThatFailsItsConfirmKeepsTheServerStoppedAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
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
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || len(cl.startArgs) != 1 || cl.startArgs[0] != (fakeStart{"RerunOnFailure", false}) {
		t.Fatalf("the VM the tool stopped must run again with its own run strategy: %v %+v", w.calls, cl.startArgs)
	}
	mustBefore(t, w.world, "StopBareMetal", "OCPVStart")
	if joined := strings.Join(rec.Notes, "\n"); !strings.Contains(joined, "powered on again") || !strings.Contains(joined, "web01") {
		t.Fatalf("the record does not say the VM was started again: %v", rec.Notes)
	}
	if cl.exportNames() != 0 {
		t.Fatalf("the export was left: %v", cl.exports)
	}
}

func TestAnOCPVBareMetalMoveThatFailsItsRestartKeepsTheServerStoppedAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	w.fail["RestartBareMetal"] = errors.New("the restart was refused")
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "9-bm-restart" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	if w.count("StopBareMetal") == 0 || w.count("OCPVStart") != 1 || cl.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "OCPVStart")
}

func TestAnOCPVBareMetalMoveCancelledDuringTheFetchDeletesTheServerAndTheExportAndStartsTheVM(t *testing.T) {
	w, ow, cl, e := newBMOCPVWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 1, Total: 100}}}
	ow.onStart = cancel
	rec, err := e.Move(ctx, bmOCPVPlan(), Options{})
	if !errors.Is(err, context.Canceled) || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "OCPVDeleteExport", "OCPVStart")
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if ow.cleanups == 0 {
		t.Fatal("the export's token file was not removed from the worker")
	}
}

func bmOCPVReusePlan() plan.Plan {
	p := bmOCPVPlan()
	p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ReuseServerID = reusedName, reusedID
	return p
}

// A server the tool did not order is stopped, never deleted, whatever step fails (spec 16); the export is deleted and the VM
// is still started again when the failure is before the restart.
func TestAnOCPVBareMetalMoveOntoAReusedServerStopsItAndStartsTheVMWhenTheFetchFails(t *testing.T) {
	w, ow, cl, e := newBMOCPVWorld(t)
	seedReused(w)
	ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "dd could not write"}}}
	rec, err := e.Move(context.Background(), bmOCPVReusePlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "6-fetch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if w.count("OCPVStart") != 1 || cl.state() != "Running" || cl.exportNames() != 0 {
		t.Fatalf("calls %v", w.calls)
	}
	if w.count("CreateBareMetal") != 0 {
		t.Fatalf("a reused server was ordered: %v", w.calls)
	}
}

func TestAnOCPVBareMetalMoveOntoAReusedServerThatFailsItsConfirmStopsItAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	seedReused(w)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmOCPVReusePlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if w.count("OCPVStart") != 1 || cl.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "OCPVStart")
}

func TestAnOCPVBareMetalMoveOntoAReusedServerIsReinitializedNotOrdered(t *testing.T) {
	w, _, _, e := newBMOCPVWorld(t)
	seedReused(w)
	rec, err := e.Move(context.Background(), bmOCPVReusePlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v\n%v", err, rec.Outcome, w.calls)
	}
	if w.count("CreateBareMetal") != 0 || w.count("ReinitializeBareMetal") != 1 {
		t.Fatalf("calls %v", w.calls)
	}
	// the VM runs until the reused server is ready too
	mustBefore(t, w.world, "ReinitializeBareMetal", "OCPVStop")
}

// A cancel after the server passed its confirm step finishes the move: the server works, and the VM stays off.
func TestACancelOfAnOCPVBareMetalMoveAfterItsConfirmPassedLeavesTheVMOff(t *testing.T) {
	w, _, cl, e := newBMOCPVWorld(t)
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Steps = rec.Steps[:10] // stopped in the finish step, after the confirm step passed
	rec.Step = rec.Steps[9].Name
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
	if w.count("OCPVStart") != 0 || cl.state() != "Stopped" {
		t.Fatalf("the VM was started beside a server that works: %v", w.calls)
	}
	if servers := w.bm.serverNames(); len(servers) != 1 {
		t.Fatalf("servers %v, want the working server kept", servers)
	}
}

// resumeOCPVBMAt makes the record of a good move into one a control process left running in the step with that index (1
// based), with its ledger as the move held it then, and the export that step would hold in the cluster.
func resumeOCPVBMAt(t *testing.T, w *bmWorld, cl *fakeOCPVCluster, e *Engine, steps int, exportLive bool) store.Record {
	t.Helper()
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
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
	// the first process had stopped the VM; the good move above started nothing
	cl.mu.Lock()
	cl.vm.Status, cl.vm.HasInstance = "Stopped", false
	if exportLive {
		cl.exports["v2v-t-"+rec.ID+"-export"] = true
	}
	cl.mu.Unlock()
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// A cold bare metal move is not continued by a new control process, so an OpenShift one is not either, though an OpenShift
// move onto volumes is: it is tidied, the server first, the export deleted, and the VM the first process stopped is started
// again.
func TestAnOCPVBareMetalMoveStoppedBeforeConfirmIsTidiedOnResumeTheExportDeletedAndTheVMStarted(t *testing.T) {
	for name, tc := range map[string]struct {
		steps      int
		exportLive bool
	}{
		"in the fetch step":   {6, true},
		"in the export step":  {5, true},
		"in the convert step": {8, false},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, cl, e := newBMOCPVWorld(t)
			rec := resumeOCPVBMAt(t, w, cl, e, tc.steps, tc.exportLive)
			before := w.count("OCPVStart")
			got, err := e.Resume(context.Background(), rec.ID, Options{})
			if got.Outcome.ErrorCode != "bm-move-interrupted" || got.Outcome.Status != store.StatusFellBack {
				t.Fatalf("err %v, outcome %+v", err, got.Outcome)
			}
			if servers := w.bm.serverNames(); len(servers) != 0 {
				t.Fatalf("servers left %v", servers)
			}
			if w.count("OCPVStart") != before+1 || cl.state() != "Running" {
				t.Fatalf("the VM the first process stopped must run again: %v", w.calls)
			}
			if cl.exportNames() != 0 {
				t.Fatalf("the export was left: %v", cl.exports)
			}
			if len(cl.exportAtStart) == 0 || cl.exportAtStart[len(cl.exportAtStart)-1] {
				t.Fatalf("an export still held the VM's volumes when it was started: %v", cl.exportAtStart)
			}
			if left := w.vpc.leftovers(); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

// Step 1 reads the VM as the cluster reports it now, and the bare metal plan: a plan it refuses makes nothing and touches
// nothing on the source.
func TestAnOCPVBareMetalPlanThatIsRefusedAtStepOneMakesAndStopsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*plan.Plan, *fakeOCPVCluster)
		text   string
	}{
		"warm":       {func(p *plan.Plan, _ *fakeOCPVCluster) { p.Mode = plan.ModeWarm }, ""},
		"no block":   {func(p *plan.Plan, _ *fakeOCPVCluster) { p.OCPV = nil }, ""},
		"running":    {func(p *plan.Plan, _ *fakeOCPVCluster) { p.OCPV.StopSource = false }, "running"},
		"paused":     {func(_ *plan.Plan, c *fakeOCPVCluster) { c.vm.Status = "Paused" }, "Paused"},
		"disk count": {func(_ *plan.Plan, c *fakeOCPVCluster) { c.vm.Disks = c.vm.Disks[:1] }, ""},
		"windows": {func(p *plan.Plan, _ *fakeOCPVCluster) {
			p.Guest.Family, p.Guest.OSSystem, p.Guest.OSVersion = "windows", "windows-server", "2022"
		}, "Windows"},
		"guest not proved": {func(p *plan.Plan, _ *fakeOCPVCluster) { p.Guest.OSSystem, p.Guest.OSVersion = "ubuntu", "18.04" }, "18.04"},
		"guest not known":  {func(p *plan.Plan, _ *fakeOCPVCluster) { p.Guest.OSSystem, p.Guest.OSVersion = "", "" }, ""},
		"secure boot":      {func(p *plan.Plan, _ *fakeOCPVCluster) { p.Target.SecureBoot = true }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, cl, e := newBMOCPVWorld(t)
			p := bmOCPVPlan()
			tc.change(&p, cl)
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || rec.Outcome.FailedStep != "1-plan-check" || rec.Outcome.Status != store.StatusFailed {
				t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
			}
			if !strings.Contains(strings.ToLower(rec.Outcome.Error), strings.ToLower(tc.text)) {
				t.Errorf("error %q does not mention %q", rec.Outcome.Error, tc.text)
			}
			for _, c := range []string{"CreateBareMetal", "CreateWorker", "OCPVStop", "OCPVStart", "OCPVCreateExport", "StartOCPVFetch"} {
				if w.count(c) != 0 {
					t.Errorf("%s was called: %v", c, w.calls)
				}
			}
		})
	}
}

// The step set that names a record's steps (restore, step ordering) is the OpenShift bare metal one; the others are not
// changed.
func TestTheStepSetOfAnOCPVBareMetalRecordIsItsOwn(t *testing.T) {
	got := stepSetOf(store.Record{Plan: bmOCPVPlan()})
	if got == bmColdSteps || got == bmOVASteps || got == bmHyperVSteps || got == ocpvSteps || got.index(stepBMStop) < 0 || got.index(stepBMExport) < got.index(stepBMStop) ||
		got.index(stepBMFetch) < got.index(stepBMExport) || got.index(stepBMCopy) >= 0 {
		t.Fatalf("step set %v", got.order)
	}
	if !got.fallback[stepBMStop] || !got.fallback[stepBMExport] || !got.fallback[stepBMFetch] || !got.fallback[stepBMRestart] || got.fallback[stepBMOrder] || got.fallback[stepBMRAM] {
		t.Fatalf("fall-back steps %v", got.fallback)
	}
	if got := stepSetOf(store.Record{Plan: bmHyperVPlan()}); got != bmHyperVSteps {
		t.Fatalf("a Hyper-V bare metal record's step set changed: %v", got.order)
	}
	if got := stepSetOf(store.Record{Plan: bmOVAPlan()}); got != bmOVASteps {
		t.Fatalf("an OVA record's step set changed: %v", got.order)
	}
	if got := stepSetOf(store.Record{Plan: bmTestPlan()}); got != bmColdSteps {
		t.Fatalf("a vSphere record's step set changed: %v", got.order)
	}
	if got := stepSetOf(store.Record{Plan: ocpvTestPlan()}); got != ocpvSteps {
		t.Fatalf("an OpenShift record onto volumes changed its step set: %v", got.order)
	}
}
