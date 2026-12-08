// Package source is everything the cold-move engine needs from vCenter, behind one interface. It is built on
// VVM's pkg/vsphere and pkg/nfc and changes only three things on the source: the change-tracking setting, the
// tool's own snapshots and the power state (spec 5.3).
package source

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// Source is the vSphere side of a move.
type Source interface {
	// Describe reads the VM: disks (key, size, datastore, type), firmware, NICs and the IPs Tools reports, guest OS,
	// CPU, memory, power state and snapshot count.
	Describe(ctx context.Context, moref string) (VMInfo, error)
	// Prepare refuses a VM that is not powered off, enables tracking if it is off (only when the VM has no
	// snapshots) and takes the move's snapshot.
	Prepare(ctx context.Context, moref, moveID string) (Prepared, error)
	// InUse returns the areas of a disk in use, or the whole disk with its cause.
	InUse(ctx context.Context, p Prepared, diskKey int32) (vsphere.Changes, error)
	// DiskFile names the file that holds the disk as it was at the move's snapshot.
	DiskFile(ctx context.Context, p Prepared, diskKey int32) (nfc.DiskFile, error)
	// Tickets mints single-use NFC tickets for the VM.
	Tickets(moref string) nfc.TicketSource
	// Finish removes the move's snapshots and disables tracking only if Prepare enabled it.
	Finish(ctx context.Context, p Prepared) error
	// HostAddresses maps each ESXi host's name to its management address, because the names in NFC tickets do
	// not resolve in the VPC.
	HostAddresses(ctx context.Context) (map[string]string, error)
	// PowerOn starts the VM again, as the fallback does.
	PowerOn(ctx context.Context, moref string) error

	// PrepareWarm is Prepare for a warm move: the VM may be powered on or off, but not suspended. Tracking is
	// switched on only when the VM has no snapshots, and the first snapshot is taken.
	PrepareWarm(ctx context.Context, moref, moveID string) (Prepared, error)
	// Snapshot takes the next pass's snapshot of a prepared VM.
	Snapshot(ctx context.Context, p Prepared) (vsphere.MoveSnapshot, error)
	// Changes says which areas of a disk changed between prev (nil for the first pass) and cur. A disk with no
	// change ID is read whole, with cause CauseNotTracking.
	Changes(ctx context.Context, cur vsphere.MoveSnapshot, prev *vsphere.MoveSnapshot, diskKey int32) (vsphere.Changes, error)
	// DiskFileAt names the file that holds the disk as it was at snap.
	DiskFileAt(ctx context.Context, moref string, snap vsphere.MoveSnapshot, diskKey int32) (nfc.DiskFile, error)
	// RemoveSnapshot removes one snapshot, and only if this move took it.
	RemoveSnapshot(ctx context.Context, snap vsphere.MoveSnapshot) error
	// Stop shuts the guest down through VMware Tools, waiting up to wait, and powers the VM off if Tools is not
	// running or the guest does not stop in time.
	Stop(ctx context.Context, moref string, wait time.Duration) (vsphere.StopMethod, error)
	// ToolsRunning is whether vCenter reports VMware Tools running in the guest now.
	ToolsRunning(ctx context.Context, moref string) (bool, error)
}

// VMInfo is a VM as the plan sees it.
type VMInfo struct {
	vsphere.VM
	// SnapshotCount is every snapshot in the VM's tree, the tool's and anyone else's.
	SnapshotCount int
	// ToolsRunning is whether vCenter reports VMware Tools running in the guest.
	ToolsRunning bool
	// ToolsGuestName is the operating system name VMware Tools reports from inside the guest: the pretty name of the detailed guest data, else guest.guestFullName.
	// It is empty when Tools has not run.
	ToolsGuestName string
	// SharedDisks holds the key of every disk whose sharing setting in vCenter is multi-writer: a disk another VM
	// may write to at the same time.
	SharedDisks map[int32]bool
}

