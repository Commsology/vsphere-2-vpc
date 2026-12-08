package source

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Copied from vvm@a4c17621 pkg/vsphere/sim_test.go; changed: a narrow fake that stamps change IDs on snapshots and
// answers QueryChangedDiskAreas with scripted replies only; the rest of that file's helpers are not needed here.

// vcsim is one in-process vCenter (govmomi's vcsim) with a change-tracking double bolted on, because vcsim has
// neither QueryChangedDiskAreas nor disk change IDs.
type vcsim struct {
	ctx   context.Context
	model *simulator.Model
	vc    *nfc.VCenter
	src   Source
	cbt   *fakeCBT
	vm    *object.VirtualMachine
}

func newVCSim(t *testing.T) *vcsim {
	t.Helper()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	model.Service.TLS = new(tls.Config)
	server := model.Service.NewServer()
	t.Cleanup(func() {
		server.Close()
		model.Remove()
	})
	f := &fakeCBT{model: model, epoch: map[string]string{}, seq: map[string]int{}, answers: map[answerKey]types.DiskChangeInfo{}}
	model.Map().Handler = f.handle

	ctx := context.Background()
	pw, _ := server.URL.User.Password()
	vc, err := nfc.Login(ctx, nfc.VCenterConfig{
		URL:        "https://" + server.URL.Host + "/sdk",
		User:       server.URL.User.Username(),
		Password:   pw,
		Thumbprint: soap.ThumbprintSHA1(server.Certificate()),
	})
	if err != nil {
		t.Fatal(err)
	}
	// vcsim cannot answer QueryChangedDiskAreas, so that one call is answered on the client side.
	vc.Client().RoundTripper = &cbtRoundTripper{next: vc.Client().RoundTripper, f: f}
	vm, err := find.NewFinder(vc.Client()).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatal(err)
	}
	return &vcsim{ctx: ctx, model: model, vc: vc, src: newSource(vc), cbt: f, vm: vm}
}

