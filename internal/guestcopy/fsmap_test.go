package guestcopy

import (
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
)

type rec struct {
	dev         uint32
	flags       uint32
	phys, owner uint64
	length      uint64
}

const (
	freeOwner = 1
	special   = 0x10
	last      = 0x20
)

func putRec(b []byte, r rec) {
	binary.NativeEndian.PutUint32(b[0:], r.dev)
	binary.NativeEndian.PutUint32(b[4:], r.flags)
	binary.NativeEndian.PutUint64(b[8:], r.phys)
	binary.NativeEndian.PutUint64(b[16:], r.owner)
	binary.NativeEndian.PutUint64(b[32:], r.length)
}

// fakeKernel answers GETFSMAP pages: each call returns the next page and checks that the low key is the last record
// of the page before.
type fakeKernel struct {
	pages [][]rec
	calls int
	t     *testing.T
}

func (k *fakeKernel) ioctl(buf []byte) error {
	if binary.NativeEndian.Uint32(buf[8:]) == 0 {
		k.t.Fatal("asked for no records")
	}
	if k.calls > 0 {
		prev := k.pages[k.calls-1]
		if got := binary.NativeEndian.Uint64(buf[fsmapHead+8:]); got != prev[len(prev)-1].phys {
			k.t.Fatalf("low key is %d, want the last record at %d", got, prev[len(prev)-1].phys)
		}
	}
	if k.calls >= len(k.pages) {
		k.t.Fatal("asked past the last page")
	}
	page := k.pages[k.calls]
	k.calls++
	for i, r := range page {
		putRec(buf[fsmapHead+2*fsmapRec+i*fsmapRec:], r)
	}
	binary.NativeEndian.PutUint32(buf[12:], uint32(len(page)))
	return nil
}

func TestFsmapExtentsKeepsUsedBlocksOfTheDeviceAcrossPages(t *testing.T) {
	const dev = 0x801
	k := &fakeKernel{t: t, pages: [][]rec{
		{{dev: dev, phys: 0, owner: 7, length: 4096}, {dev: dev, flags: special, phys: 4096, owner: freeOwner, length: 8192}},
		{{dev: dev, flags: special, phys: 12288, owner: 3, length: 4096}, {dev: dev, flags: last, phys: 16384, owner: 8, length: 4096}},
	}}
	got, err := fsmapExtents(k.ioctl, dev, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Extent{{0, 4096}, {12288, 4096}, {16384, 4096}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if k.calls != 2 {
		t.Fatalf("calls %d", k.calls)
	}
}

func TestFsmapExtentsAsksForTheWholeFilesystem(t *testing.T) {
	var buf []byte
	_, _ = fsmapExtents(func(b []byte) error {
		buf = append([]byte(nil), b...)
		binary.NativeEndian.PutUint32(b[12:], 1)
		putRec(b[fsmapHead+2*fsmapRec:], rec{flags: last})
		return nil
	}, 1, 4)
	for _, o := range []int{fsmapHead + 0, fsmapHead + 8, fsmapHead + 16, fsmapHead + 24} {
		if binary.NativeEndian.Uint64(buf[o:]) != 0 {
			t.Fatalf("low key not zero at %d", o)
		}
	}
	for _, o := range []int{fsmapHead + fsmapRec, fsmapHead + fsmapRec + 8, fsmapHead + fsmapRec + 16, fsmapHead + fsmapRec + 24} {
		if binary.NativeEndian.Uint64(buf[o:]) != ^uint64(0) {
			t.Fatalf("high key not all ones at %d", o)
		}
	}
	if binary.NativeEndian.Uint32(buf[8:]) != 4 {
		t.Fatalf("count %d", binary.NativeEndian.Uint32(buf[8:]))
	}
}

func TestFsmapExtentsFailsWhenAPageIsEmptyAndNotLast(t *testing.T) {
	k := &fakeKernel{t: t, pages: [][]rec{{}}}
	if _, err := fsmapExtents(k.ioctl, 1, 4); err == nil {
		t.Fatal("want an error instead of a loop")
	}
}

func TestFsmapExtentsReturnsTheIoctlError(t *testing.T) {
	boom := errors.New("boom")
	if _, err := fsmapExtents(func([]byte) error { return boom }, 1, 4); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestEncodeDevMatchesTheKernel(t *testing.T) {
	if got := encodeDev(8, 1); got != 0x801 {
		t.Fatalf("%x", got)
	}
	if got := encodeDev(259, 300); got != uint32(259<<8|(300&0xff)|((300&^0xff)<<12)) {
		t.Fatalf("%x", got)
	}
}

func TestFsmapExtentsRefusesACountLargerThanTheBuffer(t *testing.T) {
	for _, n := range []uint32{5, 1 << 31, ^uint32(0)} {
		_, err := fsmapExtents(func(b []byte) error {
			binary.NativeEndian.PutUint32(b[12:], n)
			return nil
		}, 1, 4)
		if err == nil || errors.Is(err, ErrNoFsmap) {
			t.Fatalf("count %d: got %v, want a hard error", n, err)
		}
	}
}

func TestFsmapExtentsFailsClosedOnARecordOfAnotherDevice(t *testing.T) {
	k := &fakeKernel{t: t, pages: [][]rec{{{dev: 1, phys: 0, owner: 7, length: 4096}, {dev: 2, flags: last, phys: 0, owner: 9, length: 99}}}}
	got, err := fsmapExtents(k.ioctl, 1, 4)
	if !errors.Is(err, ErrNoFsmap) || got != nil {
		t.Fatalf("got %v, %v: the partition must be read whole", got, err)
	}
}

func TestFsmapExtentsFailsClosedWhenNothingIsUsed(t *testing.T) {
	k := &fakeKernel{t: t, pages: [][]rec{{{dev: 1, flags: special | last, phys: 0, owner: freeOwner, length: 1 << 20}}}}
	got, err := fsmapExtents(k.ioctl, 1, 4)
	if !errors.Is(err, ErrNoFsmap) || got != nil {
		t.Fatalf("got %v, %v: an empty list for a filesystem must not be believed", got, err)
	}
}

func TestListedUsedBytesBelowWhatTheFilesystemReportsAreNotBelieved(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		name   string
		listed uint64
		used   uint64
		ok     bool
	}{
		{"the lab server: 2.0 GB listed, 9.85 GB used", 2003763200, 9851539456, false},
		{"listed equals used", 9 * gib, 9 * gib, true},
		{"listed above used (metadata, journal)", 10 * gib, 9 * gib, true},
		{"a little below, within the allowance", 9*gib - 32<<20, 9 * gib, true},
		{"an empty filesystem", 100 << 20, 0, true},
	}
	for _, c := range cases {
		if got := listCoversUse([]Extent{{0, c.listed}}, c.used); got != c.ok {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestShortListReasonGivesTheListedAndUsedBytes(t *testing.T) {
	err := shortListError(2<<30, 9<<30)
	if !errors.Is(err, ErrNoFsmap) {
		t.Fatalf("%v", err)
	}
	if got, want := err.Error(), "the kernel cannot list the extents of this filesystem: list shorter than statfs used: 2147483648 listed of 9663676416 used bytes"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
