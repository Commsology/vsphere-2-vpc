package guestcompare

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

type fakeTracker struct {
	marked    map[uint64]bool
	untrusted []uint8
}

func (f *fakeTracker) Marked(_ uint8, block uint64) bool { return f.marked[block] }
func (f *fakeTracker) MarkUntrusted(disk uint8)          { f.untrusted = append(f.untrusted, disk) }

func change(src []byte, blocks ...int) []byte {
	out := append([]byte(nil), src...)
	for _, blk := range blocks {
		for i := blk * B; i < (blk+1)*B; i++ {
			out[i] ^= 0x33
		}
	}
	return out
}

func TestDifferencesTheTrackerMarkedLeaveItTrusted(t *testing.T) {
	src := pattern(6 * B)
	l, _ := copied(t, src)
	tr := &fakeTracker{marked: map[uint64]bool{1: true, 4: true}}
	res := run(t, l, change(src, 1, 4), Options{Tracker: tr})
	if res.Differing != 2 || res.UnmarkedCount != 0 || res.Untrusted || len(tr.untrusted) != 0 {
		t.Fatalf("%+v %v", res, tr.untrusted)
	}
}

func TestOneUnmarkedDifferenceMarksTheTrackerUntrustedOnceAndStillRepairsTheBlock(t *testing.T) {
	src := pattern(6 * B)
	l, dev := copied(t, src)
	tr := &fakeTracker{marked: map[uint64]bool{1: true}}
	changed := change(src, 1, 3, 5)
	res := run(t, l, changed, Options{Tracker: tr})
	if res.UnmarkedCount != 2 || !res.Untrusted || len(res.Unmarked) != 2 || res.Unmarked[0] != 3 || res.Unmarked[1] != 5 {
		t.Fatalf("%+v", res)
	}
	if len(tr.untrusted) != 1 || tr.untrusted[0] != 0 {
		t.Fatalf("untrusted calls %v", tr.untrusted)
	}
	if string(dev.b) != string(changed) {
		t.Fatal("the compare must still send the differing blocks")
	}
}

func TestOnlyWrittenRegionsCountInTheSelfCheck(t *testing.T) {
	src := pattern(6 * B)
	l, _ := copied(t, src)
	tr := &fakeTracker{}
	// Block 2 differs outside any written region (a sector never written on a RAID 1 disk reads differently each time).
	res := run(t, l, change(src, 2), Options{Tracker: tr, Written: []guestcopy.Extent{{Offset: 0, Length: 2 * B}, {Offset: 4 * B, Length: 2 * B}}})
	if res.Differing != 1 || res.UnmarkedCount != 0 || res.Untrusted {
		t.Fatalf("%+v", res)
	}
	l, _ = copied(t, src)
	res = run(t, l, change(src, 2), Options{Tracker: tr, Written: []guestcopy.Extent{{Offset: 2 * B, Length: B}}})
	if res.UnmarkedCount != 1 || !res.Untrusted {
		t.Fatalf("a difference inside a written region must count: %+v", res)
	}
}

func TestWithoutATrackerNothingIsChecked(t *testing.T) {
	src := pattern(3 * B)
	l, _ := copied(t, src)
	res := run(t, l, change(src, 1), Options{})
	if res.UnmarkedCount != 0 || res.Untrusted {
		t.Fatalf("%+v", res)
	}
}

func TestOnlyTheFirstUnmarkedBlocksAreListed(t *testing.T) {
	src := pattern(40 * B)
	l, _ := copied(t, src)
	all := make([]int, 40)
	for i := range all {
		all[i] = i
	}
	res := run(t, l, change(src, all...), Options{Tracker: &fakeTracker{}})
	if res.UnmarkedCount != 40 || len(res.Unmarked) != MaxListed {
		t.Fatalf("count %d listed %d", res.UnmarkedCount, len(res.Unmarked))
	}
}
