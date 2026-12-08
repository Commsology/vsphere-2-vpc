package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const (
	ocpvTestToken   = "sha256~cluster-token-77"
	ocpvExportToken = "export-token-ZZ9"
)

// fakeOCPVCluster is the cluster: it keeps the VM's power and run state and the exports, and logs each call into the
// world's call log.
type fakeOCPVCluster struct {
	w *world

	mu         sync.Mutex
	vm         ocpv.VM
	exports    map[string]bool
	stopArgs   []bool
	startArgs  []fakeStart
	stopErr    error
	startErr   error
	createErr  error
	waitErr    error
	linksErr   error
	deleteErr  error
	deletes    int
	creates    int
	describes  int
	onDescribe func(n int)
	links      ocpv.ExportLinks
	// deleteBeforeStart records, at each start, whether an export still existed
	exportAtStart []bool
	waitStopLimit time.Duration
}

type fakeStart struct {
	strategy string
	legacy   bool
}

func (f *fakeOCPVCluster) DescribeVM(ctx context.Context, ns, name string) (ocpv.VM, error) {
	if err := f.w.log("OCPVDescribe"); err != nil {
		return ocpv.VM{}, err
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

func (f *fakeOCPVCluster) Stop(ctx context.Context, ns, name string, legacy bool) error {
	_ = f.w.log("OCPVStop")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopArgs = append(f.stopArgs, legacy)
	if f.stopErr != nil {
		return f.stopErr
	}
	f.vm.Status, f.vm.HasInstance = "Stopped", false
	if legacy {
		f.vm.RunStrategy = "Halted"
	} else {
		f.vm.RunStrategy = "Halted"
	}
	return nil
}

func (f *fakeOCPVCluster) WaitStopped(ctx context.Context, ns, name string, limit time.Duration) error {
	_ = f.w.log("OCPVWaitStopped")
	f.mu.Lock()
	f.waitStopLimit = limit
	f.mu.Unlock()
	return nil
}

func (f *fakeOCPVCluster) Start(ctx context.Context, ns, name, strategy string, legacy bool) error {
	_ = f.w.log("OCPVStart")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exportAtStart = append(f.exportAtStart, len(f.exports) > 0)
	if f.startErr != nil {
		return f.startErr
	}
	f.startArgs = append(f.startArgs, fakeStart{strategy, legacy})
	f.vm.Status, f.vm.HasInstance, f.vm.RunStrategy = "Running", true, strategy
	return nil
}

func (f *fakeOCPVCluster) CreateExport(ctx context.Context, ns, name, vm string) error {
	if err := f.w.log("OCPVCreateExport"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	if f.createErr != nil {
		return f.createErr
	}
	f.exports[name] = true
	return nil
}

func (f *fakeOCPVCluster) WaitExportReady(ctx context.Context, ns, name string, limit time.Duration) error {
	_ = f.w.log("OCPVWaitExportReady")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.waitErr != nil {
		return f.waitErr
	}
	if !f.exports[name] {
		return help.Errorf("ocpv-export-gone", name, ns)
	}
	return nil
}

func (f *fakeOCPVCluster) ExportLinks(ctx context.Context, ns, name string) (ocpv.ExportLinks, error) {
	_ = f.w.log("OCPVExportLinks")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.links, f.linksErr
}

func (f *fakeOCPVCluster) DeleteExport(ctx context.Context, ns, name string) error {
	_ = f.w.log("OCPVDeleteExport")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes++
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.exports, name)
	return nil
}

func (f *fakeOCPVCluster) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vm.Status
}

func (f *fakeOCPVCluster) exportNames() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.exports)
}

type fakeOCPVWorker struct {
	*fakeWorker

	hmu        sync.Mutex
	fetches    []worker.OCPVFetch
	startErr   error
	statuses   []worker.OCPVStatus
	cleanups   int
	cleanupErr error
	onStart    func()
}

