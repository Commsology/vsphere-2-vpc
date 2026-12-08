package guesttrack

import (
	"reflect"
	"testing"
)

func TestNextSkipsZeroBecauseZeroMeansNeverWritten(t *testing.T) {
	if got := Next(1); got != 2 {
		t.Fatalf("Next(1) = %d, want 2", got)
	}
	if got := Next(255); got != 1 {
		t.Fatalf("Next(255) = %d, want 1 (0 is never a generation)", got)
	}
}

func TestSelectedCopiesThreeGenerationsAfterOneStep(t *testing.T) {
	// The agent raised from 9 to 10 and the worker confirmed the pass at 9: copy stamps 8, 9 and 10.
	for stamp, want := range map[byte]bool{0: false, 7: false, 8: true, 9: true, 10: true, 11: false} {
		if got := Selected(stamp, 9, 10); got != want {
			t.Errorf("Selected(stamp %d) = %v, want %v", stamp, got, want)
		}
	}
}

func TestSelectedWrapsAroundTheGenerationCycle(t *testing.T) {
	// Confirmed 255, current 1: the three generations are 254, 255 and 1.
	for stamp, want := range map[byte]bool{253: false, 254: true, 255: true, 1: true, 2: false, 0: false} {
		if got := Selected(stamp, 255, 1); got != want {
			t.Errorf("Selected(stamp %d) = %v, want %v", stamp, got, want)
		}
	}
}

func TestSelectedWidensAfterAMissedConfirmation(t *testing.T) {
	// The agent died after raising to 12 and the worker only confirmed 10: stamps 9 to 12 are copied.
	for stamp, want := range map[byte]bool{8: false, 9: true, 10: true, 11: true, 12: true, 13: false} {
		if got := Selected(stamp, 10, 12); got != want {
			t.Errorf("Selected(stamp %d) = %v, want %v", stamp, got, want)
		}
	}
}

func TestSelectedWithNothingConfirmedCopiesEveryWrittenBlock(t *testing.T) {
	if !Selected(200, 0, 5) || !Selected(1, 0, 5) {
		t.Fatal("with no confirmed pass every written block must be selected")
	}
	if Selected(0, 0, 5) {
		t.Fatal("a never-written block must not be selected")
	}
}

func TestSelectedCopiesEverythingWrittenWhenTheGapIsAFullCycle(t *testing.T) {
	if !Selected(100, 3, 2) { // 254 steps behind: the stamps can no longer be told apart
		t.Fatal("a gap of a whole cycle must select every written block")
	}
}

// A request reads generation g, the agent raises to g+1 and scans, then the request stores g. The next pass
// raises to g+2 and still copies g.
func TestAWriteStampedJustBeforeARaiseIsCopiedByTheNextPass(t *testing.T) {
	const g = 40
	late := byte(g) // the program's stamp, stored after the pass at g+1 had already scanned
	if Selected(late, g, g+1) != true {
		t.Fatal("pass at g+1 may copy it, but must not be relied on")
	}
	if !Selected(late, g+1, g+2) {
		t.Fatal("pass at g+2 must copy a block stamped g")
	}
	if Selected(late, g+2, g+3) {
		t.Fatal("pass at g+3 is past the window; the block was copied twice by then")
	}
}

func TestLayoutGivesEachDiskItsOwnRunOfStamps(t *testing.T) {
	l := NewLayout([]uint64{3 * BlockSize, 2*BlockSize + 1, 0 + 1})
	want := []DiskExtent{{Base: 0, Blocks: 3}, {Base: 3, Blocks: 3}, {Base: 6, Blocks: 1}}
	if !reflect.DeepEqual(l.Disks, want) {
		t.Fatalf("extents = %+v, want %+v", l.Disks, want)
	}
	if l.Total != 7 {
		t.Fatalf("total = %d, want 7", l.Total)
	}
	if l.Pages() != 1 {
		t.Fatalf("pages = %d, want 1", l.Pages())
	}
}

func TestLayoutPagesRoundUp(t *testing.T) {
	l := NewLayout([]uint64{(PageEntries + 1) * BlockSize})
	if l.Pages() != 2 {
		t.Fatalf("pages = %d, want 2", l.Pages())
	}
}

func TestRangesMergeAdjacentSelectedBlocks(t *testing.T) {
	stamps := []byte{0, 5, 5, 0, 4, 0, 9, 9, 9}
	got := Ranges(stamps, 4, 5) // confirmed 4, current 5: stamps 3, 4, 5
	want := []Range{{Block: 1, Count: 2}, {Block: 4, Count: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ranges = %+v, want %+v", got, want)
	}
}

func TestRangeByteBounds(t *testing.T) {
	r := Range{Block: 2, Count: 3}
	if r.Offset() != 2*BlockSize || r.Length() != 3*BlockSize {
		t.Fatalf("offset %d length %d", r.Offset(), r.Length())
	}
}

func TestDevNumberMatchesTheKernelEncoding(t *testing.T) {
	if got := DevNumber(8, 16); got != 8<<20|16 {
		t.Fatalf("DevNumber(8,16) = %#x", got)
	}
}
