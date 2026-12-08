package guestcutover

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

const B = guestlink.BlockSize

type memDev struct{ b []byte }

func (m *memDev) WriteAt(p []byte, off int64) (int, error) { copy(m.b[off:], p); return len(p), nil }
func (m *memDev) Sync() error                              { return nil }

// memLink is the agent's end of a link whose other end is a Receiver in the same process.
type memLink struct {
	rcv       *guestlink.Receiver
	replies   []guestlink.Frame
	sent      []guestlink.Frame
	failSends bool
}

func (l *memLink) Send(f guestlink.Frame) error {
	if l.failSends {
		return errors.New("link lost")
	}
	l.sent = append(l.sent, f)
	rep, err := l.rcv.Handle(f)
	if err != nil {
		return err
	}
	if rep != nil {
		l.replies = append(l.replies, *rep)
	}
	return nil
}

func (l *memLink) Recv() (guestlink.Frame, error) {
	if len(l.replies) == 0 {
		return guestlink.Frame{}, errors.New("link lost")
	}
	f := l.replies[0]
	l.replies = l.replies[1:]
	return f, nil
}

type fakeTracker struct {
	changed   map[int][]guesttrack.Range
	force     bool
	passErr   error
	confirmed []byte // the confirmed generation each Pass call was given
	kept      []byte // the generations SetConfirmed was given
	gen       byte
	switched  bool // Pass was called
}

func (f *fakeTracker) SetConfirmed(g byte) error { f.kept = append(f.kept, g); return nil }

func (f *fakeTracker) Pass(confirmed byte) (guesttrack.Pass, error) {
	f.confirmed = append(f.confirmed, confirmed)
	f.gen++
	f.switched = true
	return guesttrack.Pass{Gen: f.gen, Confirmed: confirmed, ForceCompare: f.force}, f.passErr
}

func (f *fakeTracker) Changed(p guesttrack.Pass, i int) ([]guesttrack.Range, error) {
	return f.changed[i], nil
}

func fill(n int, v byte) []byte { return bytes.Repeat([]byte{v}, n) }

type finalRig struct {
	fp   *FinalPass
	tr   *fakeTracker
	link *memLink
	dev  []*memDev
	src  [][]byte
}

// newFinalRig makes two disks of 8 blocks. The worker's copy holds 0xAA everywhere; the source holds 0xBB, so a block
// the final pass sends shows as 0xBB on the target.
func newFinalRig(t *testing.T) *finalRig {
	t.Helper()
	r := &finalRig{tr: &fakeTracker{changed: map[int][]guesttrack.Range{}}}
	var targets []guestlink.Target
	var disks []FinalDisk
	for i := 0; i < 2; i++ {
		d := &memDev{b: fill(8*B, 0xAA)}
		h, err := guestlink.OpenHashFile(filepath.Join(t.TempDir(), "h"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Close() })
		r.dev = append(r.dev, d)
		targets = append(targets, guestlink.Target{Dev: d, Hashes: h})
		src := fill(8*B, 0xBB)
		r.src = append(r.src, src)
		disks = append(disks, FinalDisk{Index: i, Src: bytes.NewReader(src), Size: 8 * B})
	}
	r.link = &memLink{rcv: guestlink.NewReceiver(targets)}
	r.fp = &FinalPass{Tracker: r.tr, Disks: disks, Sender: guestcopy.NewSender(r.link, guestcopy.Options{}), Now: time.Now}
	return r
}

func at(d []byte, blk int) byte { return d[blk*B] }

func TestFinalPassSendsOnlyTheMarkedBlocksOfEachDiskAndReportsThem(t *testing.T) {
	r := newFinalRig(t)
	r.tr.changed[0] = []guesttrack.Range{{Block: 1, Count: 2}}
	r.tr.changed[1] = []guesttrack.Range{{Block: 7, Count: 1}}
	rep, err := r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if at(r.dev[0].b, 0) != 0xAA || at(r.dev[0].b, 1) != 0xBB || at(r.dev[0].b, 2) != 0xBB || at(r.dev[0].b, 3) != 0xAA {
		t.Fatal("disk 0 holds the wrong blocks")
	}
	if at(r.dev[1].b, 6) != 0xAA || at(r.dev[1].b, 7) != 0xBB {
		t.Fatal("disk 1 holds the wrong blocks")
	}
	if rep.Bytes != 3*B {
		t.Fatalf("bytes %d", rep.Bytes)
	}
	if len(rep.Disks) != 2 || rep.Disks[0].Disk != 0 || rep.Disks[0].BytesCopied != 2*B {
		t.Fatalf("disks %+v", rep.Disks)
	}
}

