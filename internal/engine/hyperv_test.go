package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const hvTestPassword = "hv-secret-pw-9"

// fakeHyperVHost is the Hyper-V host: it keeps the VM's power state, logs each call into the world's call log, and
// remembers how it was asked to stop.
type fakeHyperVHost struct {
	w *world

	mu         sync.Mutex
	vm         hyperv.VM
	stops      []hvStopCall
	stopErr    error
	startErr   error
	describes  int
	onDescribe func(n int)
}

type hvStopCall struct {
	graceful bool
	after    time.Duration
	// room is how long the call had before its own deadline
	room time.Duration
}

func (f *fakeHyperVHost) DescribeVM(ctx context.Context, name string) (hyperv.VM, error) {
	if err := f.w.log("HyperVDescribe"); err != nil {
		return hyperv.VM{}, err
	}
	f.mu.Lock()
	f.describes++
	n, vm, hook := f.describes, f.vm, f.onDescribe
	f.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return vm, nil
}

func (f *fakeHyperVHost) Stop(ctx context.Context, name string, graceful bool, turnOffAfter time.Duration) error {
	_ = f.w.log("HyperVStop")
	f.mu.Lock()
	defer f.mu.Unlock()
	call := hvStopCall{graceful: graceful, after: turnOffAfter}
	if dl, ok := ctx.Deadline(); ok {
		call.room = time.Until(dl)
	}
	f.stops = append(f.stops, call)
	if f.stopErr != nil {
		return f.stopErr
	}
	f.vm.State = "Off"
	return nil
}

func (f *fakeHyperVHost) Start(ctx context.Context, name string) error {
	_ = f.w.log("HyperVStart")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	f.vm.State = "Running"
	return nil
}

func (f *fakeHyperVHost) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vm.State
}

func (f *fakeHyperVHost) stopCalls() []hvStopCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hvStopCall(nil), f.stops...)
}

// fakeHyperVWorker is the fake worker that can also read a Hyper-V VM's disks over SMB. The fetch it reports is a
// script of statuses, consumed one per poll with the last repeating.
type fakeHyperVWorker struct {
	*fakeWorker

	hmu        sync.Mutex
	fetches    []worker.HyperVFetch
	startErr   error
	statuses   []worker.HyperVStatus
	statusErr  error
	cleanups   int
	cleanupCtx []bool
	cleanupErr error
	onStart    func()
}

func (f *fakeHyperVWorker) StartHyperVFetch(ctx context.Context, fetch worker.HyperVFetch) error {
	if err := f.w.log("StartHyperVFetch"); err != nil {
		return err
	}
	f.hmu.Lock()
	f.fetches = append(f.fetches, fetch)
	f.hmu.Unlock()
	if f.onStart != nil {
		f.onStart()
	}
	return f.startErr
}

func (f *fakeHyperVWorker) HyperVStatus(ctx context.Context) (worker.HyperVStatus, error) {
	_ = f.w.log("HyperVStatus")
	if f.statusErr != nil {
		return worker.HyperVStatus{}, f.statusErr
	}
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if len(f.statuses) == 0 {
		f.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 10, Total: 100}}, f.doneStatus()}
	}
	s := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return s, nil
}

func (f *fakeHyperVWorker) doneStatus() worker.HyperVStatus {
	st := worker.OVAStatus{Done: true, Phase: "done"}
	if n := len(f.fetches); n > 0 {
		for _, d := range f.fetches[n-1].Disks {
			st.Disks = append(st.Disks, worker.OVADiskDone{Device: d.Device, Bytes: 30 << 30})
			st.Bytes += 30 << 30
		}
		st.Total = st.Bytes
	}
	return worker.HyperVStatus{OVAStatus: st}
}