func (f *fakeOCPVWorker) StartOCPVFetch(ctx context.Context, fetch worker.OCPVFetch) error {
	if err := f.w.log("StartOCPVFetch"); err != nil {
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

func (f *fakeOCPVWorker) OCPVStatus(ctx context.Context) (worker.OCPVStatus, error) {
	_ = f.w.log("OCPVStatus")
	f.hmu.Lock()
	defer f.hmu.Unlock()
	if len(f.statuses) == 0 {
		f.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 10, Total: 100}}, f.doneStatus()}
	}
	s := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return s, nil
}

func (f *fakeOCPVWorker) doneStatus() worker.OCPVStatus {
	st := worker.OVAStatus{Done: true, Phase: "done"}
	if n := len(f.fetches); n > 0 {
		for _, d := range f.fetches[n-1].Disks {
			st.Disks = append(st.Disks, worker.OVADiskDone{Device: d.Device, Bytes: 30 << 30})
			st.Bytes += 30 << 30
		}
		st.Total = st.Bytes
	}
	return worker.OCPVStatus{OVAStatus: st}
}

func (f *fakeOCPVWorker) RemoveOCPVFetch(ctx context.Context) error {
	f.hmu.Lock()
	f.cleanups++
	f.hmu.Unlock()
	_ = f.w.log("RemoveOCPVFetch")
	return f.cleanupErr
}

func (f *fakeOCPVWorker) fetched() []worker.OCPVFetch {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return append([]worker.OCPVFetch(nil), f.fetches...)
}

