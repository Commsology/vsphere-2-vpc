package guestcopy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// memDev is the worker's target volume in memory; it remembers what was written so a test can see what was skipped.
type memDev struct {
	b       []byte
	written [][2]int
}

func (m *memDev) WriteAt(p []byte, off int64) (int, error) {
	copy(m.b[off:], p)
	m.written = append(m.written, [2]int{int(off), len(p)})
	return len(p), nil
}
func (m *memDev) Sync() error { return nil }

func newWorker(t *testing.T, size int, fill byte, skipZeros bool) (*guestlink.Receiver, *memDev) {
	t.Helper()
	d := &memDev{b: bytes.Repeat([]byte{fill}, size)}
	h, err := guestlink.OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return guestlink.NewReceiver([]guestlink.Target{{Dev: d, Hashes: h, SkipZeros: skipZeros}}), d
}

// memLink is the agent's end of a connection whose other end is a Receiver in the same process.
type memLink struct {
	rcv          *guestlink.Receiver
	replies      []guestlink.Frame
	sent         []guestlink.Frame
	loseConfirms int // flushes the worker performs but whose confirmation never arrives
	failSends    bool
	// mu, when set, is shared by the links of one worker: its receiver takes one frame at a time, as the hub makes it
	mu     *sync.Mutex
	closed bool
}

// Close is what the sender calls on a link it replaces.
func (l *memLink) Close() error { l.closed = true; return nil }

func (l *memLink) Send(f guestlink.Frame) error {
	if l.mu != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
	}
	if l.failSends {
		return errors.New("link lost")
	}
	l.sent = append(l.sent, f)
	rep, err := l.rcv.Handle(f)
	if err != nil {
		return err
	}
	if rep != nil {
		if rep.Type == guestlink.TConfirm && l.loseConfirms > 0 {
			l.loseConfirms--
			return nil
		}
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

func pattern(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i*7 + i/B + 1)
	}
	return b
}

func TestCopyWritesUsedBlocksAndExplicitZerosElsewhereOnABootVolume(t *testing.T) {
	size := 12 * B
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0xEE, false)
	used := []Extent{{B, 2 * B}, {8 * B, B}}
	s := NewSender(&memLink{rcv: rcv}, Options{})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, used); err != nil {
		t.Fatal(err)
	}
	for _, e := range used {
		if !bytes.Equal(dev.b[e.Offset:e.Offset+e.Length], src[e.Offset:e.Offset+e.Length]) {
			t.Fatalf("used extent %v differs", e)
		}
	}
	for _, r := range [][2]int{{0, B}, {3 * B, 5 * B}, {9 * B, 3 * B}} {
		if !bytes.Equal(dev.b[r[0]:r[0]+r[1]], make([]byte, r[1])) {
			t.Fatalf("skipped range %v was not zeroed on the boot volume", r)
		}
	}
}

func TestCopyLeavesSkippedRangesAloneOnABlankDataVolume(t *testing.T) {
	size := 6 * B
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0, true)
	s := NewSender(&memLink{rcv: rcv}, Options{})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{2 * B, B}}); err != nil {
		t.Fatal(err)
	}
	if len(dev.written) != 1 || dev.written[0] != [2]int{2 * B, B} {
		t.Fatalf("writes %v", dev.written)
	}
}

func TestCopySendsZeroBlocksInsideUsedExtentsAsZeroRanges(t *testing.T) {
	size := 6 * B
	src := pattern(size)
	for i := 2 * B; i < 4*B; i++ {
		src[i] = 0
	}
	rcv, dev := newWorker(t, size, 0xEE, false)
	l := &memLink{rcv: rcv}
	if err := NewSender(l, Options{}).CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	var zero, data int
	for _, f := range l.sent {
		switch f.Type {
		case guestlink.TZero:
			zero++
			if f.Offset != 2*B || f.Length != 2*B {
				t.Fatalf("zero range %d+%d", f.Offset, f.Length)
			}
		case guestlink.TData:
			data++
		}
	}
	if zero != 1 || data != 2 || !bytes.Equal(dev.b, src) {
		t.Fatalf("zero %d data %d", zero, data)
	}
}

