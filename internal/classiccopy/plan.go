package classiccopy

import (
	"cmp"
	"fmt"
	"io"
	"slices"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

// Plan returns the extents of the source disk that a copy must read: every byte outside an ext4 filesystem and, inside each
// ext4 filesystem, the blocks its own bitmaps mark in use (Ext4Used). The kernel's list of used blocks is not used: it left
// out blocks the guest needs (P-670, run 4). XFS has no reader yet, so an XFS partition is read whole, as is an ext4
// partition the reader refuses, and every ext4 partition when fsckErr says the copy cannot be checked afterwards. When the
// partition table cannot be read, Plan returns the whole disk and true, and logs why. It never returns an error: reading the
// whole disk is always correct, only slower.
func Plan(src string, r io.ReaderAt, size uint64, fsckErr error, logf func(string)) (extents []guestcopy.Extent, whole bool, report DiskReport) {
	all := []guestcopy.Extent{{Offset: 0, Length: size}}
	parts, err := ReadTable(r, size)
	if err != nil {
		logf(fmt.Sprintf("the used blocks of %s cannot be listed, so the whole disk is read: %v", src, err))
		return all, true, DiskReport{Size: size, Whole: true, Reason: err.Error()}
	}
	slices.SortFunc(parts, func(a, b Part) int { return cmp.Compare(a.Start, b.Start) })
	report = DiskReport{Size: size}
	var out []guestcopy.Extent
	cursor := uint64(0)
	for _, p := range parts {
		pr := PartReport{Start: p.Start, Length: p.Length, FS: p.FS}
		wholePart := func(reason string) {
			pr.Whole, pr.Reason = true, reason
			logf(fmt.Sprintf("the %s partition at byte %d of %s is read whole: %s", cmp.Or(p.FS, "unsupported"), p.Start, src, reason))
		}
		switch {
		case p.FS == "":
			pr.Whole, pr.Reason = true, "unsupported type"
		case p.FS == "xfs":
			wholePart("xfs: read whole")
		case fsckErr != nil:
			wholePart(fsckErr.Error() + ", so the copy cannot be checked: read whole")
		default:
			res, err := Ext4Used(io.NewSectionReader(r, int64(p.Start), int64(p.Length)), p.Length)
			if err != nil {
				wholePart("ext4 used blocks cannot be read: " + err.Error() + ": read whole")
				break
			}
			pr.Listed, pr.Used, pr.HasUsed, pr.Skipped = res.Listed, res.Used, true, res.Skipped
			if p.Start > cursor {
				out = append(out, guestcopy.Extent{Offset: cursor, Length: p.Start - cursor})
			}
			for _, e := range res.Extents {
				out = append(out, guestcopy.Extent{Offset: p.Start + e.Offset, Length: e.Length})
			}
			cursor = p.Start + p.Length
		}
		report.Parts = append(report.Parts, pr)
	}
	if size > cursor {
		out = append(out, guestcopy.Extent{Offset: cursor, Length: size - cursor})
	}
	return guestcopy.Align(out, size), false, report
}
