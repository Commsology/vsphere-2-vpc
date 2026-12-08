package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// ---- a warm move onto a bare metal server: the warm move's source, clock and readers, the bare metal worker's drives ----

// warmBMWorker is the warm move's worker, whose readers take time and name their pass, with the drive, check and fetch
// calls of the bare metal worker.
type warmBMWorker struct {
	*warmWorker
	bm *fakeBMWorker
}

func (f *warmBMWorker) StartServer(ctx context.Context, srv worker.BMServer, key, agent []byte, disks []plan.BareMetalDisk) (worker.BMStart, error) {
	return f.bm.StartServer(ctx, srv, key, agent, disks)
}

func (f *warmBMWorker) AttachDrives(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) (map[string]worker.Device, error) {
	return f.bm.AttachDrives(ctx, srv, disks, bm)
}

func (f *warmBMWorker) CheckDrives(ctx context.Context, srv worker.BMServer) error {
	return f.bm.CheckDrives(ctx, srv)
}

func (f *warmBMWorker) WriteHead(ctx context.Context, srv worker.BMServer) error {
	return f.bm.WriteHead(ctx, srv)
}

func (f *warmBMWorker) DiscardPast(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) error {
	return f.bm.DiscardPast(ctx, srv, disks, bm)
}

func (f *warmBMWorker) StopReaders(ctx context.Context, devs []string) error {
	return f.bm.StopReaders(ctx, devs)
}

func (f *warmBMWorker) DetachDrives(ctx context.Context) error { return f.bm.DetachDrives(ctx) }

func (f *warmBMWorker) StopAgent(ctx context.Context, srv worker.BMServer) error {
	return f.bm.StopAgent(ctx, srv)
}

func (f *warmBMWorker) BareMetalCheck(ctx context.Context, devs []string, root string, pkgs []string, src worker.PackageSources) (worker.BareMetalFacts, error) {
	return f.bm.BareMetalCheck(ctx, devs, root, pkgs, src)
}

func (f *warmBMWorker) FetchDriverPackages(ctx context.Context, devs []string, root string, facts worker.BareMetalFacts, pkgs []string, mode string, src worker.PackageSources) ([]worker.DriverPackage, error) {
	return f.bm.FetchDriverPackages(ctx, devs, root, facts, pkgs, mode, src)
}

func (f *warmBMWorker) FixGuest(ctx context.Context, dev string, fix worker.GuestFix) ([]help.Message, error) {
	return f.bm.FixGuest(ctx, dev, fix)
}

type bmWarmWorld struct {
	*warmWorld
	bm *fakeBareMetal
	bw *fakeBMWorker
}

func newBMWarmWorld(t *testing.T) *bmWarmWorld {
	t.Helper()
	ww := newWarmWorld(t)
	bw := newFakeBMWorker(ww.world)
	bm := newFakeBareMetal(ww.world)
	d := &ww.e.d
	d.BareMetal = bm
	d.Agent = []byte("agent-binary")
	d.NewRSAKey = func() (worker.KeyPair, error) { return bmWarmKey() }
	wk := &warmBMWorker{warmWorker: ww.wk, bm: bw}
	d.Dial = func(string, worker.KeyPair) Worker { return wk }
	d.HostKey = func(ctx context.Context, addr string) (string, error) {
		if ww.count("RestartBareMetal") == 0 {
			return "SHA256:stock-image", nil
		}
		return "SHA256:the-guest", nil
	}
	d.BareMetalConsole = func(ctx context.Context, id string) (BMConsole, error) {
		if err := ww.log("ConsoleOpen"); err != nil {
			return nil, err
		}
		return &fakeConsole{w: ww.world, out: "ionic 0000:41:00.0 eth0\napp01 login: "}, nil
	}
	// the switchover is asked for once the first repeat pass has started
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	return &bmWarmWorld{warmWorld: ww, bm: bm, bw: bw}
}

// bmWarmKey is one RSA key for every test of this file, made once: a move that is resumed must read its saved key,
// and making an RSA key takes long enough to slow each test down.
var bmWarmKey = sync.OnceValues(worker.NewRSAKeyPair)

func bmWarmPlan() plan.Plan {
	p := bmTestPlan()
	p.Mode = plan.ModeWarm
	p.Guest.ToolsRunning = true
	return p
}

// lastIndex is the index of the last call with exactly this name, or -1.
func (ww *warmWorld) lastIndex(call string) int {
	ww.mu.Lock()
	defer ww.mu.Unlock()
	for i := len(ww.calls) - 1; i >= 0; i-- {
		if ww.calls[i] == call {
			return i
		}
	}
	return -1
}

const bmWarmServerName = "v2v-t-w1-app01-moved"

func serverGone(t *testing.T, bw *bmWarmWorld) {
	t.Helper()
	if got := bw.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v, want the server deleted", got)
	}
}

// ---- tests ----

// A step's number is its place in the status, so no two steps of one move share one (#478, #482).
func TestBareMetalStepSetsNeverRepeatAStepNumber(t *testing.T) {
	sets := map[string]*stepSet{"cold": bmColdSteps, "ova": bmOVASteps, "hyperv": bmHyperVSteps, "ocpv": bmOCPVSteps, "warm": bmWarmSteps}
	for name, sd := range sets {
		seen := map[string]string{}
		for _, step := range sd.order {
			number, _, _ := strings.Cut(step, "-")
			if other, dup := seen[number]; dup {
				t.Errorf("%s: %s and %s share the number %s", name, other, step, number)
			}
			seen[number] = step
		}
	}
}

