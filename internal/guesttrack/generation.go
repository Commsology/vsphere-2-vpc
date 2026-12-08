// Package guesttrack tracks which blocks of a whole disk changed on a Linux guest, for the warm-move agent (spec
// docs/specs/2026-12-04-warm-agent.md, section 4.1). Two eBPF programs stamp each completed write into a map with the
// current generation; each pass raises the generation and copies the blocks stamped in the last three. The arithmetic
// here is pure so it can be tested without a kernel; loading and reading the programs sits behind Kernel.
package guesttrack

// BlockSize is the size of one tracked block: one stamp byte covers 64 KiB.
const BlockSize = 64 * 1024

// PageEntries is the number of stamp bytes in one entry of the stamp map. The map is an array of pages because one array
// entry is limited in size and the program writes a single byte at a time.
const PageEntries = 4096

// cycle is the number of distinct generations. Generation 0 is never used: a stamp of 0 means "never written".
const cycle = 255

// Next returns the generation after g, skipping 0.
func Next(g byte) byte { return g%cycle + 1 }

func index(g byte) int { return int(g) - 1 }

// Selected reports whether a block stamped stamp must be copied by the pass that raised the generation to current, when
// the last pass the worker confirmed ran at confirmed (0 when none). A block is copied when it was stamped in the last
// three generations (current-2 to current); after a missed confirmation the window grows to cover every generation since
// the confirmed pass. Three generations are needed because a program that read the generation just before a raise may
// store its stamp after the agent scanned, so the next pass must still look at the generation before the raise.
func Selected(stamp, confirmed, current byte) bool {
	if stamp == 0 {
		return false
	}
	if confirmed == 0 {
		return true
	}
	span := (index(current) - index(confirmed) + cycle) % cycle
	if span+1 >= cycle-1 {
		return true
	}
	age := (index(current) - index(stamp) + cycle) % cycle
	return age <= span+1
}

// DiskExtent is the run of stamps of one disk inside the stamp map.
type DiskExtent struct {
	Base   uint64
	Blocks uint64
}

// Layout places every tracked disk's stamps one after another in a single stamp map.
type Layout struct {
	Disks []DiskExtent
	Total uint64
}

// NewLayout lays out disks of the given sizes in bytes. A partial last block counts as a whole block.
func NewLayout(sizes []uint64) Layout {
	var l Layout
	for _, s := range sizes {
		n := (s + BlockSize - 1) / BlockSize
		l.Disks = append(l.Disks, DiskExtent{Base: l.Total, Blocks: n})
		l.Total += n
	}
	return l
}

// Pages is the number of entries the stamp map needs.
func (l Layout) Pages() uint32 {
	return uint32((l.Total + PageEntries - 1) / PageEntries)
}

// Range is a run of consecutive blocks.
type Range struct {
	Block uint64
	Count uint64
}

// Offset is the byte offset of the first block.
func (r Range) Offset() uint64 { return r.Block * BlockSize }

// Length is the length of the run in bytes.
func (r Range) Length() uint64 { return r.Count * BlockSize }

// Ranges returns the blocks of one disk's stamps that a pass must copy, with adjacent blocks merged.
func Ranges(stamps []byte, confirmed, current byte) []Range {
	var out []Range
	for i, s := range stamps {
		if !Selected(s, confirmed, current) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Block+out[n-1].Count == uint64(i) {
			out[n-1].Count++
			continue
		}
		out = append(out, Range{Block: uint64(i), Count: 1})
	}
	return out
}

// DevNumber encodes a device's major and minor number the way the kernel does in a request's disk.
func DevNumber(major, minor uint32) uint32 { return major<<20 | minor }