func (s *vcsim) run(t *testing.T) func(*object.Task, error) types.AnyType {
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

func (s *vcsim) powerOff(t *testing.T) { t.Helper(); s.run(t)(s.vm.PowerOff(s.ctx)) }

func (s *vcsim) setTracking(t *testing.T, on bool) {
	t.Helper()
	s.run(t)(s.vm.Reconfigure(s.ctx, types.VirtualMachineConfigSpec{ChangeTrackingEnabled: types.NewBool(on)}))
}

func (s *vcsim) foreignSnapshot(t *testing.T, name string) {
	t.Helper()
	s.run(t)(s.vm.CreateSnapshot(s.ctx, name, "taken by someone else", false, false))
}

func (s *vcsim) props(t *testing.T) mo.VirtualMachine {
	t.Helper()
	var m mo.VirtualMachine
	if err := s.vm.Properties(s.ctx, s.vm.Reference(), []string{"config.changeTrackingEnabled", "snapshot", "runtime.powerState"}, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (s *vcsim) trackingOn(t *testing.T) bool {
	m := s.props(t)
	return m.Config != nil && m.Config.ChangeTrackingEnabled != nil && *m.Config.ChangeTrackingEnabled
}

func (s *vcsim) snapshotNames(t *testing.T) []string {
	t.Helper()
	var out []string
	var walk func([]types.VirtualMachineSnapshotTree)
	walk = func(l []types.VirtualMachineSnapshotTree) {
		for _, n := range l {
			out = append(out, n.Name)
			walk(n.ChildSnapshotList)
		}
	}
	if m := s.props(t); m.Snapshot != nil {
		walk(m.Snapshot.RootSnapshotList)
	}
	return out
}

func (s *vcsim) diskKey(t *testing.T) int32 {
	t.Helper()
	info, err := s.src.Describe(s.ctx, s.vm.Reference().Value)
	if err != nil || len(info.Disks) == 0 {
		t.Fatalf("describe: %v, %d disks", err, len(info.Disks))
	}
	return info.Disks[0].Key
}

type answerKey struct {
	snapChangeID string
	disk         int32
	since        string
	start        int64
}

// fakeCBT stands in for ESXi's change tracking. A snapshot of a VM with tracking on gets "<epoch>/<n>" change IDs
// on its disks; QueryChangedDiskAreas is answered only with scripted replies.
type fakeCBT struct {
	model       *simulator.Model
	mu          sync.Mutex
	epoch       map[string]string
	seq         map[string]int
	neverStarts bool
	answers     map[answerKey]types.DiskChangeInfo
}

func (f *fakeCBT) handle(ctx *simulator.Context, m *simulator.Method) (mo.Reference, types.BaseMethodFault) {
	if m.This.Type == "VirtualMachine" && (m.Name == "CreateSnapshot_Task" || m.Name == "CreateSnapshotEx_Task") {
		vm := ctx.Map.Get(m.This).(*simulator.VirtualMachine)
		ctx.WithLock(vm, func() { f.stamp(vm) })
	}
	return nil, nil
}

func (f *fakeCBT) stamp(vm *simulator.VirtualMachine) {
	if vm.Config.ChangeTrackingEnabled == nil || !*vm.Config.ChangeTrackingEnabled {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.neverStarts {
		return
	}
	id := vm.Self.Value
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

func (f *fakeCBT) script(snapChangeID string, disk int32, since string, p types.DiskChangeInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[answerKey{snapChangeID, disk, since, p.StartOffset}] = p
}

type cbtRoundTripper struct {
	next soap.RoundTripper
	f    *fakeCBT
}

func (rt *cbtRoundTripper) RoundTrip(ctx context.Context, req, res soap.HasFault) error {
	q, ok := req.(*methods.QueryChangedDiskAreasBody)
	if !ok {
		return rt.next.RoundTrip(ctx, req, res)
	}
	snap, ok := rt.f.model.Map().Get(*q.Req.Snapshot).(*simulator.VirtualMachineSnapshot)
	if !ok {
		return fmt.Errorf("fake vSphere fault: no such snapshot")
	}
	var snapID string
	for _, d := range snap.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok && disk.Key == q.Req.DeviceKey {
			if b, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok {
				snapID = b.ChangeId
			}
		}
	}
	if snapID == "" {
		return fmt.Errorf("fake vSphere fault: VMware CBT is not active on this disk")
	}
	rt.f.mu.Lock()
	a, ok := rt.f.answers[answerKey{snapID, q.Req.DeviceKey, q.Req.ChangeId, q.Req.StartOffset}]
	rt.f.mu.Unlock()
	if !ok {
		return fmt.Errorf("fake vSphere fault: no scripted answer for %s disk %d since %s at %d", snapID, q.Req.DeviceKey, q.Req.ChangeId, q.Req.StartOffset)
	}
	res.(*methods.QueryChangedDiskAreasBody).Res = &types.QueryChangedDiskAreasResponse{Returnval: a}
	return nil
}

func (s *vcsim) moref() string { return s.vm.Reference().Value }

func TestDescribeReportsWhetherToolsIsRunning(t *testing.T) {
	s := newVCSim(t)
	var m mo.VirtualMachine
	if err := s.vm.Properties(s.ctx, s.vm.Reference(), []string{"guest.toolsRunningStatus"}, &m); err != nil {
		t.Fatal(err)
	}
	want := m.Guest != nil && m.Guest.ToolsRunningStatus == string(types.VirtualMachineToolsRunningStatusGuestToolsRunning)
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if info.ToolsRunning != want {
		t.Fatalf("ToolsRunning = %v, vCenter says %q", info.ToolsRunning, m.Guest.ToolsRunningStatus)
	}
}

func TestDescribeReadsTheGuestNameToolsReports(t *testing.T) {
	s := newVCSim(t)
	vm := s.model.Map().Get(s.vm.Reference()).(*simulator.VirtualMachine)
	vm.Guest.GuestFullName = "Microsoft Windows Server 2019 Standard"
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if info.ToolsGuestName != "Microsoft Windows Server 2019 Standard" {
		t.Fatalf("ToolsGuestName = %q", info.ToolsGuestName)
	}
}

func TestDescribeReadsDisksFirmwareAndPower(t *testing.T) {
	s := newVCSim(t)
	// vcsim gives the VM an EFI firmware setting only when asked; set it so the test reads something it chose.
	s.run(t)(s.vm.Reconfigure(s.ctx, types.VirtualMachineConfigSpec{Firmware: string(types.GuestOsDescriptorFirmwareTypeEfi)}))
	s.foreignSnapshot(t, "before")
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if info.Moref != s.moref() || info.Name != "DC0_H0_VM0" {
		t.Errorf("identity = %q %q", info.Moref, info.Name)
	}
	if info.Firmware != "efi" {
		t.Errorf("firmware = %q, want efi", info.Firmware)
	}
	if info.PowerState != "poweredOn" {
		t.Errorf("power state = %q, want poweredOn", info.PowerState)
	}
	if info.SnapshotCount != 1 {
		t.Errorf("snapshot count = %d, want 1", info.SnapshotCount)
	}
	if len(info.Disks) != 1 {
		t.Fatalf("disks = %d, want 1", len(info.Disks))
	}
	d := info.Disks[0]
	if d.Key == 0 || d.CapacityBytes <= 0 || d.Datastore == "" || d.DatastoreType == "" {
		t.Errorf("disk is missing key, size, datastore or type: %+v", d)
	}
	if info.NumCPU == 0 || info.MemoryMB == 0 || info.GuestID == "" {
		t.Errorf("cpu, memory or guest OS not read: %+v", info)
	}
	if len(info.NICs) == 0 {
		t.Errorf("no NICs read")
	}
}

func TestPrepareEnablesTrackingWhenNoSnapshots(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, false)
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !p.EnabledTracking {
		t.Error("Prepare did not record that it switched tracking on")
	}
	if !s.trackingOn(t) {
		t.Error("tracking is still off")
	}
	if p.MoRef != s.moref() || p.MoveID != "m1" || p.Snapshot.Moref == "" {
		t.Errorf("prepared = %+v", p)
	}
	if got := s.snapshotNames(t); len(got) != 1 || !strings.HasPrefix(got[0], "vvm-move m1") {
		t.Errorf("snapshots = %v, want the move's one snapshot", got)
	}
}

func TestPrepareLeavesTrackingAloneWhenAlreadyOn(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, true)
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if p.EnabledTracking {
		t.Error("Prepare claims it switched on a setting that was already on")
	}
}

func TestPrepareRefusesForeignSnapshotWhenTrackingOff(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, false)
	s.foreignSnapshot(t, "backup-agent")
	_, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if help.CodeOf(err) != "snapshot-blocks-tracking" {
		t.Fatalf("error = %v (code %q), want code snapshot-blocks-tracking", err, help.CodeOf(err))
	}
	if s.trackingOn(t) {
		t.Error("tracking was switched on despite the snapshot")
	}
	if got := s.snapshotNames(t); len(got) != 1 || got[0] != "backup-agent" {
		t.Errorf("snapshots = %v, want only the foreign one", got)
	}
}

func TestPrepareRefusesPoweredOnVMForColdMove(t *testing.T) {
	s := newVCSim(t)
	_, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if help.CodeOf(err) != "vm-powered-on" {
		t.Fatalf("error = %v (code %q), want code vm-powered-on", err, help.CodeOf(err))
	}
	if st := s.props(t).Runtime.PowerState; st != types.VirtualMachinePowerStatePoweredOn {
		t.Errorf("the tool changed the power state to %s", st)
	}
	if names := s.snapshotNames(t); len(names) != 0 {
		t.Errorf("snapshots = %v, want none", names)
	}
}

func TestFinishDisablesTrackingOnlyIfEnabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabledByPrepare=%v", enabled), func(t *testing.T) {
			s := newVCSim(t)
			s.powerOff(t)
			s.setTracking(t, !enabled)
			p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
			if err != nil {
				t.Fatal(err)
			}
			if p.EnabledTracking != enabled {
				t.Fatalf("EnabledTracking = %v, want %v", p.EnabledTracking, enabled)
			}
			if err := s.src.Finish(s.ctx, p); err != nil {
				t.Fatal(err)
			}
			if got := s.trackingOn(t); got == enabled {
				t.Errorf("tracking after Finish = %v; it was %v before Prepare", got, !enabled)
			}
		})
	}
}