func TestBareMetalWarmMoveRunsItsOwnSteps(t *testing.T) {
	bw := newBMWarmWorld(t)
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	want := "1-plan-check 2-bm-order 3-bm-ram 4-first-copy 5-bm-check 6-repeat 7-catch-up 8-stop 9-final-pass 10-convert 12-bm-restart 13-confirm 14-finish"
	if got := strings.Join(stepNames(rec), " "); got != want {
		t.Fatalf("steps %q, want %q", got, want)
	}
	for _, c := range []string{"CreateStockInstance", "CreateTarget", "AttachVolume", "CreateVolume"} {
		if bw.count(c) != 0 {
			t.Fatalf("a bare metal move called %s: %v", c, bw.calls)
		}
	}
	if got := bw.bm.serverNames(); len(got) != 1 || got[0] != bmWarmServerName {
		t.Fatalf("servers left %v, want the moved server only", got)
	}
	if left := bw.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if rec.Outcome.TargetInstanceID != "bm-1" || rec.Outcome.TargetIP != "10.0.0.50" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	// every pass, the first copy's included, writes the joined devices; the first copy zero-fills every gap
	for _, j := range bw.wk.reads("s0") {
		if !strings.HasPrefix(j.Device, "/dev/bmd") || !j.ZeroSkipped {
			t.Fatalf("first copy job %+v", j)
		}
	}
	for _, j := range bw.wk.reads("s1") {
		if !strings.HasPrefix(j.Device, "/dev/bmd") || j.PassID == "" {
			t.Fatalf("repeat job %+v", j)
		}
	}
	if st := rec.Warm.Stop; st == nil || st.Answered.IsZero() {
		t.Fatalf("the measured stop must end when the server answered: %+v", st)
	}
	if rec.Warm.Switchover != "completed" {
		t.Fatalf("warm %+v", rec.Warm)
	}
	if len(bw.bw.fixes) != 1 || !bw.bw.fixes[0].BareMetal {
		t.Fatalf("guest fixes %+v", bw.bw.fixes)
	}
	mustBefore(t, bw.world, "Stop", "WriteHead")
	mustBefore(t, bw.world, "WriteHead", "StartInPlace")
	mustBefore(t, bw.world, "FixGuest", "DetachDrives")
	mustBefore(t, bw.world, "DetachDrives", "StopAgent")
	mustBefore(t, bw.world, "StopAgent", "RestartBareMetal")
	mustBefore(t, bw.world, "RestartBareMetal", "Probe:10.0.0.50:22")
	if bw.count("DeleteBareMetal") != 0 || bw.count("StopBareMetal") != 0 {
		t.Fatalf("a successful move stopped or deleted its server: %v", bw.calls)
	}
}

// Nothing but the copy passes writes the server's drives before the final pass is done: the first MiB, the conversion
// and the guest fixes all come after the final pass's readers finished.
func TestBareMetalWarmWritesNothingButCopiesBeforeTheFinalPass(t *testing.T) {
	bw := newBMWarmWorld(t)
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	final := rec.Warm.LastSnapshot.Name
	lastRead := bw.lastIndex("Read:" + final)
	if lastRead < 0 || lastRead < bw.index("Stop") {
		t.Fatalf("the final pass from %s must follow the stop: %v", final, bw.calls)
	}
	lastStatus := -1
	for _, dev := range []string{"ReaderStatus:bmd0", "ReaderStatus:bmd1"} {
		lastStatus = max(lastStatus, bw.lastIndex(dev))
	}
	for _, c := range []string{"WriteHead", "StartInPlace", "FixGuest"} {
		if i := bw.index(c); i < lastStatus {
			t.Fatalf("%s ran at %d, before the final pass ended at %d: %v", c, i, lastStatus, bw.calls)
		}
	}
}

// The driver packages are fetched once, after the first copy and before the switchover; the stop waits on no fetch.
func TestBareMetalWarmFetchesTheDriverBeforeTheStop(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bw.facts = worker.BareMetalFacts{EFI: "fallback", Kernel: "6.8.0-40-generic", HasIonic: false,
		PackageAvailable: map[string]bool{"linux-modules-extra-6.8.0-40-generic": true}}
	bw.bw.pkgs = []worker.DriverPackage{{Name: "linux-modules-extra-6.8.0-40-generic", Version: "6.8.0-40.40", File: "a.deb"}}
	bw.bw.onFix = func() { bw.bw.facts.HasIonic = true }
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.exactly("FetchDriverPackages") != 1 {
		t.Fatalf("want one fetch: %v", bw.calls)
	}
	mustBefore(t, bw.world, "RemoveSnapshot:s0", "FetchDriverPackages")
	mustBefore(t, bw.world, "FetchDriverPackages", "Snapshot")
	if len(bw.bw.fixes) != 1 || bw.bw.fixes[0].Driver == nil || len(bw.bw.fixes[0].Driver.Packages) != 1 {
		t.Fatalf("the fixes must install the fetched packages: %+v", bw.bw.fixes)
	}
	if rec.BareMetal.Driver == nil || rec.BareMetal.Driver.KernelBefore != "6.8.0-40-generic" {
		t.Fatalf("driver record %+v", rec.BareMetal.Driver)
	}
}

