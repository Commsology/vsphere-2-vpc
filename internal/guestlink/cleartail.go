package guestlink

import (
	"errors"
	"fmt"
	"io"
)

// A target volume is bigger than the disk written onto it (VPC sizes are whole GB) and can hold what an earlier user of its
// storage left, such as a backup GPT header in its last sector. libguestfs reads that header in preference to the disk that was
// written, so the conversion fails with "invalid main GPT header, but valid backup". ClearTail is the receiver's counterpart of
// the fetch scripts' clear_tail (internal/worker/scripts/clear-tail.sh), with the same rules.

const (
	tailFirst = 1 << 20 // the part of a large gap zeroed after the written bytes, and the part at the end of the volume
	tailLimit = 2 << 30 // a gap up to this size is zeroed whole
)

// ZeroRange writes zeros over n bytes of dev from off.
func ZeroRange(dev io.WriterAt, off, n int64) error {
	zeros := make([]byte, min(n, 1<<20))
	for n > 0 {
		step := min(n, int64(len(zeros)))
		if _, err := dev.WriteAt(zeros[:step], off); err != nil {
			return err
		}
		off, n = off+step, n-step
	}
	return nil
}

// ClearTail zeroes what lies after the first written bytes of a volume of size bytes, and returns how many bytes it zeroed. When
// the gap to the end of the volume is at most 2 GiB all of it is zeroed; when it is larger, the first MiB of it and the last MiB
// of the volume. A written byte is never touched. A written size of 0, or one that does not fit the volume, is refused.
func ClearTail(dev io.WriterAt, size, written int64) (int64, error) {
	switch {
	case written <= 0:
		return 0, errors.New("clear tail: the written size is 0")
	case size <= 0:
		return 0, errors.New("clear tail: the size of the volume is not known")
	case written > size:
		return 0, fmt.Errorf("clear tail: %d written bytes do not fit the volume (%d bytes)", written, size)
	}
	gap := size - written
	if gap <= tailLimit {
		return gap, ZeroRange(dev, written, gap)
	}
	if err := ZeroRange(dev, written, tailFirst); err != nil {
		return 0, err
	}
	if err := ZeroRange(dev, size-tailFirst, tailFirst); err != nil {
		return 0, err
	}
	return 2 * tailFirst, nil
}

// ClearEnds zeroes the first and the last MiB of a volume of size bytes (all of it when it is smaller than 2 MiB): the places a
// partition table and its backup live. A blank data volume is taken to read as zeros (D284), but a new volume can hold a stale
// header in either place, and a zero range over a block the receiver never wrote is skipped.
func ClearEnds(dev io.WriterAt, size int64) error {
	if size <= 0 {
		return errors.New("clear ends: the size of the volume is not known")
	}
	if size <= 2*tailFirst {
		return ZeroRange(dev, 0, size)
	}
	if err := ZeroRange(dev, 0, tailFirst); err != nil {
		return err
	}
	return ZeroRange(dev, size-tailFirst, tailFirst)
}

// noteEnd keeps the highest end of any byte the worker was told of on a disk: a data frame, a zero range, or a hash request (a
// compare, rounded up to its block). A receiver that was started again learns the size of the disk from the compare.
func (r *Receiver) noteEnd(f Frame) {
	var end uint64
	switch f.Type {
	case TData:
		end = f.Offset + uint64(len(f.Payload))
	case TZero:
		end = f.Offset + uint64(f.Length)
	case THashBatch:
		end = (f.Offset + uint64(len(f.Payload)/32)) * BlockSize
	default:
		return
	}
	if r.ends == nil {
		r.ends = map[uint8]uint64{}
	}
	r.ends[f.Disk] = max(r.ends[f.Disk], end)
}

// ClearTails zeroes what lies after each disk on its volume, while no frame is being applied. floors are the sizes the plan
// gives the disks and sizes the sizes of the volumes, read from the devices. A disk is written to at least its planned size and
// to the highest end any frame reached, whichever is larger, and that is where the zeroing starts, so a disk that is a few KiB
// larger than planned keeps all of its bytes. A disk with no floor and no frame is left as it is. It returns the bytes zeroed on
// each disk.
func (h *Hub) ClearTails(floors []uint64, sizes []int64) ([]uint64, error) {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	out := make([]uint64, len(h.rcv.targets))
	for i, t := range h.rcv.targets {
		written := max(floors[i], h.rcv.ends[uint8(i)])
		if written == 0 {
			continue
		}
		n, err := ClearTail(t.Dev, sizes[i], int64(written))
		if err != nil {
			return nil, fmt.Errorf("disk %d: %w", i, err)
		}
		out[i] = uint64(n)
	}
	return out, nil
}