func TestFinishRemovesOnlyMoveSnapshots(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, true)
	s.foreignSnapshot(t, "backup-agent")
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.snapshotNames(t)) != 2 {
		t.Fatalf("snapshots = %v, want 2 before Finish", s.snapshotNames(t))
	}
	if err := s.src.Finish(s.ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := s.snapshotNames(t); len(got) != 1 || got[0] != "backup-agent" {
		t.Errorf("snapshots = %v, want only the foreign one", got)
	}
}

// vcsim cannot answer QueryChangedDiskAreas, so the answer for the first copy on NFS is scripted in the narrow
// fake: the whole disk, which is what vSphere does on NFS (SPIKE-006). The datastore's type is set to NFS in vcsim.
func TestInUseOnNFSIsWhole(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, true)
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range s.vcDatastores(t) {
		s.model.Map().Get(ref).(*simulator.Datastore).Summary.Type = "NFS"
	}
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := info.Disks[0].Key
	d, ok := p.Snapshot.Disk(key)
	if !ok || d.ChangeID == "" || d.DatastoreType != "NFS" {
		t.Fatalf("snapshot disk = %+v, %v; the fake did not stamp a change ID or the datastore is not NFS", d, ok)
	}
	s.cbt.script(d.ChangeID, key, "*", types.DiskChangeInfo{StartOffset: 0, Length: d.CapacityBytes,
		ChangedArea: []types.DiskChangeExtent{{Start: 0, Length: d.CapacityBytes}}})
	ch, err := s.src.InUse(s.ctx, p, key)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Whole || ch.Cause != vsphere.WholeNFS {
		t.Errorf("changes = %+v, want Whole with cause nfs", ch)
	}
}

