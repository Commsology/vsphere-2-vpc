package guestlink

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// Device is a target volume or drive the worker writes with positional writes and flushes on request.
type Device interface {
	io.WriterAt
	Sync() error
}

// HashFile keeps the SHA-256 of every block the worker wrote, 32 bytes per block, so a compare reads only the source
// (spec 5, D253). A block never written holds 32 zero bytes, which no real block hashes to.
type HashFile struct{ f *os.File }

// OpenHashFile opens or creates the file.
func OpenHashFile(path string) (*HashFile, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return &HashFile{f: f}, nil
}

// Get returns the hash kept for block n; all zero if none.
func (h *HashFile) Get(n uint64) ([sha256.Size]byte, error) {
	var out [sha256.Size]byte
	_, err := h.f.ReadAt(out[:], int64(n)*sha256.Size)
	if errors.Is(err, io.EOF) {
		return out, nil
	}
	return out, err
}

// Put keeps the hash of block n.
func (h *HashFile) Put(n uint64, sum [sha256.Size]byte) error {
	_, err := h.f.WriteAt(sum[:], int64(n)*sha256.Size)
	return err
}

// Rebuild reads size bytes of a target volume and keeps the hash of every block, in place of whatever the file held for those
// blocks. A worker that replaced a lost one has the volumes but not their hash file, so a compare would find every block
// different; after a rebuild it finds only the blocks that changed (spec 11). A block of zeros gets the known zero hash without
// being hashed, and a short last block is hashed at its own length, as the agent hashes it.
func (h *HashFile) Rebuild(vol io.ReaderAt, size uint64) error {
	const batch = 256 // blocks read at once: 16 MiB
	buf := make([]byte, batch*BlockSize)
	zero := make([]byte, BlockSize)
	for off := uint64(0); off < size; {
		n := min(uint64(len(buf)), size-off)
		if got, err := vol.ReadAt(buf[:n], int64(off)); got < int(n) {
			if err == nil || errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("reading the volume at %d: %w", off, err)
		}
		sums := make([]byte, 0, (n+BlockSize-1)/BlockSize*sha256.Size)
		for at := uint64(0); at < n; at += BlockSize {
			b := buf[at:min(at+BlockSize, n)]
			sum := zeroSum
			if len(b) < BlockSize || !bytes.Equal(b, zero) {
				sum = sha256.Sum256(b)
			}
			sums = append(sums, sum[:]...)
		}
		if _, err := h.f.WriteAt(sums, int64(off/BlockSize)*sha256.Size); err != nil {
			return err
		}
		off += n
	}
	return nil
}

// Sync flushes the file.
func (h *HashFile) Sync() error { return h.f.Sync() }

// Close closes the file.
func (h *HashFile) Close() error { return h.f.Close() }

// Target is one disk the receiver writes.
type Target struct {
	Dev    Device
	Hashes *HashFile
	// SkipZeros skips a zero range over a block the worker has not written or has only zeroed, for a blank data volume
	// that already reads as zeros (spec 8.3, main spec 7, D284). A block that holds data the worker wrote is zeroed. The
	// boot volume starts as a stock image, so there every zero range must be written.
	SkipZeros bool
}

// Receiver applies frames from the agent to the targets. It is not safe for concurrent use on one target; the caller
// serialises the frames of one stream.
type Receiver struct {
	targets  []Target
	progress []DiskProgress
	ends     map[uint8]uint64 // the highest end noted on each disk (noteEnd)
	// Now is the clock for LastConfirmed; nil means time.Now.
	Now func() time.Time
}

// DiskProgress is how much of a disk the worker has received: Written is every byte of data and zero range since the move
// began, Confirmed the part of it that a flush has put on the device, and LastConfirmed when that flush ended.
type DiskProgress struct {
	Written, Confirmed uint64
	LastConfirmed      time.Time
}

// NewReceiver returns a receiver for the disks, numbered by their position.
func NewReceiver(targets []Target) *Receiver {
	return &Receiver{targets: targets, progress: make([]DiskProgress, len(targets))}
}