func ocpvTestPlan() plan.Plan {
	p := testPlan()
	p.Kind = plan.SourceOCPV
	p.VM = plan.Source{Name: "web01", NICs: []plan.NIC{{Key: 0, Label: "default", MAC: "02:00:00:00:00:01", Carried: true}}}
	p.Target.IP = "10.0.0.50"
	p.OCPV = &plan.OCPV{Namespace: "v2v-b17", VM: "web01", StopSource: true}
	p.Disks = []plan.Disk{
		{Name: "rootdisk", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose"},
		{Name: "datadisk", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
	}
	return p
}

func ocpvTestVM() ocpv.VM {
	return ocpv.VM{Namespace: "v2v-b17", Name: "web01", Status: "Running", RunStrategy: "RerunOnFailure", HasInstance: true, Firmware: "bios",
		Disks: []ocpv.Disk{
			{Name: "rootdisk", Kind: ocpv.KindDataVolume, Claim: "web01-root", SizeBytes: 30 * gib, BootOrder: 1},
			{Name: "datadisk", Kind: ocpv.KindPVC, Claim: "web01-data", SizeBytes: 5 * gib},
			{Name: "cloudinit", Kind: ocpv.KindOther},
		}}
}

// ocpvTestLinks are the export's links for ocpvTestVM: one volume for each claim.
func ocpvTestLinks() ocpv.ExportLinks {
	return ocpv.ExportLinks{
		Cert: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", Token: ocpvExportToken,
		Volumes: []ocpv.ExportVolume{
			{Name: "web01-root", Format: "gzip", URL: "https://virt-export.apps.example/v/web01-root/disk.img.gz"},
			{Name: "web01-data", Format: "raw", URL: "https://virt-export.apps.example/v/web01-data/disk.img"},
		}}
}

func newOCPVWorld(t *testing.T) (*world, *fakeOCPVWorker, *fakeOCPVCluster, *Engine) {
	t.Helper()
	w, _ := newWorld(t)
	ow := &fakeOCPVWorker{fakeWorker: w.worker}
	cl := &fakeOCPVCluster{w: w, vm: ocpvTestVM(), exports: map[string]bool{}, links: ocpvTestLinks()}
	n := 0
	e := New(Deps{
		VPC: w.vpc, Store: w.st,
		OCPV: &OCPVSource{Cluster: cl, Token: ocpvTestToken},
		ResolveExport: func(ctx context.Context, rawURL string) (string, error) {
			_ = w.log("ResolveExport:" + rawURL)
			return "10.7.7.7", nil
		},
		NewKey:     func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-ed25519 AAAA test"}, nil },
		NewRSAKey:  func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test"}, nil },
		Dial:       func(ip string, kp worker.KeyPair) Worker { return ow },
		Probe:      func(ctx context.Context, addr string) error { w.log("Probe:" + addr); return w.probeErr },
		Now:        time.Now,
		NewID:      func() string { n++; return "o" + string(rune('0'+n)) },
		NamePrefix: "v2v-t",
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second,
			SourceStop: 5 * time.Minute},
	})
	return w, ow, cl, e
}

var ocpvSteps12 = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-stop-source", "6-export", "6-fetch", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}

func TestOCPVMoveStopsExportsFetchesThenRunsTheSharedConversionOnward(t *testing.T) {
	w, ow, cl, e := newOCPVWorld(t)
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(ocpvSteps12, " ") {
		t.Fatalf("steps %s", got)
	}
	for _, pair := range [][2]string{{"AttachVolume", "OCPVStop"}, {"OCPVStop", "OCPVWaitStopped"}, {"OCPVWaitStopped", "OCPVCreateExport"},
		{"OCPVCreateExport", "OCPVWaitExportReady"}, {"OCPVWaitExportReady", "OCPVExportLinks"}, {"OCPVExportLinks", "StartOCPVFetch"},
		{"StartOCPVFetch", "RemoveOCPVFetch"}, {"RemoveOCPVFetch", "OCPVDeleteExport"}, {"OCPVDeleteExport", "StartInPlace"}, {"StartInPlace", "CreateTarget"}} {
		mustBefore(t, w, pair[0], pair[1])
	}
	for _, call := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward", "OCPVStart"} {
		if w.count(call) != 0 {
			t.Errorf("an OpenShift move has no vCenter and no reader and the VM stays stopped after a good move, but %s was called", call)
		}
	}
	if cl.state() != "Stopped" || cl.exportNames() != 0 {
		t.Fatalf("VM %s, exports %d", cl.state(), cl.exportNames())
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if rec.OCPVStop == nil || rec.OCPVStop.Method != "stopped" || rec.OCPVStop.RunStrategy != "RerunOnFailure" || rec.OCPVStop.LegacyRunning {
		t.Fatalf("the record does not say how the tool stopped the VM: %+v", rec.OCPVStop)
	}
	f := ow.fetched()
	if len(f) != 1 || f[0].Token != ocpvExportToken || f[0].IP != "10.7.7.7" || !strings.Contains(f[0].CA, "BEGIN CERTIFICATE") {
		t.Fatalf("fetches %+v", f)
	}
	// each plan disk is read by its claim's volume, boot disk first, onto the device of its own volume
	if len(f[0].Disks) != 2 || f[0].Disks[0].Format != "gzip" || !strings.HasSuffix(f[0].Disks[0].URL, "web01-root/disk.img.gz") ||
		f[0].Disks[1].Format != "raw" || !strings.HasSuffix(f[0].Disks[1].URL, "web01-data/disk.img") {
		t.Fatalf("disks %+v", f[0].Disks)
	}
	if want := w.worker.inPlaceDevs; len(want) != 2 || want[0] != f[0].Disks[0].Device || want[1] != f[0].Disks[1].Device {
		t.Fatalf("the fetch wrote %v but the conversion reads %v", f[0].Disks, want)
	}
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "rootdisk" {
		t.Fatalf("passes %+v", rec.Passes)
	}
	if cl.waitStopLimit != 5*time.Minute {
		t.Fatalf("the stop waited %v", cl.waitStopLimit)
	}
}

func TestOCPVMoveNeedsNoScratchVolume(t *testing.T) {
	w, _, _, e := newOCPVWorld(t)
	if _, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	if w.vpc.workerSpec.ScratchGB != 0 {
		t.Fatalf("scratch GB %d", w.vpc.workerSpec.ScratchGB)
	}
}

func TestOCPVStopsARunningVMOnlyWhenThePlanSaysSo(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	p := ocpvTestPlan()
	p.OCPV.StopSource = false
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if help.CodeOf(err) != "ocpv-vm-running" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVCreateExport") != 0 || cl.state() != "Running" {
		t.Fatalf("the VM was touched: %v", w.calls)
	}
}