func TestCopyFramesAreBlockAlignedAndBoundedAndTheTailMayBeShort(t *testing.T) {
	size := 5*B + 100
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0, false)
	l := &memLink{rcv: rcv}
	if err := NewSender(l, Options{Chunk: 2 * B}).CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	for _, f := range l.sent {
		if f.Type == guestlink.TData && (f.Offset%B != 0 || len(f.Payload) > 2*B) {
			t.Fatalf("data frame at %d, %d bytes", f.Offset, len(f.Payload))
		}
	}
	if !bytes.Equal(dev.b, src) {
		t.Fatal("copy differs")
	}
}

func TestCopyFlushesEveryWindowAndReportsConfirmedProgress(t *testing.T) {
	size := 8 * B
	rcv, _ := newWorker(t, size, 0, false)
	l := &memLink{rcv: rcv}
	var progress []uint64
	s := NewSender(l, Options{Window: 3 * B, Progress: func(disk uint8, off uint64) { progress = append(progress, off) }})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(pattern(size)), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	flushes := 0
	for _, f := range l.sent {
		if f.Type == guestlink.TFlush {
			flushes++
		}
	}
	if flushes != 3 || len(progress) != 3 || progress[len(progress)-1] != uint64(size) {
		t.Fatalf("flushes %d progress %v", flushes, progress)
	}
	if l.sent[len(l.sent)-1].Type != guestlink.TFlush {
		t.Fatal("the last frame must be a flush so the whole disk is confirmed")
	}
}

func TestAnUnconfirmedWindowIsSentAgainOnANewLinkAndNotReportedUntilConfirmed(t *testing.T) {
	size := 6 * B
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0, false)
	first := &memLink{rcv: rcv, loseConfirms: 1}
	second := &memLink{rcv: rcv}
	redials := 0
	var progress []uint64
	s := NewSender(first, Options{Window: 3 * B, Retries: 2,
		Redial:   func(context.Context) (Link, error) { redials++; return second, nil },
		Progress: func(_ uint8, off uint64) { progress = append(progress, off) }})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	if redials != 1 || !bytes.Equal(dev.b, src) {
		t.Fatalf("redials %d", redials)
	}
	if len(progress) != 2 || progress[0] != 3*B {
		t.Fatalf("progress %v", progress)
	}
	resent := 0
	for _, f := range second.sent {
		if f.Type == guestlink.TData && f.Offset == 0 {
			resent++
		}
	}
	if resent != 1 {
		t.Fatalf("the first window was sent %d times on the new link", resent)
	}
}

func TestCopyGivesUpAfterTheRetriesAreSpent(t *testing.T) {
	rcv, _ := newWorker(t, 2*B, 0, false)
	dead := func(context.Context) (Link, error) { return &memLink{rcv: rcv, failSends: true}, nil }
	s := NewSender(&memLink{rcv: rcv, failSends: true}, Options{Retries: 2, Redial: dead})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(pattern(2*B)), 2*B, 0, []Extent{{0, 2 * B}}); err == nil {
		t.Fatal("want an error")
	}
}

func TestCopyWithoutRedialFailsOnTheFirstLinkError(t *testing.T) {
	rcv, _ := newWorker(t, 2*B, 0, false)
	s := NewSender(&memLink{rcv: rcv, failSends: true}, Options{})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(pattern(2*B)), 2*B, 0, []Extent{{0, 2 * B}}); err == nil {
		t.Fatal("want an error")
	}
}

