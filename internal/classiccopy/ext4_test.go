package classiccopy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

// ext4Cfg describes a small ext4 image built in pure Go. The builder writes only what the reader looks at: a superblock,
// group descriptors, block bitmaps and the metadata layout; there are no inodes and no files.
type ext4Cfg struct {
	bs, bpg, ipg       uint32
	groups             int
	tailBlocks         uint32 // blocks in the last group when it is partial (0 = full)
	incompat, ro, comp uint32
	descSize           uint16
	uninit             map[int]bool // groups flagged BLOCK_UNINIT (no bitmap on disk)
	data               []uint64     // blocks in use outside the metadata
	freeDelta          int64        // added to the free block count the superblock holds
	state              uint16
	reserved           uint16
	firstMetaBG        uint32
	itableUnused       map[int]uint32 // inodes of each group that the descriptor says were never used
	badDescCsum        bool           // write a descriptor checksum that is wrong
	inodeSize          uint16         // 0 = 128
}

const (
	fIncompatRecover = 0x4
	fIncompat64      = 0x80
	fIncompatFlex    = 0x200
	fIncompatMeta    = 0x10
	fRoSparse        = 0x1
	fRoGdtCsum       = 0x10
	fRoCsum          = 0x400
	fRoBigalloc      = 0x200
	fCompJournal     = 0x4
)

type builtExt4 struct {
	b    []byte
	used map[uint64]bool // blocks the reader must list (inside the groups' coverage)
	bs   uint64
	// unwritten is the blocks of inode tables that the descriptors say were never used: marked in the bitmaps, not listed
	unwritten map[uint64]bool
}

func (c ext4Cfg) firstData() uint64 {
	if c.bs == 1024 {
		return 1
	}
	return 0
}

func (c ext4Cfg) blocksCount() uint64 {
	n := uint64(c.groups) * uint64(c.bpg)
	if c.tailBlocks != 0 {
		n = uint64(c.groups-1)*uint64(c.bpg) + uint64(c.tailBlocks)
	}
	return n + c.firstData()
}

func hasSuper(g int, sparse bool) bool {
	if !sparse || g <= 1 {
		return true
	}
	for _, p := range []int{3, 5, 7} {
		for x := p; x <= g; x *= p {
			if x == g {
				return true
			}
		}
	}
	return false
}

func put16(b []byte, off int, v uint16) { binary.LittleEndian.PutUint16(b[off:], v) }
func put32(b []byte, off int, v uint32) { binary.LittleEndian.PutUint32(b[off:], v) }