// PlanNICs lists the VM's network cards as a plan records them. No card is marked carried; plan.MarkCarried does that.
func (v VMInfo) PlanNICs() []plan.NIC {
	var out []plan.NIC
	for _, n := range v.NICs {
		out = append(out, plan.NIC{Key: n.Key, Label: n.Label, MAC: n.MAC, IPs: n.IPs})
	}
	return out
}

// Prepared is a VM that is ready to be read.
type Prepared struct {
	MoRef, MoveID   string
	Snapshot        vsphere.MoveSnapshot
	EnabledTracking bool // Prepare switched tracking on, so Finish switches it off
}

// CauseNotTracking is the cause InUse gives when vSphere has no change ID for the disk, so it cannot say what is
// in use. VMware starts tracking at the next power-on, so a VM that has not run since tracking was switched on is
// in this state. The whole disk is read, which is correct, only slower.
const CauseNotTracking vsphere.WholeCause = "not-tracking"

// Finder turns a VM's name into its moref. The command line uses it for --vm; the engine does not need it.
type Finder interface {
	// FindVM returns the moref of the VM with this name (an inventory name or path). A moref is returned unchanged.
	FindVM(ctx context.Context, nameOrMoref string) (string, error)
}

var morefRE = regexp.MustCompile(`^vm-[0-9]+$`)

// FindVM implements Finder.
func (s *source) FindVM(ctx context.Context, nameOrMoref string) (string, error) {
	if morefRE.MatchString(nameOrMoref) {
		return nameOrMoref, nil
	}
	vm, err := find.NewFinder(s.vc.Client()).VirtualMachine(ctx, nameOrMoref)
	if err != nil {
		return "", help.Errorf("vm-not-found", nameOrMoref, err)
	}
	return vm.Reference().Value, nil
}

type source struct {
	vc *nfc.VCenter
	vs *vsphere.Client
}