func TestFinalPassClipsTheLastBlockToTheSizeOfTheDisk(t *testing.T) {
	r := newFinalRig(t)
	r.fp.Disks[0].Size = 7*B + 100
	r.fp.Disks[0].Src = bytes.NewReader(r.src[0][:7*B+100])
	r.tr.changed[0] = []guesttrack.Range{{Block: 7, Count: 4}}
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatalf("a range running past the end of the disk must be clipped, not read: %v", err)
	}
}

func TestFinalPassGivesTheTrackerTheGenerationOfTheLastConfirmedPassAndAdvancesItOnConfirm(t *testing.T) {
	r := newFinalRig(t)
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.tr.confirmed; len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("confirmed generations given to the tracker: %v", got)
	}
}

func TestFinalPassThatIsNotConfirmedKeepsTheOldConfirmedGeneration(t *testing.T) {
	r := newFinalRig(t)
	r.tr.changed[0] = []guesttrack.Range{{Block: 0, Count: 1}}
	r.link.failSends = true
	if _, err := r.fp.Run(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	r.link.failSends = false
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.tr.confirmed; got[1] != 0 {
		t.Fatalf("the second pass must still start from the generation nothing confirmed: %v", got)
	}
}

func TestFinalPassComparesTheWholeDiskWhenTheTrackerCannotBeTrusted(t *testing.T) {
	r := newFinalRig(t)
	r.tr.force = true // a program was skipped: the marks cannot be trusted
	rep, err := r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// the worker holds 0xAA, the source 0xBB: every block differs and is sent
	if at(r.dev[0].b, 0) != 0xBB || at(r.dev[1].b, 7) != 0xBB || rep.Bytes != 16*B {
		t.Fatalf("a forced compare must find every block that differs; bytes %d", rep.Bytes)
	}
}

func TestFinalPassComparesADiskThatHasNoTracker(t *testing.T) {
	r := newFinalRig(t)
	r.fp.Tracker = nil
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if at(r.dev[0].b, 3) != 0xBB {
		t.Fatal("with no tracker every pass is a compare")
	}
}

func TestFinalPassComparesADiskTheTrackerMissedAWriteOn(t *testing.T) {
	r := newFinalRig(t)
	r.fp.Untrusted = func(disk uint8) bool { return disk == 1 }
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if at(r.dev[0].b, 3) != 0xAA || at(r.dev[1].b, 3) != 0xBB {
		t.Fatal("only the untrusted disk is compared")
	}
}

func TestFinalPassFailsWhenTheTrackerFails(t *testing.T) {
	r := newFinalRig(t)
	r.tr.passErr = errors.New("map gone")
	if _, err := r.fp.Run(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
}

func TestFinalPassReportsTheNumberOfThePass(t *testing.T) {
	r := newFinalRig(t)
	r.fp.Seq = 12
	rep, err := r.fp.Run(context.Background())
	if err != nil || rep.Pass != 13 || r.fp.Seq != 13 {
		t.Fatalf("pass %d seq %d err %v", rep.Pass, r.fp.Seq, err)
	}
}

func TestFinalPassWithNothingChangedStillNeedsTheWorkerToAnswerAFlush(t *testing.T) {
	r := newFinalRig(t)
	r.link.failSends = true
	if _, err := r.fp.Run(context.Background()); err == nil {
		t.Fatal("a source must not be powered off on a pass the worker never confirmed, even when no block changed")
	}
	r.link.failSends = false
	r.link.sent = nil
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.link.sent); n != 1 || r.link.sent[0].Type != guestlink.TFlush {
		t.Fatalf("a pass with no changes should send one flush, sent %d frames", n)
	}
}

// A compare of a filesystem's free space sends what deleted files left there, which the first copy never sent (#644): the final
// pass compares the regions the agent lists at the stop.
func TestFinalPassComparesOnlyTheRegionsOfADiskItCompares(t *testing.T) {
	r := newFinalRig(t)
	r.tr.force = true
	r.fp.Disks[0].Regions = func() ([]guestcopy.Extent, error) { return []guestcopy.Extent{{Offset: B, Length: 2 * B}}, nil }
	rep, err := r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if at(r.dev[0].b, 0) != 0xAA || at(r.dev[0].b, 1) != 0xBB || at(r.dev[0].b, 2) != 0xBB || at(r.dev[0].b, 3) != 0xAA {
		t.Fatal("disk 0 must hold the source's blocks 1 and 2 and nothing else of it")
	}
	if at(r.dev[1].b, 0) != 0xBB || rep.Bytes != 2*B+8*B {
		t.Fatalf("a disk with no regions is compared whole; bytes %d", rep.Bytes)
	}
}

func TestFinalPassComparesTheWholeDiskWhenTheRegionsCannotBeListed(t *testing.T) {
	r := newFinalRig(t)
	r.tr.force = true
	r.fp.Disks[0].Regions = func() ([]guestcopy.Extent, error) { return nil, errors.New("the filesystem is frozen") }
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if at(r.dev[0].b, 0) != 0xBB || at(r.dev[0].b, 7) != 0xBB {
		t.Fatal("regions that cannot be listed must not leave blocks uncompared")
	}
}

// The lab is the only place where the list of used blocks of a frozen filesystem is read, so a list that failed must be visible
// in the report of the stop, with the disk and the reason, and must have cost nothing but a whole-disk compare (#644).
func TestFinalPassSaysInItsLogWhichDiskWasComparedWholeAndWhy(t *testing.T) {
	r := newFinalRig(t)
	r.tr.force = true
	r.fp.Disks[0].Regions = func() ([]guestcopy.Extent, error) { return nil, errors.New("EBUSY") }
	rep, err := r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Log) != 1 || !strings.Contains(rep.Log[0], "disk 0") || !strings.Contains(rep.Log[0], "EBUSY") {
		t.Fatalf("log %q", rep.Log)
	}
	if at(r.dev[0].b, 0) != 0xBB || at(r.dev[0].b, 7) != 0xBB {
		t.Fatal("blocks were left uncompared")
	}
}

