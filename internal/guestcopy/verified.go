package guestcopy

import (
	"fmt"
)

// Verified checks the kernel's list of a mounted ext4 filesystem's used blocks against the filesystem's own block bitmaps,
// read from the partition's device. The kernel's list once left out used blocks that a copy then skipped (#656, and 988 MiB
// in the lab run of 4 December 2026), and the total-size check against statfs cannot see a missing block in a list of about
// the right size. A block that the bitmaps mark in use and the list does not hold, after both are rounded out to the copy's
// 64 KiB blocks, makes Used refuse with ErrNoFsmap, so the partition is read whole.
//
// The bitmaps on disk are only the filesystem's state while it is quiet: a mounted journalled ext4 keeps newer bitmaps in the
// journal and sets needs_recovery. So Quiesce freezes the filesystem around both reads. A freeze flushes the journal into the
// filesystem and clears needs_recovery on the way (ext4_freeze), so the device holds one consistent state that the list and
// the bitmaps both describe. Quiesce is nil where the caller already holds the freeze (the final pass).
type Verified struct {
	Inner FSMapper
	// Quiesce freezes the filesystem of p and returns the function that thaws it.
	Quiesce func(p Partition) (release func() error, err error)
	// Bitmaps lists the used extents the filesystem's own bitmaps give, as byte offsets from the start of the partition.
	Bitmaps func(p Partition) ([]Extent, error)
}

// Used implements FSMapper. Only ext4 is checked: there is no reader of XFS's own records, so its list is the kernel's.
func (v Verified) Used(p Partition) ([]Extent, error) {
	if p.FSType != "ext4" {
		return v.Inner.Used(p)
	}
	release := func() error { return nil }
	if v.Quiesce != nil {
		r, err := v.Quiesce(p)
		if err != nil {
			return nil, noFsmap("the filesystem could not be frozen to check the list (" + err.Error() + ")")
		}
		release = r
	}
	list, lerr := v.Inner.Used(p)
	var bitmaps []Extent
	var berr error
	if lerr == nil {
		bitmaps, berr = v.Bitmaps(p)
	}
	if err := release(); err != nil {
		return nil, fmt.Errorf("thaw %s: %w", p.Mount, err) // a filesystem left frozen is not a reason to read the partition whole
	}
	if lerr != nil {
		return nil, lerr
	}
	if berr != nil {
		return nil, noFsmap("the filesystem's own records could not be read to check the list (" + berr.Error() + ")")
	}
	if n, first := uncovered(Align(bitmaps, p.Length), Align(list, p.Length)); n > 0 {
		return nil, noFsmap(fmt.Sprintf("the kernel's list misses %d bytes the filesystem's bitmaps mark in use, the first at byte %d of the partition", n, first))
	}
	return list, nil
}

// uncovered returns how many bytes of want (sorted, merged) lie outside have (sorted, merged), and where the first is.
func uncovered(want, have []Extent) (n, first uint64) {
	j := 0
	for _, w := range want {
		pos, end := w.Offset, w.Offset+w.Length
		for pos < end {
			for j < len(have) && have[j].Offset+have[j].Length <= pos {
				j++
			}
			if j < len(have) && have[j].Offset <= pos {
				pos = min(end, have[j].Offset+have[j].Length)
				continue
			}
			gap := end
			if j < len(have) {
				gap = min(end, have[j].Offset)
			}
			if n == 0 {
				first = pos
			}
			n += gap - pos
			pos = gap
		}
	}
	return n, first
}
