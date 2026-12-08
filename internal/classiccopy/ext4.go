package classiccopy

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

// Ext4Result is what Ext4Used found: the extents to read, as byte offsets from the start of the partition, merged and
// sorted; Listed is their total; Used is the bytes the superblock says the filesystem uses.
type Ext4Result struct {
	Extents []guestcopy.Extent
	Listed  uint64
	Used    uint64
	Skipped uint64 // bytes of inode tables left out because no inode ever used them
}

const (
	incompatFiletype   = 0x2
	incompatRecover    = 0x4
	incompatMetaBG     = 0x10
	incompatExtents    = 0x40
	incompat64bit      = 0x80
	incompatMMP        = 0x100
	incompatFlexBG     = 0x200
	incompatEAInode    = 0x400
	incompatCsumSeed   = 0x2000
	incompatLargedir   = 0x4000
	incompatInline     = 0x8000
	incompatEncrypt    = 0x10000
	incompatCasefold   = 0x20000
	knownIncompat      = incompatFiletype | incompatRecover | incompatMetaBG | incompatExtents | incompat64bit | incompatMMP | incompatFlexBG | incompatEAInode | incompatCsumSeed | incompatLargedir | incompatInline | incompatEncrypt | incompatCasefold
	compatHasJournal   = 0x4
	compatSparseSuper2 = 0x200
	roSparseSuper      = 0x1
	roGdtCsum          = 0x10
	roBigalloc         = 0x200
	roMetadataCsum     = 0x400
	bgBlockUninit      = 0x2
	bootBytes          = 1 << 20
)

// kcrc32c is the kernel's crc32c: the CRC-32C of data continued from seed, with no inversion at the start or the end.
func kcrc32c(seed uint32, data []byte) uint32 {
	return ^crc32.Update(^seed, crc32.MakeTable(crc32.Castagnoli), data)
}