// The list is read after the stop has frozen the filesystems, once for each disk that is compared, and a block that changed
// inside a listed region is sent whatever else is skipped.
func TestFinalPassListsTheRegionsAfterTheTrackerSwitchAndSendsAChangeInThem(t *testing.T) {
	r := newFinalRig(t)
	r.tr.force = true
	calls := 0
	r.fp.Disks[0].Regions = func() ([]guestcopy.Extent, error) {
		calls++
		if !r.tr.switched {
			t.Error("the regions were listed before the tracker's markers were switched")
		}
		return []guestcopy.Extent{{Offset: 5 * B, Length: B}}, nil
	}
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || at(r.dev[0].b, 5) != 0xBB {
		t.Fatalf("calls %d; the changed block in the listed region was not sent", calls)
	}
}

// What the worker confirmed is kept with the tracker, so an agent that restarts carries on from it instead of sending every
// block ever marked (#644).
func TestFinalPassKeepsTheConfirmedGenerationWithTheTrackerOnlyOnceTheWorkerConfirmed(t *testing.T) {
	r := newFinalRig(t)
	r.link.failSends = true
	r.tr.changed[0] = []guesttrack.Range{{Block: 0, Count: 1}}
	if _, err := r.fp.Run(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if len(r.tr.kept) != 0 {
		t.Fatalf("a pass nobody confirmed was kept: %v", r.tr.kept)
	}
	r.link.failSends = false
	if _, err := r.fp.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.tr.kept) != 1 || r.tr.kept[0] != 2 {
		t.Fatalf("kept generations %v, want the generation of the second pass", r.tr.kept)
	}
}

// Each disk's report says what that disk sent in the pass, so the move can show what the last pass did (#643).
func TestFinalPassReportsWhatEachDiskSent(t *testing.T) {
	r := newFinalRig(t)
	r.tr.changed[0] = []guesttrack.Range{{Block: 1, Count: 2}}
	rep, err := r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Disks) != 2 || rep.Disks[0].Sent != 2*B || rep.Disks[1].Sent != 0 {
		t.Fatalf("disks %+v", rep.Disks)
	}
	r.tr.force = true
	rep, err = r.fp.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Disks[0].Sent != 6*B || rep.Disks[1].Sent != 8*B {
		t.Fatalf("a compare reports the bytes it sent: %+v", rep.Disks)
	}
}
