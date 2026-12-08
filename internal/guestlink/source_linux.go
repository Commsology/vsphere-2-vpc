//go:build linux

package guestlink

import (
	"errors"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var errInvalid = syscall.EINVAL

// OpenSource opens a source disk for reading only. The agent never writes a source disk (spec 9, D266), so this is the
// only way its code opens one. It asks for O_DIRECT, and opens the disk without it when the file system refuses it.
func OpenSource(path string) (*Source, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECT, 0)
	direct := err == nil
	if errors.Is(err, syscall.EINVAL) {
		f, err = os.OpenFile(path, os.O_RDONLY, 0)
	}
	if err != nil {
		return nil, errors.New("cannot open " + path + " for reading: " + err.Error())
	}
	s := &Source{File: f}
	s.direct.Store(direct)
	return s, nil
}

// fallBack makes the source read through the page cache: the descriptor stops being O_DIRECT, because a plain read of one that
// is refuses an unaligned buffer.
func (s *Source) fallBack() {
	if flags, err := unix.FcntlInt(s.Fd(), unix.F_GETFL, 0); err == nil {
		_, _ = unix.FcntlInt(s.Fd(), unix.F_SETFL, flags&^unix.O_DIRECT)
	}
	s.direct.Store(false)
}

// readUncached drops the range from the page cache, then reads it.
func readUncached(r io.ReaderAt, p []byte, off int64) (int, error) {
	if f, ok := r.(*os.File); ok {
		_ = unix.Fadvise(int(f.Fd()), off, int64(len(p)), unix.FADV_DONTNEED)
	}
	return r.ReadAt(p, off)
}
