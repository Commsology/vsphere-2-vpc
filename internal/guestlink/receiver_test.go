package guestlink

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"path/filepath"
	"testing"
)

type memDev struct {
	b        []byte
	synced   int
	failSync bool
}

func (m *memDev) WriteAt(p []byte, off int64) (int, error) { copy(m.b[off:], p); return len(p), nil }
func (m *memDev) Sync() error {
	m.synced++
	if m.failSync {
		return errSync
	}
	return nil
}

var errSync = &syncErr{}

type syncErr struct{}

func (*syncErr) Error() string { return "sync failed" }

func newRecv(t *testing.T, size int) (*Receiver, *memDev, string) {
	t.Helper()
	d := &memDev{b: make([]byte, size)}
	p := filepath.Join(t.TempDir(), "hashes")
	h, err := OpenHashFile(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return NewReceiver([]Target{{Dev: d, Hashes: h, SkipZeros: false}}), d, p
}

func TestDataIsWrittenAtItsOffset(t *testing.T) {
	r, d, _ := newRecv(t, 3*BlockSize)
	data := bytes.Repeat([]byte{7}, BlockSize)
	if _, err := r.Handle(Frame{Type: TData, Offset: BlockSize, Payload: data}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d.b[BlockSize:2*BlockSize], data) || d.b[0] != 0 {
		t.Fatal("wrong bytes written")
	}
}

func TestMisalignedDataIsRefused(t *testing.T) {
	r, _, _ := newRecv(t, 2*BlockSize)
	if _, err := r.Handle(Frame{Type: TData, Offset: 10, Payload: []byte("x")}); err == nil {
		t.Fatal("want an error")
	}
}

func TestFlushIsConfirmedOnlyAfterTheDeviceIsSynced(t *testing.T) {
	r, d, _ := newRecv(t, BlockSize)
	rep, err := r.Handle(Frame{Type: TFlush, Offset: 42})
	if err != nil {
		t.Fatal(err)
	}
	if rep == nil || rep.Type != TConfirm || rep.Offset != 42 || d.synced != 1 {
		t.Fatalf("reply %+v synced %d", rep, d.synced)
	}
}

func TestAFailedSyncIsNotConfirmed(t *testing.T) {
	r, d, _ := newRecv(t, BlockSize)
	d.failSync = true
	rep, err := r.Handle(Frame{Type: TFlush, Offset: 1})
	if err == nil || rep != nil {
		t.Fatalf("rep %+v err %v", rep, err)
	}
}

func TestZeroRangeWritesZerosOverOldData(t *testing.T) {
	r, d, _ := newRecv(t, 2*BlockSize)
	copy(d.b, bytes.Repeat([]byte{9}, 2*BlockSize))
	if _, err := r.Handle(Frame{Type: TZero, Offset: 0, Length: 2 * BlockSize}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d.b, make([]byte, 2*BlockSize)) {
		t.Fatal("not zeroed")
	}
}

func TestZeroRangeIsSkippedOnABlankDataVolume(t *testing.T) {
	d := &memDev{b: bytes.Repeat([]byte{9}, BlockSize)}
	h, _ := OpenHashFile(filepath.Join(t.TempDir(), "h"))
	defer h.Close()
	r := NewReceiver([]Target{{Dev: d, Hashes: h, SkipZeros: true}})
	if _, err := r.Handle(Frame{Type: TZero, Length: BlockSize}); err != nil {
		t.Fatal(err)
	}
	if d.b[0] != 9 {
		t.Fatal("a blank volume should not be written")
	}
}

func hashes(blocks ...[]byte) []byte {
	var out []byte
	for _, b := range blocks {
		s := sha256.Sum256(b)
		out = append(out, s[:]...)
	}
	return out
}

func TestHashBatchAnswersWithTheBlocksThatDiffer(t *testing.T) {
	r, _, _ := newRecv(t, 3*BlockSize)
	a := bytes.Repeat([]byte{1}, BlockSize)
	b := bytes.Repeat([]byte{2}, BlockSize)
	_, _ = r.Handle(Frame{Type: TData, Offset: 0, Payload: append(append([]byte{}, a...), b...)})
	changed := bytes.Repeat([]byte{3}, BlockSize)
	never := bytes.Repeat([]byte{0}, BlockSize)
	// blocks 0 same, 1 changed, 2 never written by the worker
	rep, err := r.Handle(Frame{Type: THashBatch, Offset: 0, Payload: hashes(a, changed, never)})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Type != TDiff || len(rep.Payload) != 8 {
		t.Fatalf("reply %+v", rep)
	}
	got := []uint32{binary.BigEndian.Uint32(rep.Payload[0:4]), binary.BigEndian.Uint32(rep.Payload[4:8])}
	if got[0] != 1 || got[1] != 2 {
		t.Fatalf("differing blocks %v", got)
	}
}

func TestZeroedBlocksCompareEqualToAKnownZeroHash(t *testing.T) {
	r, _, _ := newRecv(t, BlockSize)
	_, _ = r.Handle(Frame{Type: TZero, Length: BlockSize})
	rep, _ := r.Handle(Frame{Type: THashBatch, Payload: hashes(make([]byte, BlockSize))})
	if len(rep.Payload) != 0 {
		t.Fatalf("zero block reported as different: %v", rep.Payload)
	}
}

func TestHashesSurviveAReopen(t *testing.T) {
	r, _, p := newRecv(t, BlockSize)
	data := bytes.Repeat([]byte{5}, BlockSize)
	_, _ = r.Handle(Frame{Type: TData, Payload: data})
	if _, err := r.Handle(Frame{Type: TFlush, Offset: 1}); err != nil {
		t.Fatal(err)
	}
	h2, err := OpenHashFile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()
	got, err := h2.Get(0)
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(data); got != want {
		t.Fatal("hash not kept")
	}
}

func TestAnUnknownDiskIsRefused(t *testing.T) {
	r, _, _ := newRecv(t, BlockSize)
	if _, err := r.Handle(Frame{Type: TData, Disk: 5, Payload: make([]byte, BlockSize)}); err == nil {
		t.Fatal("want an error")
	}
}

func TestABlockThatBecomesZeroIsZeroedOnABlankDataVolumeInALaterPass(t *testing.T) {
	d := &memDev{b: make([]byte, 2*BlockSize)}
	h, _ := OpenHashFile(filepath.Join(t.TempDir(), "h"))
	defer h.Close()
	r := NewReceiver([]Target{{Dev: d, Hashes: h, SkipZeros: true}})
	data := bytes.Repeat([]byte{9}, 2*BlockSize)
	// first pass: block 0 holds data, block 1 is zero on the source and skipped
	_, _ = r.Handle(Frame{Type: TData, Offset: 0, Payload: data[:BlockSize]})
	_, _ = r.Handle(Frame{Type: TZero, Offset: BlockSize, Length: BlockSize})
	// a later pass: block 0 became zero on the source
	_, _ = r.Handle(Frame{Type: TZero, Offset: 0, Length: BlockSize})
	if !bytes.Equal(d.b[:BlockSize], make([]byte, BlockSize)) {
		t.Fatal("a block that became zero on the source still holds old data on the target")
	}
}

func TestAZeroRangeOverAZeroBlockIsStillSkippedOnABlankDataVolume(t *testing.T) {
	d := &countDev{memDev: memDev{b: make([]byte, BlockSize)}}
	h, _ := OpenHashFile(filepath.Join(t.TempDir(), "h"))
	defer h.Close()
	r := NewReceiver([]Target{{Dev: d, Hashes: h, SkipZeros: true}})
	_, _ = r.Handle(Frame{Type: TZero, Length: BlockSize})
	_, _ = r.Handle(Frame{Type: TZero, Length: BlockSize})
	if d.writes != 0 {
		t.Fatalf("%d writes for a block that was already zero", d.writes)
	}
}

type countDev struct {
	memDev
	writes int
}

func (c *countDev) WriteAt(p []byte, off int64) (int, error) {
	c.writes++
	return c.memDev.WriteAt(p, off)
}

// A worker that replaced a lost one has the target volumes but not the hash file: the file is rebuilt by reading the volume.
func TestHashesRebuiltFromAVolumeLetACompareFindOnlyWhatDiffers(t *testing.T) {
	vol := make([]byte, 6*BlockSize)
	for i := range vol {
		vol[i] = byte(i/BlockSize*3 + 1)
	}
	for i := 4 * BlockSize; i < 5*BlockSize; i++ {
		vol[i] = 0 // a block of zeros on the volume
	}
	h, err := OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Rebuild(bytes.NewReader(vol), uint64(len(vol))); err != nil {
		t.Fatal(err)
	}
	r := NewReceiver([]Target{{Dev: &memDev{b: make([]byte, len(vol))}, Hashes: h}})
	source := append([]byte(nil), vol...)
	source[2*BlockSize] ^= 0xFF                         // changed while the worker was gone
	source[4*BlockSize] = 9                             // a zero block that became data
	copy(source[5*BlockSize:], make([]byte, BlockSize)) // a block that became zero
	var blocks [][]byte
	for i := 0; i < 6; i++ {
		blocks = append(blocks, source[i*BlockSize:(i+1)*BlockSize])
	}
	rep, err := r.Handle(Frame{Type: THashBatch, Offset: 0, Payload: hashes(blocks...)})
	if err != nil {
		t.Fatal(err)
	}
	var got []uint32
	for i := 0; i < len(rep.Payload); i += 4 {
		got = append(got, binary.BigEndian.Uint32(rep.Payload[i:]))
	}
	if len(got) != 3 || got[0] != 2 || got[1] != 4 || got[2] != 5 {
		t.Fatalf("differing blocks %v, want 2 4 5", got)
	}
	// an unchanged zero block compares equal, so the receiver may still skip a zero range over it on a blank data volume
	rep, _ = r.Handle(Frame{Type: THashBatch, Offset: 0, Payload: hashes(vol[:BlockSize])})
	if len(rep.Payload) != 0 {
		t.Fatalf("an unchanged block differs: %v", rep.Payload)
	}
}

func TestRebuildReplacesWhatTheFileHeldAndStopsAtTheSize(t *testing.T) {
	vol := bytes.Repeat([]byte{7}, 4*BlockSize)
	h, err := OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	_ = h.Put(0, sha256.Sum256([]byte("stale")))
	_ = h.Put(3, sha256.Sum256([]byte("stale")))
	if err := h.Rebuild(bytes.NewReader(vol), 3*BlockSize); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(vol[:BlockSize])
	for n := uint64(0); n < 3; n++ {
		if got, _ := h.Get(n); got != want {
			t.Fatalf("block %d not rebuilt", n)
		}
	}
	if got, _ := h.Get(3); got != sha256.Sum256([]byte("stale")) {
		t.Fatal("a block past the size was touched")
	}
}

func TestRebuildHashesAPartialLastBlockByItsLength(t *testing.T) {
	vol := bytes.Repeat([]byte{7}, BlockSize+100)
	h, err := OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Rebuild(bytes.NewReader(vol), uint64(len(vol))); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.Get(1); got != sha256.Sum256(vol[BlockSize:]) {
		t.Fatal("the short last block was hashed at the wrong length")
	}
}

func TestRebuildFailsWhenTheVolumeCannotBeReadToItsSize(t *testing.T) {
	h, err := OpenHashFile(filepath.Join(t.TempDir(), "hashes"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Rebuild(bytes.NewReader(make([]byte, BlockSize)), 3*BlockSize); err == nil {
		t.Fatal("a volume shorter than its size was accepted")
	}
}