func (f *fakeHyperVWorker) RemoveHyperVFetch(ctx context.Context) error {
	f.hmu.Lock()
	f.cleanups++
	f.cleanupCtx = append(f.cleanupCtx, ctx.Err() == nil)
	f.hmu.Unlock()
	_ = f.w.log("RemoveHyperVFetch")
	return f.cleanupErr
}

func (f *fakeHyperVWorker) fetched() []worker.HyperVFetch {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return append([]worker.HyperVFetch(nil), f.fetches...)
}

func hvTestPlan() plan.Plan {
	p := testPlan()
	p.Kind = plan.SourceHyperV
	p.VM = plan.Source{Name: "web01"}
	p.Target.IP = "10.0.0.50"
	p.HyperV = &plan.HyperV{VM: "web01", Host: "hv.example", StopSource: true}
	p.Disks = []plan.Disk{
		{Name: "web01.vhdx", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose", SourcePath: "web01/Virtual Hard Disks/web01.vhdx"},
		{Name: "data.vhd", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose", SourcePath: "web01/Virtual Hard Disks/data.vhd"},
	}
	return p
}

// newHyperVWorld is a world whose engine has no vCenter, no VBR and no reader, so any call to a source would panic, a
// Hyper-V host whose VM runs, and a worker that can read the VM's disks.
func newHyperVWorld(t *testing.T) (*world, *fakeHyperVWorker, *fakeHyperVHost, *Engine) {
	t.Helper()
	w, _ := newWorld(t)
	hw := &fakeHyperVWorker{fakeWorker: w.worker}
	host := &fakeHyperVHost{w: w, vm: hyperv.VM{Name: "web01", State: "Running", Generation: 1, Disks: []hyperv.Disk{{Path: `D:\VMs\web01\Virtual Hard Disks\web01.vhdx`}, {Path: `D:\VMs\web01\Virtual Hard Disks\data.vhd`}}}}
	n := 0
	e := New(Deps{
		VPC: w.vpc, Store: w.st,
		HyperV:    &HyperVSource{Host: host, Share: `\\hv.example\VMShare\VMs`, Username: `HV\admin`, Password: hvTestPassword},
		NewKey:    func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-ed25519 AAAA test"}, nil },
		NewRSAKey: func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test"}, nil },
		Dial:      func(ip string, kp worker.KeyPair) Worker { return hw },
		Probe:     func(ctx context.Context, addr string) error { w.log("Probe:" + addr); return w.probeErr },
		Now:       time.Now,
		NewID: func() string {
			n++
			return "h" + string(rune('0'+n))
		},
		NamePrefix: "v2v-t",
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second,
			SourceStop: 5 * time.Minute},
	})
	return w, hw, host, e
}

var hvSteps11 = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-stop-source", "6-fetch", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}

func TestHyperVMoveStopsTheSourceFetchesThenRunsTheSharedConversionOnward(t *testing.T) {
	w, hw, host, e := newHyperVWorld(t)
	rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(hvSteps11, " ") {
		t.Fatalf("steps %s", got)
	}
	mustBefore(t, w, "AttachVolume", "HyperVStop")
	mustBefore(t, w, "HyperVStop", "StartHyperVFetch")
	mustBefore(t, w, "StartHyperVFetch", "StartInPlace")
	mustBefore(t, w, "StartInPlace", "CreateTarget")
	for _, call := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward", "HyperVStart"} {
		if w.count(call) != 0 {
			t.Errorf("a Hyper-V move has no vCenter and no reader and the VM stays off after a good move, but %s was called", call)
		}
	}
	if host.state() != "Off" {
		t.Fatalf("the VM is %s", host.state())
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if rec.HyperVStop == nil || rec.HyperVStop.Method != "stopped" {
		t.Fatalf("the record does not say the tool stopped the VM: %+v", rec.HyperVStop)
	}
	// the fetch reads each disk below the share from the folder of HYPERV_SHARE, onto the device of its own volume, boot disk first
	f := hw.fetched()
	if len(f) != 1 || f[0].ShareHost != "hv.example" || f[0].ShareName != "VMShare" || f[0].Username != `HV\admin` || f[0].Password != hvTestPassword || f[0].NoEncryption {
		t.Fatalf("fetches %+v", f)
	}
	if len(f[0].Disks) != 2 || f[0].Disks[0].Path != "VMs/web01/Virtual Hard Disks/web01.vhdx" || f[0].Disks[0].Format != "vhdx" ||
		f[0].Disks[1].Path != "VMs/web01/Virtual Hard Disks/data.vhd" || f[0].Disks[1].Format != "vpc" {
		t.Fatalf("disks %+v", f[0].Disks)
	}
	if want := w.worker.inPlaceDevs; len(want) != 2 || want[0] != f[0].Disks[0].Device || want[1] != f[0].Disks[1].Device {
		t.Fatalf("the fetch wrote %v but the conversion reads %v", f[0].Disks, want)
	}
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "web01.vhdx" || rec.Passes[0].Bytes != 30<<30 {
		t.Fatalf("passes %+v", rec.Passes)
	}
	if hw.cleanups != 1 {
		t.Fatalf("the share was cleaned up %d times", hw.cleanups)
	}
	mustBefore(t, w, "RemoveHyperVFetch", "DeleteInstance:worker")
}

func TestHyperVMoveNeedsNoScratchVolume(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"}); err != nil {
		t.Fatal(err)
	}
	if w.vpc.workerSpec.ScratchGB != 0 {
		t.Fatalf("scratch GB %d", w.vpc.workerSpec.ScratchGB)
	}
}