// New logs in to vCenter.
func New(ctx context.Context, cfg nfc.VCenterConfig) (Source, error) {
	vc, err := nfc.Login(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return newSource(vc), nil
}

// Logout ends the vCenter session that New opened.
func (s *source) Logout(ctx context.Context) error { return s.vc.Logout(ctx) }

func newSource(vc *nfc.VCenter) Source {
	return &source{vc: vc, vs: vsphere.New(vc.Client())}
}

func (s *source) Describe(ctx context.Context, moref string) (VMInfo, error) {
	vm, err := s.vs.GetVM(ctx, moref)
	if err != nil {
		return VMInfo{}, help.Errorf("vm-describe-failed", moref, err)
	}
	running, toolsName, err := s.toolsState(ctx, moref)
	if err != nil {
		return VMInfo{}, help.Errorf("vm-describe-failed", moref, err)
	}
	shared, err := s.sharedDisks(ctx, moref)
	if err != nil {
		return VMInfo{}, help.Errorf("vm-describe-failed", moref, err)
	}
	return VMInfo{VM: vm, SnapshotCount: len(vm.Snapshots), ToolsRunning: running, ToolsGuestName: toolsName, SharedDisks: shared}, nil
}

// sharedDisks reads the sharing setting of each of the VM's disks and returns the keys of those set to multi-writer.
func (s *source) sharedDisks(ctx context.Context, moref string) (map[int32]bool, error) {
	var props mo.VirtualMachine
	ref := types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
	if err := object.NewVirtualMachine(s.vc.Client(), ref).Properties(ctx, ref, []string{"config.hardware.device"}, &props); err != nil {
		return nil, err
	}
	shared := map[int32]bool{}
	if props.Config == nil {
		return shared, nil
	}
	for _, dev := range props.Config.Hardware.Device {
		disk, ok := dev.(*types.VirtualDisk)
		if !ok {
			continue
		}
		if b, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok && b.Sharing == string(types.VirtualDiskSharingSharingMultiWriter) {
			shared[disk.Key] = true
		}
	}
	return shared, nil
}

func (s *source) ToolsRunning(ctx context.Context, moref string) (bool, error) {
	running, _, err := s.toolsState(ctx, moref)
	return running, err
}

// toolsState reads whether VMware Tools is running and the guest name it reports, in one call. The name is the pretty
// name of vCenter 8's detailed guest data when there is one, because it holds the exact version where the short name
// may not ("CentOS 9" for a CentOS Stream 10 guest, no version for Rocky) (#229). A vCenter older than 8.0.2 has no
// detailed guest data and refuses the property, so the call is made again without it.
func (s *source) toolsState(ctx context.Context, moref string) (bool, string, error) {
	var props mo.VirtualMachine
	ref := types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
	vm := object.NewVirtualMachine(s.vc.Client(), ref)
	short := []string{"guest.toolsRunningStatus", "guest.guestFullName"}
	if err := vm.Properties(ctx, ref, append(short, "guest.guestDetailedData"), &props); err != nil {
		if !soap.IsSoapFault(err) {
			return false, "", err
		}
		if err := vm.Properties(ctx, ref, short, &props); err != nil {
			return false, "", err
		}
	}
	if props.Guest == nil {
		return false, "", nil
	}
	name := prettyName(props.Guest.GuestDetailedData)
	if name == "" {
		name = props.Guest.GuestFullName
	}
	return props.Guest.ToolsRunningStatus == string(types.VirtualMachineToolsRunningStatusGuestToolsRunning), name, nil
}

var prettyNameRE = regexp.MustCompile(`(?:^|\s)prettyName='([^']*)'`)

// prettyName returns the prettyName value of vCenter's detailed guest data, a list of key='value' pairs, or "".
func prettyName(detailed string) string {
	if m := prettyNameRE.FindStringSubmatch(detailed); m != nil {
		return m[1]
	}
	return ""
}

func (s *source) Prepare(ctx context.Context, moref, moveID string) (Prepared, error) {
	return s.prepare(ctx, moref, moveID, false)
}

func (s *source) PrepareWarm(ctx context.Context, moref, moveID string) (Prepared, error) {
	return s.prepare(ctx, moref, moveID, true)
}

func (s *source) prepare(ctx context.Context, moref, moveID string, warm bool) (Prepared, error) {
	vm, err := s.vs.GetVM(ctx, moref)
	if err != nil {
		return Prepared{}, help.Errorf("vm-describe-failed", moref, err)
	}
	switch vm.PowerState {
	case string(types.VirtualMachinePowerStatePoweredOff):
	case string(types.VirtualMachinePowerStatePoweredOn):
		if !warm {
			return Prepared{}, help.Errorf("vm-powered-on", moref)
		}
	default:
		return Prepared{}, help.Errorf("vm-suspended", moref)
	}
	p := Prepared{MoRef: moref, MoveID: moveID}
	if !vm.ChangeTracking {
		if n := len(vm.Snapshots); n > 0 {
			return Prepared{}, help.Errorf("snapshot-blocks-tracking", moref, n)
		}
		if _, err := s.vs.EnableChangeTracking(ctx, moref, moveID); err != nil {
			if errors.Is(err, vsphere.ErrHasSnapshots) {
				return Prepared{}, help.Errorf("snapshot-blocks-tracking", moref, 1)
			}
			return Prepared{}, help.Errorf("source-prepare-failed", moref, "switching on change tracking", err)
		}
		p.EnabledTracking = true
	}
	snap, err := s.vs.TakeSnapshot(ctx, moref, moveID)
	if err != nil {
		// Never read a disk that is in use: with no snapshot there is nothing to read from (spec 5.3).
		return p.undo(ctx, s, help.Errorf("source-prepare-failed", moref, "taking the move's snapshot", err))
	}
	p.Snapshot = snap
	return p, nil
}

// undo puts back what Prepare changed before it failed, and returns the failure.
func (p Prepared) undo(ctx context.Context, s *source, cause error) (Prepared, error) {
	if p.EnabledTracking {
		_ = s.setTracking(context.WithoutCancel(ctx), p.MoRef, false)
	}
	return Prepared{}, cause
}

func (s *source) setTracking(ctx context.Context, moref string, on bool) error {
	task, err := object.NewVirtualMachine(s.vc.Client(), types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}).
		Reconfigure(ctx, types.VirtualMachineConfigSpec{ChangeTrackingEnabled: types.NewBool(on)})
	if err == nil {
		err = task.Wait(ctx)
	}
	return err
}

