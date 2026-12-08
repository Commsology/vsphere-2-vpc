package vsphere_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

func (s *sim) tracking(vm *object.VirtualMachine) bool {
	truth := s.model.Map().Get(vm.Reference()).(*simulator.VirtualMachine)
	return truth.Config.ChangeTrackingEnabled != nil && *truth.Config.ChangeTrackingEnabled
}

// callsOn returns the methods called on the VM and on its snapshots, in order.
func (s *sim) callsOn(vm *object.VirtualMachine) []string {
	var out []string
	for _, c := range s.vmwareCBT.callLog() {
		name, ref, _ := strings.Cut(c, " ")
		if ref == vm.Reference().Value || strings.HasPrefix(ref, "snapshot-") {
			out = append(out, name)
		}
	}
	return out
}

func TestEnableChangeTrackingOnARunningVMCyclesASnapshotAfterSwitchingItOn(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	before := len(s.vmwareCBT.callLog())

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != vsphere.TrackingSwitchedOn {
		t.Errorf("result = %q, want %q", got, vsphere.TrackingSwitchedOn)
	}
	if !s.tracking(vm) {
		t.Fatal("VMware CBT is still off")
	}
	// VMware's documented rule: the setting takes effect at the next stun
	// and unstun, which a snapshot taken and removed after the change gives.
	s.vmwareCBT.mu.Lock()
	s.vmwareCBT.calls = s.vmwareCBT.calls[before:]
	s.vmwareCBT.mu.Unlock()
	var order []string
	for _, c := range s.callsOn(vm) {
		switch c {
		case "ReconfigVM_Task", "CreateSnapshot_Task", "RemoveSnapshot_Task":
			order = append(order, c)
		}
	}
	if strings.Join(order, ",") != "ReconfigVM_Task,CreateSnapshot_Task,RemoveSnapshot_Task" {
		t.Errorf("calls = %v, want reconfigure, then snapshot, then remove it", order)
	}
	if left := s.snapshotRefs(t, vm); len(left) != 0 {
		t.Errorf("snapshots left behind: %v", left)
	}
}

// Real vSphere shows a change ID only on a snapshot's disks. A running VM with
// tracking on and no snapshot reports none on its own disks, however recently a
// snapshot was cycled, so the check that tracking started must read the
// snapshot's disks, before the snapshot is removed. Found on the first real copy,
// 2026-10-18: every running VM was refused with "its disks still carry no change IDs".
func TestEnableChangeTrackingReadsTheSnapshotsDisksNotTheVMsOwn(t *testing.T) {
	s := newSim(t)
	s.vmwareCBT.mu.Lock()
	s.vmwareCBT.blankOnRemove = true
	s.vmwareCBT.mu.Unlock()
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatalf("a running VM whose tracking started was refused: %v", err)
	}
	if got != vsphere.TrackingSwitchedOn {
		t.Errorf("result = %q, want %q", got, vsphere.TrackingSwitchedOn)
	}
	if left := s.snapshotRefs(t, vm); len(left) != 0 {
		t.Errorf("snapshots left behind: %v", left)
	}
}

func TestEnableChangeTrackingRefusesAVMWithSnapshots(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	foreign := s.foreignSnapshot(t, vm, "nightly", "someone else's")
	before := len(s.vmwareCBT.callLog())

	_, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if !errors.Is(err, vsphere.ErrHasSnapshots) {
		t.Fatalf("err = %v, want ErrHasSnapshots", err)
	}
	if s.tracking(vm) {
		t.Error("VMware CBT was switched on anyway")
	}
	for _, c := range s.vmwareCBT.callLog()[before:] {
		if !strings.HasPrefix(c, "RetrieveProperties") && !strings.HasPrefix(c, "RetrievePropertiesEx") {
			t.Errorf("unexpected call %s", c)
		}
	}
	if _, ok := s.snapshotRefs(t, vm)[foreign.Value]; !ok {
		t.Error("the foreign snapshot is gone")
	}
}