func TestHyperVStopsARunningVMOnlyWhenThePlanSaysSo(t *testing.T) {
	w, hw, host, e := newHyperVWorld(t)
	p := hvTestPlan()
	p.HyperV.StopSource = false
	rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
	if help.CodeOf(err) != "hyperv-vm-running" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStop") != 0 || w.count("CreateWorker") != 0 || len(hw.fetched()) != 0 || host.state() != "Running" {
		t.Fatalf("nothing may be made or stopped: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestHyperVLeavesAVMThatIsAlreadyOffAloneAndNeverStartsIt(t *testing.T) {
	for name, stopSource := range map[string]bool{"stopSource set": true, "stopSource not set": false} {
		t.Run(name, func(t *testing.T) {
			w, hw, host, e := newHyperVWorld(t)
			host.vm.State = "Off"
			hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "qemu-img could not write"}}}
			p := hvTestPlan()
			p.HyperV.StopSource = stopSource
			rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
			if err == nil {
				t.Fatal("the fetch was told to fail")
			}
			if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 || host.state() != "Off" {
				t.Fatalf("a VM that was off is left off: %v", w.calls)
			}
			if rec.HyperVStop != nil {
				t.Fatalf("the tool did not stop it, but the record says %+v", rec.HyperVStop)
			}
			if rec.Outcome.Status != store.StatusFailed {
				t.Fatalf("a failed fetch of a VM the tool did not stop removes everything: %+v", rec.Outcome)
			}
			if left := w.vpc.leftovers(); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

func TestHyperVTurnsTheVMOffOnlyWhenThePlanAllowsIt(t *testing.T) {
	_, _, host, e := newHyperVWorld(t)
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"}); err != nil {
		t.Fatal(err)
	}
	if s := host.stopCalls(); len(s) != 1 || !s[0].graceful || s[0].after != 0 {
		t.Fatalf("without allowTurnOff the stop is a graceful one that never turns the VM off: %+v", s)
	}
	_, _, host, e = newHyperVWorld(t)
	p := hvTestPlan()
	p.HyperV.AllowTurnOff = true
	if _, err := e.Move(context.Background(), p, Options{ID: "h2"}); err != nil {
		t.Fatal(err)
	}
	s := host.stopCalls()
	if len(s) != 1 || !s[0].graceful || s[0].after != 5*time.Minute {
		t.Fatalf("with allowTurnOff the stop turns the VM off after the time limit: %+v", s)
	}
	// the host waits up to two minutes more for the turn-off itself, and the engine must not give up before that
	if s[0].room < 5*time.Minute+3*time.Minute {
		t.Fatalf("the stop call has only %s before its deadline, so a slow turn-off would be taken for a failed stop", s[0].room)
	}
}

func TestHyperVRefusesACheckpointedOrPausedVMAtStepOne(t *testing.T) {
	for code, mod := range map[string]func(*hyperv.VM){
		"hyperv-checkpoints": func(v *hyperv.VM) { v.HasCheckpoints = true },
		"hyperv-vm-state":    func(v *hyperv.VM) { v.State = "Saved" },
		"plan-vm-changed":    func(v *hyperv.VM) { v.Disks = v.Disks[:1] },
	} {
		w, _, host, e := newHyperVWorld(t)
		mod(&host.vm)
		_, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
		if help.CodeOf(err) != code {
			t.Errorf("want %s, got %v", code, err)
		}
		if w.count("CreateWorker") != 0 || w.count("HyperVStop") != 0 {
			t.Errorf("%s: something was made or stopped: %v", code, w.calls)
		}
	}
}

func TestHyperVPlanNeedsTheHyperVSettingsAndABlock(t *testing.T) {
	_, _, _, e := newHyperVWorld(t)
	e.d.HyperV = nil
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"}); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("err %v", err)
	}
	_, _, _, e = newHyperVWorld(t)
	p := hvTestPlan()
	p.HyperV = nil
	if _, err := e.Move(context.Background(), p, Options{ID: "h2"}); err == nil {
		t.Fatal("a plan with no hyperv block moved")
	}
}