// Progress is the progress of each disk, in order.
func (r *Receiver) Progress() []DiskProgress { return append([]DiskProgress(nil), r.progress...) }

func (r *Receiver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

var zeroSum = sha256.Sum256(make([]byte, BlockSize))

// Handle applies one frame and returns the reply the agent is waiting for, if any. A flush is confirmed only after every
// device and hash file has synced, so the agent can resend anything not confirmed (writes are idempotent).
func (r *Receiver) Handle(f Frame) (*Frame, error) {
	if f.Type == TFlush {
		for i, t := range r.targets {
			if err := t.Dev.Sync(); err != nil {
				return nil, fmt.Errorf("sync of disk %d failed: %w", i, err)
			}
			if err := t.Hashes.Sync(); err != nil {
				return nil, fmt.Errorf("sync of hashes of disk %d failed: %w", i, err)
			}
		}
		at := r.now()
		for i := range r.progress {
			r.progress[i].Confirmed, r.progress[i].LastConfirmed = r.progress[i].Written, at
		}
		return &Frame{Type: TConfirm, Offset: f.Offset}, nil
	}
	if int(f.Disk) >= len(r.targets) {
		return nil, fmt.Errorf("disk %d is not part of this move", f.Disk)
	}
	r.noteEnd(f)
	t := r.targets[f.Disk]
	switch f.Type {
	case TData:
		r.progress[f.Disk].Written += uint64(len(f.Payload))
		return nil, r.data(t, f)
	case TZero:
		r.progress[f.Disk].Written += uint64(f.Length)
		return nil, r.zero(t, f)
	case THashBatch:
		return r.compare(t, f)
	}
	return nil, fmt.Errorf("frame type %d is not accepted by the worker", f.Type)
}

func (r *Receiver) data(t Target, f Frame) error {
	if f.Offset%BlockSize != 0 {
		return fmt.Errorf("data at offset %d is not on a %d-byte block", f.Offset, BlockSize)
	}
	if _, err := t.Dev.WriteAt(f.Payload, int64(f.Offset)); err != nil {
		return err
	}
	for i := 0; i*BlockSize < len(f.Payload); i++ {
		end := min((i+1)*BlockSize, len(f.Payload))
		if err := t.Hashes.Put(f.Offset/BlockSize+uint64(i), sha256.Sum256(f.Payload[i*BlockSize:end])); err != nil {
			return err
		}
	}
	return nil
}

func (r *Receiver) zero(t Target, f Frame) error {
	if f.Offset%BlockSize != 0 {
		return fmt.Errorf("zero range at offset %d is not on a %d-byte block", f.Offset, BlockSize)
	}
	zeros := make([]byte, BlockSize)
	for done := uint64(0); done < uint64(f.Length); done += BlockSize {
		n := min(uint64(f.Length)-done, BlockSize)
		block := (f.Offset + done) / BlockSize
		sum := zeroSum
		if n < BlockSize {
			sum = sha256.Sum256(zeros[:n])
		}
		skip := false
		if t.SkipZeros {
			kept, err := t.Hashes.Get(block)
			if err != nil {
				return err
			}
			skip = kept == [sha256.Size]byte{} || kept == sum
		}
		if !skip {
			if _, err := t.Dev.WriteAt(zeros[:n], int64(f.Offset+done)); err != nil {
				return err
			}
		}
		if err := t.Hashes.Put(block, sum); err != nil {
			return err
		}
	}
	return nil
}

func (r *Receiver) compare(t Target, f Frame) (*Frame, error) {
	if len(f.Payload)%sha256.Size != 0 {
		return nil, errors.New("a hash batch must hold whole 32-byte hashes")
	}
	var diff []byte
	for i := 0; i*sha256.Size < len(f.Payload); i++ {
		kept, err := t.Hashes.Get(f.Offset + uint64(i))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(kept[:], f.Payload[i*sha256.Size:(i+1)*sha256.Size]) {
			diff = binary.BigEndian.AppendUint32(diff, uint32(i))
		}
	}
	return &Frame{Type: TDiff, Disk: f.Disk, Offset: f.Offset, Payload: diff}, nil
}
