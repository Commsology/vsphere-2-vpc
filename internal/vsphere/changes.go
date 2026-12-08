package vsphere

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/types"
)

// Area is a run of bytes of a disk.
type Area struct {
	Offset int64
	Length int64
}

// Changes says which areas of a disk a copy reads.
type Changes struct {
	// Areas are in disk order and never overlap. They are vSphere's areas
	// exactly as it reported them, or the whole disk when Whole is true.
	Areas []Area
	// Whole is true when the copy must read the whole disk.
	Whole bool
	// Cause says why the whole disk is read, and Reason says it in words for
	// the move's report.
	Cause  WholeCause
	Reason string
}

// WholeCause is why a copy reads the whole disk.
type WholeCause string

const (
	// WholeNFS: asked which areas are in use, vSphere answered with the
	// whole disk, as it always does on NFS.
	WholeNFS WholeCause = "nfs"
	// WholeAllInUse: asked which areas are in use, vSphere answered with the
	// whole disk on a datastore that can say, so every area is in use.
	WholeAllInUse WholeCause = "all-in-use"
	// WholeReset: VMware CBT was reset since the last copy.
	WholeReset WholeCause = "reset"
	// WholeResize: the disk's size changed since the last copy.
	WholeResize WholeCause = "resize"
	// WholeNewDisk: the last copy's snapshot did not have this disk.
	WholeNewDisk WholeCause = "new-disk"
	// WholeNotTrackedBefore: the last copy's snapshot had this disk but no
	// change ID for it.
	WholeNotTrackedBefore WholeCause = "not-tracked-before"
)

var (
	// ErrNotTracking means the disk has no change ID at the snapshot, so
	// vSphere cannot say what changed.
	ErrNotTracking = errors.New("vsphere: VMware CBT is not active on the disk")
	// ErrChangeIDReused means the previous copy's change ID is the one the
	// current snapshot carries: the same snapshot was passed twice.
	ErrChangeIDReused = errors.New("vsphere: the previous change ID is the snapshot's own")
	// ErrChangeIDOrder means the previous copy's change ID is newer than the
	// current snapshot's: the two were passed the wrong way round.
	ErrChangeIDOrder = errors.New("vsphere: the previous change ID is newer than the snapshot's")
)

// ChangedAreas says which areas of disk diskKey to copy from snapshot cur.
//
// prev is the snapshot the last copy of this disk was made from, and nil for
// the first copy. The change ID asked about is always prev's own ID for this
// disk, so the caller never handles change IDs.
//
// The first copy asks vSphere which areas are in use ("*"). The copy it
// feeds must start from a disk that reads as zeros, because areas not in use
// are not read. On NFS vSphere answers with the whole disk; on
// other datastores that answer means every area is in use. The result's
// Cause says which.
//
// The whole disk is read, without asking, when the disk is new since the
// last copy, when the last copy had no change ID for it, when its size
// changed, or when VMware CBT was reset (for example by a storage vMotion):
// in each case a list of changes since prev cannot be trusted ).
func (c *Client) ChangedAreas(ctx context.Context, cur MoveSnapshot, prev *MoveSnapshot, diskKey int32) (Changes, error) {
	d, ok := cur.Disk(diskKey)
	if !ok {
		return Changes{}, fmt.Errorf("vsphere: snapshot %s holds no disk %d", cur.Moref, diskKey)
	}
	if d.ChangeID == "" {
		return Changes{}, fmt.Errorf("%w: disk %d at snapshot %s", ErrNotTracking, diskKey, cur.Moref)
	}
	curEpoch, curSeq, err := parseChangeID(d.ChangeID)
	if err != nil {
		return Changes{}, err
	}
	whole := func(cause WholeCause, reason string) (Changes, error) {
		return Changes{Areas: []Area{{0, d.CapacityBytes}}, Whole: true, Cause: cause, Reason: reason}, nil
	}

	since := "*"
	if prev != nil {
		if prev.VM != cur.VM {
			return Changes{}, fmt.Errorf("vsphere: previous snapshot %s is of %s, not %s", prev.Moref, prev.VM, cur.VM)
		}
		if prev.Moref == cur.Moref {
			return Changes{}, fmt.Errorf("%w: both are snapshot %s", ErrChangeIDReused, cur.Moref)
		}
		p, ok := prev.Disk(diskKey)
		if !ok {
			return whole(WholeNewDisk, "the disk was added after the last copy's snapshot")
		}
		if p.ChangeID == "" {
			return whole(WholeNotTrackedBefore, "the last copy's snapshot had no VMware CBT change ID for this disk")
		}
		if p.CapacityBytes != d.CapacityBytes {
			return whole(WholeResize, fmt.Sprintf("the disk's size changed from %d to %d bytes since the last copy", p.CapacityBytes, d.CapacityBytes))
		}
		prevEpoch, prevSeq, err := parseChangeID(p.ChangeID)
		if err != nil {
			return Changes{}, err
		}
		if prevEpoch != curEpoch {
			return whole(WholeReset, "VMware CBT was reset since the last copy, for example by a storage vMotion")
		}
		if prevSeq == curSeq {
			return Changes{}, fmt.Errorf("%w: %q at snapshots %s and %s", ErrChangeIDReused, p.ChangeID, prev.Moref, cur.Moref)
		}
		if prevSeq > curSeq {
			return Changes{}, fmt.Errorf("%w: %q (snapshot %s) is after %q (snapshot %s)", ErrChangeIDOrder, p.ChangeID, prev.Moref, d.ChangeID, cur.Moref)
		}
		since = p.ChangeID
	}

	areas, err := c.query(ctx, cur, d, since)
	if err != nil {
		return Changes{}, err
	}
	if since == "*" && len(areas) == 1 && areas[0] == (Area{0, d.CapacityBytes}) {
		if strings.HasPrefix(d.DatastoreType, "NFS") {
			return whole(WholeNFS, "on NFS vSphere cannot say which areas are in use, so it reports the whole disk")
		}
		return whole(WholeAllInUse, fmt.Sprintf("vSphere reports every area of the disk in use (datastore type %s)", d.DatastoreType))
	}
	return Changes{Areas: areas}, nil
}