func buildExt4(t *testing.T, c ext4Cfg) *builtExt4 {
	t.Helper()
	if c.ipg == 0 {
		c.ipg = 32
	}
	if c.descSize == 0 {
		c.descSize = 32
		if c.incompat&fIncompat64 != 0 {
			c.descSize = 64
		}
	}
	if c.inodeSize == 0 {
		c.inodeSize = 128
	}
	if c.state == 0 {
		c.state = 1
	}
	if c.reserved == 0 {
		c.reserved = 4
	}
	bs := uint64(c.bs)
	total := c.blocksCount()
	img := make([]byte, total*bs)
	sparse := c.ro&fRoSparse != 0
	csum := c.ro&fRoCsum != 0
	gcsum := csum || c.ro&fRoGdtCsum != 0
	dpb := uint64(c.bs) / uint64(c.descSize)
	gdtBlocks := (uint64(c.groups)*uint64(c.descSize) + bs - 1) / bs
	itb := uint64(c.ipg) * uint64(c.inodeSize) / bs
	first := func(g int) uint64 { return c.firstData() + uint64(g)*uint64(c.bpg) }
	_ = dpb
	unwritten := map[uint64]bool{}
	type gd struct{ bb, ib, it uint64 }
	gds := make([]gd, c.groups)
	used := map[uint64]bool{}
	mark := func(b uint64) {
		if b < total {
			used[b] = true
		}
	}
	// superblock, descriptors and reserved descriptors of each group that has them
	for g := 0; g < c.groups; g++ {
		if hasSuper(g, sparse) {
			for i := uint64(0); i < 1+gdtBlocks+uint64(c.reserved); i++ {
				mark(first(g) + i)
			}
		}
	}
	// bitmaps and tables: with flex_bg they are packed after the descriptors of group 0, else each group has its own
	flex := c.incompat&fIncompatFlex != 0
	next := first(0) + 1 + gdtBlocks + uint64(c.reserved)
	for g := 0; g < c.groups; g++ {
		if !flex {
			next = first(g)
			if hasSuper(g, sparse) {
				next += 1 + gdtBlocks + uint64(c.reserved)
			}
			gds[g] = gd{next, next + 1, next + 2}
			for i := uint64(0); i < 2+itb; i++ {
				mark(next + i)
			}
		}
	}
	if flex {
		bb := next
		ib := bb + uint64(c.groups)
		it := ib + uint64(c.groups)
		for g := 0; g < c.groups; g++ {
			gds[g] = gd{bb + uint64(g), ib + uint64(g), it + uint64(g)*itb}
		}
		for i := uint64(0); i < uint64(c.groups)*(2+itb); i++ {
			mark(bb + i)
		}
	}
	for _, d := range c.data {
		mark(d)
	}
	// superblock
	sb := img[1024:2048]
	put32(sb, 0x0, c.ipg*uint32(c.groups))
	put32(sb, 0x4, uint32(c.blocksCount()))
	put32(sb, 0x14, uint32(c.firstData()))
	put32(sb, 0x18, uint32(bits(c.bs/1024)))
	put32(sb, 0x1C, uint32(bits(c.bs/1024)))
	put32(sb, 0x20, c.bpg)
	put32(sb, 0x24, c.bpg)
	put32(sb, 0x28, c.ipg)
	put16(sb, 0x38, 0xEF53)
	put16(sb, 0x3A, c.state)
	put32(sb, 0x4C, 1)
	put32(sb, 0x54, 11)
	put16(sb, 0x58, c.inodeSize)
	put32(sb, 0x5C, c.comp)
	put32(sb, 0x60, c.incompat)
	put32(sb, 0x64, c.ro)
	copy(sb[0x68:], []byte("0123456789abcdef"))
	put16(sb, 0xCE, c.reserved)
	if c.incompat&fIncompat64 != 0 {
		put16(sb, 0xFE, c.descSize)
	}
	put32(sb, 0x104, c.firstMetaBG)
	if csum {
		sb[0x175] = 1
	}
	// bitmaps
	covered := func(g int) uint64 {
		if g == c.groups-1 && c.tailBlocks != 0 {
			return uint64(c.tailBlocks)
		}
		return uint64(c.bpg)
	}
	var usedCount uint64
	for g := 0; g < c.groups; g++ {
		bm := make([]byte, c.bs)
		for i := uint64(0); i < covered(g); i++ {
			if used[first(g)+i] {
				bm[i/8] |= 1 << (i % 8)
				usedCount++
			}
		}
		for i := covered(g); i < uint64(c.bs)*8; i++ { // padding is set, as the kernel writes it
			bm[i/8] |= 1 << (i % 8)
		}
		d := img[(c.firstData()+1)*bs+uint64(g)*uint64(c.descSize):]
		d = d[:c.descSize]
		put32(d, 0x0, uint32(gds[g].bb))
		put32(d, 0x4, uint32(gds[g].ib))
		put32(d, 0x8, uint32(gds[g].it))
		var flags uint16
		if c.uninit[g] {
			flags |= 2
		}
		put16(d, 0x12, flags)
		if un := c.itableUnused[g]; un > 0 {
			put16(d, 0x1C, uint16(un))
			if c.descSize >= 64 {
				put16(d, 0x32, uint16(un>>16))
			}
			keep := (uint64(c.ipg-un)*uint64(c.inodeSize) + bs - 1) / bs
			for i := keep; i < itb; i++ {
				unwritten[gds[g].it+i] = true
			}
		}
		if c.uninit[g] {
			putDescCsum(img[1024:2048], d, g, c)
			continue
		}
		copy(img[gds[g].bb*bs:], bm)
		if csum {
			sum := kcrc32c(ext4Seed(sb[0x68:0x78]), bm[:c.bpg/8])
			put16(d, 0x18, uint16(sum))
			if c.descSize >= 64 {
				put16(d, 0x38, uint16(sum>>16))
			}
		}
		putDescCsum(sb, d, g, c)
	}
	_ = gcsum
	free := int64(total-c.firstData()) - int64(usedCount) + c.freeDelta
	put32(sb, 0xC, uint32(free))
	return &builtExt4{b: img, used: used, bs: bs, unwritten: unwritten}
}