func TestCopyStopsWhenTheContextEnds(t *testing.T) {
	rcv, _ := newWorker(t, 2*B, 0, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewSender(&memLink{rcv: rcv}, Options{}).CopyDisk(ctx, bytes.NewReader(pattern(2*B)), 2*B, 0, []Extent{{0, 2 * B}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestCopyReportsAReadError(t *testing.T) {
	rcv, _ := newWorker(t, 2*B, 0, false)
	if err := NewSender(&memLink{rcv: rcv}, Options{}).CopyDisk(context.Background(), failingReader{}, 2*B, 0, []Extent{{0, 2 * B}}); err == nil {
		t.Fatal("want an error")
	}
}

type failingReader struct{}

func (failingReader) ReadAt([]byte, int64) (int, error) { return 0, errors.New("i/o error") }

func TestCopyRefusesADiskThatIsShorterThanItsSize(t *testing.T) {
	rcv, _ := newWorker(t, 4*B, 0, false)
	if err := NewSender(&memLink{rcv: rcv}, Options{}).CopyDisk(context.Background(), bytes.NewReader(pattern(2*B)), 4*B, 0, []Extent{{0, 4 * B}}); err == nil {
		t.Fatal("a short read must not be sent as zeros")
	}
}

func TestFirstCopyChoosesDisksBySizeAndRoleAndCopiesEachToItsTarget(t *testing.T) {
	dir := t.TempDir()
	boot, data, config := pattern(8*B), pattern(4*B), vfat16("config-2")
	for i := 2 * B; i < 3*B; i++ {
		boot[i] = 0
	}
	paths := map[string][]byte{"sdc": boot, "sda": data, "sdb": config}
	var disks []Disk
	for _, n := range []string{"sda", "sdb", "sdc"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, paths[n], 0o600); err != nil {
			t.Fatal(err)
		}
		size := uint64(len(paths[n]))
		if n == "sdb" {
			size = 64 << 20
		}
		disks = append(disks, Disk{Name: n, Path: p, Size: size})
	}
	h := func() (*guestlink.HashFile, error) { return guestlink.OpenHashFile(filepath.Join(t.TempDir(), "h")) }
	h0, _ := h()
	h1, _ := h()
	defer h0.Close()
	defer h1.Close()
	d0, d1 := &memDev{b: bytes.Repeat([]byte{0xEE}, 8*B)}, &memDev{b: bytes.Repeat([]byte{0xEE}, 4*B)}
	rcv := guestlink.NewReceiver([]guestlink.Target{{Dev: d0, Hashes: h0}, {Dev: d1, Hashes: h1, SkipZeros: true}})
	m := &fakeMapper{used: map[uint64][]Extent{0: {{0, B}}}}
	disks[2].Parts = []Partition{{Start: 0, Length: 8 * B, FSType: "ext4", Mount: "/"}}
	err := FirstCopy(context.Background(), NewSender(&memLink{rcv: rcv}, Options{}), disks, []uint64{8 * B, 4 * B}, m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d0.b[:B], boot[:B]) || !bytes.Equal(d0.b[B:], make([]byte, 7*B)) {
		t.Fatal("boot volume: used block copied and the rest zeroed")
	}
	if !bytes.Equal(d1.b, data) {
		t.Fatal("data volume differs")
	}
}

func TestFirstCopyStopsWhenTheGuestDisksAreNotThePlans(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sda")
	if err := os.WriteFile(p, make([]byte, B), 0o600); err != nil {
		t.Fatal(err)
	}
	rcv, _ := newWorker(t, B, 0, false)
	err := FirstCopy(context.Background(), NewSender(&memLink{rcv: rcv}, Options{}), []Disk{{Name: "sda", Path: p, Size: B}}, []uint64{2 * B}, &fakeMapper{})
	if err == nil {
		t.Fatal("want an error")
	}
}

func TestSendExtentsSendsOnlyTheExtentsAndLeavesTheRestOfTheTargetAlone(t *testing.T) {
	const blocks = 8
	size := uint64(blocks * B)
	src := pattern(int(size))
	rcv, dev := newWorker(t, int(size), 0xEE, false)
	s := NewSender(&memLink{rcv: rcv}, Options{})
	ext := []Extent{{Offset: 1 * B, Length: 2 * B}, {Offset: 5 * B, Length: B}}
	if err := s.SendExtents(context.Background(), bytes.NewReader(src), size, 0, ext); err != nil {
		t.Fatal(err)
	}
	for blk := 0; blk < blocks; blk++ {
		got, want := dev.b[blk*B:(blk+1)*B], bytes.Repeat([]byte{0xEE}, B)
		if blk == 1 || blk == 2 || blk == 5 {
			want = src[blk*B : (blk+1)*B]
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("block %d is not as expected", blk)
		}
	}
}

func TestSendExtentsSendsAnAllZeroBlockAsAZeroRangeSoItOverwritesWhatWasThere(t *testing.T) {
	size := uint64(2 * B)
	rcv, dev := newWorker(t, int(size), 0xEE, false)
	if err := NewSender(&memLink{rcv: rcv}, Options{}).SendExtents(context.Background(), bytes.NewReader(make([]byte, size)), size, 0, []Extent{{Offset: B, Length: B}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dev.b[B:], make([]byte, B)) || dev.b[0] != 0xEE {
		t.Fatal("the block that became zero must be zero on the target, and the block before it untouched")
	}
}

func TestSendExtentsWithNoExtentsSendsNothingAndDoesNotCallTheWorker(t *testing.T) {
	rcv, _ := newWorker(t, B, 0, false)
	l := &memLink{rcv: rcv}
	if err := NewSender(l, Options{}).SendExtents(context.Background(), bytes.NewReader(nil), B, 0, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("sent %d frames", len(l.sent))
	}
}

// A run of zero blocks is one zero range however many frames carry it: a window of 2 blocks cuts a gap of 5 into three frames,
// and a chunk of 1 block cuts a zero stretch of the data into more.
func TestZeroStatsCountARunOfZeroBlocksOnceHoweverManyFramesCarryIt(t *testing.T) {
	size := 14 * B
	src := pattern(size)
	for i := 8 * B; i < 10*B; i++ { // two zero blocks inside the used extent, apart from the gaps
		src[i] = 0
	}
	rcv, _ := newWorker(t, size, 0xEE, false)
	s := NewSender(&memLink{rcv: rcv}, Options{Window: 2 * B, Chunk: B})
	used := []Extent{{5 * B, 5 * B}, {12 * B, B}}
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, used); err != nil {
		t.Fatal(err)
	}
	// ranges: the gap of blocks 0-4, then the zero blocks 8-9 and the gap 10-11 that follows them (one run of four), then the gap
	// that is block 13
	if z := s.ZeroStats(0); z.Ranges != 3 || z.Bytes != (5+4+1)*B {
		t.Fatalf("zero stats %+v", z)
	}
	if z := s.ZeroStats(1); z.Ranges != 0 || z.Bytes != 0 {
		t.Fatalf("a disk that was never sent has stats %+v", z)
	}
}

// twoLinks are two streams to one worker: its receiver takes one frame at a time.
func twoLinks(rcv *guestlink.Receiver) (*memLink, *memLink) {
	mu := &sync.Mutex{}
	return &memLink{rcv: rcv, mu: mu}, &memLink{rcv: rcv, mu: mu}
}

func count(l *memLink, t guestlink.Type) int {
	n := 0
	for _, f := range l.sent {
		if f.Type == t {
			n++
		}
	}
	return n
}

func TestTwoStreamsShareTheFramesOfAWindowAndEveryStreamIsFlushedBeforeTheWindowIsConfirmed(t *testing.T) {
	size := 24 * B
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0xEE, false)
	a, b := twoLinks(rcv)
	var progress []uint64
	s := NewStreamSender([]Link{a, b}, Options{Window: 8 * B, Chunk: B, Progress: func(_ uint8, off uint64) { progress = append(progress, off) }})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dev.b, src) {
		t.Fatal("the target differs from the source")
	}
	if count(a, guestlink.TData) == 0 || count(b, guestlink.TData) == 0 {
		t.Fatalf("data on stream 1: %d, on stream 2: %d", count(a, guestlink.TData), count(b, guestlink.TData))
	}
	// three windows of 8 blocks: each ends with a flush on both streams, so neither stream's data is left unconfirmed
	if count(a, guestlink.TFlush) != 3 || count(b, guestlink.TFlush) != 3 {
		t.Fatalf("flushes %d and %d", count(a, guestlink.TFlush), count(b, guestlink.TFlush))
	}
	if len(progress) != 3 || progress[2] != uint64(size) {
		t.Fatalf("progress %v", progress)
	}
}

func TestAFlushWithNothingToSendStillGoesOnEveryStream(t *testing.T) {
	rcv, _ := newWorker(t, B, 0, false)
	a, b := twoLinks(rcv)
	if err := NewStreamSender([]Link{a, b}, Options{}).Deliver(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if count(a, guestlink.TFlush) != 1 || count(b, guestlink.TFlush) != 1 {
		t.Fatalf("flushes %d and %d", count(a, guestlink.TFlush), count(b, guestlink.TFlush))
	}
}

func TestOnlyTheStreamThatFailedIsMadeAgainAndTheWholeWindowIsSentAgain(t *testing.T) {
	size := 8 * B
	src := pattern(size)
	rcv, dev := newWorker(t, size, 0xEE, false)
	a, b := twoLinks(rcv)
	b.loseConfirms = 1
	c := &memLink{rcv: rcv, mu: a.mu}
	redials := 0
	s := NewStreamSender([]Link{a, b}, Options{Window: 8 * B, Chunk: B, Retries: 2, Redial: func(context.Context) (Link, error) { redials++; return c, nil }})
	if err := s.CopyDisk(context.Background(), bytes.NewReader(src), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	if redials != 1 || !b.closed || a.closed || !bytes.Equal(dev.b, src) {
		t.Fatalf("redials %d, failed stream closed %v, good stream closed %v", redials, b.closed, a.closed)
	}
	if count(c, guestlink.TData) == 0 || count(a, guestlink.TFlush) != 2 {
		t.Fatalf("the new stream carried %d data frames; the good stream was flushed %d times", count(c, guestlink.TData), count(a, guestlink.TFlush))
	}
}

// Passes that follow each other change the same blocks: data, then zeros, then data again. Each pass ends with a flush on every
// stream, so a later pass can never be overtaken by an earlier one that is still arriving on the other stream.
func TestLaterPassesOverwriteEarlierOnesWhateverStreamCarriedThem(t *testing.T) {
	const blocks = 40
	size := blocks * B
	src := make([]byte, size)
	rcv, dev := newWorker(t, size, 0, false)
	a, b := twoLinks(rcv)
	s := NewStreamSender([]Link{a, b}, Options{Window: 8 * B, Chunk: B})
	for pass := 1; pass <= 6; pass++ {
		var ext []Extent
		for blk := 0; blk < blocks; blk++ {
			if (blk+pass)%3 == 0 {
				continue
			}
			fill := byte(pass*16 + blk%7 + 1)
			if pass%2 == 0 && blk%2 == 0 {
				fill = 0 // the block became zero
			}
			copy(src[blk*B:(blk+1)*B], bytes.Repeat([]byte{fill}, B))
			ext = append(ext, Extent{uint64(blk * B), B})
		}
		if err := s.SendExtents(context.Background(), bytes.NewReader(src), uint64(size), 0, ext); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(dev.b, src) {
			t.Fatalf("after pass %d the target differs from the source", pass)
		}
	}
}

func TestACompareRequestGoesOnTheFirstStreamAfterTheFramesOnBothAreConfirmed(t *testing.T) {
	size := 4 * B
	rcv, _ := newWorker(t, size, 0, false)
	a, b := twoLinks(rcv)
	s := NewStreamSender([]Link{a, b}, Options{Chunk: B})
	if err := s.SendExtents(context.Background(), bytes.NewReader(pattern(size)), uint64(size), 0, []Extent{{0, uint64(size)}}); err != nil {
		t.Fatal(err)
	}
	reply, err := s.Request(context.Background(), guestlink.Frame{Type: guestlink.THashBatch, Disk: 0, Offset: 0, Payload: make([]byte, 32)}, guestlink.TDiff)
	if err != nil || reply.Type != guestlink.TDiff || count(a, guestlink.THashBatch) != 1 || count(b, guestlink.THashBatch) != 0 {
		t.Fatalf("%+v %v", reply, err)
	}
}