func TestHyperVFallBackStartsAVMTheToolStopped(t *testing.T) {
	w, ow, host, e := newHyperVWorld(t)
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
	if help.CodeOf(err) != "guest-os-disk-mismatch" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "7-convert" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("the VM the tool stopped must run again: %v", w.calls)
	}
	mustBefore(t, w, "HyperVStop", "HyperVStart")
	volumesKeptAndNothingElseLeft(t, w)
	joined := strings.Join(rec.Notes, "\n")
	if !strings.Contains(joined, "powered on again") && !strings.Contains(joined, "started again") {
		t.Fatalf("the record says nothing about starting the VM: %v", rec.Notes)
	}
}

func TestHyperVFailedFetchAfterTheStopFallsBackAndStartsTheVM(t *testing.T) {
	w, ow, host, e := newHyperVWorld(t)
	ow.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 3, Tail: "mount error(13): Permission denied"}}}
	rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
	if help.CodeOf(err) != "hyperv-share-mount-failed" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	if ow.cleanups < 1 {
		t.Fatal("the share was not cleaned up")
	}
}

func TestHyperVStopThatFailsHalfWayStillStartsTheVMAgain(t *testing.T) {
	w, _, host, e := newHyperVWorld(t)
	host.stopErr = help.Errorf("hyperv-stop-timeout", "web01", 10*time.Minute)
	rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
	if help.CodeOf(err) != "hyperv-stop-timeout" || rec.Outcome.FailedStep != "5-stop-source" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFellBack || w.count("HyperVStart") != 1 {
		t.Fatalf("the stop may have worked on the guest; the VM is started again: %+v %v", rec.Outcome, w.calls)
	}
	if w.count("StartHyperVFetch") != 0 {
		t.Fatal("the fetch started after a failed stop")
	}
}