// The byte-for-byte check of one repeat copy reads the server's boot drive through the worker.
func TestBareMetalWarmCheckReadsTheServersDrive(t *testing.T) {
	bw := newBMWarmWorld(t)
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	cmp := bw.wk.compareJobs()
	if len(cmp) != 1 || cmp[0].Device != "/dev/bmd0" || !cmp[0].Whole || snapOf(cmp[0]) != "s1" {
		t.Fatalf("check jobs %+v", cmp)
	}
	mustBefore(t, bw.world, "Compare:s1", "Stop")
}

// A cancel before the stop deletes the server at once and leaves the VM running.
func TestBareMetalWarmCancelBeforeTheStopDeletesTheServer(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.src.onSnapshot = func(k int) {
		if k == 1 {
			bw.request(t, "cancel")
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustCancelled(t, bw.warmWorld, rec, err)
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
	if left := bw.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A cancel after the stop falls back: the server, which never ran the guest, is deleted before the VM is powered on.
func TestBareMetalWarmCancelAfterTheStopFallsBack(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.src.onStop = func() { bw.request(t, "cancel") }
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if bw.powerOns() != 1 {
		t.Fatalf("the VM must be powered on again: %v", bw.calls)
	}
	serverGone(t, bw)
	mustBefore(t, bw.world, "DeleteBareMetal", "PowerOn")
}

// A server that fails its confirm step is stopped and kept, and only then is the VM powered on.
func TestBareMetalWarmFailedConfirmKeepsTheServerStopped(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.probeErr = errors.New("connection refused")
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "13-confirm" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if got := bw.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	if rec.BareMetal == nil || rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	if bw.powerOns() != 1 {
		t.Fatalf("the VM must be powered on again: %v", bw.calls)
	}
	mustBefore(t, bw.world, "StopBareMetal", "PowerOn")
}

// A pass whose reader started is recorded under the move's pass id, so warm reader statuses are checked on bare metal.
func TestBareMetalWarmReadersCarryThePassID(t *testing.T) {
	bw := newBMWarmWorld(t)
	var ids []string
	bw.wk.onStart = func(j reader.Job) { ids = append(ids, j.PassID) }
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	for _, id := range ids {
		if !strings.HasPrefix(id, warmID+"-") {
			t.Fatalf("pass ids %v", ids)
		}
	}
}

// A server that restarts during the repeat passes is reinitialized, run from RAM again and copied in full at once; the
// copy is checked again before the switchover, though an earlier pass had passed its check, and the VM keeps running
// throughout (D123, D33).
func TestBareMetalWarmServerRestartedDuringTheRepeatsIsCopiedAgainInFull(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.src.onSnapshot = func(k int) {
		if k == 2 {
			bw.request(t, "switchover")
		}
	}
	// the boot drive's reader of s2 fails as the server restarts; the failed reader's status stays until a new reader
	// takes the device
	bw.wk.onStart = func(j reader.Job) {
		switch {
		case snapOf(j) == "s2" && !j.Compare && j.Device == "/dev/bmd0":
			bw.wk.setReaderErr("bmd0", "nbd: connection lost")
			bw.bw.mu.Lock()
			bw.bw.drivesErr = worker.ErrServerUnreachable
			bw.bw.onCheckDrives = func() { bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil }
			bw.bw.mu.Unlock()
		case snapOf(j) == "s3":
			bw.wk.setReaderErr("bmd0", "")
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if len(bw.bm.reinit) != 1 || len(bw.bw.starts) != 2 || len(bw.bw.attached) != 2 {
		t.Fatalf("reinit %v, starts %d, attaches %d", bw.bm.reinit, len(bw.bw.starts), len(bw.bw.attached))
	}
	if rec.BareMetal == nil || !rec.BareMetal.RestartedDuringCopy || !hasWarning(rec, "restarted during the copy") || !hasWarning(rec, "the source kept running") {
		t.Fatalf("record %+v, warnings %v", rec.BareMetal, rec.Warnings)
	}
	jobs := bw.wk.reads("s3")
	if len(jobs) != 2 || !jobs[0].Whole || !jobs[1].Whole {
		t.Fatalf("the pass after the restart must read every disk whole: %+v", jobs)
	}
	s2, _ := bw.src.snap("s2")
	s3, _ := bw.src.snap("s3")
	if s3.at.Sub(s2.at) >= 30*time.Minute {
		t.Errorf("the full copy waited %v for the timer; it runs at once", s3.at.Sub(s2.at))
	}
	if cmp := bw.wk.compareJobs(); len(cmp) != 2 || snapOf(cmp[0]) != "s1" || snapOf(cmp[1]) != "s3" {
		t.Fatalf("the full copy must be checked again before the switchover: %+v", cmp)
	}
	mustBefore(t, bw.world, "ReinitializeBareMetal", "Read:s3")
	mustBefore(t, bw.world, "Compare:s3", "Stop")
}

// A server that restarts during the first copy is reinitialized and the first copy runs again under a new pass id.
func TestBareMetalWarmServerRestartedDuringTheFirstCopyIsCopiedAgain(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.wk.setReaderErr("bmd0", "nbd: connection lost")
	bw.bw.drivesErr = worker.ErrServerUnreachable
	bw.bw.onCheckDrives = func() {
		bw.wk.setReaderErr("bmd0", "")
		bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	first := bw.wk.reads("s0")
	if len(first) != 4 || len(bw.bm.reinit) != 1 {
		t.Fatalf("first copy jobs %d, reinit %v", len(first), bw.bm.reinit)
	}
	if first[0].PassID == first[2].PassID {
		t.Fatalf("the copy run again must carry a new pass id: %q", first[0].PassID)
	}
	if bw.exactly("PrepareWarm") != 1 {
		t.Fatalf("the source is prepared once: %v", bw.calls)
	}
}

// A second restart ends the move with the VM running, and the server is deleted.
func TestBareMetalWarmServerRestartedTwiceEndsTheMove(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			bw.wk.setReaderErr("bmd0", "nbd: connection lost")
			bw.bw.mu.Lock()
			bw.bw.drivesErr = worker.ErrServerUnreachable
			bw.bw.mu.Unlock()
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if help.CodeOf(err) != "bm-server-restarted-again" || rec.Outcome.FailedStep != "6-repeat" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if len(bw.bm.reinit) != 1 {
		t.Fatalf("reinit %v", bw.bm.reinit)
	}
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
}

// kernelChangesAt makes the guest boot a new kernel from snapshot k on, as a guest that installed one while it ran.
func (bw *bmWarmWorld) kernelChangesAt(t *testing.T, k int, facts worker.BareMetalFacts) {
	bw.src.onSnapshot = func(n int) {
		if n == 1 {
			bw.request(t, "switchover")
		}
		if n == k {
			bw.bw.mu.Lock()
			bw.bw.facts = facts
			bw.bw.mu.Unlock()
		}
	}
}

func bmNoIonic(kernel string) worker.BareMetalFacts {
	return worker.BareMetalFacts{EFI: "fallback", Kernel: kernel, PackageAvailable: map[string]bool{"linux-modules-extra-" + kernel: true}}
}

// A kernel that changed since the driver fetch is read before the stop, and its packages are fetched before the stop.
func TestBareMetalWarmNewKernelIsFetchedBeforeTheStop(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bw.facts = bmNoIonic("6.8.0-40-generic")
	bw.bw.pkgs = []worker.DriverPackage{{Name: "linux-modules-extra", Version: "1", File: "a.deb"}}
	bw.bw.onFix = func() { bw.bw.facts.HasIonic = true }
	bw.kernelChangesAt(t, 2, bmNoIonic("6.8.0-45-generic"))
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.exactly("FetchDriverPackages") != 2 {
		t.Fatalf("want a fetch for each kernel: %v", bw.calls)
	}
	if bw.lastIndex("FetchDriverPackages") > bw.index("Stop") {
		t.Fatalf("the fetch for the new kernel must come before the stop: %v", bw.calls)
	}
	if d := rec.BareMetal.Driver; d == nil || d.KernelBefore != "6.8.0-45-generic" || rec.BareMetal.Kernel != "6.8.0-45-generic" {
		t.Fatalf("record %+v driver %+v", rec.BareMetal, d)
	}
	if !strings.Contains(strings.Join(rec.Notes, "\n"), "6.8.0-45-generic") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

// A new kernel that has the driver needs no packages: the driver step recorded for the old kernel is dropped.
func TestBareMetalWarmNewKernelWithTheDriverDropsTheDriverStep(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bw.facts = bmNoIonic("6.8.0-40-generic")
	bw.bw.pkgs = []worker.DriverPackage{{Name: "linux-modules-extra", Version: "1", File: "a.deb"}}
	with := goodFacts()
	bw.kernelChangesAt(t, 2, with)
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if rec.BareMetal.Driver != nil || len(bw.bw.fixes) != 1 || bw.bw.fixes[0].Driver != nil {
		t.Fatalf("driver %+v, fixes %+v", rec.BareMetal.Driver, bw.bw.fixes)
	}
}

// A new kernel the plan cannot give the driver ends the move before the stop, with the VM running.
func TestBareMetalWarmNewKernelThatIsRefusedEndsTheMoveBeforeTheStop(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.kernelChangesAt(t, 2, worker.BareMetalFacts{EFI: "fallback", Kernel: "6.8.0-45-generic"})
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if help.CodeOf(err) != "bm-driver-packages-unavailable" || rec.Outcome.FailedStep != "7-catch-up" {
		t.Fatalf("err %v (%s) outcome %+v", err, help.CodeOf(err), rec.Outcome)
	}
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
}

// A fetch for the new kernel that fails ends the switchover; the passes carry on and a later switchover stops the VM.
func TestBareMetalWarmNewKernelFetchFailureEndsTheSwitchoverOnly(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bw.facts = bmNoIonic("6.8.0-40-generic")
	bw.bw.onFix = func() { bw.bw.facts.HasIonic = true }
	bw.src.onSnapshot = func(n int) {
		switch n {
		case 1:
			bw.request(t, "switchover")
		case 2:
			bw.bw.mu.Lock()
			bw.bw.facts = bmNoIonic("6.8.0-45-generic")
			bw.bw.mu.Unlock()
			bw.failNext("FetchDriverPackages", errors.New("mirror timed out"))
		case 3:
			bw.request(t, "switchover")
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if !hasWarning(rec, templateStart("switchover-ended")) {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	if bw.exactly("Stop") != 1 || bw.exactly("FetchDriverPackages") != 3 {
		t.Fatalf("calls %v", bw.calls)
	}
	if rec.BareMetal.Driver == nil || rec.BareMetal.Driver.KernelBefore != "6.8.0-45-generic" {
		t.Fatalf("driver %+v", rec.BareMetal.Driver)
	}
}

// A disk that grows and still fits its drive is read whole, with nothing expanded.
func TestBareMetalWarmDiskGrownWithinItsDriveIsReadWhole(t *testing.T) {
	bw := newBMWarmWorld(t)
	var grown int64
	bw.src.onSnapshot = func(k int) {
		if k == 1 {
			bw.request(t, "switchover")
			bw.src.setLive(func(d []vsphere.SnapshotDisk) []vsphere.SnapshotDisk {
				d[1].CapacityBytes += 20 * gib
				grown = d[1].CapacityBytes
				return d
			})
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.count("ExpandVolume") != 0 {
		t.Fatalf("nothing is expanded on bare metal: %v", bw.calls)
	}
	jobs := bw.wk.reads("s1")
	if len(jobs) != 2 || jobs[0].Whole || !jobs[1].Whole {
		t.Fatalf("the grown disk alone must be read whole: %+v", jobs)
	}
	if rec.Plan.Disks[1].SizeBytes != grown {
		t.Fatalf("plan disk %+v, want size %d", rec.Plan.Disks[1], grown)
	}
}

// A disk that grows past its drive ends the move with the VM running, and the server is deleted.
func TestBareMetalWarmDiskGrownPastItsDriveEndsTheMove(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.src.onSnapshot = func(k int) {
		if k == 1 {
			bw.src.setLive(func(d []vsphere.SnapshotDisk) []vsphere.SnapshotDisk {
				d[0].CapacityBytes = 500e9
				return d
			})
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if help.CodeOf(err) != "bm-disk-grew-past-drive" || rec.Outcome.FailedStep != "6-repeat" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
}

// A v2vd that is asked to end during the repeat passes leaves the move running, as for any warm move; the resume
// attaches the server's drives again and goes on with the passes, the switchover and the restart (D40).
func TestBareMetalWarmMoveLeftRunningIsResumed(t *testing.T) {
	bw := newBMWarmWorld(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	bw.src.onSnapshot = nil
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			cancel(ErrTerminated)
		}
	}
	rec, err := bw.runCtx(ctx, bmWarmPlan(), Options{})
	if help.CodeOf(err) != "move-left-running" {
		t.Fatalf("err %v outcome %+v\ncalls %v", err, rec.Outcome, bw.calls)
	}
	vmUntouched(t, bw.warmWorld)
	if len(bw.bm.serverNames()) != 1 || bw.count("DeleteInstance") != 0 {
		t.Fatalf("nothing may be tidied: %v", bw.calls)
	}
	bw.wk.onStart = nil
	bw.src.onSnapshot = func(k int) {
		if k == 2 {
			bw.request(t, "switchover")
		}
	}
	attached := len(bw.bw.attached)
	rec, err = bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if len(bw.bw.attached) != attached+1 || len(bw.bw.starts) != 1 {
		t.Fatalf("the resume must attach the drives again without starting the server again: attaches %d, starts %d", len(bw.bw.attached), len(bw.bw.starts))
	}
	again := bw.bw.attachedTo[len(bw.bw.attachedTo)-1]
	if again.IP != "10.0.0.50" || len(again.Drives) != 2 || again.Drives[1].Path != "/dev/nvme1n1" {
		t.Fatalf("the drives were attached again as %+v", again)
	}
	if n := len(bw.wk.reads("s1")); n != 2 {
		t.Errorf("the pass in flight must be rejoined, not started again: %d jobs from s1", n)
	}
	if got := bw.bm.serverNames(); len(got) != 1 || rec.Outcome.TargetInstanceID != "bm-1" {
		t.Fatalf("servers %v, outcome %+v", got, rec.Outcome)
	}
}

// A warm bare metal move that v2vd finds after its stop falls back from its record: the server is deleted, then the
// VM is powered on.
func TestBareMetalWarmMoveStoppedAfterTheStopFallsBackOnResume(t *testing.T) {
	bw := newBMWarmWorld(t)
	ch := make(chan struct{})
	bw.mu.Lock()
	bw.block["WriteHead"] = ch
	bw.mu.Unlock()
	go bw.runCtx(withDeadline(t), bmWarmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for bw.index("WriteHead") < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the conversion: %v", bw.calls)
		}
		time.Sleep(time.Millisecond)
	}
	bw.mu.Lock()
	delete(bw.block, "WriteHead")
	bw.mu.Unlock()
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if bw.powerOns() != 1 {
		t.Fatalf("the VM must be powered on: %v", bw.calls)
	}
	serverGone(t, bw)
	mustBefore(t, bw.world, "DeleteBareMetal", "PowerOn")
}

// A server that restarts during a catch-up pass is reinitialized; the switchover goes on from a full copy that is
// checked again, and only then is the VM stopped.
func TestBareMetalWarmServerRestartedDuringTheCatchUpIsCopiedAgainBeforeTheStop(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.wk.rate = float64(50 * mib)
	// the first probe holds 20 GiB, so it is copied as a catch-up pass
	bw.src.changes = func(k int, key int32) *vsphere.Changes {
		if k == 2 && key == 2000 {
			return &vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: 20 * gib}}}
		}
		return nil
	}
	bw.wk.onStart = func(j reader.Job) {
		switch {
		case snapOf(j) == "s2" && !j.Compare && j.Device == "/dev/bmd0":
			bw.wk.setReaderErr("bmd0", "nbd: connection lost")
			bw.bw.mu.Lock()
			bw.bw.drivesErr = worker.ErrServerUnreachable
			bw.bw.onCheckDrives = func() { bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil }
			bw.bw.mu.Unlock()
		case snapOf(j) == "s3":
			bw.wk.setReaderErr("bmd0", "")
		}
	}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if len(bw.bm.reinit) != 1 {
		t.Fatalf("reinit %v", bw.bm.reinit)
	}
	if jobs := bw.wk.reads("s3"); len(jobs) != 2 || !jobs[0].Whole || !jobs[1].Whole {
		t.Fatalf("the pass after the restart must read every disk whole: %+v", jobs)
	}
	if cmp := bw.wk.compareJobs(); len(cmp) != 2 || snapOf(cmp[1]) != "s3" {
		t.Fatalf("the full copy must be checked again: %+v", cmp)
	}
	mustBefore(t, bw.world, "Compare:s3", "Stop")
	if hasWarning(rec, templateStart("switchover-ended")) || bw.exactly("Stop") != 1 {
		t.Fatalf("the switchover must go on: warnings %v", rec.Warnings)
	}
}

// An after-first-copy check that refuses ends the move before any switchover: the VM keeps running and the server is
// deleted (spec 3.4).
func TestBareMetalWarmCheckRefusalEndsTheMoveWithTheVMRunning(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bw.facts.FstabDevices = []string{"/dev/sda1"}
	rec, err := bw.run(t, bmWarmPlan(), Options{})
	if help.CodeOf(err) != "bm-fstab-device-names" || rec.Outcome.FailedStep != "5-bm-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
}

// leaveRunning ends the process during the repeat passes, as v2vd asked to end does, and keeps the record running.
func (bw *bmWarmWorld) leaveRunning(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	bw.src.onSnapshot = nil
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			cancel(ErrTerminated)
		}
	}
	if _, err := bw.runCtx(ctx, bmWarmPlan(), Options{}); help.CodeOf(err) != "move-left-running" {
		t.Fatalf("err %v\ncalls %v", err, bw.calls)
	}
	bw.wk.onStart = nil
}

// A cancel request found by v2vd for a move it did not run, before the stop, deletes the server; the VM keeps running.
func TestBareMetalWarmMoveCancelledWhileLeftRunningIsTidied(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.leaveRunning(t)
	bw.request(t, "cancel")
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustCancelled(t, bw.warmWorld, rec, err)
	vmUntouched(t, bw.warmWorld)
	serverGone(t, bw)
}

// A move v2vd finds in its confirm step confirms again, at the server's address.
func TestBareMetalWarmMoveStoppedInItsConfirmIsConfirmedOnResume(t *testing.T) {
	bw := newBMWarmWorld(t)
	ch := make(chan struct{})
	bw.mu.Lock()
	bw.block["Probe:10.0.0.50:22"] = ch
	bw.mu.Unlock()
	go bw.runCtx(withDeadline(t), bmWarmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for bw.index("Probe:10.0.0.50:22") < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the confirm: %v", bw.calls)
		}
		time.Sleep(time.Millisecond)
	}
	bw.mu.Lock()
	delete(bw.block, "Probe:10.0.0.50:22")
	bw.mu.Unlock()
	attached := len(bw.bw.attached)
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.powerOns() != 0 || rec.Outcome.TargetInstanceID != "bm-1" || len(bw.bm.serverNames()) != 1 {
		t.Fatalf("outcome %+v, servers %v", rec.Outcome, bw.bm.serverNames())
	}
	if len(bw.bw.attached) != attached {
		t.Fatalf("the confirm must not attach the drives again: %v", bw.calls)
	}
	if st := rec.Warm.Stop; st == nil || st.Answered.IsZero() {
		t.Fatalf("stop %+v", st)
	}
}

// A server that restarted while no process ran the move cannot have its drives attached again; the move goes on, and
// its next pass finds the restart, reinitializes the server and copies in full.
func TestBareMetalWarmServerRestartedWhileLeftRunningIsReinitializedOnResume(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.leaveRunning(t)
	bw.failNext("AttachDrives", errors.New("ssh: connect to host 10.0.0.50 port 22: no route to host"))
	bw.wk.setReaderErr("bmd0", "nbd: connection lost")
	bw.bw.drivesErr = worker.ErrServerUnreachable
	checks := 0
	bw.bw.onCheckDrives = func() {
		if checks++; checks == 2 {
			bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil
		}
	}
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s3" {
			bw.wk.setReaderErr("bmd0", "")
		}
	}
	bw.src.onSnapshot = func(k int) {
		if k == 3 {
			bw.request(t, "switchover")
		}
	}
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if len(bw.bm.reinit) != 1 || !rec.BareMetal.RestartedDuringCopy {
		t.Fatalf("reinit %v, record %+v", bw.bm.reinit, rec.BareMetal)
	}
	if jobs := bw.wk.reads("s3"); len(jobs) != 2 || !jobs[0].Whole || !jobs[1].Whole {
		t.Fatalf("the pass after the restart must read every disk whole: %+v", jobs)
	}
}

// A cancel that v2vd finds for a warm move whose confirm passed finishes the move: the moved server stays and the VM
// stays off (D50).
func TestBareMetalWarmMoveCancelledAfterItsConfirmKeepsTheServer(t *testing.T) {
	bw := newBMWarmWorld(t)
	ch := make(chan struct{})
	bw.mu.Lock()
	bw.block["DeleteInstance:worker"] = ch
	bw.mu.Unlock()
	go bw.runCtx(withDeadline(t), bmWarmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for bw.index("DeleteInstance:worker") < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached its finish step: %v", bw.calls)
		}
		time.Sleep(time.Millisecond)
	}
	bw.mu.Lock()
	delete(bw.block, "DeleteInstance:worker")
	bw.mu.Unlock()
	bw.request(t, "cancel")
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if bw.powerOns() != 0 || len(bw.bm.serverNames()) != 1 || bw.count("DeleteBareMetal") != 0 {
		t.Fatalf("power ons %d, servers %v, calls %v", bw.powerOns(), bw.bm.serverNames(), bw.calls)
	}
}

// stopDuringReinitialize runs a move whose server restarts during the first repeat pass, and stops the process (its
// goroutine is left blocked) when the reinitialize after it reaches call. It returns once the move is blocked there.
func (bw *bmWarmWorld) stopDuringReinitialize(t *testing.T, firstCopy bool, call string) {
	t.Helper()
	snap := "s1"
	if firstCopy {
		snap = "s0"
	}
	bw.src.onSnapshot = nil
	ch := make(chan struct{})
	restart := func() {
		bw.wk.setReaderErr("bmd0", "nbd: connection lost")
		bw.bw.mu.Lock()
		bw.bw.drivesErr = worker.ErrServerUnreachable
		bw.bw.onCheckDrives = func() {
			bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil
			bw.mu.Lock()
			bw.block[call] = ch
			bw.mu.Unlock()
		}
		bw.bw.mu.Unlock()
	}
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == snap && !j.Compare && j.Device == "/dev/bmd0" && len(bw.bm.reinit) == 0 && bw.bw.onCheckDrives == nil && bw.bw.drivesErr == nil {
			restart()
		}
	}
	before := bw.exactly(call)
	go bw.runCtx(withDeadline(t), bmWarmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for bw.exactly(call) <= before || bw.block[call] == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached %s in its reinitialize: %v", call, bw.calls)
		}
		time.Sleep(time.Millisecond)
	}
	// let the blocked call's own record be saved before the resume reads it
	time.Sleep(20 * time.Millisecond)
	bw.mu.Lock()
	delete(bw.block, call)
	bw.mu.Unlock()
	// the server comes back from its reinitialize; the failed reader's status stays until a new reader takes the device
	bw.wk.onStart = func(reader.Job) { bw.wk.setReaderErr("bmd0", "") }
}

// A v2vd that stops at any moment of the reinitialize after a restart resumes into it, and from it into a full copy
// that is checked again; the reinitialize it was in is never taken for a second restart.
func TestBareMetalWarmMoveStoppedDuringAReinitializeIsResumedIntoAFullCopy(t *testing.T) {
	for _, call := range []string{"ReinitializeBareMetal", "WaitBareMetalRunning", "AttachDrives"} {
		t.Run(call, func(t *testing.T) {
			bw := newBMWarmWorld(t)
			bw.stopDuringReinitialize(t, false, call)
			bw.src.onSnapshot = func(k int) {
				if k == 2 {
					bw.request(t, "switchover")
				}
			}
			rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
			mustOK(t, bw.warmWorld, rec, err)
			if hasWarning(rec, "stopped answering again") {
				t.Fatalf("the reinitialize was taken for a second restart: %v", rec.Warnings)
			}
			if jobs := bw.wk.reads("s2"); len(jobs) != 2 || !jobs[0].Whole || !jobs[1].Whole {
				t.Fatalf("the first pass after the resume must read every disk whole: %+v", jobs)
			}
			if cmp := bw.wk.compareJobs(); len(cmp) == 0 || snapOf(cmp[len(cmp)-1]) != "s2" {
				t.Fatalf("the full copy must be checked before the switchover: %+v", cmp)
			}
			if rec.BareMetal.Reinit != "" {
				t.Fatalf("the reinitialize is still recorded as under way: %+v", rec.BareMetal)
			}
		})
	}
}

// A v2vd that stops during the reinitialize after a restart in the first copy resumes into a first copy of every disk,
// including one whose reader had finished before the restart.
func TestBareMetalWarmFirstCopyStoppedDuringAReinitializeCopiesEveryDiskAgain(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.stopDuringReinitialize(t, true, "WaitBareMetalRunning")
	saved, _ := bw.st.LoadRecord(warmID)
	if saved.Step != "4-first-copy" {
		t.Fatalf("step %s", saved.Step)
	}
	bw.src.onSnapshot = func(k int) {
		if k == 1 {
			bw.request(t, "switchover")
		}
	}
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	data := 0
	for _, j := range bw.wk.reads("s0") {
		if j.Device == "/dev/bmd1" {
			data++
		}
	}
	if data != 2 {
		t.Fatalf("the data disk must be copied again after the reinitialize: %d copies", data)
	}
	if len(bw.bm.reinit) != 1 {
		t.Fatalf("reinit %v", bw.bm.reinit)
	}
}

// A server restart found by a resume in the first copy, or in the after-first-copy checks, is dealt with as in the
// passes: the server is reinitialized and copied again in full, not the move failed.
func TestBareMetalWarmRestartFoundOnResumeEarlyIsCopiedAgain(t *testing.T) {
	t.Run("in the first copy", func(t *testing.T) {
		bw := newBMWarmWorld(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		bw.wk.onStart = func(j reader.Job) {
			if j.Device == "/dev/bmd1" {
				cancel(ErrTerminated)
			}
		}
		if _, err := bw.runCtx(ctx, bmWarmPlan(), Options{}); help.CodeOf(err) != "move-left-running" {
			t.Fatalf("err %v", err)
		}
		bw.wk.onStart = func(j reader.Job) {
			if len(bw.bm.reinit) > 0 {
				bw.wk.setReaderErr("bmd0", "")
			}
		}
		bw.wk.setReaderErr("bmd0", "nbd: connection lost")
		bw.failNext("AttachDrives", errors.New("no route to host"))
		bw.bw.drivesErr = worker.ErrServerUnreachable
		checks := 0
		bw.bw.onCheckDrives = func() {
			if checks++; checks == 2 {
				bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil
			}
		}
		rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
		mustOK(t, bw.warmWorld, rec, err)
		if len(bw.bm.reinit) != 1 || len(bw.wk.reads("s0")) != 4 {
			t.Fatalf("reinit %v, first copy jobs %d", bw.bm.reinit, len(bw.wk.reads("s0")))
		}
	})
	t.Run("in the after-first-copy checks", func(t *testing.T) {
		bw := newBMWarmWorld(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		bw.src.onRemove = func(name string) {
			if name == "s0" {
				cancel(ErrTerminated)
				bw.failNext("ChooseRoot", errors.New("context canceled"))
			}
		}
		if _, err := bw.runCtx(ctx, bmWarmPlan(), Options{}); help.CodeOf(err) != "move-left-running" {
			t.Fatalf("err %v\ncalls %v", err, bw.calls)
		}
		if saved, _ := bw.st.LoadRecord(warmID); saved.Step != "5-bm-check" {
			t.Fatalf("step %s", saved.Step)
		}
		bw.src.onRemove = nil
		bw.failNext("AttachDrives", errors.New("no route to host"))
		bw.failNext("ChooseRoot", errors.New("mount: no such device"))
		bw.bw.drivesErr = worker.ErrServerUnreachable
		checks := 0
		bw.bw.onCheckDrives = func() {
			if checks++; checks == 2 {
				bw.bw.drivesErr, bw.bw.onCheckDrives = nil, nil
			}
		}
		rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
		mustOK(t, bw.warmWorld, rec, err)
		if len(bw.bm.reinit) != 1 {
			t.Fatalf("reinit %v", bw.bm.reinit)
		}
		if jobs := bw.wk.reads("s1"); len(jobs) != 2 || !jobs[0].Whole || !jobs[1].Whole {
			t.Fatalf("the checks must run on a full copy: %+v", jobs)
		}
		mustBefore(t, bw.world, "ReinitializeBareMetal", "BareMetalCheck")
	})
}

// D145: a resumed move whose server started by kexec attaches its drives again as root, not as the image's user.
func TestBareMetalWarmKexecMoveResumedAttachesAsRoot(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bm.images = append(bw.bm.images, vpc.BareMetalImage{ID: "img-rhel", Name: "ibm-redhat-9-8-minimal-amd64-5", OS: "red-9-amd64"})
	p := bmWarmPlan()
	p.Target.StockImage = "ibm-redhat-9-8-minimal-amd64-5"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	bw.src.onSnapshot = nil
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			cancel(ErrTerminated)
		}
	}
	if _, err := bw.runCtx(ctx, p, Options{}); help.CodeOf(err) != "move-left-running" {
		t.Fatalf("err %v", err)
	}
	bw.wk.onStart = nil
	bw.src.onSnapshot = func(k int) {
		if k == 2 {
			bw.request(t, "switchover")
		}
	}
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if !bw.bw.starts[0].Kexec || bw.bw.starts[0].Login != "vpcuser" {
		t.Fatalf("started as %+v", bw.bw.starts[0])
	}
	for _, a := range bw.bw.attachedTo {
		if a.Login != "root" {
			t.Fatalf("attached as %+v", a)
		}
	}
}
