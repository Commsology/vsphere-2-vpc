package guestcopy

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// Link is the agent's end of one stream to the worker: frames out, replies in.
type Link interface {
	Send(guestlink.Frame) error
	Recv() (guestlink.Frame, error)
}

// ConnLink is a Link over a connection from guestlink.Dial. A reply that takes longer than Timeout (zero: no limit)
// is an error, so a lost worker ends the attempt and the unconfirmed ranges are sent again.
type ConnLink struct {
	Conn    net.Conn
	Timeout time.Duration
}

// Send writes one frame.
func (c ConnLink) Send(f guestlink.Frame) error { return guestlink.WriteFrame(c.Conn, f) }

// Recv reads one frame.
func (c ConnLink) Recv() (guestlink.Frame, error) {
	if c.Timeout > 0 {
		if err := c.Conn.SetReadDeadline(time.Now().Add(c.Timeout)); err != nil {
			return guestlink.Frame{}, err
		}
	}
	return guestlink.ReadFrame(c.Conn)
}

// Options tune a Sender. The zero value is usable.
type Options struct {
	// Window is how many bytes of a disk are sent before the worker is asked to flush and confirm (default 64 MiB).
	Window uint64
	// Chunk is the most bytes read and sent in one data frame (default 1 MiB, never more than Window).
	Chunk uint64
	// Retries is how many times a failed window is sent again on new links from Redial (default 3).
	Retries int
	// Redial makes a new link to replace one that failed; nil means the first failure ends the copy. A failed link that is an
	// io.Closer is closed first.
	Redial func(ctx context.Context) (Link, error)
	// Progress is told after each confirmation that every byte of the disk before offset is on the worker's device.
	Progress func(disk uint8, offset uint64)
}

// Sender sends frames to the worker over one or more streams and gets each batch confirmed. Writes are idempotent, so after a
// failure the whole unconfirmed batch is sent again (spec 8.3). It is not safe for concurrent use.
//
// With several streams a batch is shared between them, and each stream ends with a flush that the worker confirms. A batch is
// confirmed only when every stream has confirmed its flush, so everything sent before it is on the device on all streams, and
// a later batch cannot be overtaken by frames of an earlier one that are still arriving on another stream (D301). The frames
// of one batch never touch the same block, so their order inside a batch does not matter.
type Sender struct {
	links []Link
	opt   Options
	seq   uint64
	zero  map[uint8]*ZeroStats
}

// Close lets a Link that holds a connection end it.
func (c ConnLink) Close() error { return c.Conn.Close() }

// NewSender returns a Sender on one link.
func NewSender(link Link, opt Options) *Sender { return NewStreamSender([]Link{link}, opt) }

// NewStreamSender returns a Sender that shares each batch between the links. Hash requests go on the first link.
func NewStreamSender(links []Link, opt Options) *Sender {
	if len(links) == 0 {
		panic("guestcopy: a sender needs at least one link")
	}
	if opt.Window == 0 {
		opt.Window = 64 << 20
	}
	opt.Window = max(opt.Window/guestlink.BlockSize, 1) * guestlink.BlockSize
	if opt.Chunk == 0 {
		opt.Chunk = 1 << 20
	}
	opt.Chunk = min(max(opt.Chunk/guestlink.BlockSize, 1)*guestlink.BlockSize, opt.Window)
	if opt.Retries == 0 {
		opt.Retries = 3
	}
	return &Sender{links: append([]Link(nil), links...), opt: opt}
}

// ZeroStats is how many zero ranges a Sender has made for a disk and how many bytes they cover. A run of zero blocks is one
// range however many frames carried it.
type ZeroStats struct {
	Ranges, Bytes uint64
	end           uint64 // where the last zero frame ended, so that a frame that starts there carries on the same range
}

// ZeroStats says what SendExtents and CopyDisk have sent of a disk as zero ranges since the Sender was made.
func (s *Sender) ZeroStats(disk uint8) ZeroStats {
	if z := s.zero[disk]; z != nil {
		return *z
	}
	return ZeroStats{}
}

func (s *Sender) countZero(f guestlink.Frame, n uint64) {
	if f.Type != guestlink.TZero {
		return
	}
	if s.zero == nil {
		s.zero = map[uint8]*ZeroStats{}
	}
	z := s.zero[f.Disk]
	if z == nil {
		z = &ZeroStats{}
		s.zero[f.Disk] = z
	}
	if z.Bytes == 0 || f.Offset != z.end {
		z.Ranges++
	}
	z.Bytes += n
	z.end = f.Offset + n
}