func TestOCPVLeavesAVMThatIsAlreadyStoppedAloneAndNeverStartsIt(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	cl.vm.Status, cl.vm.HasInstance = "Stopped", false
	p := ocpvTestPlan()
	p.OCPV.StopSource = false
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVStart") != 0 || rec.OCPVStop != nil {
		t.Fatalf("calls %v stop %+v", w.calls, rec.OCPVStop)
	}
	// and a later failure puts nothing back
	w, ow, cl, e := newOCPVWorld(t)
	cl.vm.Status, cl.vm.HasInstance = "Stopped", false
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err = e.Move(context.Background(), p, Options{ID: "o2"})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || w.count("OCPVStart") != 0 || cl.state() != "Stopped" {
		t.Fatalf("a VM that was already stopped stays stopped: %v %+v %v", err, rec.Outcome, w.calls)
	}
}

func TestOCPVRefusesAVMInAStateOtherThanStoppedOrRunning(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	cl.vm.Status = "Paused"
	_, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ocpv-vm-state" || w.count("OCPVStop") != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestOCPVRefusesAVMWhoseDisksAreNotThePlans(t *testing.T) {
	for name, mod := range map[string]func(*ocpv.VM){
		"extra disk": func(v *ocpv.VM) {
			v.Disks = append(v.Disks, ocpv.Disk{Name: "more", Kind: ocpv.KindPVC, Claim: "m", SizeBytes: gib})
		},
		"gone disk": func(v *ocpv.VM) { v.Disks = v.Disks[:1] },
		"grown":     func(v *ocpv.VM) { v.Disks[0].SizeBytes = 31 * gib },
		"hotplug":   func(v *ocpv.VM) { v.Disks[1].Hotplug = true },
		"container": func(v *ocpv.VM) { v.Disks[1].Kind = ocpv.KindContainerDisk },
	} {
		w, _, cl, e := newOCPVWorld(t)
		mod(&cl.vm)
		_, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
		if help.CodeOf(err) != "plan-vm-changed" || w.count("OCPVStop") != 0 {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

func TestOCPVMovePlanNeedsTheSettingsAndABlock(t *testing.T) {
	_, _, _, e := newOCPVWorld(t)
	e.d.OCPV = nil
	if _, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"}); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("err %v", err)
	}
	_, _, _, e = newOCPVWorld(t)
	p := ocpvTestPlan()
	p.OCPV = nil
	if _, err := e.Move(context.Background(), p, Options{ID: "o1"}); help.CodeOf(err) != "plan-no-ocpv" {
		t.Fatalf("err %v", err)
	}
}

func TestOCPVMoveIsRefusedWhenWarm(t *testing.T) {
	_, _, _, e := newOCPVWorld(t)
	if _, err := e.MoveWarm(context.Background(), ocpvTestPlan(), Options{ID: "o1"}); err == nil {
		t.Fatal("an OpenShift move is always cold")
	}
}

func TestOCPVTheExportIsPinnedToTheCheckedAddressOfItsHost(t *testing.T) {
	w, ow, _, e := newOCPVWorld(t)
	if _, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	if w.count("ResolveExport:https://virt-export.apps.example/v/web01-root/disk.img.gz") != 1 {
		t.Fatalf("the address was not checked on the control side: %v", w.calls)
	}
	mustBefore(t, w, "ResolveExport:https://virt-export.apps.example/v/web01-root/disk.img.gz", "StartOCPVFetch")
	if f := ow.fetched(); f[0].IP != "10.7.7.7" {
		t.Fatalf("the worker is given %s, not the checked address", f[0].IP)
	}
}

func TestOCPVAnExportAddressTheControlSideRefusesNeverReachesTheWorker(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	e.d.ResolveExport = func(ctx context.Context, rawURL string) (string, error) {
		return "", help.Errorf("ocpv-export-address-refused", "https://virt-export.apps.example", "it points at a loopback address")
	}
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ocpv-export-address-refused" || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StartOCPVFetch") != 0 || cl.exportNames() != 0 || w.count("OCPVStart") != 1 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestOCPVExportWithoutAVolumeForADiskIsRefused(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	cl.links.Volumes = cl.links.Volumes[:1]
	_, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ocpv-export-volume-missing" || w.count("StartOCPVFetch") != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestOCPVExportOnTwoHostsIsRefused(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	cl.links.Volumes[1].URL = "https://elsewhere.example/v/web01-data/disk.img"
	_, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if err == nil || w.count("StartOCPVFetch") != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestOCPVExportIsDeletedOnSuccessFailureCancelAndTidyUp(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		_, _, cl, e := newOCPVWorld(t)
		if _, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"}); err != nil || cl.exportNames() != 0 || cl.deletes < 1 {
			t.Fatalf("%v exports %d", err, cl.exportNames())
		}
	})
	t.Run("failed fetch", func(t *testing.T) {
		w, ow, cl, e := newOCPVWorld(t)
		ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 4, Tail: "curl exit 22"}}}
		rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
		if help.CodeOf(err) != "ocpv-download-failed" || rec.Outcome.Status != store.StatusFellBack || cl.exportNames() != 0 {
			t.Fatalf("err %v outcome %+v exports %d", err, rec.Outcome, cl.exportNames())
		}
		mustBefore(t, w, "OCPVDeleteExport", "OCPVStart")
	})
	t.Run("export never ready", func(t *testing.T) {
		w, _, cl, e := newOCPVWorld(t)
		cl.waitErr = help.Errorf("ocpv-export-timeout", "x", "v2v-b17", time.Minute)
		rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
		if help.CodeOf(err) != "ocpv-export-timeout" || rec.Outcome.FailedStep != "6-export" || cl.exportNames() != 0 || rec.Outcome.Status != store.StatusFellBack {
			t.Fatalf("err %v outcome %+v exports %d", err, rec.Outcome, cl.exportNames())
		}
		if w.count("OCPVStart") != 1 || cl.state() != "Running" {
			t.Fatalf("the VM the tool stopped must run again: %v", w.calls)
		}
		mustBefore(t, w, "OCPVDeleteExport", "OCPVStart")
	})
	t.Run("cancel during the fetch", func(t *testing.T) {
		w, ow, cl, e := newOCPVWorld(t)
		ctx, cancel := context.WithCancel(context.Background())
		ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 1, Total: 100}}}
		ow.onStart = cancel
		rec, err := e.Move(ctx, ocpvTestPlan(), Options{ID: "o1"})
		if err == nil || rec.Outcome.ErrorCode != "move-cancelled" || rec.Outcome.Status != store.StatusFellBack || cl.exportNames() != 0 {
			t.Fatalf("err %v outcome %+v exports %d", err, rec.Outcome, cl.exportNames())
		}
		if w.count("OCPVStart") != 1 || cl.state() != "Running" || ow.cleanups < 1 {
			t.Fatalf("calls %v", w.calls)
		}
		mustBefore(t, w, "OCPVDeleteExport", "OCPVStart")
	})
	t.Run("a delete that failed is tried again by the finish step", func(t *testing.T) {
		w, _, cl, e := newOCPVWorld(t)
		cl.deleteErr = errors.New("cluster busy")
		rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
		if err != nil || rec.Outcome.Status != store.StatusSucceeded {
			t.Fatalf("%v %+v", err, rec.Outcome)
		}
		if cl.deletes < 2 || len(rec.Warnings) == 0 {
			t.Fatalf("deletes %d warnings %v calls %v", cl.deletes, rec.Warnings, w.calls)
		}
		w, _, cl, e = newOCPVWorld(t)
		id := crashedAtOCPV(t, e, ocpvTestPlan(), stepFetch)
		cl.exports["v2v-t-"+id+"-export"] = true
		if err := e.Tidy(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if cl.exportNames() != 0 {
			t.Fatal("the tidy-up left the export")
		}
	})
}

