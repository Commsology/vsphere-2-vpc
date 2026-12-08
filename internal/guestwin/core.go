package guestwin

import (
	"slices"
	"sync"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// Next returns the generation after g, skipping 0 (a stamp of 0 means never written). It is the Linux rule.
func Next(g byte) byte { return guesttrack.Next(g) }

// DiskInfo is one whole physical disk to track: its number in \\.\PhysicalDriveN and its size in bytes.
type DiskInfo struct {
	Number uint32
	Size   uint64
}

// cut is a pass boundary that is not closed yet: events stamped up to at belong to generation gen.
type cut struct {
	gen byte
	at  int64
}

// Core keeps one stamp byte per 64 KiB block of each tracked disk. It assigns every write event to a generation by the
// event's own timestamp and the pass cuts, never by when the agent read it (spec 4.2, D251), and it uses the Linux
// selection of three generations to say what a pass must copy.
type Core struct {
	mu         sync.Mutex
	disks      []DiskInfo
	index      map[uint32]int
	stamps     [][]byte
	untrusted  []bool
	gen        byte
	pending    []cut
	closedUpTo int64 // the latest finished cut: an event stamped at or before it is late
	watermark  int64 // the latest event time seen, from any event
	late       uint64
}

// NewCore starts at generation 1 with nothing marked.
func NewCore(disks []DiskInfo) *Core {
	c := &Core{disks: disks, index: map[uint32]int{}, gen: 1, untrusted: make([]bool, len(disks))}
	for i, d := range disks {
		c.index[d.Number] = i
		c.stamps = append(c.stamps, make([]byte, (d.Size+guesttrack.BlockSize-1)/guesttrack.BlockSize))
	}
	return c
}

// Generation is the generation writes are stamped with now.
func (c *Core) Generation() byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// Late is how many write events arrived stamped before a finished cut. Each was marked in the current generation, so the
// next pass copies it; a non-zero count means the session delivered events out of order.
func (c *Core) Late() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.late
}

// Apply records an event. Every event moves the clock; a write also stamps the blocks it covers.
func (c *Core) Apply(e Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watermark = max(c.watermark, e.Time)
	if !e.Write || e.Size == 0 {
		return
	}
	i, ok := c.index[e.Disk]
	if !ok {
		return
	}
	g := c.genAt(e.Time)
	s := c.stamps[i]
	first := e.Offset / guesttrack.BlockSize
	last := (e.Offset + uint64(e.Size) - 1) / guesttrack.BlockSize
	for b := first; b <= last && b < uint64(len(s)); b++ {
		s[b] = g
	}
}

func (c *Core) genAt(t int64) byte {
	if t <= c.closedUpTo {
		c.late++
		return c.gen
	}
	for _, p := range c.pending {
		if t <= p.at {
			return p.gen
		}
	}
	return c.gen
}

// Cut closes the generation that was current at time at and returns the new one. Events stamped up to at belong to the
// closed generation, wherever they arrive.
func (c *Core) Cut(at int64) byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = append(c.pending, cut{gen: c.gen, at: at})
	c.gen = Next(c.gen)
	return c.gen
}

// Ready reports whether an event stamped later than the cut has been seen. The session delivers events in time order, so
// from then on no event stamped up to the cut is still on its way.
func (c *Core) Ready(at int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.watermark > at
}

// Finish closes the cut. An event stamped up to it that arrives afterwards is late.
func (c *Core) Finish(at int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = slices.DeleteFunc(c.pending, func(p cut) bool { return p.at == at })
	c.closedUpTo = max(c.closedUpTo, at)
}

// Changed returns the blocks of disk i (the index given to NewCore) that the pass at generation gen must copy, when the
// worker last confirmed generation confirmed (0 when none).
func (c *Core) Changed(i int, confirmed, gen byte) []guesttrack.Range {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 || i >= len(c.stamps) {
		return nil
	}
	return guesttrack.Ranges(c.stamps[i], confirmed, gen)
}

// Marked says whether the tracker has marked the block of disk i since the generation the worker confirmed.
func (c *Core) Marked(i int, block uint64, confirmed, gen byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 || i >= len(c.stamps) || block >= uint64(len(c.stamps[i])) {
		return false
	}
	return guesttrack.Selected(c.stamps[i][block], confirmed, gen)
}

// MarkUntrusted records that the tracker missed a write on disk i: every later pass on it is a checksum compare.
func (c *Core) MarkUntrusted(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i >= 0 && i < len(c.untrusted) {
		c.untrusted[i] = true
	}
}

// Untrusted reports whether disk i was marked untrusted.
func (c *Core) Untrusted(i int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return i >= 0 && i < len(c.untrusted) && c.untrusted[i]
}