func bits(n uint32) int {
	i := 0
	for ; n > 1; n >>= 1 {
		i++
	}
	return i
}

func (e *builtExt4) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(e.b).ReadAt(p, off)
}
func (e *builtExt4) len() uint64 { return uint64(len(e.b)) }

// blocksOf expands extents of bytes to the set of blocks they hold, and fails when an extent is not block aligned.
func blocksOf(t *testing.T, ex []guestcopy.Extent, bs uint64) map[uint64]bool {
	t.Helper()
	out := map[uint64]bool{}
	for _, e := range ex {
		if e.Offset%bs != 0 || e.Length%bs != 0 {
			t.Fatalf("extent %+v is not aligned to %d", e, bs)
		}
		for b := e.Offset / bs; b < (e.Offset+e.Length)/bs; b++ {
			out[b] = true
		}
	}
	return out
}

// wantList is what the reader must list: every block in use, and the first MiB of the partition.
func wantList(e *builtExt4) map[uint64]bool {
	w := map[uint64]bool{}
	for b := range e.used {
		w[b] = true
	}
	for b := uint64(0); b < min(1<<20/e.bs, uint64(len(e.b))/e.bs); b++ {
		w[b] = true
	}
	return w
}

func sameBlocks(t *testing.T, name string, got, want map[uint64]bool) {
	t.Helper()
	for b := range want {
		if !got[b] {
			t.Errorf("%s: block %d is in use and is not listed", name, b)
			return
		}
	}
	for b := range got {
		if !want[b] {
			t.Errorf("%s: block %d is listed and is not in use", name, b)
			return
		}
	}
}

func TestExt4UsedListsTheBitmapAndTheMetadata(t *testing.T) {
	flexBlocks := ext4Cfg{bs: 1024, bpg: 2048, groups: 4, incompat: fIncompatFlex | fIncompat64, ro: fRoSparse | fRoCsum, comp: fCompJournal,
		uninit: map[int]bool{1: true, 2: true, 3: true}, data: []uint64{300, 301, 302, 900}}
	cases := map[string]ext4Cfg{
		"plain, 1 KiB blocks": {bs: 1024, bpg: 2048, groups: 4, ro: fRoSparse, data: []uint64{100, 101, 102, 2100, 5000, 6143}},
		"no sparse_super":     {bs: 1024, bpg: 2048, groups: 3, data: []uint64{100, 4097}},
		"4 KiB blocks":        {bs: 4096, bpg: 1024, groups: 4, ro: fRoSparse, data: []uint64{500, 501, 3000}},
		"flex_bg, 64bit, checksums, uninit groups": flexBlocks,
		"last group partial":                       {bs: 1024, bpg: 2048, groups: 3, tailBlocks: 700, ro: fRoSparse | fRoCsum, data: []uint64{10, 4096 + 650}},
		"gdt_csum with an uninit group":            {bs: 1024, bpg: 2048, groups: 3, ro: fRoSparse | fRoGdtCsum, uninit: map[int]bool{2: true}, data: []uint64{100}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := buildExt4(t, c)
			got, err := Ext4Used(e, e.len())
			if err != nil {
				t.Fatal(err)
			}
			sameBlocks(t, name, blocksOf(t, got.Extents, e.bs), wantList(e))
			// extents are sorted and merged
			for i := 1; i < len(got.Extents); i++ {
				if got.Extents[i].Offset <= got.Extents[i-1].Offset+got.Extents[i-1].Length {
					t.Fatalf("not merged and sorted: %+v", got.Extents)
				}
			}
			var n uint64
			for _, x := range got.Extents {
				n += x.Length
			}
			if got.Listed != n {
				t.Errorf("Listed %d, extents hold %d", got.Listed, n)
			}
		})
	}
}

