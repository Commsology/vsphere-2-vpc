package classiccopy

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

// StockImageBytes is the size of the stock image that a Classic move's boot volume is made from (64 GiB). A new volume holds
// what that image left in its first StockImageBytes, so on the boot disk the gaps between the listed extents inside this
// area are zeroed; everywhere else a byte that is not listed is not written, because the volume is blank there.
const StockImageBytes = 64 << 30

// chunk is the size of one read and one write.
const chunk = 4 << 20

// Step is one range of the target: bytes copied from the source, or zeros.
type Step struct {
	Offset, Length uint64
	Zero           bool
}

// Steps turns the listed extents of a disk of size bytes into what is written, in order. On a boot disk the gaps inside the
// first StockImageBytes become zero steps (D326).
func Steps(list []guestcopy.Extent, size uint64, boot bool) []Step {
	var out []Step
	limit := min(size, uint64(StockImageBytes))
	cursor := uint64(0)
	zero := func(to uint64) {
		to = min(to, limit)
		if boot && to > cursor {
			out = append(out, Step{cursor, to - cursor, true})
		}
	}
	for _, e := range list {
		if e.Offset > cursor {
			zero(e.Offset)
		}
		out = append(out, Step{e.Offset, e.Length, false})
		cursor = e.Offset + e.Length
	}
	zero(limit)
	return out
}

// Total is the number of bytes the steps write.
func Total(steps []Step) uint64 {
	c, z := Split(steps)
	return c + z
}

// Split is the bytes the steps copy from the source and the bytes they zero.
func Split(steps []Step) (copied, zeroed uint64) {
	for _, s := range steps {
		if s.Zero {
			zeroed += s.Length
		} else {
			copied += s.Length
		}
	}
	return copied, zeroed
}

// ReadError and WriteError say which side of a copy failed, so the fetch can report its exit code (5 or 6).
type ReadError struct{ Err error }

func (e *ReadError) Error() string { return "the source cannot be read: " + e.Err.Error() }
func (e *ReadError) Unwrap() error { return e.Err }

type WriteError struct{ Err error }

func (e *WriteError) Error() string { return "the target cannot be written: " + e.Err.Error() }
func (e *WriteError) Unwrap() error { return e.Err }

// Written is what Copy wrote: bytes read from the source and zeros.
type Written struct{ Copied, Zeroed uint64 }

// Copy performs the steps, in chunks of 4 MiB, and calls progress with the bytes done after each chunk. It returns the bytes
// it wrote, also when it fails part way. Running it again writes the same bytes again.
func Copy(src io.ReaderAt, dst io.WriterAt, steps []Step, progress func(done uint64)) (Written, error) {
	var w Written
	buf := make([]byte, chunk)
	zeros := make([]byte, chunk)
	var done uint64
	for _, s := range steps {
		for off, end := s.Offset, s.Offset+s.Length; off < end; {
			n := min(uint64(chunk), end-off)
			data := zeros[:n]
			if !s.Zero {
				data = buf[:n]
				if got, err := src.ReadAt(data, int64(off)); uint64(got) < n {
					if err == nil || err == io.EOF {
						err = io.ErrUnexpectedEOF
					}
					return w, &ReadError{fmt.Errorf("at byte %d: %w", off, err)}
				}
			}
			if _, err := dst.WriteAt(data, int64(off)); err != nil {
				return w, &WriteError{fmt.Errorf("at byte %d: %w", off, err)}
			}
			off += n
			done += n
			if s.Zero {
				w.Zeroed += n
			} else {
				w.Copied += n
			}
			progress(done)
		}
	}
	return w, nil
}

// WriteExtents saves a list as one "offset length" line each.
func WriteExtents(path string, list []guestcopy.Extent) error {
	var b strings.Builder
	for _, e := range list {
		fmt.Fprintf(&b, "%d %d\n", e.Offset, e.Length)
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// ReadExtents reads a list saved by WriteExtents.
func ReadExtents(path string) ([]guestcopy.Extent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []guestcopy.Extent
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			return nil, fmt.Errorf("the line %q is not an offset and a length", sc.Text())
		}
		o, err1 := strconv.ParseUint(f[0], 10, 64)
		l, err2 := strconv.ParseUint(f[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("the line %q is not an offset and a length", sc.Text())
		}
		out = append(out, guestcopy.Extent{Offset: o, Length: l})
	}
	return out, sc.Err()
}