func TestHyperVCancelDuringTheFetchStartsTheVMAndAfterAFetchThatNeverStoppedItDoesNot(t *testing.T) {
	w, ow, host, e := newHyperVWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	ow.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 1, Total: 100}}}
	ow.onStart = cancel
	rec, err := e.Move(ctx, hvTestPlan(), Options{ID: "h1"})
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("a cancel after the stop starts the VM: %v", w.calls)
	}
	if ow.cleanups < 1 || !ow.cleanupCtx[0] {
		t.Fatalf("cleanups %d contexts %v", ow.cleanups, ow.cleanupCtx)
	}

	// cancelled before the stop: the tool never touched the VM
	w, ow, host, e = newHyperVWorld(t)
	_ = ow
	ctx, cancel = context.WithCancel(context.Background())
	host.onDescribe = func(n int) {
		if n == 2 {
			cancel() // the stop step has looked at the VM and has not yet touched it
		}
	}
	rec, err = e.Move(ctx, hvTestPlan(), Options{ID: "h2"})
	if err == nil {
		t.Fatal("cancelled move succeeded")
	}
	if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 || host.state() != "Running" {
		t.Fatalf("the VM was not touched: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestHyperVHooksRunAtTheRightPlaces(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := hvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	mustBefore(t, w, "Hook:beforeStop", "HyperVStop")
	mustBefore(t, w, "HyperVStop", "Hook:beforeFirstCopy")
	mustBefore(t, w, "Hook:beforeFirstCopy", "StartHyperVFetch")
	mustBefore(t, w, "SerialConsole", "Hook:afterAnswer")
	if fh.ran("afterFallBack") != 0 {
		t.Fatal("no fall-back, so no afterFallBack hook")
	}
	if got := strings.Join(hookRunsOf(rec), " "); got != "beforeStop:stop-app beforeFirstCopy:drain afterAnswer:smoke" {
		t.Fatalf("hook runs %s", got)
	}
}

func TestHyperVBeforeStopHookFailureLeavesTheVMRunningAndRemovesEverything(t *testing.T) {
	w, _, host, e := newHyperVWorld(t)
	fh := newFakeHooks(w)
	fh.exit["beforeStop"] = 1
	e.d.Hooks = fh
	p := hvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
	if help.CodeOf(err) != "hook-failed" || rec.Outcome.FailedStep != "5-stop-source" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStop") != 0 || w.count("HyperVStart") != 0 || host.state() != "Running" || rec.HyperVStop != nil {
		t.Fatalf("the VM must not be touched: %v", w.calls)
	}
	if rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("nothing was copied or stopped, so nothing falls back: %+v", rec.Outcome)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestHyperVBeforeFirstCopyHookFailureAfterTheStopStartsTheVMAgain(t *testing.T) {
	w, _, host, e := newHyperVWorld(t)
	fh := newFakeHooks(w)
	fh.exit["beforeFirstCopy"] = 1
	e.d.Hooks = fh
	p := hvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
	if help.CodeOf(err) != "hook-failed" || rec.Outcome.FailedStep != "6-fetch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StartHyperVFetch") != 0 || w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	mustBefore(t, w, "HyperVStart", "Hook:afterFallBack")
}

func TestHyperVAfterAnswerHookFailureIsOnlyAWarning(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	fh := newFakeHooks(w)
	fh.exit["afterAnswer"] = 2
	e.d.Hooks = fh
	p := hvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "h1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || len(rec.Warnings) == 0 {
		t.Fatalf("err %v outcome %+v warnings %v", err, rec.Outcome, rec.Warnings)
	}
}

func TestHyperVMoveNeedsAWorkerThatCanReadOverSMB(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return w.worker }
	rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"})
	if help.CodeOf(err) != "worker-no-hyperv-support" || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
}

func TestHyperVMoveIsRefusedWhenWarm(t *testing.T) {
	_, _, _, e := newHyperVWorld(t)
	if _, err := e.MoveWarm(context.Background(), hvTestPlan(), Options{ID: "h1"}); err == nil {
		t.Fatal("a Hyper-V move is always cold")
	}
}

// ---- resume ----

