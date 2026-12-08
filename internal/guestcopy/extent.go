// Package guestcopy is the agent's first copy of a Linux disk (spec docs/specs/2026-12-04-warm-agent.md, section 8.3).
// It reads only the blocks a filesystem uses, sends every skipped range as a zero range, and sends the result to the
// worker as guestlink frames in 64 KiB-aligned ranges that the worker confirms after it has flushed them.
package guestcopy

import (
	"cmp"
	"errors"
	"slices"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// Extent is a byte range of a disk.
type Extent struct{ Offset, Length uint64 }

// Align rounds every extent outward to whole 64 KiB blocks, clips it to a disk of size bytes, drops empty ones and
// returns them sorted and merged. The last block of a disk may be shorter than 64 KiB.
func Align(in []Extent, size uint64) []Extent {
	const bs = guestlink.BlockSize
	var out []Extent
	for _, e := range in {
		if e.Length == 0 || e.Offset >= size {
			continue
		}
		start := e.Offset / bs * bs
		end := min((e.Offset+e.Length+bs-1)/bs*bs, size)
		out = append(out, Extent{start, end - start})
	}
	slices.SortFunc(out, func(a, b Extent) int { return cmp.Compare(a.Offset, b.Offset) })
	var merged []Extent
	for _, e := range out {
		if n := len(merged); n > 0 && e.Offset <= merged[n-1].Offset+merged[n-1].Length {
			last := &merged[n-1]
			last.Length = max(last.Length, e.Offset+e.Length-last.Offset)
			continue
		}
		merged = append(merged, e)
	}
	return merged
}

// Partition is a partition, or a whole-disk filesystem as one partition from byte 0, with what the system says about it.
type Partition struct {
	Start, Length uint64
	Major, Minor  uint32 // the device the filesystem is on, as /proc/self/mountinfo gives it
	FSType        string // the type the kernel mounted it as; empty when it is not mounted
	Mount         string // where it is mounted; empty when it is not
}

// ErrNoFsmap says the kernel cannot list the filesystem's extents (before 4.12, or a driver without support).
var ErrNoFsmap = errors.New("the kernel cannot list the extents of this filesystem")

// FSMapper lists the extents a mounted filesystem uses, as byte offsets from the start of the partition.
type FSMapper interface {
	Used(p Partition) ([]Extent, error)
}

// UsedExtents returns the aligned extents of a disk of size bytes that the first copy must read: every byte outside a
// mounted ext4 or XFS filesystem (partition table, boot areas, swap, other filesystems, unmounted ones), and inside those
// filesystems only the blocks in use. A filesystem whose extents the kernel cannot list is read whole.
func UsedExtents(size uint64, parts []Partition, m FSMapper) ([]Extent, error) {
	type mapped struct {
		p    Partition
		used []Extent
	}
	var maps []mapped
	for _, p := range parts {
		if p.Mount == "" || (p.FSType != "ext4" && p.FSType != "xfs") {
			continue
		}
		used, err := m.Used(p)
		if errors.Is(err, ErrNoFsmap) {
			continue
		}
		if err != nil {
			return nil, err
		}
		maps = append(maps, mapped{p, used})
	}
	slices.SortFunc(maps, func(a, b mapped) int { return cmp.Compare(a.p.Start, b.p.Start) })
	var out []Extent
	cursor := uint64(0)
	for _, mp := range maps {
		if mp.p.Start > cursor {
			out = append(out, Extent{cursor, mp.p.Start - cursor})
		}
		for _, u := range mp.used {
			if u.Offset >= mp.p.Length {
				continue
			}
			out = append(out, Extent{mp.p.Start + u.Offset, min(u.Length, mp.p.Length-u.Offset)})
		}
		cursor = mp.p.Start + mp.p.Length
	}
	if size > cursor {
		out = append(out, Extent{cursor, size - cursor})
	}
	return Align(out, size), nil
}
