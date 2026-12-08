package guestwin

import (
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

const blk = guesttrack.BlockSize

func write(t int64, disk uint32, offset uint64, size uint32) Event {
	return Event{Time: t, Write: true, Disk: disk, Offset: offset, Size: size}
}

func newCore() *Core {
	return NewCore([]DiskInfo{{Number: 0, Size: 10 * blk}, {Number: 3, Size: 4 * blk}})
}

func ranges(c *Core, disk int, confirmed, gen byte) []guesttrack.Range {
	return c.Changed(disk, confirmed, gen)
}

func TestAWriteMarksEveryBlockItCovers(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 0, blk-1, 2)) // the last byte of block 0 and the first of block 1
	c.Apply(write(2, 0, 5*blk, blk))
	got := ranges(c, 0, 0, c.Generation())
	want := []guesttrack.Range{{Block: 0, Count: 2}, {Block: 5, Count: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDisksAreNumberedByTheKernelAndKeptApart(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 3, 0, 512))
	c.Apply(write(2, 7, 0, 512)) // a disk that is not tracked
	if len(ranges(c, 0, 0, c.Generation())) != 0 || len(ranges(c, 1, 0, c.Generation())) != 1 {
		t.Fatal("marks on the wrong disk")
	}
}

func TestAWriteBeyondTheEndOfTheDiskIsClipped(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 3, 3*blk, 4*blk))
	if got := ranges(c, 1, 0, c.Generation()); !reflect.DeepEqual(got, []guesttrack.Range{{Block: 3, Count: 1}}) {
		t.Fatalf("%v", got)
	}
}

func TestAnEventBeforeTheCutBelongsToTheClosingPassEvenWhenItArrivesAfterTheCut(t *testing.T) {
	c := newCore()
	g0 := c.Generation()
	g1 := c.Cut(100)
	c.Apply(write(90, 0, 0, 512))    // stamped before the cut, delivered after it
	c.Apply(write(110, 0, blk, 512)) // stamped after the cut
	if g1 != Next(g0) {
		t.Fatalf("cut raised %d to %d", g0, g1)
	}
	if s := c.stamps[0]; s[0] != g0 || s[1] != g1 {
		t.Fatalf("stamps %d %d, want %d %d", s[0], s[1], g0, g1)
	}
}

func TestAPassIsReadyOnlyAfterAnEventStampedLaterThanTheCut(t *testing.T) {
	c := newCore()
	c.Cut(100)
	if c.Ready(100) {
		t.Fatal("ready with no event")
	}
	c.Apply(Event{Time: 100}) // the same instant as the cut does not prove later events were delivered
	if c.Ready(100) {
		t.Fatal("ready on an event stamped at the cut")
	}
	c.Apply(Event{Time: 101}) // any disk event, a read too, later than the cut
	if !c.Ready(100) {
		t.Fatal("not ready after a later event")
	}
}

func TestTwoOpenCutsAssignEachEventToTheCutAfterIt(t *testing.T) {
	c := newCore()
	g0 := c.Generation()
	g1 := c.Cut(100)
	g2 := c.Cut(200)
	c.Apply(write(150, 0, 0, 512))
	c.Apply(write(250, 0, blk, 512))
	if s := c.stamps[0]; s[0] != g1 || s[1] != g2 || g0 == g1 {
		t.Fatalf("stamps %d %d, want %d %d", s[0], s[1], g1, g2)
	}
}

func TestAnEventOlderThanAFinishedCutIsLateAndIsTakenByTheNextPass(t *testing.T) {
	c := newCore()
	c.Cut(100)
	c.Finish(100)
	g := c.Generation()
	c.Apply(write(50, 0, 0, 512))
	if c.stamps[0][0] != g || c.Late() != 1 {
		t.Fatalf("stamp %d late %d, want %d and 1", c.stamps[0][0], c.Late(), g)
	}
}

func TestThreeGenerationsAreCopiedAsOnLinux(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 0, 0, 512)) // block 0, stamped in the first generation
	c.Cut(10)
	c.Apply(write(11, 0, blk, 512)) // block 1, stamped in the second
	g2 := c.Cut(20)
	c.Apply(write(21, 0, 2*blk, 512)) // block 2, stamped in the third
	g3 := c.Cut(30)
	// the pass that raised to g3 after the worker confirmed g2 copies the last three generations: block 0 is too old
	got := ranges(c, 0, g2, g3)
	if want := []guesttrack.Range{{Block: 1, Count: 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("copied %v, want %v", got, want)
	}
}

func TestMarkedFollowsTheSelectionRule(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 0, 2*blk, 512))
	g := c.Generation()
	if !c.Marked(0, 2, 0, g) || c.Marked(0, 3, 0, g) {
		t.Fatal("marked wrong")
	}
	if c.Marked(5, 0, 0, g) {
		t.Fatal("an unknown disk index is never marked")
	}
}

func TestUntrustedIsPerDisk(t *testing.T) {
	c := newCore()
	c.MarkUntrusted(1)
	if c.Untrusted(0) || !c.Untrusted(1) {
		t.Fatal("untrusted wrong")
	}
}