// A VM that has not run since tracking was switched on has no change IDs on its snapshots (vSphere starts tracking
// at the next power-on), so vSphere cannot say what is in use. The copy then reads the whole disk.
func TestInUseWithNoChangeIDsIsWhole(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	s.setTracking(t, true)
	s.cbt.neverStarts = true
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := s.diskKey(t)
	ch, err := s.src.InUse(s.ctx, p, key)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := p.Snapshot.Disk(key)
	if !ch.Whole || ch.Cause != CauseNotTracking || len(ch.Areas) != 1 || ch.Areas[0] != (vsphere.Area{Offset: 0, Length: d.CapacityBytes}) {
		t.Errorf("changes = %+v, want the whole disk with cause %q", ch, CauseNotTracking)
	}
}

func TestDiskFileNamesTheDiskAtTheSnapshot(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	p, err := s.src.Prepare(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := s.diskKey(t)
	f, err := s.src.DiskFile(s.ctx, p, key)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := p.Snapshot.Disk(key)
	if f.Path == "" || f.Size != d.CapacityBytes {
		t.Errorf("disk file = %+v, want a path and size %d", f, d.CapacityBytes)
	}
	if s.src.Tickets(s.moref()) == nil {
		t.Error("no ticket source")
	}
}

func TestPowerOnStartsAStoppedVM(t *testing.T) {
	s := newVCSim(t)
	s.powerOff(t)
	if err := s.src.PowerOn(s.ctx, s.moref()); err != nil {
		t.Fatal(err)
	}
	if st := s.props(t).Runtime.PowerState; st != types.VirtualMachinePowerStatePoweredOn {
		t.Errorf("power state = %s", st)
	}
}

func (s *vcsim) vcDatastores(t *testing.T) []types.ManagedObjectReference {
	t.Helper()
	var out []types.ManagedObjectReference
	for _, o := range s.model.Map().AllReference("Datastore") {
		out = append(out, o.Reference())
	}
	if len(out) == 0 {
		t.Fatal("vcsim has no datastores")
	}
	return out
}

func TestHostAddressesGivesEveryESXiHostAnAddress(t *testing.T) {
	s := newVCSim(t)
	got, err := s.src.HostAddresses(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("the simulator has hosts, so the map must not be empty")
	}
	for name, ip := range got {
		if name == "" || net.ParseIP(ip) == nil {
			t.Errorf("host %q has address %q; want an IP address", name, ip)
		}
	}
}

func TestPrepareWarmAcceptsRunningVM(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, false)
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !p.EnabledTracking || !s.trackingOn(t) {
		t.Errorf("EnabledTracking = %v, tracking on = %v; want both true", p.EnabledTracking, s.trackingOn(t))
	}
	if st := s.props(t).Runtime.PowerState; st != types.VirtualMachinePowerStatePoweredOn {
		t.Errorf("the tool changed the power state to %s", st)
	}
	if p.Snapshot.Moref == "" || p.MoveID != "m1" || p.MoRef != s.moref() {
		t.Errorf("prepared = %+v", p)
	}
	if got := s.snapshotNames(t); len(got) != 1 || !strings.HasPrefix(got[0], "vvm-move m1") {
		t.Errorf("snapshots = %v, want the move's one snapshot", got)
	}
}

