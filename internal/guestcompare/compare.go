// Package guestcompare is the block checksum compare of the warm agent (spec docs/specs/2026-12-04-warm-agent.md,
// section 5). The agent reads every block of a source disk, hashes it, and sends the hashes to the worker, which keeps the
// hash of every block it wrote and answers with the blocks that differ; the agent then sends only those. It also runs the
// self-check before switchover: a difference the tracker did not mark means the tracker missed a write.
package guestcompare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// MaxListed is how many unmarked block numbers a Result names.
const MaxListed = 16

// Tracker is what the compare needs to know about the agent's write tracker for one disk.
type Tracker interface {
	// Marked says whether the tracker has marked the block since the block was last sent and confirmed.
	Marked(disk uint8, block uint64) bool
	// MarkUntrusted records that the tracker missed a write on this disk: every later pass on it is a checksum compare.
	MarkUntrusted(disk uint8)
}

// Options tune a compare. The zero value compares the whole disk without a self-check and without a rate cap.
type Options struct {
	// BatchBlocks is how many blocks are read, hashed and sent in one batch (default 256, 16 MiB).
	BatchBlocks int
	// MiBPerSec caps the read rate; zero means no cap.
	MiBPerSec float64
	// Tracker turns on the self-check: a differing block that the tracker did not mark counts as unmarked.
	Tracker Tracker
	// Written limits the self-check to these byte ranges (aligned, sorted); nil means every block. Sectors never
	// written read differently each time on Classic bare metal RAID 1 (D272), so there the caller passes the written
	// regions, such as guestcopy.UsedExtents.
	Written []guestcopy.Extent
	// Only limits what is read, compared and sent to these byte ranges (aligned, sorted, as guestcopy.UsedExtents returns
	// them); nil means the whole disk. The first copy sends a filesystem's free space as zeros, so the blocks outside the
	// ranges are ones the worker was never given, and the source's free space holds what deleted files left (#644).
	Only []guestcopy.Extent

	now   func() time.Time
	sleep func(time.Duration)
}

// Result is what a compare found.
type Result struct {
	Blocks    uint64 // blocks read
	Differing uint64 // blocks that differed and were sent
	Sent      uint64 // bytes sent
	// UnmarkedCount is the differing blocks in written regions that the tracker had not marked; Unmarked names the first
	// MaxListed of them.
	UnmarkedCount uint64
	Unmarked      []uint64
	// Untrusted is set when the tracker was marked untrusted for this disk.
	Untrusted bool
}

var zeroSum = sha256.Sum256(make([]byte, guestlink.BlockSize))