func TestExt4UsedReportsTheBytesTheSuperblockSaysAreUsed(t *testing.T) {
	e := buildExt4(t, ext4Cfg{bs: 1024, bpg: 2048, groups: 2, ro: fRoSparse, data: []uint64{100, 101}})
	got, err := Ext4Used(e, e.len())
	if err != nil {
		t.Fatal(err)
	}
	free := uint64(binary.LittleEndian.Uint32(e.b[1024+0xC:]))
	if want := (e.len()/1024 - free) * 1024; got.Used != want {
		t.Errorf("Used %d want %d", got.Used, want)
	}
}

func TestExt4UsedRefuses(t *testing.T) {
	base := ext4Cfg{bs: 1024, bpg: 2048, groups: 3, ro: fRoSparse | fRoCsum, incompat: fIncompatFlex, data: []uint64{100}}
	type tc struct {
		cfg   func(c *ext4Cfg)
		patch func(b []byte)
		len   func(n uint64) uint64
		read  func(r io.ReaderAt) io.ReaderAt
		want  string
	}
	cases := map[string]tc{
		"the journal needs recovery":             {cfg: func(c *ext4Cfg) { c.incompat |= fIncompatRecover; c.comp |= fCompJournal }, want: "needs_recovery"},
		"an unknown incompat feature":            {cfg: func(c *ext4Cfg) { c.incompat |= 0x1 }, want: "incompat"},
		"a journal device":                       {cfg: func(c *ext4Cfg) { c.incompat |= 0x8 }, want: "incompat"},
		"a feature bit nobody defined":           {cfg: func(c *ext4Cfg) { c.incompat |= 1 << 25 }, want: "incompat"},
		"bigalloc":                               {cfg: func(c *ext4Cfg) { c.ro |= fRoBigalloc }, want: "bigalloc"},
		"the error flag":                         {cfg: func(c *ext4Cfg) { c.state = 3 }, want: "errors"},
		"not cleanly unmounted and no journal":   {cfg: func(c *ext4Cfg) { c.state = 0x4000 }, want: "unmounted"},
		"a bitmap checksum":                      {patch: func(b []byte) { b[bitmapOffset(b, 1)+5] ^= 0x10 }, want: "checksum"},
		"a free count far from the bitmaps":      {cfg: func(c *ext4Cfg) { c.freeDelta = 5000 }, want: "free"},
		"a filesystem longer than its partition": {len: func(n uint64) uint64 { return n - 4096 }, want: "partition"},
		"no magic":                               {patch: func(b []byte) { b[1024+0x38] = 0 }, want: "magic"},
		"a read error":                           {read: func(r io.ReaderAt) io.ReaderAt { return failAfter{r, 3 * 1024} }, want: "read"},
		"a block bitmap outside the filesystem":  {patch: func(b []byte) { put32(b, 2*1024+0x0, 0xFFFFFF) }, want: "outside"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			e := buildExt4(t, cfg)
			if c.patch != nil {
				c.patch(e.b)
			}
			var r io.ReaderAt = e
			if c.read != nil {
				r = c.read(r)
			}
			n := e.len()
			if c.len != nil {
				n = c.len(n)
			}
			_, err := Ext4Used(r, n)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
		})
	}
}

