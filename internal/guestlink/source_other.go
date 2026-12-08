//go:build !linux

package guestlink

import (
	"errors"
	"io"
	"os"
)

var errInvalid = errors.New("invalid argument")

// OpenSource opens a source disk for reading only. The agent never writes a source disk (spec 9, D266), so this is the
// only way its code opens one. Only the Linux agent reads a guest's disks, so reads here are plain.
func OpenSource(path string) (*Source, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, errors.New("cannot open " + path + " for reading: " + err.Error())
	}
	return &Source{File: f}, nil
}

func readUncached(r io.ReaderAt, p []byte, off int64) (int, error) { return r.ReadAt(p, off) }

func (s *Source) fallBack() { s.direct.Store(false) }
