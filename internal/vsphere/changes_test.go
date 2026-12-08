package vsphere_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

const kib, mib = int64(1024), int64(1024 * 1024)

// trackedVM returns a running VM with VMware CBT on and two disks.
func (s *sim) trackedVM(t *testing.T) *object.VirtualMachine {
	t.Helper()
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	devices, err := vm.Device(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := devices.SelectByType((*types.VirtualDisk)(nil))[0].(*types.VirtualDisk)
	ctrl, err := devices.FindDiskController("")
	if err != nil {
		t.Fatal(err)
	}
	ds := first.Backing.(*types.VirtualDiskFlatVer2BackingInfo).Datastore
	disk := devices.CreateDisk(ctrl, *ds, "")
	disk.CapacityInKB = 64 * 1024
	disk.CapacityInBytes = 64 * mib
	if err := vm.AddDevice(s.ctx, disk); err != nil {
		t.Fatal(err)
	}
	s.setVMwareCBT(t, vm, true)
	return vm
}

func (s *sim) take(t *testing.T, vm *object.VirtualMachine) vsphere.MoveSnapshot {
	t.Helper()
	snap, err := s.src.TakeSnapshot(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Disks) != 2 {
		t.Fatalf("snapshot has %d disks, want 2", len(snap.Disks))
	}
	return snap
}

func page(start, length int64, areas ...vsphere.Area) types.DiskChangeInfo {
	p := types.DiskChangeInfo{StartOffset: start, Length: length}
	for _, a := range areas {
		p.ChangedArea = append(p.ChangedArea, types.DiskChangeExtent{Start: a.Offset, Length: a.Length})
	}
	return p
}

func TestFirstCopyReadsTheInUseAreasExactlyAsReportedAcrossPages(t *testing.T) {
	s := newSim(t)
	vm := s.trackedVM(t)
	snap := s.take(t, vm)
	d := snap.Disks[1]
	size := d.CapacityBytes
	// Two pages. Areas touch each other, and each must come back as its own
	// area, in vSphere's order.
	want := []vsphere.Area{{0, 64 * kib}, {64 * kib, 64 * kib}, {mib, 4 * kib}, {size / 2, 128 * kib}, {size - 64*kib, 64 * kib}}
	s.vmwareCBT.script(d.ChangeID, d.Key, "*",
		page(0, size/2, want[0], want[1], want[2]),
		page(size/2, size/2, want[3], want[4]))

	got, err := s.src.ChangedAreas(s.ctx, snap, nil, d.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Areas, want) || got.Whole {
		t.Fatalf("areas = %v whole=%v, want %v", got.Areas, got.Whole, want)
	}
	q := s.vmwareCBT.queryLog()
	if len(q) != 2 || q[0].StartOffset != 0 || q[1].StartOffset != size/2 {
		t.Fatalf("queries = %+v, want from 0 then from %d", q, size/2)
	}
	for _, x := range q {
		if x.ChangeId != "*" || x.DeviceKey != d.Key || x.Snapshot == nil || x.Snapshot.Value != snap.Moref || x.This.Value != snap.VM {
			t.Errorf("query = %+v, want * for disk %d at snapshot %s", x, d.Key, snap.Moref)
		}
	}
}

// On NFS, vSphere answers "*" with one area covering the disk.
// The same answer on VMFS means every area really is in use (a thick disk),
// and the reason must not blame NFS.
func TestAWholeDiskAnswerToStarSaysWhichDatastoreKindGaveIt(t *testing.T) {
	for dsType, want := range map[string]vsphere.WholeCause{
		"NFS":   vsphere.WholeNFS,
		"NFS41": vsphere.WholeNFS,
		"VMFS":  vsphere.WholeAllInUse,
		"vsan":  vsphere.WholeAllInUse,
	} {
		t.Run(dsType, func(t *testing.T) {
			s := newSim(t)
			vm := s.trackedVM(t)
			snap := s.take(t, vm)
			snap.Disks[0].DatastoreType = dsType
			d := snap.Disks[0]
			s.vmwareCBT.script(d.ChangeID, d.Key, "*", page(0, d.CapacityBytes, vsphere.Area{Offset: 0, Length: d.CapacityBytes}))

			got, err := s.src.ChangedAreas(s.ctx, snap, nil, d.Key)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Whole || got.Cause != want || !reflect.DeepEqual(got.Areas, []vsphere.Area{{0, d.CapacityBytes}}) {
				t.Fatalf("got %+v, want the whole disk, cause %q", got, want)
			}
			if mentions := strings.Contains(got.Reason, "NFS"); mentions != (want == vsphere.WholeNFS) {
				t.Errorf("reason %q on %s", got.Reason, dsType)
			}
		})
	}
}

func TestRepeatCopyAsksFromThePreviousSnapshotsChangeIDForThatDisk(t *testing.T) {
	s := newSim(t)
	vm := s.trackedVM(t)
	prev := s.take(t, vm)
	cur := s.take(t, vm)
	for _, d := range cur.Disks {
		p, _ := prev.Disk(d.Key)
		if p.ChangeID == d.ChangeID {
			t.Fatalf("disk %d change ID did not move between snapshots: %s", d.Key, d.ChangeID)
		}
		s.vmwareCBT.script(d.ChangeID, d.Key, p.ChangeID, page(0, d.CapacityBytes, vsphere.Area{Offset: 4 * kib, Length: 4 * kib}, vsphere.Area{Offset: 8 * kib, Length: 4 * kib}))
	}

	for _, d := range cur.Disks {
		got, err := s.src.ChangedAreas(s.ctx, cur, &prev, d.Key)
		if err != nil {
			t.Fatalf("disk %d: %v", d.Key, err)
		}
		if want := []vsphere.Area{{4 * kib, 4 * kib}, {8 * kib, 4 * kib}}; !reflect.DeepEqual(got.Areas, want) || got.Whole {
			t.Errorf("disk %d: areas = %v whole=%v, want %v", d.Key, got.Areas, got.Whole, want)
		}
	}
	for _, q := range s.vmwareCBT.queryLog() {
		p, _ := prev.Disk(q.DeviceKey)
		if q.ChangeId != p.ChangeID || q.Snapshot.Value != cur.Moref {
			t.Errorf("disk %d asked since %q at %s, want since %q at %s", q.DeviceKey, q.ChangeId, q.Snapshot.Value, p.ChangeID, cur.Moref)
		}
	}
}

func TestAChangeIDIsNeverReusedOrTakenOutOfOrder(t *testing.T) {
	s := newSim(t)
	vm := s.trackedVM(t)
	prev := s.take(t, vm)
	cur := s.take(t, vm)
	key := cur.Disks[0].Key

	if _, err := s.src.ChangedAreas(s.ctx, cur, &cur, key); !errors.Is(err, vsphere.ErrChangeIDReused) {
		t.Errorf("same snapshot twice: err = %v, want ErrChangeIDReused", err)
	}
	same := cur
	same.Moref = prev.Moref
	if _, err := s.src.ChangedAreas(s.ctx, cur, &same, key); !errors.Is(err, vsphere.ErrChangeIDReused) {
		t.Errorf("same change ID from another record: err = %v, want ErrChangeIDReused", err)
	}
	if _, err := s.src.ChangedAreas(s.ctx, prev, &cur, key); !errors.Is(err, vsphere.ErrChangeIDOrder) {
		t.Errorf("snapshots swapped: err = %v, want ErrChangeIDOrder", err)
	}
	otherVM := prev
	otherVM.VM = "vm-other"
	if _, err := s.src.ChangedAreas(s.ctx, cur, &otherVM, key); err == nil {
		t.Error("a previous snapshot of another VM was accepted")
	}
	if q := s.vmwareCBT.queryLog(); len(q) != 0 {
		t.Errorf("vSphere was asked %d times; a bad change ID must be refused before asking", len(q))
	}
}

func TestAResetOrResizeMakesAWholeCopy(t *testing.T) {
	s := newSim(t)
	vm := s.trackedVM(t)
	prev := s.take(t, vm)
	cur := s.take(t, vm)
	key := cur.Disks[0].Key

	grown := prev
	grown.Disks = append([]vsphere.SnapshotDisk(nil), prev.Disks...)
	grown.Disks[0].CapacityBytes -= mib
	got, err := s.src.ChangedAreas(s.ctx, cur, &grown, key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Whole || got.Cause != vsphere.WholeResize || !strings.Contains(got.Reason, "size") || !reflect.DeepEqual(got.Areas, []vsphere.Area{{0, cur.Disks[0].CapacityBytes}}) {
		t.Errorf("after a resize: %+v, want the whole disk because its size changed", got)
	}

	noDisk := prev
	noDisk.Disks = prev.Disks[1:]
	got, err = s.src.ChangedAreas(s.ctx, cur, &noDisk, key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Whole || got.Cause != vsphere.WholeNewDisk {
		t.Errorf("a disk the last copy did not have: %+v, want the whole disk, cause %q", got, vsphere.WholeNewDisk)
	}

	untracked := prev
	untracked.Disks = append([]vsphere.SnapshotDisk(nil), prev.Disks...)
	untracked.Disks[0].ChangeID = ""
	got, err = s.src.ChangedAreas(s.ctx, cur, &untracked, key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Whole || got.Cause != vsphere.WholeNotTrackedBefore {
		t.Errorf("a disk the last copy had no change ID for: %+v, want cause %q", got, vsphere.WholeNotTrackedBefore)
	}

	s.vmwareCBT.reset(vm.Reference())
	after := s.take(t, vm)
	got, err = s.src.ChangedAreas(s.ctx, after, &cur, key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Whole || got.Cause != vsphere.WholeReset || !strings.Contains(got.Reason, "reset") {
		t.Errorf("after a reset: %+v, want the whole disk because tracking was reset", got)
	}
	if q := s.vmwareCBT.queryLog(); len(q) != 0 {
		t.Errorf("vSphere was asked %d times; a whole copy needs no answer", len(q))
	}
}

func TestChangedAreasRefusesADiskWithNoChangeID(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	snap, err := s.src.TakeSnapshot(s.ctx, vm.Reference().Value, "move-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.src.ChangedAreas(s.ctx, snap, nil, snap.Disks[0].Key); !errors.Is(err, vsphere.ErrNotTracking) {
		t.Fatalf("err = %v, want ErrNotTracking", err)
	}
	if _, err := s.src.ChangedAreas(s.ctx, snap, nil, 9999); err == nil {
		t.Fatal("a disk the snapshot does not hold was accepted")
	}
}

func TestChangedAreasRefusesAnAnswerItCannotTrust(t *testing.T) {
	cases := map[string]func(size int64) []types.DiskChangeInfo{
		"areas out of order": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, size, vsphere.Area{Offset: mib, Length: kib}, vsphere.Area{Offset: 0, Length: kib})}
		},
		"areas overlap": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, size, vsphere.Area{Offset: 0, Length: 8 * kib}, vsphere.Area{Offset: 4 * kib, Length: 8 * kib})}
		},
		"second page repeats the first": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{
				page(0, size/2, vsphere.Area{Offset: 0, Length: kib}),
				page(size/2, size/2, vsphere.Area{Offset: 0, Length: kib}),
			}
		},
		"area outside the page": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{
				page(0, size/2, vsphere.Area{Offset: size / 2, Length: kib}),
				page(size/2, size/2),
			}
		},
		"area past the end of the disk": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, size, vsphere.Area{Offset: size - kib, Length: 2 * kib})}
		},
		"empty area": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, size, vsphere.Area{Offset: kib, Length: 0})}
		},
		"page makes no progress": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, 0)}
		},
		"page skips part of the disk": func(size int64) []types.DiskChangeInfo {
			return []types.DiskChangeInfo{page(0, size/4)}
		},
	}
	for name, pages := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			vm := s.trackedVM(t)
			snap := s.take(t, vm)
			d := snap.Disks[1]
			ps := pages(d.CapacityBytes)
			s.vmwareCBT.script(d.ChangeID, d.Key, "*", ps...)
			// The skip case: asked from a quarter of the way, vSphere answers
			// from half way, leaving a quarter of the disk undescribed.
			if name == "page skips part of the disk" {
				s.vmwareCBT.scriptAt(d.ChangeID, d.Key, "*", d.CapacityBytes/4, page(d.CapacityBytes/2, d.CapacityBytes/2))
			}
			if got, err := s.src.ChangedAreas(s.ctx, snap, nil, d.Key); err == nil {
				t.Fatalf("accepted %+v", got)
			}
		})
	}
}
