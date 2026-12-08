package guestcutover

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcompare"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// Tracker is what the final pass needs of the write tracker; *guesttrack.Tracker is the real one.
type Tracker interface {
	Pass(confirmed byte) (guesttrack.Pass, error)
	Changed(p guesttrack.Pass, i int) ([]guesttrack.Range, error)
	// SetConfirmed keeps the generation of a pass the worker confirmed, with the tracker, so an agent that restarts carries
	// on from it (#644).
	SetConfirmed(gen byte) error
}

// FinalDisk is one source disk of the final pass. Src is opened read-only.
type FinalDisk struct {
	Index int
	Src   io.ReaderAt
	Size  uint64
	// Regions lists the byte ranges a compare of the disk reads and sends: what a filesystem uses, and everything outside it
	// (guestcopy.UsedExtents). Nil compares the whole disk, and so does a list that fails.
	Regions func() ([]guestcopy.Extent, error)
}

// FinalPass is the last pass of a stop. One FinalPass is shared with the ordinary passes of the move, because the
// generation of the last confirmed pass and the pass number belong to the move.
type FinalPass struct {
	Tracker Tracker
	Disks   []FinalDisk
	Sender  *guestcopy.Sender
	// Untrusted says the tracker missed a write on the disk, so every pass on it is a compare (D254).
	Untrusted func(disk uint8) bool
	Now       func() time.Time
	// Seq is the number of the last pass; Confirmed is the generation of the last pass the worker confirmed.
	Seq       int
	Confirmed byte
}

// Run is the final pass: the tracker raises its generation, then for each disk the blocks it marked are read from the source
// and sent, and the worker confirms them as written and flushed. A disk the tracker cannot vouch for (no tracker, a skipped
// program, a write it missed) is compared whole instead. It returns nil only when every disk is confirmed, and only then does
// Confirmed advance, so a pass that failed is covered by the next one. It reads the source disks and writes nothing.
func (f *FinalPass) Run(ctx context.Context) (guestlink.Report, error) {
	now := f.Now
	if now == nil {
		now = time.Now
	}
	start := now()
	var pass guesttrack.Pass
	if f.Tracker != nil {
		var err error
		if pass, err = f.Tracker.Pass(f.Confirmed); err != nil {
			return guestlink.Report{}, fmt.Errorf("switch the tracker's markers: %w", err)
		}
	}
	rep := guestlink.Report{Pass: f.Seq + 1}
	for _, d := range f.Disks {
		disk := uint8(d.Index)
		sent, err := f.disk(ctx, d, pass, &rep)
		if err != nil {
			return guestlink.Report{}, fmt.Errorf("disk %d: %w", d.Index, err)
		}
		rep.Bytes += sent
		tracker := guestlink.TrackerTracking
		switch {
		case f.Tracker == nil:
			tracker = guestlink.TrackerCompare
		case f.untrusted(disk):
			tracker = guestlink.TrackerUntrusted
		}
		rep.Disks = append(rep.Disks, guestlink.DiskReport{Disk: d.Index, BytesCopied: sent, Sent: sent, Pass: rep.Pass, Tracker: tracker, LastConfirmed: now()})
	}
	// A flush that the worker confirms ends every pass, so a pass that changed nothing still proves the worker is there and
	// has everything it was sent before.
	if err := f.Sender.Deliver(ctx, nil); err != nil {
		return guestlink.Report{}, err
	}
	rep.Took = now().Sub(start)
	f.Seq = rep.Pass
	if f.Tracker != nil {
		f.Confirmed = pass.Gen
		// A failure to keep it costs a restarted agent a bigger first pass, never a missed block, so it does not fail this pass.
		_ = f.Tracker.SetConfirmed(pass.Gen)
	}
	return rep, nil
}

func (f *FinalPass) untrusted(disk uint8) bool { return f.Untrusted != nil && f.Untrusted(disk) }

// disk sends one disk's changes and returns the bytes sent.
// A list of regions that failed is said in rep.Log, so the stop's report shows what a frozen filesystem did to it.
func (f *FinalPass) disk(ctx context.Context, d FinalDisk, pass guesttrack.Pass, rep *guestlink.Report) (uint64, error) {
	disk := uint8(d.Index)
	if f.Tracker == nil || pass.ForceCompare || f.untrusted(disk) {
		opt := guestcompare.Options{}
		if d.Regions != nil {
			// regions that cannot be listed leave the whole disk to compare, which sends more and misses nothing
			if only, err := d.Regions(); err == nil {
				opt.Only = only
			} else {
				rep.Log = append(rep.Log, fmt.Sprintf("disk %d: the blocks in use could not be listed (%v); the whole disk is compared", d.Index, err))
			}
		}
		res, err := guestcompare.Compare(ctx, f.Sender, d.Src, d.Size, disk, opt)
		return res.Sent, err
	}
	ranges, err := f.Tracker.Changed(pass, d.Index)
	if err != nil {
		return 0, err
	}
	ext := make([]guestcopy.Extent, len(ranges))
	var bytes uint64
	for i, r := range ranges {
		ext[i] = guestcopy.Extent{Offset: r.Offset(), Length: r.Length()}
	}
	ext = guestcopy.Align(ext, d.Size)
	for _, e := range ext {
		bytes += e.Length
	}
	return bytes, f.Sender.SendExtents(ctx, d.Src, d.Size, disk, ext)
}