// crc16 is the kernel's crc16: the reflected CRC-16 with polynomial 0xA001, continued from crc.
func crc16(crc uint16, data []byte) uint16 {
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

// descChecksumOK says whether the checksum a group descriptor holds (bg_checksum, at 0x1E) is the one the kernel computes:
// crc32c (low 16 bits) with metadata_csum, crc16 with only gdt_csum. The checksum field counts as two zero bytes.
func descChecksumOK(d, uuid []byte, g uint64, metadataCsum bool, seed uint32, is64 bool) bool {
	const at = 0x1E
	group := binary.LittleEndian.AppendUint32(nil, uint32(g))
	want := binary.LittleEndian.Uint16(d[at:])
	if metadataCsum {
		x := kcrc32c(seed, group)
		x = kcrc32c(x, d[:at])
		x = kcrc32c(x, []byte{0, 0})
		if len(d) > at+2 {
			x = kcrc32c(x, d[at+2:])
		}
		return uint16(x) == want
	}
	x := crc16(0xFFFF, uuid)
	x = crc16(x, group)
	x = crc16(x, d[:at])
	if is64 && len(d) > at+2 {
		x = crc16(x, d[at+2:])
	}
	return x == want
}

// ext4Seed is the checksum seed of a filesystem without a stored seed: the checksum of its UUID.
func ext4Seed(uuid []byte) uint32 { return kcrc32c(0xFFFFFFFF, uuid) }

type ext4Group struct {
	blockBitmap, inodeBitmap, inodeTable uint64
	flags                                uint16
	csum                                 uint32
	unused                               uint64 // inodes at the end of the group's table that were never used (bg_itable_unused)
	descOK                               bool   // the descriptor's own checksum is right, so bg_itable_unused can be believed
}

// Ext4Used reads an ext4 (or ext3 or ext2) filesystem of length bytes from r, without mounting it, and lists the bytes a
// copy must read: every block the block bitmaps mark in use, every metadata area (the first MiB, the superblock and
// descriptor copies, the reserved descriptors, the bitmaps and the inode tables) and nothing else. It refuses, with an error
// that says why, a filesystem whose bitmaps cannot be trusted: a journal that needs recovery, a feature it does not know,
// bigalloc, a bad bitmap checksum, a read error, or numbers that do not agree. The caller then reads the partition whole.
func Ext4Used(r io.ReaderAt, length uint64) (Ext4Result, error) {
	read := func(off, n uint64) ([]byte, error) {
		b := make([]byte, n)
		if got, err := r.ReadAt(b, int64(off)); got < int(n) {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, fmt.Errorf("read error at byte %d: %w", off, err)
		}
		return b, nil
	}
	sb, err := read(1024, 1024)
	if err != nil {
		return Ext4Result{}, err
	}
	le16 := func(o int) uint64 { return uint64(binary.LittleEndian.Uint16(sb[o:])) }
	le32 := func(o int) uint64 { return uint64(binary.LittleEndian.Uint32(sb[o:])) }
	if le16(0x38) != 0xEF53 {
		return Ext4Result{}, errors.New("no ext4 magic in the superblock")
	}
	var comp, incompat, ro uint64
	inodeSize := uint64(128)
	if le32(0x4C) >= 1 {
		comp, incompat, ro = le32(0x5C), le32(0x60), le32(0x64)
		inodeSize = le16(0x58)
	}
	if incompat&^knownIncompat != 0 {
		return Ext4Result{}, fmt.Errorf("an incompat feature it does not know (flags %#x)", incompat&^knownIncompat)
	}
	if ro&roBigalloc != 0 {
		return Ext4Result{}, errors.New("bigalloc is not supported")
	}
	if incompat&incompatRecover != 0 {
		return Ext4Result{}, errors.New("the journal needs recovery (needs_recovery is set), so the bitmaps are stale")
	}
	state := le16(0x3A)
	if state&0x2 != 0 {
		return Ext4Result{}, errors.New("the superblock records errors")
	}
	if state&0x1 == 0 && comp&compatHasJournal == 0 {
		return Ext4Result{}, errors.New("the filesystem was not cleanly unmounted and has no journal")
	}
	if le32(0x18) > 6 || le32(0x1C) != le32(0x18) {
		return Ext4Result{}, errors.New("the block size or cluster size is not supported")
	}
	bs := uint64(1024) << le32(0x18)
	blocks, free := le32(0x4), le32(0xC)
	descSize := uint64(32)
	if incompat&incompat64bit != 0 {
		blocks |= le32(0x150) << 32
		free |= le32(0x158) << 32
		descSize = le16(0xFE)
		if descSize < 64 || descSize > bs || descSize&(descSize-1) != 0 {
			return Ext4Result{}, fmt.Errorf("the descriptor size %d is not valid", descSize)
		}
	}
	first, bpg, ipg := le32(0x14), le32(0x20), le32(0x28)
	if bpg == 0 || bpg%8 != 0 || bpg > bs*8 || le32(0x24) != bpg || ipg == 0 || inodeSize == 0 || blocks <= first {
		return Ext4Result{}, errors.New("the superblock numbers are not valid")
	}
	if blocks*bs > length {
		return Ext4Result{}, fmt.Errorf("the filesystem (%d bytes) is longer than its partition (%d bytes)", blocks*bs, length)
	}
	groups := (blocks - first + bpg - 1) / bpg
	if groups > 1<<22 {
		return Ext4Result{}, errors.New("too many block groups")
	}
	metaBG := incompat&incompatMetaBG != 0
	firstMetaBG := le32(0x104)
	reserved := le16(0xCE)
	dpb := bs / descSize
	gdtBlocks := (groups + dpb - 1) / dpb
	csum := ro&roMetadataCsum != 0
	uninitOK := csum || ro&roGdtCsum != 0
	seed := ext4Seed(sb[0x68:0x78])
	if csum && incompat&incompatCsumSeed != 0 {
		seed = uint32(le32(0x270))
	}
	groupFirst := func(g uint64) uint64 { return first + g*bpg }
	backups := func(g uint64) bool {
		if ro&roSparseSuper == 0 && comp&compatSparseSuper2 == 0 {
			return true
		}
		if g <= 1 {
			return true
		}
		if comp&compatSparseSuper2 != 0 {
			return g == le32(0x24C) || g == le32(0x250)
		}
		for _, p := range []uint64{3, 5, 7} {
			for x := p; x <= g; x *= p {
				if x == g {
					return true
				}
			}
		}
		return false
	}

	var blockRuns []guestcopy.Extent // in blocks
	addRun := func(start, n uint64) error {
		if n == 0 {
			return nil
		}
		if start < first || start+n > blocks {
			return fmt.Errorf("a metadata area at block %d (%d blocks) lies outside the filesystem", start, n)
		}
		blockRuns = append(blockRuns, guestcopy.Extent{Offset: start, Length: n})
		return nil
	}

	// the descriptors
	gds := make([]ext4Group, groups)
	var cache = map[uint64][]byte{}
	for g := uint64(0); g < groups; g++ {
		idx := g / dpb
		blk := first + 1 + idx
		if metaBG && idx >= firstMetaBG {
			g0 := idx * dpb
			blk = groupFirst(g0)
			if backups(g0) {
				blk++
			}
		}
		if blk >= blocks {
			return Ext4Result{}, errors.New("a group descriptor block lies outside the filesystem")
		}
		buf, ok := cache[blk]
		if !ok {
			if buf, err = read(blk*bs, bs); err != nil {
				return Ext4Result{}, err
			}
			cache[blk] = buf
		}
		d := buf[(g%dpb)*descSize:][:descSize]
		d32 := func(o int) uint64 { return uint64(binary.LittleEndian.Uint32(d[o:])) }
		d16 := func(o int) uint64 { return uint64(binary.LittleEndian.Uint16(d[o:])) }
		gd := ext4Group{blockBitmap: d32(0x0), inodeBitmap: d32(0x4), inodeTable: d32(0x8), flags: uint16(d16(0x12)), csum: uint32(d16(0x18))}
		if descSize >= 64 {
			gd.blockBitmap |= d32(0x20) << 32
			gd.inodeBitmap |= d32(0x24) << 32
			gd.inodeTable |= d32(0x28) << 32
			gd.csum |= uint32(d16(0x38)) << 16
		}
		if uninitOK {
			gd.unused = d16(0x1C)
			if descSize >= 64 {
				gd.unused |= d16(0x32) << 16
			}
			gd.descOK = descChecksumOK(d, sb[0x68:0x78], g, csum, seed, incompat&incompat64bit != 0)
		}
		gds[g] = gd
	}

	// metadata areas
	tableBlocks := (ipg*inodeSize + bs - 1) / bs
	var neverWritten []guestcopy.Extent // in blocks: the part of an inode table that no inode ever used
	for g := uint64(0); g < groups; g++ {
		gd := gds[g]
		if gd.descOK && gd.unused > 0 && gd.unused <= ipg {
			if keep := (ipg - gd.unused) * inodeSize; keep/bs < tableBlocks {
				start := (keep + bs - 1) / bs
				neverWritten = append(neverWritten, guestcopy.Extent{Offset: gd.inodeTable + start, Length: tableBlocks - start})
			}
		}
		if err := addRun(gd.blockBitmap, 1); err != nil {
			return Ext4Result{}, fmt.Errorf("block bitmap of group %d: %w", g, err)
		}
		if err := addRun(gd.inodeBitmap, 1); err != nil {
			return Ext4Result{}, fmt.Errorf("inode bitmap of group %d: %w", g, err)
		}
		if err := addRun(gd.inodeTable, tableBlocks); err != nil {
			return Ext4Result{}, fmt.Errorf("inode table of group %d: %w", g, err)
		}
		if backups(g) {
			n := 1 + gdtBlocks + reserved
			if metaBG {
				n = 1 + min(gdtBlocks, firstMetaBG) + reserved
			}
			if err := addRun(groupFirst(g), min(n, blocks-groupFirst(g))); err != nil {
				return Ext4Result{}, err
			}
		}
	}
	if metaBG {
		for idx := firstMetaBG; idx < gdtBlocks; idx++ {
			for _, g := range []uint64{idx * dpb, idx*dpb + 1, idx*dpb + dpb - 1} {
				if g >= groups {
					continue
				}
				blk := groupFirst(g)
				if backups(g) {
					blk++
				}
				if err := addRun(blk, 1); err != nil {
					return Ext4Result{}, err
				}
			}
		}
	}

	// the bitmaps
	for g := uint64(0); g < groups; g++ {
		gd := gds[g]
		if uninitOK && gd.flags&bgBlockUninit != 0 {
			continue
		}
		bm, err := read(gd.blockBitmap*bs, bs)
		if err != nil {
			return Ext4Result{}, err
		}
		if csum {
			sum := kcrc32c(seed, bm[:bpg/8])
			if descSize < 64 {
				sum &= 0xFFFF
			}
			if sum != gd.csum {
				return Ext4Result{}, fmt.Errorf("the block bitmap checksum of group %d does not match", g)
			}
		}
		n := min(bpg, blocks-groupFirst(g))
		for i := uint64(0); i < n; {
			if bm[i/8]>>(i%8)&1 == 0 {
				i++
				continue
			}
			j := i
			for j < n && bm[j/8]>>(j%8)&1 == 1 {
				j++
			}
			blockRuns = append(blockRuns, guestcopy.Extent{Offset: groupFirst(g) + i, Length: j - i})
			i = j
		}
	}

	merged := mergeRuns(blockRuns)
	var usedBlocks uint64
	for _, e := range merged {
		usedBlocks += e.Length
	}
	sbUsed := blocks - first - free
	if free > blocks-first {
		return Ext4Result{}, errors.New("the free block count is larger than the filesystem")
	}
	if diff := max(usedBlocks, sbUsed) - min(usedBlocks, sbUsed); diff > 256+blocks/1000 {
		return Ext4Result{}, fmt.Errorf("the bitmaps mark %d blocks in use and the free block count says %d", usedBlocks, sbUsed)
	}

	// The bitmaps mark every inode table in use, but the bytes of a table past its last used inode were never written
	// (D329). They are left out of the list, except inside the first MiB, which is always listed.
	boot := min(uint64(bootBytes), length)
	var out []guestcopy.Extent
	for _, e := range merged {
		out = append(out, guestcopy.Extent{Offset: e.Offset * bs, Length: e.Length * bs})
	}
	var skip []guestcopy.Extent
	for _, e := range neverWritten {
		skip = append(skip, guestcopy.Extent{Offset: e.Offset * bs, Length: e.Length * bs})
	}
	bootRun := guestcopy.Extent{Offset: 0, Length: boot}
	total := func(runs []guestcopy.Extent) (n uint64) {
		for _, e := range runs {
			n += e.Length
		}
		return n
	}
	whole := total(mergeRuns(append(slices.Clone(out), bootRun)))
	out = mergeRuns(append(subtractRuns(out, mergeRuns(skip)), bootRun))
	listed := total(out)
	return Ext4Result{Extents: out, Listed: listed, Used: (blocks - free) * bs, Skipped: whole - listed}, nil
}

// mergeRuns sorts extents and joins those that touch or overlap.
func mergeRuns(in []guestcopy.Extent) []guestcopy.Extent {
	s := slices.Clone(in)
	slices.SortFunc(s, func(a, b guestcopy.Extent) int { return cmp.Compare(a.Offset, b.Offset) })
	var out []guestcopy.Extent
	for _, e := range s {
		if n := len(out); n > 0 && e.Offset <= out[n-1].Offset+out[n-1].Length {
			last := &out[n-1]
			last.Length = max(last.Length, e.Offset+e.Length-last.Offset)
			continue
		}
		out = append(out, e)
	}
	return out
}

// subtractRuns removes the sorted, merged runs cut from the sorted, merged runs in, in one pass over both.
func subtractRuns(in, cut []guestcopy.Extent) []guestcopy.Extent {
	var out []guestcopy.Extent
	j := 0
	for _, e := range in {
		start, end := e.Offset, e.Offset+e.Length
		for ; j < len(cut) && cut[j].Offset < end; j++ {
			cs, ce := cut[j].Offset, cut[j].Offset+cut[j].Length
			if ce <= start {
				continue
			}
			if cs > start {
				out = append(out, guestcopy.Extent{Offset: start, Length: cs - start})
			}
			start = max(start, ce)
			if ce > end { // this cut goes on into the next run
				break
			}
		}
		if start < end {
			out = append(out, guestcopy.Extent{Offset: start, Length: end - start})
		}
	}
	return out
}