func (s *source) InUse(ctx context.Context, p Prepared, diskKey int32) (vsphere.Changes, error) {
	ch, err := s.vs.ChangedAreas(ctx, p.Snapshot, nil, diskKey)
	if errors.Is(err, vsphere.ErrNotTracking) {
		d, _ := p.Snapshot.Disk(diskKey)
		return vsphere.Changes{
			Areas: []vsphere.Area{{Offset: 0, Length: d.CapacityBytes}}, Whole: true, Cause: CauseNotTracking,
			Reason: "vSphere has no change ID for the disk, so it cannot say which areas are in use",
		}, nil
	}
	return ch, err
}

func (s *source) DiskFile(ctx context.Context, p Prepared, diskKey int32) (nfc.DiskFile, error) {
	return s.vc.DiskAtSnapshot(ctx, p.MoRef, p.Snapshot.Moref, diskKey)
}

func (s *source) Tickets(moref string) nfc.TicketSource { return s.vc.Tickets(moref) }

func (s *source) Finish(ctx context.Context, p Prepared) error {
	if _, err := s.vs.RemoveMoveSnapshots(ctx, p.MoRef, p.MoveID); err != nil {
		return help.Errorf("source-finish-failed", p.MoRef, err)
	}
	if p.EnabledTracking {
		if err := s.setTracking(ctx, p.MoRef, false); err != nil {
			return help.Errorf("source-finish-failed", p.MoRef, err)
		}
	}
	return nil
}

func (s *source) PowerOn(ctx context.Context, moref string) error { return s.vs.PowerOn(ctx, moref) }

func (s *source) HostAddresses(ctx context.Context) (map[string]string, error) {
	return s.vs.HostAddresses(ctx)
}

func (s *source) Snapshot(ctx context.Context, p Prepared) (vsphere.MoveSnapshot, error) {
	snap, err := s.vs.TakeSnapshot(ctx, p.MoRef, p.MoveID)
	if err != nil {
		return vsphere.MoveSnapshot{}, help.Errorf("source-prepare-failed", p.MoRef, "taking the move's snapshot", err)
	}
	return snap, nil
}

func (s *source) Changes(ctx context.Context, cur vsphere.MoveSnapshot, prev *vsphere.MoveSnapshot, diskKey int32) (vsphere.Changes, error) {
	ch, err := s.vs.ChangedAreas(ctx, cur, prev, diskKey)
	if errors.Is(err, vsphere.ErrNotTracking) {
		d, _ := cur.Disk(diskKey)
		return vsphere.Changes{
			Areas: []vsphere.Area{{Offset: 0, Length: d.CapacityBytes}}, Whole: true, Cause: CauseNotTracking,
			Reason: "vSphere has no change ID for the disk, so it cannot say which areas changed",
		}, nil
	}
	return ch, err
}

func (s *source) DiskFileAt(ctx context.Context, moref string, snap vsphere.MoveSnapshot, diskKey int32) (nfc.DiskFile, error) {
	return s.vc.DiskAtSnapshot(ctx, moref, snap.Moref, diskKey)
}

func (s *source) RemoveSnapshot(ctx context.Context, snap vsphere.MoveSnapshot) error {
	return s.vs.RemoveSnapshot(ctx, snap.VM, snap.Moref, snap.MoveID)
}

func (s *source) Stop(ctx context.Context, moref string, wait time.Duration) (vsphere.StopMethod, error) {
	return s.vs.StopGuest(ctx, moref, wait)
}