// crashedAtHyperV runs a Hyper-V move up to the start of a step and stops there, as a dead control process would.
func crashedAtHyperV(t *testing.T, e *Engine, p plan.Plan, stop string) string {
	t.Helper()
	e.d.NewKey = worker.NewKeyPair
	id := "rs1"
	r := newRun(e, context.Background(), Options{}, id)
	r.kind, r.sd = plan.SourceHyperV, hypervSteps
	r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	for _, s := range r.stepList() {
		if s.name == stop {
			break
		}
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			t.Fatalf("step %s: %v", s.name, err)
		}
	}
	r.mu.Lock()
	r.rec.Step = stop
	r.rec.Steps = append(r.rec.Steps, store.Step{Name: stop, Start: time.Now().UTC()})
	r.mu.Unlock()
	r.save()
	return id
}

func TestHyperVResumeAtFetchRestartsTheFetchKeepsTheStopAndGoesOn(t *testing.T) {
	w, ow, host, e := newHyperVWorld(t)
	id := crashedAtHyperV(t, e, hvTestPlan(), stepFetch)
	if host.state() != "Off" {
		t.Fatal("the stop step did not run")
	}
	before := w.count("HyperVStop")
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if n := len(ow.fetched()); n != 1 || ow.fetched()[0].Password != hvTestPassword {
		t.Fatalf("the fetch was started %d times; a resumed fetch starts again once, with the login", n)
	}
	if w.count("HyperVStop") != before {
		t.Fatal("a resumed fetch must not stop the VM again")
	}
	if rec.HyperVStop == nil {
		t.Fatal("the stop is no longer recorded")
	}
	n := 0
	for _, s := range rec.Steps {
		if s.Name == stepFetch {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the interrupted fetch step must continue, not start a second entry; got %d", n)
	}
	for _, call := range []string{"HostAddresses", "Describe", "PowerOn", "Finish"} {
		if w.count(call) != 0 {
			t.Errorf("a Hyper-V move has no vCenter, but %s was called", call)
		}
	}
	if w.count("StartInPlace") != 1 || w.vpc.target() == nil {
		t.Fatalf("the move did not go on to convert and create the server: %v", w.calls)
	}
}

func TestHyperVResumedMoveThatFallsBackLaterStillStartsTheVMTheFirstProcessStopped(t *testing.T) {
	w, ow, host, e := newHyperVWorld(t)
	id := crashedAtHyperV(t, e, hvTestPlan(), stepFetch)
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestHyperVResumeAtTheStopStepDoesNotStopAVMThatIsAlreadyOffButKeepsItRecordedAsStopped(t *testing.T) {
	w, _, host, e := newHyperVWorld(t)
	id := crashedAtHyperV(t, e, hvTestPlan(), stepStopSource)
	// the first process saved the stop as pending, stopped the VM, and died before it recorded the result
	rec, _ := e.d.Store.LoadRecord(id)
	rec.HyperVStop = &store.Stop{Started: time.Now().UTC(), Method: "pending"}
	if err := e.d.Store.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	host.vm.State = "Off"
	out, err := e.Resume(context.Background(), id, Options{})
	if err != nil || out.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v\ncalls: %v", err, out.Outcome, w.calls)
	}
	if w.count("HyperVStop") != 0 {
		t.Fatal("the VM was stopped again")
	}
	if out.HyperVStop == nil || out.HyperVStop.Method != "stopped" {
		t.Fatalf("stop %+v", out.HyperVStop)
	}
}

func TestHyperVResumeBeforeTheStopRefusesLikeAnyEarlyStep(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	_ = w
	id := crashedAtHyperV(t, e, hvTestPlan(), stepAttach)
	if _, err := e.Resume(context.Background(), id, Options{}); help.CodeOf(err) != "resume-step-not-resumable" {
		t.Fatalf("err %v", err)
	}
}

func TestHyperVCancelRequestOfAMoveWhoseProcessDiedStartsTheVMTheToolStopped(t *testing.T) {
	w, _, host, e := newHyperVWorld(t)
	id := crashedAtHyperV(t, e, hvTestPlan(), stepFetch)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("HyperVStart") != 1 || host.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
}

// ---- the password never reaches a log, a record or a message ----

func assertNoHyperVPassword(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range []string{hvTestPassword, b64ForTest(hvTestPassword)} {
		if strings.Contains(text, leak) {
			t.Errorf("%s shows the Hyper-V password:\n%s", what, text)
		}
	}
}

func b64ForTest(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestARecordedFailureThatQuotesTheHyperVPasswordIsRedactedInLogsRecordsAndMessages(t *testing.T) {
	for name, inject := range map[string]func(w *world, ow *fakeHyperVWorker, host *fakeHyperVHost){
		"worker tail": func(w *world, ow *fakeHyperVWorker, host *fakeHyperVHost) {
			ow.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "mount said password=" + hvTestPassword}}}
		},
		"start error": func(w *world, ow *fakeHyperVWorker, host *fakeHyperVHost) {
			w.fail["StartHyperVFetch"] = errors.New("ssh: could not run with " + hvTestPassword)
		},
		"stop error": func(w *world, ow *fakeHyperVWorker, host *fakeHyperVHost) {
			host.stopErr = errors.New("winrm said " + hvTestPassword + " or " + b64ForTest(hvTestPassword))
		},
		"conversion log": func(w *world, ow *fakeHyperVWorker, host *fakeHyperVHost) {
			ow.convLog = "reading with " + hvTestPassword
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, ow, host, e := newHyperVWorld(t)
			inject(w, ow, host)
			var logs []string
			var mu sync.Mutex
			rec, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }})
			if err != nil {
				assertNoHyperVPassword(t, "the returned error", err.Error())
			}
			assertNoHyperVPassword(t, "the outcome", rec.Outcome.Error)
			for _, s := range rec.Steps {
				assertNoHyperVPassword(t, "step "+s.Name, s.Err)
			}
			assertNoHyperVPassword(t, "the log", strings.Join(logs, "\n"))
			assertNoHyperVPassword(t, "the notes", strings.Join(rec.Notes, "\n"))
			assertNoHyperVPassword(t, "the warnings", strings.Join(rec.Warnings, "\n"))
			b, _ := e.d.Store.LoadRecord("h1")
			if text, _ := plan.Marshal(b.Plan); strings.Contains(string(text), hvTestPassword) {
				t.Error("the plan holds the password")
			}
		})
	}
}

