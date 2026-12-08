package vsphere_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

func TestTakeSnapshotTagsItAndRecordsEachDiskAsItWas(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.setVMwareCBT(t, vm, true)

	snap, err := s.src.TakeSnapshot(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.VM != vm.Reference().Value || snap.MoveID != "move-1" || snap.Moref == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
	truth := s.model.Map().Get(types.ManagedObjectReference{Type: "VirtualMachineSnapshot", Value: snap.Moref}).(*simulator.VirtualMachineSnapshot)
	var want []*types.VirtualDisk
	for _, d := range truth.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok {
			want = append(want, disk)
		}
	}
	if len(snap.Disks) != len(want) || len(want) == 0 {
		t.Fatalf("%d disks, want %d", len(snap.Disks), len(want))
	}
	for i, w := range want {
		b := w.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
		got := snap.Disks[i]
		if got.Key != w.Key || got.File != b.FileName || got.CapacityBytes != w.CapacityInBytes || got.ChangeID != b.ChangeId || got.ChangeID == "" {
			t.Errorf("disk %d = %+v, want key %d file %s size %d change ID %q", i, got, w.Key, b.FileName, w.CapacityInBytes, b.ChangeId)
		}
		ds := s.model.Map().Get(*b.Datastore).(*simulator.Datastore)
		if got.DatastoreType != ds.Summary.Type || got.DatastoreType == "" {
			t.Errorf("disk %d datastore type = %q, want %q", i, got.DatastoreType, ds.Summary.Type)
		}
	}

	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vms {
		if v.Moref != snap.VM {
			continue
		}
		if len(v.Snapshots) != 1 || v.Snapshots[0].Moref != snap.Moref || v.Snapshots[0].MoveID != "move-1" {
			t.Fatalf("inventory snapshots = %+v, want VVM's for move-1", v.Snapshots)
		}
		if !strings.Contains(v.Snapshots[0].Description, "VVM") {
			t.Errorf("description %q does not say VVM took it", v.Snapshots[0].Description)
		}
	}
}

func TestTakeSnapshotRefusesABadMoveID(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	for _, id := range []string{"", "has space", "a/b", "x\nvvm-move-id=y", strings.Repeat("a", 65)} {
		if _, err := s.src.TakeSnapshot(s.ctx, vm.Reference().Value, id); err == nil {
			t.Errorf("move ID %q accepted", id)
		}
	}
	if n := len(s.snapshotRefs(t, vm)); n != 0 {
		t.Errorf("%d snapshots taken for bad IDs", n)
	}
}

