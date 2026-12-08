package vsphere

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// Tracking says what EnableChangeTracking did.
type Tracking string

const (
	// TrackingAlreadyOn: it was on, and nothing was changed.
	TrackingAlreadyOn Tracking = "already-on"
	// TrackingSwitchedOn: it was switched on and is working now.
	TrackingSwitchedOn Tracking = "switched-on"
	// TrackingOnAtPowerOn: it was switched on and starts when the VM next
	// powers on or resumes.
	TrackingOnAtPowerOn Tracking = "on-at-power-on"
)

// ErrHasSnapshots means the VM has snapshots, so VVM will not switch change
// tracking on.
var ErrHasSnapshots = errors.New("vsphere: the VM has snapshots")

// MinChangeTrackingHardware is the first virtual hardware version with VMware CBT.
const MinChangeTrackingHardware = 7

// EnableChangeTracking switches on VMware CBT for vm,
// and makes it take effect.
//
// It refuses when the VM has any snapshot, because Broadcom documents that
// VMware CBT switched on while snapshots exist can report wrong areas with no
// error. The setting takes effect only at the VM's
// next stun and unstun, so on a running VM it then takes a snapshot for the
// move moveID and removes it, as VMware documents; a stopped or suspended VM
// starts tracking when it next runs.
func (c *Client) EnableChangeTracking(ctx context.Context, vm, moveID string) (Tracking, error) {
	if err := validMoveID(moveID); err != nil {
		return "", err
	}
	m, err := c.trackingState(ctx, vm)
	if err != nil {
		return "", err
	}
	flag := on(m.Config.ChangeTrackingEnabled)
	if flag && everyDiskHasChangeID(m.Config.Hardware.Device) {
		return TrackingAlreadyOn, nil
	}
	if n, err := ParseHardwareVersion(m.Config.Version); err != nil {
		return "", fmt.Errorf("vsphere: %s: %w", vm, err)
	} else if n < MinChangeTrackingHardware {
		return "", fmt.Errorf("vsphere: %s has hardware version %d; VMware CBT needs %d or later", vm, n, MinChangeTrackingHardware)
	}
	if m.Snapshot != nil && len(m.Snapshot.RootSnapshotList) > 0 {
		return "", fmt.Errorf("%w: %s; VMware CBT is switched on only when a VM has none", ErrHasSnapshots, vm)
	}

	if !flag {
		task, err := object.NewVirtualMachine(c.c, vmRef(vm)).Reconfigure(ctx, types.VirtualMachineConfigSpec{ChangeTrackingEnabled: types.NewBool(true)})
		if err == nil {
			err = task.Wait(ctx)
		}
		if err != nil {
			return "", fmt.Errorf("vsphere: switch on VMware CBT for %s: %w", vm, err)
		}
		after, err := c.trackingState(ctx, vm)
		if err != nil {
			return "", err
		}
		if !on(after.Config.ChangeTrackingEnabled) {
			return "", fmt.Errorf("vsphere: %s accepted the change but VMware CBT is still off", vm)
		}
	}

	if m.Runtime.PowerState != types.VirtualMachinePowerStatePoweredOn {
		return TrackingOnAtPowerOn, nil
	}
	snap, err := c.TakeSnapshot(ctx, vm, moveID)
	if err != nil {
		return "", fmt.Errorf("vsphere: start VMware CBT on %s: %w", vm, err)
	}
	// vSphere shows a change ID on a snapshot's disks and not on the VM's own: a
	// running VM with tracking on and no snapshot reports none, before a snapshot
	// and after one is removed (read on a real vCenter, 2026-10-18). So tracking is
	// read from the snapshot, before it is removed.
	devices, readErr := c.snapshotDevices(ctx, snap.Moref)
	if err := c.RemoveSnapshot(ctx, vm, snap.Moref, moveID); err != nil {
		return "", fmt.Errorf("vsphere: start VMware CBT on %s: %w", vm, err)
	}
	if readErr != nil {
		return "", readErr
	}
	after, err := c.trackingState(ctx, vm)
	if err != nil {
		return "", err
	}
	if !on(after.Config.ChangeTrackingEnabled) || !everyDiskHasChangeID(devices) {
		return "", fmt.Errorf("vsphere: VMware CBT is on for %s, but after a snapshot its disks still carry no change IDs", vm)
	}
	return TrackingSwitchedOn, nil
}

// snapshotDevices is the device list a snapshot holds: the disks as they were.
func (c *Client) snapshotDevices(ctx context.Context, snapshot string) ([]types.BaseVirtualDevice, error) {
	var s mo.VirtualMachineSnapshot
	ref := types.ManagedObjectReference{Type: "VirtualMachineSnapshot", Value: snapshot}
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, ref, []string{"config.hardware.device"}, &s); err != nil {
		return nil, fmt.Errorf("vsphere: read snapshot %s: %w", snapshot, err)
	}
	return s.Config.Hardware.Device, nil
}

func (c *Client) trackingState(ctx context.Context, vm string) (mo.VirtualMachine, error) {
	var m mo.VirtualMachine
	props := []string{"config.changeTrackingEnabled", "config.version", "config.hardware.device", "runtime.powerState", "snapshot"}
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, vmRef(vm), props, &m); err != nil {
		return m, fmt.Errorf("vsphere: read %s: %w", vm, err)
	}
	if m.Config == nil {
		return m, fmt.Errorf("vsphere: %s has no configuration", vm)
	}
	return m, nil
}

// everyDiskHasChangeID says whether VMware CBT is working on every disk it
// can track. vSphere gives a disk a change ID only once tracking has
// started, so the flag alone does not show it.
func everyDiskHasChangeID(devices []types.BaseVirtualDevice) bool {
	for _, d := range devices {
		disk, ok := d.(*types.VirtualDisk)
		if !ok || toDisk(disk, nil).Blocker != "" {
			continue
		}
		if changeIDOf(disk.Backing) == "" {
			return false
		}
	}
	return true
}

func on(b *bool) bool { return b != nil && *b }

// ParseHardwareVersion reads "vmx-19" as 19.
func ParseHardwareVersion(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(v, "vmx-"))
	if err != nil || !strings.HasPrefix(v, "vmx-") {
		return 0, fmt.Errorf("hardware version %q is not vmx-<number>", v)
	}
	return n, nil
}