func TestPrepareWarmRefusesSuspended(t *testing.T) {
	s := newVCSim(t)
	s.run(t)(s.vm.Suspend(s.ctx))
	_, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if help.CodeOf(err) != "vm-suspended" {
		t.Fatalf("error = %v (code %q), want code vm-suspended", err, help.CodeOf(err))
	}
	if names := s.snapshotNames(t); len(names) != 0 {
		t.Errorf("snapshots = %v, want none", names)
	}
}

func TestPrepareWarmRefusesForeignSnapshotWhenTrackingOff(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, false)
	s.foreignSnapshot(t, "backup-agent")
	_, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if help.CodeOf(err) != "snapshot-blocks-tracking" {
		t.Fatalf("error = %v (code %q), want code snapshot-blocks-tracking", err, help.CodeOf(err))
	}
	if s.trackingOn(t) {
		t.Error("tracking was switched on despite the snapshot")
	}
	if got := s.snapshotNames(t); len(got) != 1 || got[0] != "backup-agent" {
		t.Errorf("snapshots = %v, want only the foreign one", got)
	}
}

// twoPasses prepares a tracked VM and takes a second snapshot, as the second pass of a warm move does.
func (s *vcsim) twoPasses(t *testing.T) (first, second vsphere.MoveSnapshot, key int32) {
	t.Helper()
	s.setTracking(t, true)
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key = s.diskKey(t)
	second, err = s.src.Snapshot(s.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	return p.Snapshot, second, key
}

func TestChangesSinceLastPass(t *testing.T) {
	s := newVCSim(t)
	first, second, key := s.twoPasses(t)
	d1, _ := first.Disk(key)
	d2, _ := second.Disk(key)
	if d1.ChangeID == "" || d2.ChangeID == "" || d1.ChangeID == d2.ChangeID {
		t.Fatalf("change IDs %q and %q: the fake did not stamp two distinct IDs", d1.ChangeID, d2.ChangeID)
	}
	const mib = 1 << 20
	s.cbt.script(d2.ChangeID, key, d1.ChangeID, types.DiskChangeInfo{StartOffset: 0, Length: d2.CapacityBytes,
		ChangedArea: []types.DiskChangeExtent{{Start: mib, Length: mib}, {Start: 4 * mib, Length: 2 * mib}}})
	ch, err := s.src.Changes(s.ctx, second, &first, key)
	if err != nil {
		t.Fatal(err)
	}
	want := []vsphere.Area{{Offset: mib, Length: mib}, {Offset: 4 * mib, Length: 2 * mib}}
	if ch.Whole || len(ch.Areas) != 2 || ch.Areas[0] != want[0] || ch.Areas[1] != want[1] {
		t.Errorf("changes = %+v, want areas %v as vSphere gave them", ch, want)
	}
}

func TestChangesAfterResetReadsWhole(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, true)
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := s.diskKey(t)
	s.cbt.mu.Lock()
	s.cbt.epoch[s.moref()] = "52 bb 00 reset"
	s.cbt.mu.Unlock()
	second, err := s.src.Snapshot(s.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := second.Disk(key)
	ch, err := s.src.Changes(s.ctx, second, &p.Snapshot, key)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Whole || ch.Cause != vsphere.WholeReset || len(ch.Areas) != 1 || ch.Areas[0] != (vsphere.Area{Offset: 0, Length: d.CapacityBytes}) {
		t.Errorf("changes = %+v, want the whole disk with cause reset", ch)
	}
}

func TestChangesNotTrackingReadsWhole(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, true)
	s.cbt.neverStarts = true
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := s.diskKey(t)
	d, _ := p.Snapshot.Disk(key)
	ch, err := s.src.Changes(s.ctx, p.Snapshot, nil, key)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Whole || ch.Cause != CauseNotTracking || len(ch.Areas) != 1 || ch.Areas[0] != (vsphere.Area{Offset: 0, Length: d.CapacityBytes}) {
		t.Errorf("changes = %+v, want the whole disk with cause %q", ch, CauseNotTracking)
	}
}