func TestOCPVTokenIsGivenToTheWorkerOnlyAsTheFetchRequest(t *testing.T) {
	_, ow, _, e := newOCPVWorld(t)
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if err != nil {
		t.Fatal(err)
	}
	if f := ow.fetched(); len(f) != 1 || f[0].Token != ocpvExportToken {
		t.Fatalf("fetches %+v", f)
	}
	b, _ := json.Marshal(rec)
	for _, secret := range []string{ocpvExportToken, ocpvTestToken} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("the record holds %s", secret)
		}
	}
	if text, _ := plan.Marshal(rec.Plan); strings.Contains(string(text), ocpvExportToken) || strings.Contains(string(text), ocpvTestToken) {
		t.Fatal("the plan holds a token")
	}
}

func assertNoOCPVTokens(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range []string{ocpvTestToken, ocpvExportToken, b64ForTest(ocpvExportToken), b64ForTest(ocpvTestToken)} {
		if strings.Contains(text, leak) {
			t.Errorf("%s shows a token:\n%s", what, text)
		}
	}
}

func TestARecordedFailureThatQuotesAnOpenShiftTokenIsRedactedInLogsRecordsAndMessages(t *testing.T) {
	for name, inject := range map[string]func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster){
		"worker tail": func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster) {
			ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "dd said " + ocpvExportToken + " and " + ocpvTestToken}}}
		},
		"start error": func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster) {
			w.fail["StartOCPVFetch"] = errors.New("ssh: could not run with " + ocpvExportToken)
		},
		"stop error": func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster) {
			cl.stopErr = errors.New("cluster said " + ocpvTestToken + " or " + b64ForTest(ocpvTestToken))
		},
		"delete error": func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster) {
			cl.deleteErr = errors.New("cluster said " + ocpvExportToken)
		},
		"conversion log": func(w *world, ow *fakeOCPVWorker, cl *fakeOCPVCluster) {
			ow.convLog = "reading with " + ocpvExportToken
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, ow, cl, e := newOCPVWorld(t)
			inject(w, ow, cl)
			var logs []string
			var mu sync.Mutex
			rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }})
			if err != nil {
				assertNoOCPVTokens(t, "the returned error", err.Error())
			}
			assertNoOCPVTokens(t, "the outcome", rec.Outcome.Error)
			for _, s := range rec.Steps {
				assertNoOCPVTokens(t, "step "+s.Name, s.Err)
			}
			assertNoOCPVTokens(t, "the log", strings.Join(logs, "\n"))
			assertNoOCPVTokens(t, "the notes", strings.Join(rec.Notes, "\n"))
			assertNoOCPVTokens(t, "the warnings", strings.Join(rec.Warnings, "\n"))
			b, _ := e.d.Store.LoadRecord("o1")
			raw, _ := json.Marshal(b)
			assertNoOCPVTokens(t, "the stored record", string(raw))
		})
	}
}

