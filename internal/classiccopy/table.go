// Package classiccopy copies a Classic server's source disk onto its target volume, reading only the blocks that its ext4
// filesystems use (spec docs/specs/2026-12-03-classic-sources.md, step 6, D326, D327). The worker sees the source disk only as
// a read-only block device, so the package reads the partition table and each ext4 partition's block bitmaps itself, with no
// mount and no help from the kernel, copies those blocks, and checks each copied ext4 partition with a read-only fsck. XFS
// and every other type are read whole.
package classiccopy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Part is a partition (or a filesystem that has the whole disk) with the filesystem its first bytes show.
type Part struct {
	Start, Length uint64
	FS            string // "ext4" (also ext2 and ext3), "xfs", or empty for anything else
}

const sectorMBR = 512

// detectFS reads the superblock magic of a filesystem that starts at start: ext2/3/4 0xEF53 at byte 1080, XFS "XFSB" at 0.
func detectFS(r io.ReaderAt, start uint64) string {
	buf := make([]byte, 1082)
	n, _ := r.ReadAt(buf, int64(start))
	if n >= 4 && string(buf[:4]) == "XFSB" {
		return "xfs"
	}
	if n >= 1082 && binary.LittleEndian.Uint16(buf[1080:]) == 0xEF53 {
		return "ext4"
	}
	return ""
}

func readFull(r io.ReaderAt, off, n int) ([]byte, error) {
	b := make([]byte, n)
	if got, err := r.ReadAt(b, int64(off)); got < n {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return b, nil
}

// ReadTable returns the partitions of the disk of size bytes, in table order, from its GPT or MBR, or the one filesystem
// that has the whole disk. Extended MBR partitions are left out: the bytes they cover are not in any listed partition, so
// they are read whole. A table it cannot read, or a partition that does not lie inside the disk, is an error.
func ReadTable(r io.ReaderAt, size uint64) ([]Part, error) {
	if fs := detectFS(r, 0); fs != "" {
		return []Part{{Start: 0, Length: size, FS: fs}}, nil
	}
	mbr, err := readFull(r, 0, sectorMBR)
	if err != nil {
		return nil, fmt.Errorf("the first sector cannot be read: %w", err)
	}
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return nil, errors.New("the disk has no partition table and no ext4 or XFS filesystem at its start")
	}
	var parts []Part
	for n := 0; n < 4; n++ {
		e := mbr[446+16*n:][:16]
		switch typ := e[4]; typ {
		case 0:
			continue
		case 0xEE:
			return readGPT(r, size)
		case 0x05, 0x0F, 0x85:
			continue
		}
		first, count := uint64(binary.LittleEndian.Uint32(e[8:])), uint64(binary.LittleEndian.Uint32(e[12:]))
		if count == 0 {
			continue
		}
		parts = append(parts, Part{Start: first * sectorMBR, Length: count * sectorMBR})
	}
	return finish(r, parts, size)
}

func finish(r io.ReaderAt, parts []Part, size uint64) ([]Part, error) {
	for i := range parts {
		p := &parts[i]
		if p.Start > size || p.Length > size-p.Start {
			return nil, fmt.Errorf("a partition at %d of %d bytes does not lie inside the disk of %d bytes", p.Start, p.Length, size)
		}
		p.FS = detectFS(r, p.Start)
	}
	return parts, nil
}

func readGPT(r io.ReaderAt, size uint64) ([]Part, error) {
	for _, sector := range []int{512, 4096} {
		h, err := readFull(r, sector, 92)
		if err != nil || string(h[:8]) != "EFI PART" {
			continue
		}
		at := binary.LittleEndian.Uint64(h[72:])
		count := binary.LittleEndian.Uint32(h[80:])
		esize := binary.LittleEndian.Uint32(h[84:])
		if count == 0 || count > 4096 || esize < 128 || esize > 1024 || at > size/uint64(sector) {
			return nil, errors.New("the GPT header is not valid")
		}
		raw, err := readFull(r, int(at)*sector, int(count)*int(esize))
		if err != nil {
			return nil, fmt.Errorf("the GPT entries cannot be read: %w", err)
		}
		var parts []Part
		for n := 0; n < int(count); n++ {
			e := raw[n*int(esize):][:esize]
			if allZero(e[:16]) {
				continue
			}
			first, last := binary.LittleEndian.Uint64(e[32:]), binary.LittleEndian.Uint64(e[40:])
			if last < first {
				return nil, errors.New("a GPT entry ends before it starts")
			}
			parts = append(parts, Part{Start: first * uint64(sector), Length: (last - first + 1) * uint64(sector)})
		}
		return finish(r, parts, size)
	}
	return nil, errors.New("the protective MBR is there but no GPT header is")
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