// query asks vSphere for the areas, one page at a time, and keeps them as
// reported. It refuses any answer that leaves part of the disk undescribed,
// or whose areas are out of order, overlap, or fall outside the page.
func (c *Client) query(ctx context.Context, cur MoveSnapshot, d SnapshotDisk, since string) ([]Area, error) {
	snap := snapRef(cur.Moref)
	var out []Area
	var start, end int64 // end: where the last area ended
	for start < d.CapacityBytes {
		res, err := methods.QueryChangedDiskAreas(ctx, c.c, &types.QueryChangedDiskAreas{
			This:        vmRef(cur.VM),
			Snapshot:    &snap,
			DeviceKey:   d.Key,
			StartOffset: start,
			ChangeId:    since,
		})
		if err != nil {
			return nil, fmt.Errorf("vsphere: changed areas of disk %d at %s since %q from %d: %w", d.Key, cur.Moref, since, start, err)
		}
		info := res.Returnval
		pageEnd := info.StartOffset + info.Length
		bad := func(format string, a ...any) error {
			return fmt.Errorf("vsphere: disk %d at %s since %q, asked from %d: vSphere answered [%d, %d): %s",
				d.Key, cur.Moref, since, start, info.StartOffset, pageEnd, fmt.Sprintf(format, a...))
		}
		switch {
		case info.StartOffset > start:
			return nil, bad("it skips [%d, %d)", start, info.StartOffset)
		case pageEnd <= start:
			return nil, bad("it makes no progress")
		case pageEnd > d.CapacityBytes:
			return nil, bad("it ends past the disk's %d bytes", d.CapacityBytes)
		}
		for _, a := range info.ChangedArea {
			switch {
			case a.Length <= 0:
				return nil, bad("area at %d has length %d", a.Start, a.Length)
			case a.Start < end:
				return nil, bad("area [%d, %d) is out of order or overlaps one ending at %d", a.Start, a.Start+a.Length, end)
			case a.Start < info.StartOffset || a.Start+a.Length > pageEnd:
				return nil, bad("area [%d, %d) is outside the answer", a.Start, a.Start+a.Length)
			}
			out = append(out, Area{a.Start, a.Length})
			end = a.Start + a.Length
		}
		start = pageEnd
	}
	return out, nil
}

// parseChangeID splits a vSphere change ID, "<tracking ID>/<sequence>", into
// its two parts. The tracking ID changes when tracking is reset; the
// sequence grows with each snapshot.
func parseChangeID(id string) (string, int64, error) {
	i := strings.LastIndex(id, "/")
	if i <= 0 {
		return "", 0, fmt.Errorf("vsphere: change ID %q is not <tracking ID>/<sequence>", id)
	}
	n, err := strconv.ParseInt(id[i+1:], 10, 64)
	if err != nil || n < 0 {
		return "", 0, fmt.Errorf("vsphere: change ID %q is not <tracking ID>/<sequence>", id)
	}
	return id[:i], n, nil
}