func TestExt4UsedAcceptsADirtyBitOnAJournaledFilesystemThatDoesNotNeedRecovery(t *testing.T) {
	// a journaled filesystem that was mounted has the valid bit cleared; it is consistent once the journal is clean
	e := buildExt4(t, ext4Cfg{bs: 1024, bpg: 2048, groups: 2, ro: fRoSparse, comp: fCompJournal, state: 0x4000, data: []uint64{100}})
	if _, err := Ext4Used(e, e.len()); err != nil {
		t.Fatal(err)
	}
}

// bitmapOffset is the byte offset of a group's block bitmap in a built image (descriptors follow the first superblock).
func bitmapOffset(b []byte, g int) int {
	return int(binary.LittleEndian.Uint32(b[2*1024+g*32:])) * 1024
}

type failAfter struct {
	r   io.ReaderAt
	off int64
}

func (f failAfter) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > f.off {
		return 0, errors.New("input/output error")
	}
	return f.r.ReadAt(p, off)
}

func TestExt4ChecksumMatchesTheKernelRule(t *testing.T) {
	// the kernel's crc32c has no initial or final inversion; with seed 0xFFFFFFFF over "123456789" the raw value is the
	// bitwise complement of the standard CRC-32C check value 0xE3069283.
	if got := kcrc32c(0xFFFFFFFF, []byte("123456789")); got != ^uint32(0xE3069283) {
		t.Errorf("got %#x", got)
	}
}

// refCRC16 is the kernel's refCRC16: the reflected CRC-16 with polynomial 0xA001, continued from crc.
func refCRC16(crc uint16, data []byte) uint16 {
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

// putDescCsum writes a group descriptor's checksum (bg_checksum, at 0x1E) the way the kernel does, from the rule alone.
func putDescCsum(sb, d []byte, g int, c ext4Cfg) {
	if c.ro&(fRoCsum|fRoGdtCsum) == 0 {
		return
	}
	group := make([]byte, 4)
	binary.LittleEndian.PutUint32(group, uint32(g))
	put16(d, 0x1E, 0)
	var sum uint16
	if c.ro&fRoCsum != 0 {
		x := kcrc32c(ext4Seed(sb[0x68:0x78]), group)
		x = kcrc32c(x, d[:0x1E])
		x = kcrc32c(x, []byte{0, 0})
		if len(d) > 0x20 {
			x = kcrc32c(x, d[0x20:])
		}
		sum = uint16(x)
	} else {
		x := refCRC16(0xFFFF, sb[0x68:0x78])
		x = refCRC16(x, group)
		x = refCRC16(x, d[:0x1E])
		if c.incompat&fIncompat64 != 0 && len(d) > 0x20 {
			x = refCRC16(x, d[0x20:])
		}
		sum = x
	}
	if c.badDescCsum {
		sum ^= 0x5A5A
	}
	put16(d, 0x1E, sum)
}

func TestCrc16MatchesTheKernelRule(t *testing.T) {
	if refCRC16(0xFFFF, []byte("123456789")) != crc16(0xFFFF, []byte("123456789")) {
		t.Error("the reference and the reader differ")
	}
	// CRC-16/MODBUS check value: init 0xFFFF, polynomial 0xA001 reflected, no final inversion
	if got := crc16(0xFFFF, []byte("123456789")); got != 0x4B37 {
		t.Errorf("got %#x", got)
	}
}

func TestExt4UsedSkipsInodeTablesThatWereNeverWritten(t *testing.T) {
	flex64 := ext4Cfg{bs: 4096, bpg: 4096, ipg: 4096, groups: 4, incompat: fIncompatFlex | fIncompat64, ro: fRoSparse | fRoCsum, comp: fCompJournal,
		uninit: map[int]bool{2: true, 3: true}, data: []uint64{600, 601, 900}, itableUnused: map[int]uint32{0: 1000, 1: 4096, 2: 4096, 3: 4096}}
	cases := map[string]ext4Cfg{
		"metadata_csum, 64bit": flex64,
		"flex_bg, 256-byte inodes, tables past the first MiB": {bs: 4096, bpg: 4096, ipg: 2048, inodeSize: 256, groups: 4, incompat: fIncompatFlex | fIncompat64,
			ro: fRoSparse | fRoCsum, data: []uint64{3000}, itableUnused: map[int]uint32{0: 100, 1: 2048, 2: 2048, 3: 2048}},
		"gdt_csum": {bs: 1024, bpg: 2048, ipg: 64, groups: 3, ro: fRoSparse | fRoGdtCsum, data: []uint64{100},
			itableUnused: map[int]uint32{0: 40, 1: 64, 2: 1}},
		"4 KiB blocks, a table with a part block used": {bs: 4096, bpg: 1024, ipg: 128, groups: 3, ro: fRoSparse | fRoGdtCsum, data: []uint64{500},
			itableUnused: map[int]uint32{0: 100, 1: 128}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := buildExt4(t, c)
			if len(e.unwritten) == 0 {
				t.Fatal("the fixture has no unwritten table blocks")
			}
			got, err := Ext4Used(e, e.len())
			if err != nil {
				t.Fatal(err)
			}
			want := wantList(e)
			var skipped uint64
			for b := range e.unwritten {
				if b >= 1<<20/e.bs { // the first MiB is always listed
					delete(want, b)
					skipped++
				}
			}
			if skipped == 0 {
				t.Fatal("the fixture has no unwritten table blocks outside the first MiB")
			}
			sameBlocks(t, name, blocksOf(t, got.Extents, e.bs), want)
			if got.Skipped != skipped*e.bs {
				t.Errorf("Skipped %d want %d", got.Skipped, skipped*e.bs)
			}
			free := uint64(binary.LittleEndian.Uint32(e.b[1024+0xC:]))
			if want := (e.len()/e.bs - free) * e.bs; got.Used != want {
				t.Errorf("Used %d want %d", got.Used, want)
			}
		})
	}
}

