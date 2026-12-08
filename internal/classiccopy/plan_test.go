package classiccopy

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

const mib = 1 << 20

// ext4Disk is a 12 MiB disk: a table, an ext4 partition at 1 MiB (8 MiB long, built by buildExt4) and an xfs partition at
// 9 MiB (2 MiB long).
func ext4Disk(t *testing.T, cfg ext4Cfg) (*img, *builtExt4) {
	t.Helper()
	fs := buildExt4(t, cfg)
	d := newImg(12 * mib)
	d.mbr([3]uint32{0x83, mib / 512, uint32(len(fs.b)) / 512}, [3]uint32{0x83, 9 * mib / 512, 2 * mib / 512})
	copy(d.b[mib:], fs.b)
	d.xfsAt(9 * mib)
	return d, fs
}

func goodCfg() ext4Cfg {
	return ext4Cfg{bs: 1024, bpg: 2048, groups: 4, ro: fRoSparse | fRoCsum, incompat: fIncompatFlex, data: []uint64{300, 301, 5000}}
}

func TestPlanListsExt4ByItsBitmapsAndReadsXFSWhole(t *testing.T) {
	d, fs := ext4Disk(t, goodCfg())
	var log []string
	ext, whole, rep := Plan("/dev/csrc0", d, 12*mib, nil, func(s string) { log = append(log, s) })
	if whole {
		t.Fatalf("whole disk chosen: %v", log)
	}
	have := blocksOf(t, ext, 1024)
	for b := range wantList(fs) {
		if !have[b+mib/1024] {
			t.Fatalf("block %d of the filesystem is not in the list", b)
		}
	}
	for off := uint64(0); off < mib/1024; off++ { // the table area before the partition
		if !have[off] {
			t.Fatalf("block %d before the partition is not listed", off)
		}
	}
	for b := uint64(9 * mib / 1024); b < 12*mib/1024; b++ { // the xfs partition and the rest
		if !have[b] {
			t.Fatalf("xfs block %d is not listed", b)
		}
	}
	if have[mib/1024+6000] {
		t.Error("a free block of the ext4 partition is listed")
	}
	if len(rep.Parts) != 2 {
		t.Fatalf("%+v", rep.Parts)
	}
	e, x := rep.Parts[0], rep.Parts[1]
	if e.Whole || !e.HasUsed || e.FS != "ext4" || e.Listed == 0 || e.Listed >= e.Length || e.Used == 0 {
		t.Errorf("ext4 part: %+v", e)
	}
	if !x.Whole || x.Reason != "xfs: read whole" || x.FS != "xfs" {
		t.Errorf("xfs part: %+v", x)
	}
}

func TestPlanReadsAnExt4PartitionWholeWhenTheReaderRefuses(t *testing.T) {
	cases := map[string]func(c *ext4Cfg){
		"needs_recovery": func(c *ext4Cfg) { c.incompat |= fIncompatRecover; c.comp |= fCompJournal },
		"bigalloc":       func(c *ext4Cfg) { c.ro |= fRoBigalloc },
	}
	for want, set := range cases {
		cfg := goodCfg()
		set(&cfg)
		d, _ := ext4Disk(t, cfg)
		var log []string
		ext, whole, rep := Plan("/dev/csrc0", d, 12*mib, nil, func(s string) { log = append(log, s) })
		if whole || !reflect.DeepEqual(ext, []guestcopy.Extent{{Offset: 0, Length: 12 * mib}}) {
			t.Errorf("%s: %v %+v", want, whole, ext)
		}
		p := rep.Parts[0]
		if !p.Whole || !strings.Contains(p.Reason, "ext4 used blocks cannot be read") || !strings.Contains(p.Reason, want) {
			t.Errorf("%s: %+v", want, p)
		}
		if !strings.Contains(strings.Join(log, "\n"), "read whole") {
			t.Errorf("%s: not logged: %v", want, log)
		}
	}
}

func TestPlanReadsExt4WholeWhenFsckIsMissing(t *testing.T) {
	d, _ := ext4Disk(t, goodCfg())
	var log []string
	ext, _, rep := Plan("/dev/csrc0", d, 12*mib, errors.New("e2fsck is not installed"), func(s string) { log = append(log, s) })
	p := rep.Parts[0]
	if !p.Whole || !strings.Contains(p.Reason, "e2fsck is not installed") || !strings.Contains(p.Reason, "read whole") {
		t.Errorf("%+v", p)
	}
	if !reflect.DeepEqual(ext, []guestcopy.Extent{{Offset: 0, Length: 12 * mib}}) {
		t.Errorf("%+v", ext)
	}
	if len(log) == 0 {
		t.Error("the missing e2fsck was not logged")
	}
}

func TestPlanCopiesTheWholeDiskWhenTheTableIsNotValid(t *testing.T) {
	d, _ := ext4Disk(t, goodCfg())
	d.b[510] = 0
	d.b[1080] = 0 // no filesystem at the start either
	var log []string
	ext, whole, rep := Plan("/dev/csrc0", d, 12*mib, nil, func(s string) { log = append(log, s) })
	if !whole || !rep.Whole || !reflect.DeepEqual(ext, []guestcopy.Extent{{Offset: 0, Length: 12 * mib}}) || len(log) == 0 {
		t.Errorf("%v %v %+v %v", whole, rep.Whole, ext, log)
	}
}

func TestPlanReportsAnUnsupportedType(t *testing.T) {
	d := newImg(8 * mib)
	d.mbr([3]uint32{0x83, mib / 512, 3 * mib / 512})
	_, whole, rep := Plan("/dev/csrc0", d, 8*mib, nil, func(string) {})
	if whole || len(rep.Parts) != 1 || !rep.Parts[0].Whole || rep.Parts[0].Reason != "unsupported type" {
		t.Fatalf("%v %+v", whole, rep)
	}
}

func TestPlanReadsTheWholeDiskFilesystemOfADiskWithoutATable(t *testing.T) {
	fs := buildExt4(t, goodCfg())
	ext, whole, rep := Plan("/dev/csrc1", fs, fs.len(), nil, func(string) {})
	if whole || rep.Parts[0].Whole || rep.Parts[0].Start != 0 {
		t.Fatalf("%v %+v", whole, rep)
	}
	have := blocksOf(t, ext, 1024)
	for b := range wantList(fs) {
		if !have[b] {
			t.Fatalf("block %d is in use and is not listed", b)
		}
	}
	if have[6000] {
		t.Error("a free block is listed")
	}
}

func TestPlanReportsTheInodeTablesItSkipped(t *testing.T) {
	cfg := ext4Cfg{bs: 1024, bpg: 2048, ipg: 64, groups: 4, ro: fRoSparse | fRoGdtCsum, data: []uint64{300},
		itableUnused: map[int]uint32{1: 64, 2: 64, 3: 64}}
	d, fs := ext4Disk(t, cfg)
	_, whole, rep := Plan("/dev/csrc0", d, 12*mib, nil, func(string) {})
	if whole {
		t.Fatal("whole disk chosen")
	}
	var want uint64
	for b := range fs.unwritten {
		if b >= mib/1024 {
			want += 1024
		}
	}
	if want == 0 || rep.Parts[0].Skipped != want {
		t.Errorf("Skipped %d want %d", rep.Parts[0].Skipped, want)
	}
	line := rep.Line("device-1")
	if wantText := fmt.Sprintf("did not read %d bytes of unwritten inode tables (a boot disk still writes zeros for those inside its first 64 GiB)", want); !strings.Contains(line, wantText) {
		t.Errorf("%q lacks %q", line, wantText)
	}
}
