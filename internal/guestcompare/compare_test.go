package guestcompare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

const B = guestlink.BlockSize

type memDev struct{ b []byte }

func (m *memDev) WriteAt(p []byte, off int64) (int, error) { copy(m.b[off:], p); return len(p), nil }
func (m *memDev) Sync() error                              { return nil }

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

func (l *memLink) count(t guestlink.Type) (n int) {
	for _, f := range l.sent {
		if f.Type == t {
			n++
		}
	}
	return
}

func pattern(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i*7 + i/B + 1)
	}
	return b
}

// copied returns a worker that holds a first copy of src, and the link to it.
func copied(t *testing.T, src []byte) (*memLink, *memDev) {
	t.Helper()
	dev := &memDev{b: make([]byte, len(src))}
	h, err := guestlink.OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	l := &memLink{rcv: guestlink.NewReceiver([]guestlink.Target{{Dev: dev, Hashes: h}})}
	err = guestcopy.NewSender(l, guestcopy.Options{}).CopyDisk(context.Background(), bytes.NewReader(src), uint64(len(src)), 0, []guestcopy.Extent{{Offset: 0, Length: uint64(len(src))}})
	if err != nil {
		t.Fatal(err)
	}
	l.sent = nil
	return l, dev
}

func run(t *testing.T, l *memLink, src []byte, opt Options) Result {
	t.Helper()
	res, err := Compare(context.Background(), guestcopy.NewSender(l, guestcopy.Options{}), bytes.NewReader(src), uint64(len(src)), 0, opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestAnUnchangedDiskSendsOnlyHashes(t *testing.T) {
	src := pattern(6*B + 10)
	l, _ := copied(t, src)
	res := run(t, l, src, Options{})
	if res.Blocks != 7 || res.Differing != 0 || res.Sent != 0 {
		t.Fatalf("%+v", res)
	}
	if l.count(guestlink.TData) != 0 || l.count(guestlink.TZero) != 0 || l.count(guestlink.TFlush) != 0 {
		t.Fatal("nothing but hash batches may be sent when nothing differs")
	}
}

func TestOnlyDifferingBlocksAreSentAndTheWorkerEndsEqual(t *testing.T) {
	src := pattern(8 * B)
	l, dev := copied(t, src)
	changed := append([]byte(nil), src...)
	for _, blk := range []int{2, 3, 6} {
		for i := blk * B; i < (blk+1)*B; i++ {
			changed[i] ^= 0x5a
		}
	}
	res := run(t, l, changed, Options{})
	if res.Differing != 3 || res.Sent != 3*B {
		t.Fatalf("%+v", res)
	}
	if !bytes.Equal(dev.b, changed) {
		t.Fatal("the worker does not match the source")
	}
	if l.count(guestlink.TData) != 2 || l.count(guestlink.TFlush) != 1 {
		t.Fatalf("want two runs and one confirmed flush, got %d data frames and %d flushes", l.count(guestlink.TData), l.count(guestlink.TFlush))
	}
}

func TestABlockThatBecameZeroIsSentAsAZeroRangeAndHashedAsTheKnownValue(t *testing.T) {
	src := pattern(4 * B)
	for i := B; i < 2*B; i++ {
		src[i] = 0
	}
	l, dev := copied(t, pattern(4*B))
	run(t, l, src, Options{})
	if !bytes.Equal(dev.b, src) || l.count(guestlink.TZero) != 1 {
		t.Fatal("the zero block must arrive as a zero range")
	}
	var batch guestlink.Frame
	for _, f := range l.sent {
		if f.Type == guestlink.THashBatch {
			batch = f
		}
	}
	zero := sha256.Sum256(make([]byte, B))
	if !bytes.Equal(batch.Payload[sha256.Size:2*sha256.Size], zero[:]) {
		t.Fatal("a zero block must hash to the known value")
	}
}

func TestHashBatchesCarryTheirFirstBlockNumber(t *testing.T) {
	src := pattern(5 * B)
	l, _ := copied(t, src)
	run(t, l, src, Options{BatchBlocks: 2})
	var offsets []uint64
	for _, f := range l.sent {
		if f.Type == guestlink.THashBatch {
			offsets = append(offsets, f.Offset)
		}
	}
	if len(offsets) != 3 || offsets[0] != 0 || offsets[1] != 2 || offsets[2] != 4 {
		t.Fatalf("offsets %v", offsets)
	}
}

func TestADiskTheWorkerNeverReceivedIsSentWhole(t *testing.T) {
	src := pattern(3 * B)
	dev := &memDev{b: make([]byte, len(src))}
	h, _ := guestlink.OpenHashFile(filepath.Join(t.TempDir(), "h"))
	defer h.Close()
	l := &memLink{rcv: guestlink.NewReceiver([]guestlink.Target{{Dev: dev, Hashes: h}})}
	res := run(t, l, src, Options{})
	if res.Differing != 3 || !bytes.Equal(dev.b, src) {
		t.Fatalf("%+v", res)
	}
}

func TestACompareContinuesOnANewLinkAfterAFailure(t *testing.T) {
	src := pattern(4 * B)
	l, dev := copied(t, src)
	changed := append([]byte(nil), src...)
	changed[0] ^= 1
	first := &memLink{rcv: l.rcv, failSends: true}
	second := &memLink{rcv: l.rcv}
	s := guestcopy.NewSender(first, guestcopy.Options{Redial: func(context.Context) (guestcopy.Link, error) { return second, nil }})
	if _, err := Compare(context.Background(), s, bytes.NewReader(changed), uint64(len(changed)), 0, Options{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dev.b, changed) {
		t.Fatal("the worker does not match the source")
	}
}

func TestADifferenceNumberOutsideTheBatchIsRefused(t *testing.T) {
	src := pattern(2 * B)
	l, _ := copied(t, src)
	bad := &lyingLink{memLink: l}
	if _, err := Compare(context.Background(), guestcopy.NewSender(bad, guestcopy.Options{}), bytes.NewReader(src), uint64(len(src)), 0, Options{}); err == nil {
		t.Fatal("want an error")
	}
}

type lyingLink struct{ *memLink }

func (l *lyingLink) Send(f guestlink.Frame) error {
	if f.Type == guestlink.THashBatch {
		l.replies = append(l.replies, guestlink.Frame{Type: guestlink.TDiff, Disk: f.Disk, Offset: f.Offset, Payload: []byte{0, 0, 0, 9}})
		return nil
	}
	return l.memLink.Send(f)
}

// readLog is a source that notes which blocks were read.
type readLog struct {
	src  []byte
	read map[int]bool
}

func (r *readLog) ReadAt(p []byte, off int64) (int, error) {
	for b := int(off) / B; b*B < int(off)+len(p); b++ {
		r.read[b] = true
	}
	return bytes.NewReader(r.src).ReadAt(p, off)
}

// The first copy sends only the blocks a filesystem uses and a zero range for the rest, so the worker holds zeros where the
// source's free space still holds what deleted files left. A compare that sent those blocks would send gigabytes the
// filesystem never reads (#644): it reads and sends only the regions it is given.
func TestACompareOfRegionsReadsAndSendsOnlyThoseBlocks(t *testing.T) {
	src := pattern(10 * B)
	l, dev := copied(t, src)
	changed := change(src, 1, 4, 6, 8)
	log := &readLog{src: changed, read: map[int]bool{}}
	res, err := Compare(context.Background(), guestcopy.NewSender(l, guestcopy.Options{}), log, uint64(len(changed)), 0,
		Options{Only: []guestcopy.Extent{{Offset: 0, Length: 3 * B}, {Offset: 4 * B, Length: 2 * B}, {Offset: 9 * B, Length: B}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Blocks != 6 || res.Differing != 2 || res.Sent != 2*B {
		t.Fatalf("%+v", res)
	}
	for _, b := range []int{3, 6, 7, 8} {
		if log.read[b] {
			t.Fatalf("block %d lies outside the regions and was read", b)
		}
	}
	for _, b := range []int{1, 4} {
		if !bytes.Equal(dev.b[b*B:(b+1)*B], changed[b*B:(b+1)*B]) {
			t.Fatalf("block %d is in a region and differed, but the worker does not hold it now", b)
		}
	}
	for _, b := range []int{6, 8} {
		if !bytes.Equal(dev.b[b*B:(b+1)*B], src[b*B:(b+1)*B]) {
			t.Fatalf("block %d lies outside the regions and was sent", b)
		}
	}
}

func TestARegionThatEndsInAShortLastBlockIsComparedWhole(t *testing.T) {
	src := pattern(3*B + 100)
	l, dev := copied(t, src)
	changed := append([]byte(nil), src...)
	changed[3*B+50] ^= 1
	res := run(t, l, changed, Options{Only: []guestcopy.Extent{{Offset: 3 * B, Length: 100}}})
	if res.Blocks != 1 || res.Differing != 1 || !bytes.Equal(dev.b, changed) {
		t.Fatalf("%+v", res)
	}
}