// streamError says which streams failed an attempt, so that only those are made again.
type streamError struct {
	streams []int
	err     error
}

func (e *streamError) Error() string { return e.err.Error() }
func (e *streamError) Unwrap() error { return e.err }

// Deliver shares the frames between the streams, sends a flush on every stream, and returns once the worker has confirmed every
// flush. When a stream fails it asks Redial for a new one in its place and sends everything again, up to Retries times.
func (s *Sender) Deliver(ctx context.Context, frames []guestlink.Frame) error {
	return s.retry(ctx, func() error { return s.deliverOnce(frames) })
}

func (s *Sender) deliverOnce(frames []guestlink.Frame) error {
	s.seq++
	seq := s.seq
	per := split(frames, len(s.links))
	errs := make([]error, len(s.links))
	if len(s.links) == 1 {
		errs[0] = deliverOn(s.links[0], per[0], seq)
	} else {
		var wg sync.WaitGroup
		for i := range s.links {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = deliverOn(s.links[i], per[i], seq)
			}()
		}
		wg.Wait()
	}
	var failed []int
	var first error
	for i, err := range errs {
		if err != nil {
			failed = append(failed, i)
			first = cmp.Or(first, err)
		}
	}
	if first != nil {
		return &streamError{streams: failed, err: first}
	}
	return nil
}

// split shares frames between n streams, each frame to the stream that has been given the fewest bytes, keeping the order of the
// frames on each.
func split(frames []guestlink.Frame, n int) [][]guestlink.Frame {
	per := make([][]guestlink.Frame, n)
	load := make([]int, n)
	for _, f := range frames {
		at := 0
		for i := 1; i < n; i++ {
			if load[i] < load[at] {
				at = i
			}
		}
		per[at] = append(per[at], f)
		load[at] += len(f.Payload)
	}
	return per
}

// deliverOn sends the frames and a flush on one link and waits for the confirmation of that flush.
func deliverOn(link Link, frames []guestlink.Frame, seq uint64) error {
	for _, f := range frames {
		if err := link.Send(f); err != nil {
			return err
		}
	}
	if err := link.Send(guestlink.Frame{Type: guestlink.TFlush, Offset: seq}); err != nil {
		return err
	}
	for {
		r, err := link.Recv()
		if err != nil {
			return err
		}
		if r.Type == guestlink.TConfirm && r.Offset == seq {
			return nil
		}
	}
}

// Request sends one frame on the first stream and returns the reply of type want for the same offset (a hash batch and its
// TDiff), with the same retries as Deliver. A request follows a Deliver, which has every stream confirmed, so the worker's
// hashes already hold everything sent before it.
func (s *Sender) Request(ctx context.Context, f guestlink.Frame, want guestlink.Type) (guestlink.Frame, error) {
	var reply guestlink.Frame
	err := s.retry(ctx, func() error {
		if err := s.links[0].Send(f); err != nil {
			return &streamError{streams: []int{0}, err: err}
		}
		for {
			r, err := s.links[0].Recv()
			if err != nil {
				return &streamError{streams: []int{0}, err: err}
			}
			if r.Type == want && r.Offset == f.Offset && r.Disk == f.Disk {
				reply = r
				return nil
			}
		}
	})
	return reply, err
}

func (s *Sender) retry(ctx context.Context, attempt func() error) error {
	for tries := 0; ; tries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := attempt()
		if err == nil {
			return nil
		}
		if s.opt.Redial == nil || tries >= s.opt.Retries {
			return fmt.Errorf("the worker did not confirm: %w", err)
		}
		failed := []int{0}
		if se := (*streamError)(nil); errors.As(err, &se) {
			failed = se.streams
		}
		for _, i := range failed {
			if c, ok := s.links[i].(io.Closer); ok {
				_ = c.Close()
			}
			link, derr := s.opt.Redial(ctx)
			if derr != nil {
				return fmt.Errorf("the worker did not confirm (%v) and the link could not be made again: %w", err, derr)
			}
			s.links[i] = link
		}
	}
}

// maxZeroRange keeps one zero frame's length well inside its 32 bits and a multiple of the block size.
const maxZeroRange = 1 << 30