func TestEveryLogLineOfAHyperVMoveIsFilteredEvenWhenItQuotesThePassword(t *testing.T) {
	w, ow, _, e := newHyperVWorld(t)
	ow.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 5, Total: 10, Tail: "mounted with " + hvTestPassword}}, ow.doneStatus()}
	var logs []string
	var mu sync.Mutex
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }}); err != nil {
		t.Fatalf("%v %v", err, w.calls)
	}
	assertNoHyperVPassword(t, "the log", strings.Join(logs, "\n"))
}

func TestHyperVFetchGetsTheNoEncryptionSettingFromTheEngine(t *testing.T) {
	_, ow, _, e := newHyperVWorld(t)
	e.d.HyperV.NoEncryption = true
	if _, err := e.Move(context.Background(), hvTestPlan(), Options{ID: "h1"}); err != nil {
		t.Fatal(err)
	}
	if f := ow.fetched(); len(f) != 1 || !f[0].NoEncryption {
		t.Fatalf("fetches %+v", f)
	}
}

func TestHyperVTidyUpDeletesTheWorker(t *testing.T) {
	w, _, _, e := newHyperVWorld(t)
	id := crashedAtHyperV(t, e, hvTestPlan(), stepFetch)
	if err := e.Tidy(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind after the tidy-up: %v", left)
	}
}
