package vsphere

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// A snapshot VVM takes carries two marks, and VVM counts a snapshot as its
// own only when both are there: a name starting with namePrefix, and a
// description whose last line is tagPrefix followed by the move's ID.
const (
	namePrefix = "vvm-move "
	tagPrefix  = "vvm-move-id="
)

var (
	// ErrNotOurs means a snapshot was not taken by this move, so VVM will not
	// remove it.
	ErrNotOurs = errors.New("vsphere: the snapshot was not taken by this move")
	// ErrNoSnapshot means the VM has no snapshot with that moref.
	ErrNoSnapshot = errors.New("vsphere: the VM has no such snapshot")
)

// MoveSnapshot is a snapshot a move took, and each disk as it was in it.
type MoveSnapshot struct {
	VM     string
	Moref  string
	Name   string
	MoveID string
	Disks  []SnapshotDisk
}

// SnapshotDisk is one disk as a snapshot holds it.
type SnapshotDisk struct {
	Key           int32
	File          string // the file NFC opens to read the disk as it was
	CapacityBytes int64
	DatastoreType string // NFS, NFS41, VMFS, vsan, ...
	ChangeID      string // the disk's VMware CBT change ID at this snapshot
}

// Disk returns the disk with key, and whether the snapshot holds one.
func (m MoveSnapshot) Disk(key int32) (SnapshotDisk, bool) {
	for _, d := range m.Disks {
		if d.Key == key {
			return d, true
		}
	}
	return SnapshotDisk{}, false
}

func vmRef(vm string) types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: "VirtualMachine", Value: vm}
}

func snapRef(s string) types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: "VirtualMachineSnapshot", Value: s}
}

// TakeSnapshot takes a snapshot of vm (a moref) for the move moveID, without
// memory and without quiescing the guest, and names and describes it so that
// VVM can later tell it from every snapshot it did not take. It returns each
// disk as the snapshot holds it, read from the snapshot's own device list.
func (c *Client) TakeSnapshot(ctx context.Context, vm, moveID string) (MoveSnapshot, error) {
	if err := validMoveID(moveID); err != nil {
		return MoveSnapshot{}, err
	}
	name := namePrefix + moveID + " " + time.Now().UTC().Format("20060102T150405.000Z")
	desc := "Taken by VVM to copy this VM's disks for a move. VVM removes it when the copy is done.\n" + tagPrefix + moveID
	task, err := object.NewVirtualMachine(c.c, vmRef(vm)).CreateSnapshot(ctx, name, desc, false, false)
	if err != nil {
		return MoveSnapshot{}, fmt.Errorf("vsphere: snapshot %s: %w", vm, err)
	}
	info, err := task.WaitForResult(ctx, nil)
	if err != nil {
		return MoveSnapshot{}, fmt.Errorf("vsphere: snapshot %s: %w", vm, err)
	}
	ref, ok := info.Result.(types.ManagedObjectReference)
	if !ok {
		return MoveSnapshot{}, fmt.Errorf("vsphere: snapshot %s: vCenter returned %T, not a snapshot", vm, info.Result)
	}
	disks, err := c.snapshotDisks(ctx, vm, ref)
	if err != nil {
		return MoveSnapshot{}, err
	}
	return MoveSnapshot{VM: vm, Moref: ref.Value, Name: name, MoveID: moveID, Disks: disks}, nil
}

// snapshotDisks reads each disk from the snapshot's own device list, because
// the VM's list names the file the VM writes to now.
func (c *Client) snapshotDisks(ctx context.Context, vm string, ref types.ManagedObjectReference) ([]SnapshotDisk, error) {
	var s mo.VirtualMachineSnapshot
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, ref, []string{"vm", "config.hardware.device"}, &s); err != nil {
		return nil, fmt.Errorf("vsphere: read snapshot %s: %w", ref.Value, err)
	}
	if s.Vm.Value != vm {
		return nil, fmt.Errorf("vsphere: snapshot %s belongs to %s, not %s", ref.Value, s.Vm.Value, vm)
	}
	names, err := c.names(ctx, []mo.VirtualMachine{{Config: &s.Config}})
	if err != nil {
		return nil, err
	}
	var out []SnapshotDisk
	for _, d := range s.Config.Hardware.Device {
		disk, ok := d.(*types.VirtualDisk)
		if !ok {
			continue
		}
		sd := SnapshotDisk{Key: disk.Key, CapacityBytes: disk.CapacityInBytes}
		if sd.CapacityBytes == 0 {
			sd.CapacityBytes = disk.CapacityInKB * 1024
		}
		if fb, ok := disk.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
			f := fb.GetVirtualDeviceFileBackingInfo()
			sd.File = f.FileName
			if f.Datastore != nil {
				sd.DatastoreType = names[*f.Datastore].kind
			}
		}
		sd.ChangeID = changeIDOf(disk.Backing)
		out = append(out, sd)
	}
	return out, nil
}

