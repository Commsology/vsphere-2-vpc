// Copied from veeam-vpc-restore@14e0e58 internal/engine/fakes_test.go; changed: the fake VBR and the iSCSI worker are kept here as a fake VBR and a restore worker that sits on this repo's fake worker and fake VPC.

package engine

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// fakeVBR is VBR: it holds the restore point's disks and the mounts it presents.
type fakeVBR struct {
	w     *world
	mu    sync.Mutex
	disks []vbr.Disk
	n     int
	// what Publish was last asked for
	rpID, allowedIP, reason string
	diskNames               []string
	// mounts that are open: published and not withdrawn
	open        map[string]bool
	unpublished []string
	// waitHook runs inside WaitMounted, for a test that cancels there
	waitHook func()
	// unpublishHook runs inside Unpublish and may fail it or hold it until its context ends
	unpublishHook func(ctx context.Context) error
}

func (f *fakeVBR) RestorePointDisks(ctx context.Context, id string) ([]vbr.Disk, error) {
	return f.disks, f.w.log("RestorePointDisks")
}

func (f *fakeVBR) Publish(ctx context.Context, rp, ip string, names []string, reason string) (string, error) {
	if err := f.w.log("Publish"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.rpID, f.allowedIP, f.diskNames, f.reason = rp, ip, names, reason
	id := fmt.Sprintf("mount-%d", f.n)
	if f.open == nil {
		f.open = map[string]bool{}
	}
	f.open[id] = true
	return id, nil
}

func (f *fakeVBR) WaitMounted(ctx context.Context, id string, t time.Duration) (vbr.Mount, error) {
	err := f.w.log("WaitMounted")
	if f.waitHook != nil {
		f.waitHook()
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return vbr.Mount{}, err
	}
	m := vbr.Mount{ID: id, State: "Mounted", Port: 3260, ServerIPs: []string{"fe80::1", "10.1.1.1"}}
	for _, d := range f.disks {
		m.Disks = append(m.Disks, vbr.MountDisk{Name: `vm\` + d.Name})
	}
	return m, nil
}

func (f *fakeVBR) Unpublish(ctx context.Context, id string) error {
	if err := f.w.log("Unpublish"); err != nil {
		return err
	}
	if f.unpublishHook != nil {
		if err := f.unpublishHook(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.open, id)
	f.unpublished = append(f.unpublished, id)
	return nil
}

func (f *fakeVBR) openMounts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.open)
}

// fakeRestoreWorker is the fake worker plus what a worker that reads a presented backup does.
type fakeRestoreWorker struct {
	*fakeWorker
	plan     plan.Plan
	loggedIn bool
	layout   string
	guest    worker.GuestOS
	// presentedStates is what ConvertStatus says, one per poll; the last repeats. Empty means done at once.
	states []worker.ConvertStatus
	// onStatus runs on every ConvertStatus poll, for a test that cancels there
	onStatus func()

	// restoreLog is what RestoreConversionLog reads
	restoreLog string

	// tailDevs and tailSizes are what ClearTails was asked for; clearErr makes it fail
	tailDevs  []string
	tailSizes []int64
	clearErr  error

	convSpec worker.ConvertSpec
	overlays []string
	winDevs  []string
	restored bool
}

func (f *fakeRestoreWorker) LoginISCSI(ctx context.Context, portal string, port int, mountID string) error {
	if err := f.w.log("LoginISCSI:" + portal); err != nil {
		return err
	}
	f.mu.Lock()
	f.loggedIn = true
	f.mu.Unlock()
	return nil
}

func (f *fakeRestoreWorker) Logout(ctx context.Context) error {
	f.mu.Lock()
	f.loggedIn = false
	f.mu.Unlock()
	return f.w.log("Logout")
}

// Devices adds the presented backup disks, after login, to the volumes attached to the worker.
func (f *fakeRestoreWorker) Devices(ctx context.Context) ([]worker.Device, error) {
	devs, err := f.fakeWorker.Devices(ctx)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	in := f.loggedIn
	f.mu.Unlock()
	if !in {
		return devs, nil
	}
	for i, d := range f.plan.Disks {
		devs = append(devs, worker.Device{Name: fmt.Sprintf("sd%c", 'b'+i), SizeBytes: d.SizeBytes, Serial: fmt.Sprintf("mount-1-%d", i), Tran: "iscsi"})
	}
	return devs, nil
}

func (f *fakeRestoreWorker) BootLayout(ctx context.Context, dev string) (string, error) {
	return f.layout, f.w.log("BootLayout:" + dev)
}

func (f *fakeRestoreWorker) StartConvert(ctx context.Context, c worker.ConvertSpec) error {
	f.mu.Lock()
	f.convSpec = c
	f.mu.Unlock()
	return f.w.log("StartConvert")
}

func (f *fakeRestoreWorker) ConvertStatus(ctx context.Context) (worker.ConvertStatus, error) {
	f.w.log("ConvertStatus")
	if f.onStatus != nil {
		f.onStatus()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.states) == 0 {
		return worker.ConvertStatus{Done: true, Presented: true}, nil
	}
	s := f.states[0]
	if len(f.states) > 1 {
		f.states = f.states[1:]
	}
	s.Presented = true
	return s, nil
}

func (f *fakeRestoreWorker) RestoreConversionLog(ctx context.Context) (string, error) {
	return f.restoreLog, f.w.log("RestoreConversionLog")
}

func (f *fakeRestoreWorker) IOLog(ctx context.Context) (string, error) {
	return "samples", f.w.log("IOLog")
}

func (f *fakeRestoreWorker) InspectGuest(ctx context.Context, devs []string) (worker.GuestOS, error) {
	g := f.guest
	if g == (worker.GuestOS{}) {
		g = defaultGuest(f.plan.Guest.IsWindows())
	}
	return g, f.w.log("InspectGuest")
}

func (f *fakeRestoreWorker) PrepareWindowsSources(ctx context.Context, devs []string) ([]string, error) {
	var out []string
	for _, d := range devs {
		out = append(out, "/var/lib/vvr/"+d+".qcow2")
	}
	f.mu.Lock()
	f.overlays = out
	f.mu.Unlock()
	return out, f.w.log("PrepareWindowsSources")
}

func (f *fakeRestoreWorker) ClearTails(ctx context.Context, devs []string, written []int64) ([]uint64, error) {
	f.mu.Lock()
	f.tailDevs, f.tailSizes = devs, written
	f.mu.Unlock()
	if err := f.w.log("ClearTails"); err != nil {
		return nil, err
	}
	if f.clearErr != nil {
		return nil, f.clearErr
	}
	out := make([]uint64, len(devs))
	for i := range out {
		out[i] = 1 << 20
	}
	return out, nil
}

func (f *fakeRestoreWorker) FixRestoredWindowsGuest(ctx context.Context, devs []string, licence string) ([]help.Message, error) {
	f.mu.Lock()
	f.winDevs, f.restored = devs, true
	f.mu.Unlock()
	return nil, f.w.log("FixRestoredWindowsGuest")
}

// veeamWorld is a world with no vSphere source: the engine has the fake VBR and the restore worker.
type veeamWorld struct {
	*world
	vbr *fakeVBR
	wk  *fakeRestoreWorker
}

func veeamPlan() plan.Plan {
	p := testPlan()
	p.Kind = plan.SourceVeeam
	p.VM = plan.Source{Name: "app01"}
	p.Backup = &plan.Backup{Machine: "app01", RestorePoint: plan.RestorePoint{ID: "rp1", MalwareStatus: "Clean", Scanned: true}}
	p.Guest.BootLayout = "mbr"
	p.Target.IP = "10.0.0.77"
	p.Disks = []plan.Disk{
		{Name: "disk-a", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose"},
		{Name: "disk-b", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
	}
	return p
}

func veeamWindowsPlan() plan.Plan {
	p := veeamPlan()
	p.Guest = plan.Guest{Family: "windows", OS: "Microsoft Windows Server 2022 (64-bit)", Firmware: "efi", BootLayout: "gpt-efi"}
	p.Target.Profile, p.Target.SSHKey, p.Target.StockImage = "bx3d-2x10", "winkey", imgWinName
	return p
}

func newVeeamWorld(t *testing.T, p plan.Plan) (*veeamWorld, *Engine) {
	t.Helper()
	w, e := newWorld(t)
	vb := &fakeVBR{w: w}
	for _, d := range p.Disks {
		vb.disks = append(vb.disks, vbr.Disk{Name: d.Name, Capacity: d.SizeBytes})
	}
	wk := &fakeRestoreWorker{fakeWorker: w.worker, plan: p, layout: "mbr"}
	e.d.Source, e.d.Backup = nil, vb
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return wk }
	return &veeamWorld{world: w, vbr: vb, wk: wk}, e
}

// spec is the conversion the worker was last asked to run; it fails the test when none was started.
func (f *fakeRestoreWorker) spec(t *testing.T) worker.ConvertSpec {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.convSpec.SourceDevs) == 0 {
		t.Fatal("no conversion was started")
	}
	return f.convSpec
}