func TestExt4UsedKeepsInodeTablesWhenTheDescriptorCannotBeTrusted(t *testing.T) {
	base := ext4Cfg{bs: 1024, bpg: 2048, ipg: 64, groups: 3, ro: fRoSparse | fRoGdtCsum, data: []uint64{100},
		itableUnused: map[int]uint32{0: 32, 1: 64, 2: 64}}
	cases := map[string]func(c *ext4Cfg){
		"the descriptor checksum is wrong": func(c *ext4Cfg) { c.badDescCsum = true },
		"the feature is off":               func(c *ext4Cfg) { c.ro = fRoSparse },
		"unused is larger than the group":  func(c *ext4Cfg) { c.itableUnused = map[int]uint32{0: 65, 1: 65, 2: 65} },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			c := base
			mod(&c)
			e := buildExt4(t, c)
			got, err := Ext4Used(e, e.len())
			if err != nil {
				t.Fatal(err)
			}
			if got.Skipped != 0 {
				t.Errorf("Skipped %d, want 0", got.Skipped)
			}
			want := wantList(e)
			sameBlocks(t, name, blocksOf(t, got.Extents, e.bs), want)
		})
	}
}

func TestSubtractRuns(t *testing.T) {
	x := func(a, b uint64) guestcopy.Extent { return guestcopy.Extent{Offset: a, Length: b - a} }
	in := []guestcopy.Extent{x(0, 10), x(20, 30), x(40, 50)}
	cut := []guestcopy.Extent{x(2, 4), x(8, 25), x(26, 27), x(28, 45), x(60, 70)}
	want := []guestcopy.Extent{x(0, 2), x(4, 8), x(25, 26), x(27, 28), x(45, 50)}
	got := subtractRuns(in, cut)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v want %+v", got, want)
	}
}