// Compare reads src, a disk of size bytes, hashes each block, asks the worker which blocks differ, and sends those through
// s, confirmed after a flush. Nothing is written to src. A cap in opt applies to the reads.
func Compare(ctx context.Context, s *guestcopy.Sender, src io.ReaderAt, size uint64, disk uint8, opt Options) (Result, error) {
	if opt.BatchBlocks <= 0 {
		opt.BatchBlocks = 256
	}
	if opt.now == nil {
		opt.now, opt.sleep = time.Now, time.Sleep
	}
	src = newThrottle(src, opt.MiBPerSec, opt.now, opt.sleep)
	var res Result
	buf := make([]byte, opt.BatchBlocks*guestlink.BlockSize)
	zero := make([]byte, guestlink.BlockSize)
	regions := opt.Only
	if regions == nil {
		regions = []guestcopy.Extent{{Length: size}}
	}
	for _, e := range regions {
		if err := compareRegion(ctx, s, src, size, disk, e, buf, zero, opt, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

// compareRegion compares the blocks of one aligned region of the disk, in batches.
func compareRegion(ctx context.Context, s *guestcopy.Sender, src io.ReaderAt, size uint64, disk uint8, e guestcopy.Extent, buf, zero []byte, opt Options, res *Result) error {
	end := min(e.Offset+e.Length, size)
	for off := e.Offset; off < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(uint64(len(buf)), end-off)
		if got, err := src.ReadAt(buf[:n], int64(off)); got < int(n) {
			if err == nil || errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("reading disk %d at %d: %w", disk, off, err)
		}
		batch := buf[:n]
		blocks := (len(batch) + guestlink.BlockSize - 1) / guestlink.BlockSize
		hashes := make([]byte, 0, blocks*sha256.Size)
		for i := 0; i < blocks; i++ {
			hashes = append(hashes, blockSum(blockAt(batch, i), zero)...)
		}
		first := off / guestlink.BlockSize
		reply, err := s.Request(ctx, guestlink.Frame{Type: guestlink.THashBatch, Disk: disk, Offset: first, Payload: hashes}, guestlink.TDiff)
		if err != nil {
			return err
		}
		diff, err := parseDiff(reply.Payload, blocks)
		if err != nil {
			return err
		}
		res.Blocks += uint64(blocks)
		if len(diff) > 0 {
			sent, err := sendDiff(ctx, s, batch, first, disk, diff, zero)
			if err != nil {
				return err
			}
			res.Differing += uint64(len(diff))
			res.Sent += sent
		}
		opt.selfCheck(res, disk, first, diff)
		off += n
	}
	return nil
}

func blockAt(batch []byte, i int) []byte {
	return batch[i*guestlink.BlockSize : min((i+1)*guestlink.BlockSize, len(batch))]
}

// blockSum is the SHA-256 of a block; an all-zero block gets the known value without hashing it.
func blockSum(b, zero []byte) []byte {
	if bytes.Equal(b, zero[:len(b)]) {
		if len(b) == guestlink.BlockSize {
			return zeroSum[:]
		}
		sum := sha256.Sum256(zero[:len(b)])
		return sum[:]
	}
	sum := sha256.Sum256(b)
	return sum[:]
}

func parseDiff(payload []byte, blocks int) ([]int, error) {
	if len(payload)%4 != 0 {
		return nil, errors.New("the worker's answer is not whole block numbers")
	}
	diff := make([]int, 0, len(payload)/4)
	for i := 0; i < len(payload); i += 4 {
		n := binary.BigEndian.Uint32(payload[i:])
		if int(n) >= blocks {
			return nil, fmt.Errorf("the worker named block %d of a batch of %d", n, blocks)
		}
		diff = append(diff, int(n))
	}
	return diff, nil
}

// maxRunBlocks keeps a data frame at 1 MiB, well under the frame limit.
const maxRunBlocks = 16

// sendDiff sends the differing blocks of a batch, adjacent blocks of the same kind as one frame (all-zero blocks as zero
// ranges), and returns when the worker has confirmed them after a flush. It returns the bytes sent.
func sendDiff(ctx context.Context, s *guestcopy.Sender, batch []byte, first uint64, disk uint8, diff []int, zero []byte) (uint64, error) {
	var frames []guestlink.Frame
	var sent uint64
	for i := 0; i < len(diff); {
		isZero := bytes.Equal(blockAt(batch, diff[i]), zero[:len(blockAt(batch, diff[i]))])
		j := i + 1
		for j < len(diff) && j-i < maxRunBlocks && diff[j] == diff[j-1]+1 {
			b := blockAt(batch, diff[j])
			if bytes.Equal(b, zero[:len(b)]) != isZero {
				break
			}
			j++
		}
		start := diff[i] * guestlink.BlockSize
		end := min((diff[j-1]+1)*guestlink.BlockSize, len(batch))
		f := guestlink.Frame{Disk: disk, Offset: first*guestlink.BlockSize + uint64(start)}
		if isZero {
			f.Type, f.Length = guestlink.TZero, uint32(end-start)
		} else {
			f.Type, f.Payload = guestlink.TData, batch[start:end]
		}
		frames = append(frames, f)
		sent += uint64(end - start)
		i = j
	}
	return sent, s.Deliver(ctx, frames)
}

// selfCheck counts the differing blocks of a batch that lie in written regions and that the tracker did not mark. The
// first one marks the tracker untrusted.
func (o Options) selfCheck(res *Result, disk uint8, first uint64, diff []int) {
	if o.Tracker == nil {
		return
	}
	for _, d := range diff {
		block := first + uint64(d)
		if !o.written(block) || o.Tracker.Marked(disk, block) {
			continue
		}
		res.UnmarkedCount++
		if len(res.Unmarked) < MaxListed {
			res.Unmarked = append(res.Unmarked, block)
		}
		if !res.Untrusted {
			res.Untrusted = true
			o.Tracker.MarkUntrusted(disk)
		}
	}
}

func (o Options) written(block uint64) bool {
	if o.Written == nil {
		return true
	}
	off := block * guestlink.BlockSize
	i := sort.Search(len(o.Written), func(i int) bool { return o.Written[i].Offset+o.Written[i].Length > off })
	return i < len(o.Written) && o.Written[i].Offset <= off
}
