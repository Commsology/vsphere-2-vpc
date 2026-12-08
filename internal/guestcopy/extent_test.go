package guestcopy

import (
	"errors"
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

const B = guestlink.BlockSize

func TestAlignRoundsOutwardSortsMergesAndClips(t *testing.T) {
	in := []Extent{{Offset: 5 * B, Length: 100}, {Offset: 100, Length: 10}, {Offset: B - 1, Length: 2}, {Offset: 9 * B, Length: 5 * B}}
	got := Align(in, 10*B+7)
	want := []Extent{{0, 2 * B}, {5 * B, B}, {9 * B, B + 7}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestAlignDropsEmptyExtents(t *testing.T) {
	if got := Align([]Extent{{Offset: 3 * B, Length: 0}, {Offset: 99 * B, Length: B}}, 10*B); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

type fakeMapper struct {
	used map[uint64][]Extent // by partition start
	err  error
	seen []Partition
}

func (f *fakeMapper) Used(p Partition) ([]Extent, error) {
	f.seen = append(f.seen, p)
	return f.used[p.Start], f.err
}

func TestUsedExtentsMapsExt4AndXFSAndReadsEverythingElseWhole(t *testing.T) {
	parts := []Partition{
		{Start: 1 * B, Length: 1 * B, FSType: "vfat", Mount: "/boot/efi"},
		{Start: 2 * B, Length: 10 * B, FSType: "ext4", Mount: "/"},
		{Start: 12 * B, Length: 4 * B, FSType: "swap"},
		{Start: 16 * B, Length: 4 * B, FSType: "xfs", Mount: "/data"},
	}
	m := &fakeMapper{used: map[uint64][]Extent{2 * B: {{0, B}, {4 * B, 2 * B}}, 16 * B: {{B, B}}}}
	got, err := UsedExtents(20*B, parts, m)
	if err != nil {
		t.Fatal(err)
	}
	// 0..2B (table and efi) whole, ext4 used 2B..3B and 6B..8B, swap 12B..16B whole, xfs used 17B..18B
	want := []Extent{{0, 3 * B}, {6 * B, 2 * B}, {12 * B, 4 * B}, {17 * B, B}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if len(m.seen) != 2 {
		t.Fatalf("mapper asked about %v", m.seen)
	}
}

func TestUsedExtentsReadsAFilesystemWholeWhenItIsNotMountedOrFsmapIsMissing(t *testing.T) {
	parts := []Partition{{Start: 0, Length: 4 * B, FSType: "ext4"}, {Start: 4 * B, Length: 4 * B, FSType: "xfs", Mount: "/d"}}
	m := &fakeMapper{err: ErrNoFsmap}
	got, err := UsedExtents(8*B, parts, m)
	if err != nil || !reflect.DeepEqual(got, []Extent{{0, 8 * B}}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if len(m.seen) != 1 {
		t.Fatalf("an unmounted filesystem must not be mapped: %v", m.seen)
	}
}

func TestUsedExtentsStopsOnAnyOtherMapperError(t *testing.T) {
	boom := errors.New("boom")
	_, err := UsedExtents(4*B, []Partition{{Start: 0, Length: 4 * B, FSType: "ext4", Mount: "/"}}, &fakeMapper{err: boom})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestUsedExtentsWithNoPartitionsIsTheWholeDisk(t *testing.T) {
	got, err := UsedExtents(3*B+5, nil, &fakeMapper{})
	if err != nil || !reflect.DeepEqual(got, []Extent{{0, 3*B + 5}}) {
		t.Fatalf("got %v, %v", got, err)
	}
}