func TestOCPVFallBackStartsAVMTheToolStoppedWithItsOwnRunStrategy(t *testing.T) {
	w, ow, cl, e := newOCPVWorld(t)
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "guest-os-disk-mismatch" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "7-convert" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if len(cl.startArgs) != 1 || cl.startArgs[0] != (fakeStart{"RerunOnFailure", false}) || cl.state() != "Running" {
		t.Fatalf("starts %+v", cl.startArgs)
	}
	mustBefore(t, w, "OCPVStop", "OCPVStart")
	volumesKeptAndNothingElseLeft(t, w)
	if !strings.Contains(strings.Join(rec.Notes, "\n"), "powered on again") {
		t.Fatalf("the record says nothing about starting the VM: %v", rec.Notes)
	}
}

func TestOCPVFallBackGivesAVMThatUsedTheOlderRunningFieldBackThatField(t *testing.T) {
	_, ow, cl, e := newOCPVWorld(t)
	cl.vm.RunStrategy, cl.vm.LegacyRunning = "Always", true
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, _ := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if rec.OCPVStop == nil || !rec.OCPVStop.LegacyRunning || len(cl.stopArgs) != 1 || !cl.stopArgs[0] {
		t.Fatalf("stop %+v args %v", rec.OCPVStop, cl.stopArgs)
	}
	if len(cl.startArgs) != 1 || cl.startArgs[0] != (fakeStart{"Always", true}) {
		t.Fatalf("starts %+v", cl.startArgs)
	}
}