// changeIDOf returns a disk backing's VMware CBT change ID, or "".
func changeIDOf(b types.BaseVirtualDeviceBackingInfo) string {
	switch b := b.(type) {
	case *types.VirtualDiskFlatVer2BackingInfo:
		return b.ChangeId
	case *types.VirtualDiskSparseVer2BackingInfo:
		return b.ChangeId
	case *types.VirtualDiskSeSparseBackingInfo:
		return b.ChangeId
	case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
		return b.ChangeId
	}
	return ""
}

// snapshots lists every snapshot in the VM's tree.
func (c *Client) snapshots(ctx context.Context, vm string) ([]Snapshot, error) {
	var m mo.VirtualMachine
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, vmRef(vm), []string{"snapshot"}, &m); err != nil {
		return nil, fmt.Errorf("vsphere: read snapshots of %s: %w", vm, err)
	}
	if m.Snapshot == nil {
		return nil, nil
	}
	return flatten(m.Snapshot.RootSnapshotList, nil), nil
}

// RemoveSnapshot removes one snapshot of vm, and only if the move moveID
// took it. Snapshots below it stay: whoever took them still has them.
func (c *Client) RemoveSnapshot(ctx context.Context, vm, snapshot, moveID string) error {
	// Every snapshot VVM did not take has an empty move ID, so an empty ID
	// would match all of them.
	if err := validMoveID(moveID); err != nil {
		return err
	}
	all, err := c.snapshots(ctx, vm)
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.Moref != snapshot {
			continue
		}
		if s.MoveID != moveID {
			return fmt.Errorf("%w: %s (%q) on %s", ErrNotOurs, s.Moref, s.Name, vm)
		}
		return c.remove(ctx, vm, s.Moref)
	}
	return fmt.Errorf("%w: %s on %s", ErrNoSnapshot, snapshot, vm)
}

// RemoveMoveSnapshots removes every snapshot of vm that the move moveID
// took, and returns their morefs. It is how a move tidies up after a stop it
// did not plan.
func (c *Client) RemoveMoveSnapshots(ctx context.Context, vm, moveID string) ([]string, error) {
	if err := validMoveID(moveID); err != nil {
		return nil, err
	}
	all, err := c.snapshots(ctx, vm)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, s := range all {
		if s.MoveID != moveID {
			continue
		}
		if err := c.remove(ctx, vm, s.Moref); err != nil {
			return removed, err
		}
		removed = append(removed, s.Moref)
	}
	return removed, nil
}

// remove deletes one snapshot and merges its changes into the disk below.
// It never removes the snapshot's children.
func (c *Client) remove(ctx context.Context, vm, snapshot string) error {
	res, err := methods.RemoveSnapshot_Task(ctx, c.c, &types.RemoveSnapshot_Task{
		This:           snapRef(snapshot),
		RemoveChildren: false,
		Consolidate:    types.NewBool(true),
	})
	if err != nil {
		return fmt.Errorf("vsphere: remove snapshot %s of %s: %w", snapshot, vm, err)
	}
	if err := object.NewTask(c.c, res.Returnval).Wait(ctx); err != nil {
		return fmt.Errorf("vsphere: remove snapshot %s of %s: %w", snapshot, vm, err)
	}
	return nil
}

// moveIDOf returns the move that took a snapshot, or "" when VVM did not.
func moveIDOf(name, description string) string {
	if !strings.HasPrefix(name, namePrefix) {
		return ""
	}
	lines := strings.Split(description, "\n")
	last := lines[len(lines)-1]
	id, ok := strings.CutPrefix(last, tagPrefix)
	if !ok || validMoveID(id) != nil {
		return ""
	}
	if !strings.HasPrefix(name, namePrefix+id+" ") {
		return ""
	}
	return id
}

// validMoveID accepts 1 to 64 letters, digits and hyphens, so that an ID can
// sit inside a snapshot's name and never be mistaken for another.
func validMoveID(id string) error {
	if id == "" || len(id) > 64 {
		return fmt.Errorf("vsphere: move ID %q must be 1 to 64 characters", id)
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return fmt.Errorf("vsphere: move ID %q may hold only letters, digits and hyphens", id)
		}
	}
	return nil
}
