//go:build linux

package guestlink

import (
	"bytes"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func diskFile(t *testing.T, size int) (string, []byte) {
	t.Helper()
	b := make([]byte, size)
	rand.New(rand.NewSource(2)).Read(b)
	p := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func TestSourceReadsTheDiskDirectlyWhereTheFileSystemAllows(t *testing.T) {
	p, data := diskFile(t, 1<<20)
	if f, err := os.OpenFile(p, os.O_RDONLY|unix.O_DIRECT, 0); errors.Is(err, syscall.EINVAL) {
		t.Skip("this file system refuses O_DIRECT")
	} else if err == nil {
		f.Close()
	}
	s, err := OpenSource(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	flags, err := unix.FcntlInt(s.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_DIRECT == 0 {
		t.Fatalf("the source was opened without O_DIRECT (flags %#x, err %v)", flags, err)
	}
	got := make([]byte, 5000)
	if n, err := s.ReadAt(got, 100); err != nil || n != len(got) || !bytes.Equal(got, data[100:5100]) {
		t.Fatalf("read %d bytes, err %v, equal %v", n, err, bytes.Equal(got, data[100:5100]))
	}
}

func TestSourceReadsThroughThePageCacheWhenTheDiskRefusesDirectReads(t *testing.T) {
	p, data := diskFile(t, 1<<20)
	s, err := OpenSource(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.fallBack()
	got := make([]byte, 5000)
	if n, err := s.ReadAt(got, 100); err != nil || n != len(got) || !bytes.Equal(got, data[100:5100]) {
		t.Fatalf("read %d bytes, err %v", n, err)
	}
}