func TestOCPVFallBackOfAManualVMRestoresManualAndSaysItDoesNotStartIt(t *testing.T) {
	_, ow, cl, e := newOCPVWorld(t)
	cl.vm.RunStrategy = "Manual"
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, _ := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if len(cl.startArgs) != 1 || cl.startArgs[0].strategy != "Manual" {
		t.Fatalf("starts %+v", cl.startArgs)
	}
	if !strings.Contains(strings.Join(rec.Warnings, "\n"), "Manual") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestOCPVStopThatFailsHalfWayStillStartsTheVMAgainAndNoExportIsMade(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	cl.stopErr = help.Errorf("ocpv-stop-timeout", "web01", "v2v-b17", time.Minute)
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ocpv-stop-timeout" || rec.Outcome.FailedStep != "5-stop-source" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFellBack || w.count("OCPVStart") != 1 || w.count("OCPVCreateExport") != 0 {
		t.Fatalf("outcome %+v calls %v", rec.Outcome, w.calls)
	}
}

func TestOCPVHooksRunAtTheRightPlaces(t *testing.T) {
	w, _, _, e := newOCPVWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := ocpvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	mustBefore(t, w, "Hook:beforeStop", "OCPVStop")
	mustBefore(t, w, "OCPVStop", "Hook:beforeFirstCopy")
	mustBefore(t, w, "Hook:beforeFirstCopy", "StartOCPVFetch")
	mustBefore(t, w, "SerialConsole", "Hook:afterAnswer")
	if got := strings.Join(hookRunsOf(rec), " "); got != "beforeStop:stop-app beforeFirstCopy:drain afterAnswer:smoke" {
		t.Fatalf("hook runs %s", got)
	}
}

func TestOCPVBeforeStopHookFailureLeavesTheVMRunning(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	fh := newFakeHooks(w)
	fh.exit["beforeStop"] = 1
	e.d.Hooks = fh
	p := ocpvTestPlan()
	p.Hooks = allHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if help.CodeOf(err) != "hook-failed" || rec.Outcome.FailedStep != "5-stop-source" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("OCPVStop") != 0 || w.count("OCPVStart") != 0 || cl.state() != "Running" || rec.OCPVStop != nil {
		t.Fatalf("the VM must not be touched: %v", w.calls)
	}
}