func TestStopUsesToolsThenPowerOff(t *testing.T) {
	s := newVCSim(t)
	m, err := s.src.Stop(s.ctx, s.moref(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if m != vsphere.StoppedByShutdown && m != vsphere.StoppedByPowerOff {
		t.Errorf("method = %q, want shutdown or power-off", m)
	}
	if st := s.props(t).Runtime.PowerState; st != types.VirtualMachinePowerStatePoweredOff {
		t.Errorf("power state = %s, want poweredOff", st)
	}
	again, err := s.src.Stop(s.ctx, s.moref(), time.Second)
	if err != nil || again != vsphere.AlreadyStopped {
		t.Errorf("second stop = %q, %v; want already-stopped", again, err)
	}
}

func TestToolsRunningReadsVCenter(t *testing.T) {
	s := newVCSim(t)
	var m mo.VirtualMachine
	if err := s.vm.Properties(s.ctx, s.vm.Reference(), []string{"guest.toolsRunningStatus"}, &m); err != nil {
		t.Fatal(err)
	}
	want := m.Guest != nil && m.Guest.ToolsRunningStatus == string(types.VirtualMachineToolsRunningStatusGuestToolsRunning)
	got, err := s.src.ToolsRunning(s.ctx, s.moref())
	if err != nil || got != want {
		t.Errorf("ToolsRunning = %v, %v; vCenter says %v", got, err, want)
	}
}

func TestRemoveSnapshotOnlyOurs(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, true)
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	s.foreignSnapshot(t, "backup-agent")
	foreign := s.props(t).Snapshot.CurrentSnapshot.Value
	err = s.src.RemoveSnapshot(s.ctx, vsphere.MoveSnapshot{VM: s.moref(), Moref: foreign, MoveID: "m1"})
	if !errors.Is(err, vsphere.ErrNotOurs) {
		t.Fatalf("error = %v, want ErrNotOurs", err)
	}
	if got := s.snapshotNames(t); len(got) != 2 {
		t.Errorf("snapshots = %v, want both still present", got)
	}
	if err := s.src.RemoveSnapshot(s.ctx, p.Snapshot); err != nil {
		t.Fatal(err)
	}
	if got := s.snapshotNames(t); len(got) != 1 || got[0] != "backup-agent" {
		t.Errorf("snapshots = %v, want only the foreign one", got)
	}
}

func TestDiskFileAtNamesTheDiskAtTheSnapshot(t *testing.T) {
	s := newVCSim(t)
	s.setTracking(t, true)
	p, err := s.src.PrepareWarm(s.ctx, s.moref(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	key := s.diskKey(t)
	want, err := s.src.DiskFile(s.ctx, p, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.src.DiskFileAt(s.ctx, p.MoRef, p.Snapshot, key)
	if err != nil || got != want {
		t.Errorf("DiskFileAt = %+v, %v; want %+v", got, err, want)
	}
}

// Describe says which disks are shared for multi-writer use, from the disk's own sharing setting in vCenter, so the plan
// check does not have to work it out from the text of a refusal (#59).
func TestDescribeNamesTheDisksSharedForMultiWriterUse(t *testing.T) {
	s := newVCSim(t)
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if len(info.SharedDisks) != 0 {
		t.Fatalf("an unshared disk was reported shared: %v", info.SharedDisks)
	}
	devs, err := s.vm.Device(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	disk := devs.SelectByType((*types.VirtualDisk)(nil))[0].(*types.VirtualDisk)
	disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo).Sharing = string(types.VirtualDiskSharingSharingMultiWriter)
	s.run(t)(s.vm.Reconfigure(s.ctx, types.VirtualMachineConfigSpec{DeviceChange: []types.BaseVirtualDeviceConfigSpec{
		&types.VirtualDeviceConfigSpec{Operation: types.VirtualDeviceConfigSpecOperationEdit, Device: disk},
	}}))
	info, err = s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if !info.SharedDisks[disk.Key] || len(info.SharedDisks) != 1 {
		t.Fatalf("the multi-writer disk %d is not named: %v", disk.Key, info.SharedDisks)
	}
}

func TestPlanNICsFromVMInfo(t *testing.T) {
	info := VMInfo{VM: vsphere.VM{NICs: []vsphere.NIC{
		{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:aa:bb:cc", IPs: []string{"10.0.0.5"}, Network: "pg"},
		{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:aa:bb:dd"},
	}}}
	got := info.PlanNICs()
	if len(got) != 2 || got[0].Key != 4000 || got[0].Label != "Network adapter 1" || got[0].MAC != "00:50:56:aa:bb:cc" ||
		len(got[0].IPs) != 1 || got[0].IPs[0] != "10.0.0.5" || got[0].Carried || got[1].Key != 4001 {
		t.Fatalf("PlanNICs = %+v", got)
	}
	if (VMInfo{}).PlanNICs() != nil {
		t.Fatal("no cards must give nil")
	}
}

// vCenter 8's detailed guest data names the exact version where the short name does not ("CentOS 9" for a
// CentOS Stream 10 guest, no version for Rocky), so its pretty name is read first (#229).
func TestDescribePrefersThePrettyNameOfTheDetailedGuestData(t *testing.T) {
	s := newVCSim(t)
	vm := s.model.Map().Get(s.vm.Reference()).(*simulator.VirtualMachine)
	vm.Guest.GuestFullName = "CentOS 9 (64-bit)"
	vm.Guest.GuestDetailedData = "architecture='X86' bitness='64' cpeString='cpe:/o:centos:centos:10' distroName='CentOS Stream' distroVersion='10' familyName='Linux' prettyName='CentOS Stream 10 (Coughlan)'"
	info, err := s.src.Describe(s.ctx, s.moref())
	if err != nil {
		t.Fatal(err)
	}
	if info.ToolsGuestName != "CentOS Stream 10 (Coughlan)" {
		t.Fatalf("ToolsGuestName = %q", info.ToolsGuestName)
	}
}

func TestPrettyName(t *testing.T) {
	for in, want := range map[string]string{
		"architecture='X86' distroVersion='10.3' prettyName='Rocky Linux 10.3 (Red Quartz)'":                   "Rocky Linux 10.3 (Red Quartz)",
		"buildNumber='14393' prettyName='Windows Server 2016, 64-bit (Build 14393.2214)' distroVersion='10.0'": "Windows Server 2016, 64-bit (Build 14393.2214)",
		"distroName='Ubuntu' distroVersion='22.04'":                                                            "",
		"": "",
	} {
		if got := prettyName(in); got != want {
			t.Errorf("prettyName(%q) = %q, want %q", in, got, want)
		}
	}
}
