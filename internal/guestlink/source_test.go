package guestlink

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"syscall"
	"testing"
	"unsafe"
)

// direct is a device read with O_DIRECT: it refuses a read whose offset, length or buffer is not aligned, and ends at its
// size like a block device.
type direct struct{ data []byte }

func (d direct) ReadAt(p []byte, off int64) (int, error) {
	if off%sourceAlign != 0 || len(p)%sourceAlign != 0 || uintptr(unsafe.Pointer(&p[0]))%sourceAlign != 0 {
		return 0, syscall.EINVAL
	}
	if off >= int64(len(d.data)) {
		return 0, io.EOF
	}
	n := copy(p, d.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func device(size int) direct {
	b := make([]byte, size)
	rand.New(rand.NewSource(1)).Read(b)
	return direct{b}
}

func TestAlignedReadAtReadsWhatTheCallerAsksFor(t *testing.T) {
	dev := device(10<<20 + 512)
	for _, c := range []struct {
		name     string
		off, len int
	}{
		{"an offset and a length off the grid", 100, 5000},
		{"a few bytes", 0, 10},
		{"a read across several chunks", 4095, 9<<20 + 77},
		{"the last bytes of the disk", len(dev.data) - 700, 700},
		{"a whole 64 KiB block", 64 << 10, 64 << 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := make([]byte, c.len)
			n, err := alignedReadAt(dev, p, int64(c.off))
			if err != nil || n != c.len {
				t.Fatalf("read %d bytes, err %v; want %d", n, err, c.len)
			}
			if !bytes.Equal(p, dev.data[c.off:c.off+c.len]) {
				t.Fatal("the bytes differ from the disk's")
			}
		})
	}
}

func TestAlignedReadAtEndsAtTheEndOfTheDisk(t *testing.T) {
	dev := device(8192 + 512)
	p := make([]byte, 2000)
	n, err := alignedReadAt(dev, p, int64(len(dev.data)-1000))
	if n != 1000 || !errors.Is(err, io.EOF) {
		t.Fatalf("read %d bytes, err %v; want 1000 and EOF", n, err)
	}
	if n, err := alignedReadAt(dev, p, int64(len(dev.data))); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("a read past the end returned %d, %v", n, err)
	}
}

func TestAlignedReadAtOfNothingReadsNothing(t *testing.T) {
	if n, err := alignedReadAt(device(4096), nil, 7); n != 0 || err != nil {
		t.Fatalf("read %d, %v", n, err)
	}
}