// SendExtents sends the data of the blocks in extents (aligned, as Align returns them) and nothing else: the rest of the
// target is left as it is. A block that is all zeros goes as a zero range, so it overwrites what the target held. It is the
// body of a pass, which sends only the blocks that changed. It returns when the last byte is confirmed, and does nothing
// when there are no extents.
func (s *Sender) SendExtents(ctx context.Context, src io.ReaderAt, size uint64, disk uint8, extents []Extent) error {
	return s.send(ctx, src, size, disk, extents, false)
}

// CopyDisk sends the first copy of one disk of size bytes: the data of every block in extents (aligned, from UsedExtents,
// or one extent for the whole disk), a zero range for every all-zero block in them, and a zero range for everything
// outside them, in order. The worker writes zero ranges on a boot volume and skips them on a blank data volume. src is
// read only. It returns when the last byte is confirmed.
func (s *Sender) CopyDisk(ctx context.Context, src io.ReaderAt, size uint64, disk uint8, extents []Extent) error {
	return s.send(ctx, src, size, disk, append(extents, Extent{Offset: size}), true)
}

// send sends the extents in order. With fillGaps it also sends a zero range for every byte between them (the caller ends the
// list with an empty extent at the end of the disk); without it the gaps are not sent.
func (s *Sender) send(ctx context.Context, src io.ReaderAt, size uint64, disk uint8, extents []Extent, fillGaps bool) error {
	var (
		frames  []guestlink.Frame
		covered uint64
		cursor  uint64
	)
	flush := func() error {
		if len(frames) == 0 {
			return nil
		}
		if err := s.Deliver(ctx, frames); err != nil {
			return err
		}
		if s.opt.Progress != nil {
			s.opt.Progress(disk, cursor)
		}
		frames, covered = nil, 0
		return nil
	}
	add := func(f guestlink.Frame, n uint64) error {
		s.countZero(f, n)
		frames = append(frames, f)
		covered += n
		cursor = f.Offset + n
		if covered >= s.opt.Window {
			return flush()
		}
		return nil
	}
	zero := func(off, n uint64) error {
		for n > 0 {
			step := min(n, maxZeroRange, s.opt.Window-covered)
			if err := add(guestlink.Frame{Type: guestlink.TZero, Disk: disk, Offset: off, Length: uint32(step)}, step); err != nil {
				return err
			}
			off, n = off+step, n-step
		}
		return nil
	}
	buf := make([]byte, s.opt.Chunk)
	zeroBlock := make([]byte, guestlink.BlockSize)
	for _, e := range extents {
		if fillGaps && e.Offset > cursor {
			if err := zero(cursor, e.Offset-cursor); err != nil {
				return err
			}
		}
		for off, end := e.Offset, e.Offset+e.Length; off < end; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(s.opt.Chunk, end-off, s.opt.Window-covered)
			if got, err := src.ReadAt(buf[:n], int64(off)); got < int(n) {
				if err == nil || errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
				return fmt.Errorf("reading disk %d at %d: %w", disk, off, err)
			}
			if err := s.sendChunk(buf[:n], off, disk, zeroBlock, add); err != nil {
				return err
			}
			off += n
		}
	}
	return flush()
}

// sendChunk turns a chunk read at off into runs: a zero range for each run of all-zero blocks, a data frame for each
// run of the others.
func (s *Sender) sendChunk(chunk []byte, off uint64, disk uint8, zeroBlock []byte, add func(guestlink.Frame, uint64) error) error {
	isZero := func(i int) bool {
		b := chunk[i*guestlink.BlockSize : min((i+1)*guestlink.BlockSize, len(chunk))]
		return bytes.Equal(b, zeroBlock[:len(b)])
	}
	blocks := (len(chunk) + guestlink.BlockSize - 1) / guestlink.BlockSize
	for i := 0; i < blocks; {
		z := isZero(i)
		j := i
		for j < blocks && isZero(j) == z {
			j++
		}
		start, end := i*guestlink.BlockSize, min(j*guestlink.BlockSize, len(chunk))
		f := guestlink.Frame{Disk: disk, Offset: off + uint64(start)}
		if z {
			f.Type, f.Length = guestlink.TZero, uint32(end-start)
		} else {
			f.Type, f.Payload = guestlink.TData, append([]byte(nil), chunk[start:end]...)
		}
		if err := add(f, uint64(end-start)); err != nil {
			return err
		}
		i = j
	}
	return nil
}