func TestOCPVMoveNeedsAWorkerThatCanFetchFromAnExport(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return w.worker }
	rec, err := e.Move(context.Background(), ocpvTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "worker-no-ocpv-support" || rec.Outcome.FailedStep != "6-fetch" || cl.exportNames() != 0 {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
}

// ---- resume ----

func crashedAtOCPV(t *testing.T, e *Engine, p plan.Plan, stop string) string {
	t.Helper()
	e.d.NewKey = worker.NewKeyPair
	id := "rs1"
	r := newRun(e, context.Background(), Options{}, id)
	r.kind, r.sd = plan.SourceOCPV, ocpvSteps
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

func TestOCPVResumeAtFetchRestartsTheExportAndTheFetchKeepsTheStopAndGoesOn(t *testing.T) {
	w, ow, cl, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepFetch)
	if cl.state() != "Stopped" || cl.creates != 1 {
		t.Fatalf("the earlier steps did not run: %v", w.calls)
	}
	cl.mu.Lock()
	cl.exports = map[string]bool{} // the export is gone: it expired or was deleted
	cl.mu.Unlock()
	before := w.count("OCPVStop")
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if cl.creates != 2 {
		t.Fatalf("a resumed fetch makes the export again; creates %d", cl.creates)
	}
	if n := len(ow.fetched()); n != 1 || ow.fetched()[0].Token != ocpvExportToken {
		t.Fatalf("the fetch was started %d times", n)
	}
	if w.count("OCPVStop") != before || rec.OCPVStop == nil {
		t.Fatal("a resumed fetch must not stop the VM again, and the stop stays recorded")
	}
	if cl.exportNames() != 0 {
		t.Fatal("the export was left")
	}
	for _, call := range []string{"HostAddresses", "Describe", "PowerOn", "Finish"} {
		if w.count(call) != 0 {
			t.Errorf("an OpenShift move has no vCenter, but %s was called", call)
		}
	}
}

func TestOCPVResumeAtExportMakesTheExportAndGoesOn(t *testing.T) {
	_, ow, cl, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepExport)
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || len(ow.fetched()) != 1 || cl.exportNames() != 0 {
		t.Fatalf("resume: %v %+v", err, rec.Outcome)
	}
}

func TestOCPVResumedMoveThatFallsBackLaterStillStartsTheVMTheFirstProcessStopped(t *testing.T) {
	w, ow, cl, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepFetch)
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if len(cl.startArgs) != 1 || cl.startArgs[0].strategy != "RerunOnFailure" || cl.state() != "Running" {
		t.Fatalf("starts %+v calls %v", cl.startArgs, w.calls)
	}
}

func TestOCPVResumeAtTheStopStepDoesNotStopAVMThatIsAlreadyStoppedButKeepsItRecordedAsStopped(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepStopSource)
	rec, _ := e.d.Store.LoadRecord(id)
	rec.OCPVStop = &store.OCPVStop{Started: time.Now().UTC(), Method: "pending", RunStrategy: "RerunOnFailure"}
	if err := e.d.Store.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	cl.vm.Status, cl.vm.HasInstance, cl.vm.RunStrategy = "Stopped", false, "Halted"
	out, err := e.Resume(context.Background(), id, Options{})
	if err != nil || out.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v\ncalls: %v", err, out.Outcome, w.calls)
	}
	if w.count("OCPVStop") != 0 {
		t.Fatal("the VM was stopped again")
	}
	if out.OCPVStop == nil || out.OCPVStop.Method != "stopped" || out.OCPVStop.RunStrategy != "RerunOnFailure" {
		t.Fatalf("stop %+v: the run strategy before the first stop must survive", out.OCPVStop)
	}
}

func TestOCPVResumeBeforeTheStopRefusesLikeAnyEarlyStep(t *testing.T) {
	_, _, _, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepAttach)
	if _, err := e.Resume(context.Background(), id, Options{}); help.CodeOf(err) != "resume-step-not-resumable" {
		t.Fatalf("err %v", err)
	}
}

func TestOCPVCancelRequestOfAMoveWhoseProcessDiedDeletesTheExportAndStartsTheVM(t *testing.T) {
	w, _, cl, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepFetch)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if cl.exportNames() != 0 || len(cl.startArgs) != 1 || cl.state() != "Running" {
		t.Fatalf("calls %v", w.calls)
	}
	if len(cl.exportAtStart) != 1 || cl.exportAtStart[0] {
		t.Fatal("the export must be deleted before the VM starts: starting a VM ends its export, and a held volume blocks it")
	}
	mustBefore(t, w, "OCPVDeleteExport", "OCPVStart")
}

func TestOCPVTidyUpDeletesTheWorker(t *testing.T) {
	w, _, _, e := newOCPVWorld(t)
	id := crashedAtOCPV(t, e, ocpvTestPlan(), stepFetch)
	if err := e.Tidy(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind after the tidy-up: %v", left)
	}
}