func TestRemoveSnapshotRemovesOnlyTheMovesOwn(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	other := s.vm(t, "/DC0/vm/DC0_H0_VM1")
	id := vm.Reference().Value

	foreign := s.foreignSnapshot(t, vm, "nightly", "backup product")
	lookalike := s.foreignSnapshot(t, vm, "vvm-move move-1 20260925T000000.000Z", "someone copied the name")
	tagOnly := s.foreignSnapshot(t, vm, "manual", "copied the tag\nvvm-move-id=move-1")
	otherMove, err := s.src.TakeSnapshot(s.ctx, id, "move-2")
	if err != nil {
		t.Fatal(err)
	}
	onOtherVM, err := s.src.TakeSnapshot(s.ctx, other.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}

	for name, ref := range map[string]string{
		"foreign": foreign.Value, "look-alike name": lookalike.Value, "tag only": tagOnly.Value,
		"another move's": otherMove.Moref,
	} {
		err := s.src.RemoveSnapshot(s.ctx, id, ref, "move-1")
		if !errors.Is(err, vsphere.ErrNotOurs) {
			t.Errorf("%s snapshot: err = %v, want ErrNotOurs", name, err)
		}
	}
	// The same move's snapshot, but of another VM, is not in this VM's tree.
	if err := s.src.RemoveSnapshot(s.ctx, id, onOtherVM.Moref, "move-1"); !errors.Is(err, vsphere.ErrNoSnapshot) {
		t.Errorf("another VM's snapshot: err = %v, want ErrNoSnapshot", err)
	}
	have := s.snapshotRefs(t, vm)
	for _, r := range []string{foreign.Value, lookalike.Value, tagOnly.Value, otherMove.Moref} {
		if _, ok := have[r]; !ok {
			t.Errorf("snapshot %s was removed", r)
		}
	}
	if _, ok := s.snapshotRefs(t, other)[onOtherVM.Moref]; !ok {
		t.Error("the other VM's snapshot was removed")
	}

	ours, err := s.src.TakeSnapshot(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.src.RemoveSnapshot(s.ctx, id, ours.Moref, "move-1"); err != nil {
		t.Fatal(err)
	}
	have = s.snapshotRefs(t, vm)
	if _, ok := have[ours.Moref]; ok {
		t.Error("the move's own snapshot is still there")
	}
	if len(have) != 4 {
		t.Errorf("snapshots left = %v, want the four that are not this move's", have)
	}
}

// Every snapshot VVM did not take has an empty move ID, so an empty or
// malformed move ID must never match anything.
func TestRemoveRefusesAnEmptyOrMalformedMoveID(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	id := vm.Reference().Value
	foreign := s.foreignSnapshot(t, vm, "customer's own", "before the upgrade")

	for _, bad := range []string{"", "has space", "x\ny"} {
		if err := s.src.RemoveSnapshot(s.ctx, id, foreign.Value, bad); err == nil {
			t.Errorf("RemoveSnapshot with move ID %q removed the customer's snapshot", bad)
		}
		if removed, err := s.src.RemoveMoveSnapshots(s.ctx, id, bad); err == nil || len(removed) != 0 {
			t.Errorf("RemoveMoveSnapshots with move ID %q: removed %v, err %v", bad, removed, err)
		}
		if _, err := s.src.EnableChangeTracking(s.ctx, id, bad); err == nil {
			t.Errorf("EnableChangeTracking with move ID %q accepted", bad)
		}
	}
	if _, ok := s.snapshotRefs(t, vm)[foreign.Value]; !ok {
		t.Fatal("the customer's snapshot was removed")
	}
}

// A snapshot whose name carries one move ID and whose tag carries another
// belongs to neither move.
func TestASnapshotWhoseNameAndTagDisagreeIsNobodys(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	id := vm.Reference().Value
	mixed := s.foreignSnapshot(t, vm, "vvm-move move-1 20260925T000000.000Z", "edited by hand\nvvm-move-id=move-2")

	for _, move := range []string{"move-1", "move-2"} {
		if err := s.src.RemoveSnapshot(s.ctx, id, mixed.Value, move); !errors.Is(err, vsphere.ErrNotOurs) {
			t.Errorf("as %s: err = %v, want ErrNotOurs", move, err)
		}
		if removed, err := s.src.RemoveMoveSnapshots(s.ctx, id, move); err != nil || len(removed) != 0 {
			t.Errorf("RemoveMoveSnapshots as %s: removed %v, err %v", move, removed, err)
		}
	}
	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vms {
		for _, sn := range v.Snapshots {
			if sn.Moref == mixed.Value && sn.MoveID != "" {
				t.Errorf("inventory says move %q took it", sn.MoveID)
			}
		}
	}
	if _, ok := s.snapshotRefs(t, vm)[mixed.Value]; !ok {
		t.Fatal("the snapshot was removed")
	}
}

func TestRemoveSnapshotKeepsAForeignChild(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	id := vm.Reference().Value
	ours, err := s.src.TakeSnapshot(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	child := s.foreignSnapshot(t, vm, "taken after VVM's", "someone else's")

	if err := s.src.RemoveSnapshot(s.ctx, id, ours.Moref, "move-1"); err != nil {
		t.Fatal(err)
	}
	have := s.snapshotRefs(t, vm)
	if _, ok := have[child.Value]; !ok || len(have) != 1 {
		t.Fatalf("snapshots left = %v, want only the foreign child %s", have, child.Value)
	}
}

func TestRemoveSnapshotSaysWhenItIsGone(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	id := vm.Reference().Value
	ours, err := s.src.TakeSnapshot(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.src.RemoveSnapshot(s.ctx, id, ours.Moref, "move-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.src.RemoveSnapshot(s.ctx, id, ours.Moref, "move-1"); !errors.Is(err, vsphere.ErrNoSnapshot) {
		t.Fatalf("second remove: err = %v, want ErrNoSnapshot", err)
	}
}

func TestRemoveMoveSnapshotsLeavesEveryoneElses(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	id := vm.Reference().Value
	a, err := s.src.TakeSnapshot(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	foreign := s.foreignSnapshot(t, vm, "vvm-move move-1 lookalike", "no tag")
	b, err := s.src.TakeSnapshot(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	otherMove, err := s.src.TakeSnapshot(s.ctx, id, "move-2")
	if err != nil {
		t.Fatal(err)
	}

	removed, err := s.src.RemoveMoveSnapshots(s.ctx, id, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 || !(removed[0] == a.Moref && removed[1] == b.Moref || removed[0] == b.Moref && removed[1] == a.Moref) {
		t.Errorf("removed = %v, want %s and %s", removed, a.Moref, b.Moref)
	}
	have := s.snapshotRefs(t, vm)
	if _, ok := have[foreign.Value]; !ok {
		t.Error("the look-alike foreign snapshot was removed")
	}
	if _, ok := have[otherMove.Moref]; !ok {
		t.Error("another move's snapshot was removed")
	}
	if len(have) != 2 {
		t.Errorf("snapshots left = %v, want 2", have)
	}
}