func TestEnableChangeTrackingOnAStoppedVMTakesNoSnapshot(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.run(t)(vm.PowerOff(s.ctx))
	before := len(s.vmwareCBT.callLog())

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != vsphere.TrackingOnAtPowerOn || !s.tracking(vm) {
		t.Errorf("result = %q, tracking %v; want %q and on", got, s.tracking(vm), vsphere.TrackingOnAtPowerOn)
	}
	for _, c := range s.vmwareCBT.callLog()[before:] {
		if strings.Contains(c, "Snapshot") {
			t.Errorf("a stopped VM was snapshotted: %s", c)
		}
	}
}

// A switch-on that set the flag but never cycled a snapshot (a failure half
// way, or someone else's) is not "already on": the disks carry no change IDs.
func TestEnableChangeTrackingFinishesAHalfDoneSwitchOn(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.setVMwareCBT(t, vm, true)

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != vsphere.TrackingSwitchedOn {
		t.Errorf("result = %q, want %q: the disks had no change IDs", got, vsphere.TrackingSwitchedOn)
	}
	if left := s.snapshotRefs(t, vm); len(left) != 0 {
		t.Errorf("snapshots left behind: %v", left)
	}

	stopped := s.vm(t, "/DC0/vm/DC0_H0_VM1")
	s.run(t)(stopped.PowerOff(s.ctx))
	s.setVMwareCBT(t, stopped, true)
	got, err = s.src.EnableChangeTracking(s.ctx, stopped.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != vsphere.TrackingOnAtPowerOn {
		t.Errorf("stopped VM: result = %q, want %q", got, vsphere.TrackingOnAtPowerOn)
	}
}

func TestEnableChangeTrackingSaysSoWhenTrackingNeverStarts(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.vmwareCBT.mu.Lock()
	s.vmwareCBT.neverStarts[vm.Reference().Value] = true
	s.vmwareCBT.mu.Unlock()

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err == nil {
		t.Fatalf("result = %q with no error; the disks never got change IDs", got)
	}
	if left := s.snapshotRefs(t, vm); len(left) != 0 {
		t.Errorf("snapshots left behind: %v", left)
	}
}

func TestEnableChangeTrackingLeavesItAloneWhenAlreadyOn(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.setVMwareCBT(t, vm, true)
	// A snapshot taken and removed starts tracking, so the disks carry
	// change IDs.
	s.foreignSnapshot(t, vm, "cycle", "")
	s.run(t)(vm.RemoveAllSnapshot(s.ctx, nil))
	before := len(s.vmwareCBT.callLog())

	got, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != vsphere.TrackingAlreadyOn {
		t.Errorf("result = %q, want %q", got, vsphere.TrackingAlreadyOn)
	}
	for _, c := range s.vmwareCBT.callLog()[before:] {
		if strings.HasPrefix(c, "ReconfigVM") || strings.Contains(c, "Snapshot") {
			t.Errorf("unexpected call %s", c)
		}
	}
}

func TestEnableChangeTrackingRefusesABadMoveIDBeforeChangingAnything(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	for _, bad := range []string{"", "a b"} {
		if _, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, bad); err == nil {
			t.Errorf("move ID %q accepted", bad)
		}
	}
	if s.tracking(vm) {
		t.Error("tracking was switched on for a move with no valid ID")
	}
}

func TestEnableChangeTrackingRefusesOldHardware(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.model.Map().Get(vm.Reference()).(*simulator.VirtualMachine).Config.Version = "vmx-04"

	if _, err := s.src.EnableChangeTracking(s.ctx, vm.Reference().Value, "move-1"); err == nil {
		t.Fatal("hardware version 4 accepted; VMware CBT needs 7 or later")
	}
	if s.tracking(vm) {
		t.Error("VMware CBT was switched on anyway")
	}
}
