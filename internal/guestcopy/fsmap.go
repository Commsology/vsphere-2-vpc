package guestcopy

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The layout of the kernel's struct fsmap_head and struct fsmap (linux/fsmap.h): a 64-byte header, a low and a high key
// of one record each, then the records.
const (
	fsmapHead = 64
	fsmapRec  = 64

	fmrOfSpecialOwner = 0x10
	fmrOfLast         = 0x20
	fmrOwnFree        = 1
)

// fsmapExtents asks the kernel through call (the FS_IOC_GETFSMAP ioctl on a buffer) for every extent of the filesystem on
// device dev, page records at a time, and returns the ones that are not free space. It fails closed: a count the buffer
// cannot hold is an error, and a record of another device or no used extent at all is ErrNoFsmap, so the caller reads the
// partition whole instead of trusting a partial or empty list.
func fsmapExtents(call func(buf []byte) error, dev uint32, page int) ([]Extent, error) {
	buf := make([]byte, fsmapHead+2*fsmapRec+page*fsmapRec)
	high := buf[fsmapHead+fsmapRec : fsmapHead+2*fsmapRec]
	for i := 0; i < 32; i++ {
		high[i] = 0xff
	}
	var out []Extent
	for {
		binary.NativeEndian.PutUint32(buf[8:], uint32(page))
		binary.NativeEndian.PutUint32(buf[12:], 0)
		if err := call(buf); err != nil {
			return nil, err
		}
		count := binary.NativeEndian.Uint32(buf[12:])
		if count > uint32(page) {
			return nil, fmt.Errorf("the kernel returned %d extents for a buffer of %d", count, page)
		}
		n := int(count)
		if n == 0 {
			return nil, errors.New("the kernel returned no extents and did not say it was done")
		}
		var lastRec []byte
		for i := 0; i < n; i++ {
			r := buf[fsmapHead+2*fsmapRec+i*fsmapRec:][:fsmapRec]
			lastRec = r
			if binary.NativeEndian.Uint32(r[0:]) != dev {
				return nil, noFsmap("the map holds an extent of another device") // an external journal: do not trust a partial map
			}
			flags := binary.NativeEndian.Uint32(r[4:])
			owner := binary.NativeEndian.Uint64(r[16:])
			length := binary.NativeEndian.Uint64(r[32:])
			if length == 0 || (flags&fmrOfSpecialOwner != 0 && owner == fmrOwnFree) {
				continue
			}
			out = append(out, Extent{binary.NativeEndian.Uint64(r[8:]), length})
		}
		if binary.NativeEndian.Uint32(lastRec[4:])&fmrOfLast != 0 {
			if len(out) == 0 {
				return nil, noFsmap("the kernel's map holds no used extent") // a filesystem always uses blocks; an empty map is not believed
			}
			return out, nil
		}
		copy(buf[fsmapHead:fsmapHead+fsmapRec], lastRec)
	}
}

// encodeDev is the kernel's device number as the records carry it.
func encodeDev(major, minor uint32) uint32 {
	return minor&0xff | major<<8 | (minor&^0xff)<<12
}

// listCoversUse says whether the extents the kernel listed can be all the blocks the filesystem uses. statfs says how many
// blocks are used; the list holds those and the metadata, so a list that is shorter than that by more than a small
// allowance is missing used blocks (seen on kernel 6.8 with ext4: 2.0 GB listed for 9.85 GB used, #656) and is not believed.
func listCoversUse(ext []Extent, usedBytes uint64) bool {
	return listedBytes(ext)+64<<20+usedBytes/64 >= usedBytes
}

func noFsmap(reason string) error { return fmt.Errorf("%w: %s", ErrNoFsmap, reason) }

// shortListError is the refusal of a list that holds fewer bytes than statfs says the filesystem uses.
func shortListError(listed, used uint64) error {
	return noFsmap(fmt.Sprintf("list shorter than statfs used: %d listed of %d used bytes", listed, used))
}

func listedBytes(ext []Extent) uint64 {
	var n uint64
	for _, e := range ext {
		n += e.Length
	}
	return n
}
