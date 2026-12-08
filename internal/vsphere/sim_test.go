package vsphere_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

// sim is one in-process vCenter (govmomi's vcsim) with a change-tracking
// double bolted on, because vcsim has neither QueryChangedDiskAreas nor disk
// change IDs.
type sim struct {
	ctx       context.Context
	model     *simulator.Model
	client    *vim25.Client
	src       *vsphere.Client
	vmwareCBT *fakeVMwareCBT
}

func newSim(t *testing.T) *sim {
	t.Helper()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	model.Service.TLS = new(tls.Config)
	srv := model.Service.NewServer()
	t.Cleanup(func() {
		srv.Close()
		model.Remove()
	})
	ctx := context.Background()
	c, err := govmomi.NewClient(ctx, srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeVMwareCBT{
		model:   model,
		epoch:   map[string]string{},
		seq:     map[string]int{},
		answers: map[answerKey]types.DiskChangeInfo{},

		neverStarts: map[string]bool{},
	}
	model.Map().Handler = f.handle
	// vcsim has no QueryChangedDiskAreas, and its dispatcher cannot be given
	// one, so that one call is answered on the client side. Every other call
	// goes to vcsim over SOAP.
	c.Client.RoundTripper = &vmwareCBTRoundTripper{next: c.Client.RoundTripper, f: f}
	return &sim{ctx: ctx, model: model, client: c.Client, src: vsphere.New(c.Client), vmwareCBT: f}
}

// vm finds a VM by inventory path.
func (s *sim) vm(t *testing.T, path string) *object.VirtualMachine {
	t.Helper()
	vm, err := find.NewFinder(s.client).VirtualMachine(s.ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

// run returns a function that waits for a task and fails the test if it
// fails, so that s.run(t)(vm.PowerOff(ctx)) reads as one call.
func (s *sim) run(t *testing.T) func(*object.Task, error) types.AnyType {
	return func(task *object.Task, err error) types.AnyType {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		info, err := task.WaitForResult(s.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return info.Result
	}
}

// foreignSnapshot takes a snapshot the way someone other than VVM would.
func (s *sim) foreignSnapshot(t *testing.T, vm *object.VirtualMachine, name, desc string) types.ManagedObjectReference {
	t.Helper()
	return s.run(t)(vm.CreateSnapshot(s.ctx, name, desc, false, false)).(types.ManagedObjectReference)
}

// snapshotRefs lists every snapshot moref in the VM's tree.
func (s *sim) snapshotRefs(t *testing.T, vm *object.VirtualMachine) map[string]string {
	t.Helper()
	var m mo.VirtualMachine
	if err := vm.Properties(s.ctx, vm.Reference(), []string{"snapshot"}, &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func([]types.VirtualMachineSnapshotTree)
	walk = func(l []types.VirtualMachineSnapshotTree) {
		for _, n := range l {
			out[n.Snapshot.Value] = n.Name
			walk(n.ChildSnapshotList)
		}
	}
	if m.Snapshot != nil {
		walk(m.Snapshot.RootSnapshotList)
	}
	return out
}

func (s *sim) setVMwareCBT(t *testing.T, vm *object.VirtualMachine, on bool) {
	t.Helper()
	s.run(t)(vm.Reconfigure(s.ctx, types.VirtualMachineConfigSpec{ChangeTrackingEnabled: types.NewBool(on)}))
}

// answerKey names one scripted QueryChangedDiskAreas reply: the change ID
// the snapshot's disk carries, the disk, the change ID asked about, and the
// offset asked from.
type answerKey struct {
	snapChangeID string
	disk         int32
	since        string
	start        int64
}

// fakeVMwareCBT stands in for ESXi's VMware CBT. When a snapshot is taken of
// a VM with tracking on, it stamps each disk with "<epoch>/<n>", the shape
// vSphere's change IDs take, so the snapshot's device list carries them. It
// answers QueryChangedDiskAreas only with replies a test scripted, and
// faults, as vSphere does, on a change ID from another epoch or one that is
// not older than the snapshot.
type fakeVMwareCBT struct {
	model *simulator.Model
	mu    sync.Mutex
	epoch map[string]string // vm moref -> epoch
	seq   map[string]int    // vm moref -> last sequence
	// neverStarts holds VMs whose tracking never starts, whatever is done.
	neverStarts map[string]bool
	// blankOnRemove makes the VM's own disks lose their change IDs when a snapshot
	// is removed. Real vSphere shows a change ID only on a snapshot's disks: read on
	// the Belay vCenter, 2026-10-18, a running VM with tracking on and no snapshot
	// reports none on its own, before a snapshot and after one is removed.
	blankOnRemove bool
	answers       map[answerKey]types.DiskChangeInfo
	queries       []types.QueryChangedDiskAreas
	calls         []string // "<method> <moref>" for every VM and snapshot method
}

func (f *fakeVMwareCBT) handle(ctx *simulator.Context, m *simulator.Method) (mo.Reference, types.BaseMethodFault) {
	if m.This.Type != "VirtualMachine" && m.This.Type != "VirtualMachineSnapshot" {
		return nil, nil
	}
	f.mu.Lock()
	f.calls = append(f.calls, m.Name+" "+m.This.Value)
	f.mu.Unlock()
	switch m.Name {
	case "CreateSnapshot_Task", "CreateSnapshotEx_Task":
		vm := ctx.Map.Get(m.This).(*simulator.VirtualMachine)
		ctx.WithLock(vm, func() { f.stamp(vm) })
	case "RemoveSnapshot_Task", "RemoveAllSnapshots_Task":
		f.mu.Lock()
		blank := f.blankOnRemove
		f.mu.Unlock()
		if blank && m.This.Type == "VirtualMachineSnapshot" {
			if snap, ok := ctx.Map.Get(m.This).(*simulator.VirtualMachineSnapshot); ok {
				vm := ctx.Map.Get(snap.Vm).(*simulator.VirtualMachine)
				ctx.WithLock(vm, func() { f.blank(vm) })
			}
		}
	}
	return nil, nil
}

// stamp gives every disk of a tracked VM the next change ID.
func (f *fakeVMwareCBT) stamp(vm *simulator.VirtualMachine) {
	if vm.Config.ChangeTrackingEnabled == nil || !*vm.Config.ChangeTrackingEnabled {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := vm.Self.Value
	if f.neverStarts[id] {
		return
	}
	if f.epoch[id] == "" {
		f.epoch[id] = "52 aa 00 " + id
	}
	f.seq[id]++
	for _, d := range vm.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok {
			if b, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok {
				b.ChangeId = fmt.Sprintf("%s-%d/%d", f.epoch[id], disk.Key, f.seq[id])
			}
		}
	}
}

// blank removes the change ID from each of the VM's own disks.
func (f *fakeVMwareCBT) blank(vm *simulator.VirtualMachine) {
	for _, d := range vm.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok {
			if b, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok {
				b.ChangeId = ""
			}
		}
	}
}

// reset starts a new tracking epoch, as a storage vMotion does.
func (f *fakeVMwareCBT) reset(vm types.ManagedObjectReference) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epoch[vm.Value] = "52 bb 11 " + vm.Value
}

func (f *fakeVMwareCBT) script(snapChangeID string, disk int32, since string, pages ...types.DiskChangeInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range pages {
		f.answers[answerKey{snapChangeID, disk, since, p.StartOffset}] = p
	}
}

// scriptAt scripts the answer to a query asked from offset at, whatever
// offset the answer itself starts from.
func (f *fakeVMwareCBT) scriptAt(snapChangeID string, disk int32, since string, at int64, p types.DiskChangeInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[answerKey{snapChangeID, disk, since, at}] = p
}

func (f *fakeVMwareCBT) queryLog() []types.QueryChangedDiskAreas {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]types.QueryChangedDiskAreas(nil), f.queries...)
}

func (f *fakeVMwareCBT) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// vmwareCBTRoundTripper answers QueryChangedDiskAreas from the fake and passes
// every other call on to vcsim.
type vmwareCBTRoundTripper struct {
	next soap.RoundTripper
	f    *fakeVMwareCBT
}

func (rt *vmwareCBTRoundTripper) RoundTrip(ctx context.Context, req, res soap.HasFault) error {
	q, ok := req.(*methods.QueryChangedDiskAreasBody)
	if !ok {
		return rt.next.RoundTrip(ctx, req, res)
	}
	a, err := rt.f.answer(q.Req)
	if err != nil {
		return err
	}
	res.(*methods.QueryChangedDiskAreasBody).Res = &types.QueryChangedDiskAreasResponse{Returnval: a}
	return nil
}

func (f *fakeVMwareCBT) answer(req *types.QueryChangedDiskAreas) (types.DiskChangeInfo, error) {
	fault := func(msg string) (types.DiskChangeInfo, error) {
		return types.DiskChangeInfo{}, fmt.Errorf("fake vSphere fault: %s", msg)
	}
	f.mu.Lock()
	f.queries = append(f.queries, *req)
	f.mu.Unlock()
	if req.Snapshot == nil {
		return fault("snapshot required")
	}
	snap, ok := f.model.Map().Get(*req.Snapshot).(*simulator.VirtualMachineSnapshot)
	if !ok || snap.Vm != req.This {
		return fault("snapshot is not this VM's")
	}
	var snapID string
	for _, d := range snap.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok && disk.Key == req.DeviceKey {
			if b, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok {
				snapID = b.ChangeId
			}
		}
	}
	if snapID == "" {
		return fault("VMware CBT is not active on this disk")
	}
	if req.ChangeId != "*" {
		se, sn := splitID(req.ChangeId)
		ce, cn := splitID(snapID)
		if se != ce || sn >= cn {
			return fault("changeId " + req.ChangeId + " is not an earlier ID of " + snapID)
		}
	}
	f.mu.Lock()
	a, ok := f.answers[answerKey{snapID, req.DeviceKey, req.ChangeId, req.StartOffset}]
	f.mu.Unlock()
	if !ok {
		return fault(fmt.Sprintf("no scripted answer for %s disk %d since %s at %d", snapID, req.DeviceKey, req.ChangeId, req.StartOffset))
	}
	return a, nil
}

func splitID(id string) (string, int) {
	i := strings.LastIndex(id, "/")
	if i < 0 {
		return id, -1
	}
	n, _ := strconv.Atoi(id[i+1:])
	return id[:i], n
}
