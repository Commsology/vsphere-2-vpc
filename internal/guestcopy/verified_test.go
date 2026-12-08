package guestcopy

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const blk = 64 << 10

type stubMapper struct {
	list  []Extent
	err   error
	calls *[]string
}

func (s stubMapper) Used(Partition) ([]Extent, error) {
	if s.calls != nil {
		*s.calls = append(*s.calls, "list")
	}
	return s.list, s.err
}

func verifiedFor(calls *[]string, list, bitmaps []Extent) Verified {
	return Verified{
		Inner: stubMapper{list: list, calls: calls},
		Quiesce: func(Partition) (func() error, error) {
			*calls = append(*calls, "freeze")
			return func() error { *calls = append(*calls, "thaw"); return nil }, nil
		},
		Bitmaps: func(Partition) ([]Extent, error) {
			*calls = append(*calls, "bitmaps")
			return bitmaps, nil
		},
	}
}

var ext4Part = Partition{Start: 0, Length: 100 * blk, FSType: "ext4", Mount: "/data"}

func TestAListThatHoldsEveryBitmapBlockIsKept(t *testing.T) {
	var calls []string
	list := []Extent{{0, 10 * blk}, {20 * blk, 5 * blk}}
	v := verifiedFor(&calls, list, []Extent{{blk, 2 * blk}, {22 * blk, blk}})
	got, err := v.Used(ext4Part)
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("got %v, %v; want the kernel's list", got, err)
	}
}

func TestAUsedBlockMissingFromAListOfTheRightSizeIsCaught(t *testing.T) {
	var calls []string
	// The kernel lists 15 blocks and the bitmaps mark 15 blocks, but one of the bitmap's blocks (block 50) is not in the list.
	list := []Extent{{0, 10 * blk}, {20 * blk, 5 * blk}}
	v := verifiedFor(&calls, list, []Extent{{0, 10 * blk}, {20 * blk, 4 * blk}, {50 * blk, blk}})
	_, err := v.Used(ext4Part)
	if !errors.Is(err, ErrNoFsmap) || !strings.Contains(err.Error(), "misses") {
		t.Fatalf("err = %v, want ErrNoFsmap saying the list misses blocks", err)
	}
}

func TestAMissingBlockMakesTheCopyReadTheWholePartition(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, 10 * blk}}, []Extent{{0, 10 * blk}, {50 * blk, blk}})
	got, err := UsedExtents(100*blk, []Partition{ext4Part}, v)
	if err != nil || !reflect.DeepEqual(got, []Extent{{0, 100 * blk}}) {
		t.Fatalf("got %v, %v; want the whole partition", got, err)
	}
}

func TestABitmapBlockInsideAListedAlignedBlockIsNotAMismatch(t *testing.T) {
	var calls []string
	// The list holds the first 4 KiB of block 5 and the bitmap the last 4 KiB of it; the copy reads whole 64 KiB blocks.
	v := verifiedFor(&calls, []Extent{{5 * blk, 4096}}, []Extent{{6*blk - 4096, 4096}})
	if _, err := v.Used(ext4Part); err != nil {
		t.Fatal(err)
	}
}

func TestTheFilesystemIsFrozenAroundBothReadsAndThawedAfter(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, []Extent{{0, blk}})
	if _, err := v.Used(ext4Part); err != nil {
		t.Fatal(err)
	}
	if want := []string{"freeze", "list", "bitmaps", "thaw"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestTheFilesystemIsThawedWhenTheListsDisagree(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, []Extent{{9 * blk, blk}})
	v.Used(ext4Part)
	if calls[len(calls)-1] != "thaw" {
		t.Fatalf("calls = %v, want a thaw last", calls)
	}
}

func TestAFreezeThatFailsReadsThePartitionWholeAndAsksNothing(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, []Extent{{0, blk}})
	v.Quiesce = func(Partition) (func() error, error) { return nil, errors.New("busy") }
	_, err := v.Used(ext4Part)
	if !errors.Is(err, ErrNoFsmap) || len(calls) != 0 {
		t.Fatalf("err = %v, calls = %v; want ErrNoFsmap and no reads", err, calls)
	}
}

func TestAThawThatFailsIsAnErrorNotAFallback(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, []Extent{{0, blk}})
	v.Quiesce = func(Partition) (func() error, error) { return func() error { return errors.New("stuck") }, nil }
	_, err := v.Used(ext4Part)
	if err == nil || errors.Is(err, ErrNoFsmap) {
		t.Fatalf("err = %v, want a plain error: a filesystem left frozen must stop the copy", err)
	}
}

func TestBitmapsThatCannotBeReadMeanTheWholePartition(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, nil)
	v.Bitmaps = func(Partition) ([]Extent, error) { return nil, errors.New("the journal needs recovery") }
	_, err := v.Used(ext4Part)
	if !errors.Is(err, ErrNoFsmap) || !strings.Contains(err.Error(), "journal needs recovery") {
		t.Fatalf("err = %v, want ErrNoFsmap with the reason", err)
	}
}

func TestAnErrorFromTheKernelListPassesThrough(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, nil, nil)
	v.Inner = stubMapper{err: ErrNoFsmap}
	if _, err := v.Used(ext4Part); !errors.Is(err, ErrNoFsmap) {
		t.Fatalf("err = %v", err)
	}
}

func TestWithoutQuiesceTheCallerHoldsTheFreeze(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, []Extent{{0, blk}})
	v.Quiesce = nil
	if _, err := v.Used(ext4Part); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list", "bitmaps"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestOtherFilesystemsAreNotChecked(t *testing.T) {
	var calls []string
	v := verifiedFor(&calls, []Extent{{0, blk}}, nil)
	p := ext4Part
	p.FSType = "xfs"
	if _, err := v.Used(p); err != nil || !reflect.DeepEqual(calls, []string{"list"}) {
		t.Fatalf("err = %v, calls = %v; want only the kernel's list", err, calls)
	}
}
