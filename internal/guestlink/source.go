package guestlink

import (
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"
)

// sourceAlign is the alignment of every read of a disk opened with O_DIRECT: the offset, the length and the buffer.
const sourceAlign = 4096

// sourceChunk is the most one read of the disk asks for at once.
const sourceChunk = 4 << 20

// Source is a source disk opened for reading only. A read returns what is on the disk, not what the guest's page cache of
// the disk holds: the guest writes file data through its own page cache of the file, so the page cache of the disk can hold
// an older copy of a block that the filesystem has since rewritten, and a block read from it is stale (#642). Where the disk
// can be opened with O_DIRECT the reads go straight to it; where it cannot, each range is dropped from the page cache just
// before it is read.
type Source struct {
	*os.File
	direct atomic.Bool
}

// ReadAt reads len(p) bytes at off, or fewer with io.EOF at the end of the disk.
func (s *Source) ReadAt(p []byte, off int64) (int, error) {
	if s.direct.Load() {
		n, err := alignedReadAt(s.File, p, off)
		if n > 0 || !errors.Is(err, errInvalid) {
			return n, err
		}
		// the disk refuses direct reads: read it through the page cache from now on, dropping each range first
		s.fallBack()
	}
	return readUncached(s.File, p, off)
}

var bounce = sync.Pool{New: func() any { b := make([]byte, sourceChunk+sourceAlign); return &b }}

// alignedReadAt reads through r, which accepts only reads whose offset, length and buffer are aligned to sourceAlign (a
// disk opened with O_DIRECT), and returns the bytes asked for. It reads whole aligned chunks into a buffer of its own and
// copies out of it.
func alignedReadAt(r io.ReaderAt, p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	bp := bounce.Get().(*[]byte)
	defer bounce.Put(bp)
	buf := *bp
	buf = buf[(sourceAlign-int(uintptr(unsafe.Pointer(&buf[0]))%sourceAlign))%sourceAlign:][:sourceChunk]
	done := 0
	for done < len(p) {
		pos := off + int64(done)
		start := pos / sourceAlign * sourceAlign
		skip := int(pos - start)
		want := min(len(p)-done, sourceChunk-skip)
		span := (skip + want + sourceAlign - 1) / sourceAlign * sourceAlign
		n, err := r.ReadAt(buf[:span], start)
		take := max(min(n-skip, want), 0)
		copy(p[done:], buf[skip:skip+take])
		done += take
		if take < want {
			if err == nil || errors.Is(err, io.EOF) {
				return done, io.EOF
			}
			return done, err
		}
	}
	return done, nil
}
