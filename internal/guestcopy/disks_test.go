package guestcopy

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

func writeSys(t *testing.T, root, rel, val string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(val+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListDisksReadsSizesPartitionsAndMounts(t *testing.T) {
	sys := t.TempDir()
	// xvda: 200 sectors... in 512-byte units: 100 MiB disk with two partitions; xvdb: a whole-disk XFS; others are not disks.
	writeSys(t, sys, "xvda/size", "204800")
	writeSys(t, sys, "xvda/dev", "202:0")
	writeSys(t, sys, "xvda/xvda1/partition", "1")
	writeSys(t, sys, "xvda/xvda1/start", "2048")
	writeSys(t, sys, "xvda/xvda1/size", "2048")
	writeSys(t, sys, "xvda/xvda1/dev", "202:1")
	writeSys(t, sys, "xvda/xvda2/partition", "2")
	writeSys(t, sys, "xvda/xvda2/start", "4096")
	writeSys(t, sys, "xvda/xvda2/size", "200704")
	writeSys(t, sys, "xvda/xvda2/dev", "202:2")
	writeSys(t, sys, "xvdb/size", "8192")
	writeSys(t, sys, "xvdb/dev", "202:16")
	writeSys(t, sys, "loop0/size", "100")
	writeSys(t, sys, "dm-0/size", "100")
	writeSys(t, sys, "sr0/size", "100")
	mi := `22 1 202:2 / / rw,relatime shared:1 - ext4 /dev/xvda2 rw
23 22 202:1 / /boot/efi rw - vfat /dev/xvda1 rw
24 22 202:2 /var/lib/x /bind rw - ext4 /dev/xvda2 rw
25 22 202:16 / /mnt/with\040space rw - xfs /dev/xvdb rw
26 22 0:5 / /proc rw - proc proc rw
`
	got, err := ListDisks(sys, strings.NewReader(mi))
	if err != nil {
		t.Fatal(err)
	}
	want := []Disk{
		{Name: "xvda", Path: "/dev/xvda", Major: 202, Minor: 0, Size: 204800 * 512, Parts: []Partition{
			{Start: 2048 * 512, Length: 2048 * 512, Major: 202, Minor: 1, FSType: "vfat", Mount: "/boot/efi"},
			{Start: 4096 * 512, Length: 200704 * 512, Major: 202, Minor: 2, FSType: "ext4", Mount: "/"},
		}},
		{Name: "xvdb", Path: "/dev/xvdb", Major: 202, Minor: 16, Size: 8192 * 512, Parts: []Partition{
			{Start: 0, Length: 8192 * 512, Major: 202, Minor: 16, FSType: "xfs", Mount: "/mnt/with space"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestListDisksKeepsAnUnmountedWholeDiskWithNoPartitions(t *testing.T) {
	sys := t.TempDir()
	writeSys(t, sys, "sdb/size", "8")
	writeSys(t, sys, "sdb/dev", "8:16")
	got, err := ListDisks(sys, strings.NewReader(""))
	if err != nil || len(got) != 1 || len(got[0].Parts) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func vfat16(label string) []byte {
	b := make([]byte, 1<<20)
	copy(b[43:], []byte(label+strings.Repeat(" ", 11-len(label))))
	copy(b[54:], "FAT16   ")
	return b
}

func TestIsConfigDiskByLabelAndSize(t *testing.T) {
	iso := make([]byte, 1<<20)
	copy(iso[0x8001:], "CD001")
	copy(iso[0x8028:], "config-2"+strings.Repeat(" ", 24))
	ext := make([]byte, 1<<20)
	ext[1080], ext[1081] = 0x53, 0xEF
	copy(ext[1144:], "config-2")
	fat32 := make([]byte, 1<<20)
	copy(fat32[71:], "config-2   ")
	copy(fat32[82:], "FAT32   ")
	cases := []struct {
		name string
		data []byte
		size uint64
		want bool
	}{
		{"vfat16", vfat16("config-2"), 64 << 20, true},
		{"vfat32", fat32, 64 << 20, true},
		{"iso9660", iso, 64 << 20, true},
		{"ext", ext, 64 << 20, true},
		{"other label", vfat16("DATA"), 64 << 20, false},
		{"classic's disk, 64 MiB and 16 KiB", vfat16("config-2"), 67125248, true},
		{"big disk with that label", vfat16("config-2"), 65 << 20, false},
		{"blank", make([]byte, 1<<20), 64 << 20, false},
	}
	for _, c := range cases {
		if got := IsConfigDisk(bytes.NewReader(c.data), c.size); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestAssignMatchesDisksToThePlanBySizeAndSkipsTheConfigDisk(t *testing.T) {
	disks := []Disk{{Name: "sda", Size: 100}, {Name: "sdb", Size: 50}, {Name: "sdc", Size: 100}}
	got, err := Assign(disks, []uint64{50, 100, 100})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{got[0].Name, got[1].Name, got[2].Name}
	if !reflect.DeepEqual(names, []string{"sdb", "sda", "sdc"}) {
		t.Fatalf("got %v", names)
	}
}

func TestAssignRefusesADiskThePlanDoesNotKnow(t *testing.T) {
	if _, err := Assign([]Disk{{Name: "sda", Size: 100}, {Name: "sdb", Size: 60}}, []uint64{100}); err == nil {
		t.Fatal("an extra disk must stop the move")
	}
	if _, err := Assign([]Disk{{Name: "sda", Size: 100}}, []uint64{100, 60}); err == nil {
		t.Fatal("a missing disk must stop the move")
	}
	if _, err := Assign([]Disk{{Name: "sda", Size: 99}}, []uint64{100}); err == nil {
		t.Fatal("a disk of another size must stop the move")
	}
}

func TestAssignTakesABootDiskAFewKiBLargerThanClassicReports(t *testing.T) {
	// Classic reports a 25 GB boot disk as 26843545600 bytes; the guest's disk is 26843701248 bytes (#632)
	// the first planned disk is the boot disk: it takes the disk that holds the root file system, not the data disk that
	// has exactly the size Classic reports
	disks := []Disk{{Name: "xvda", Size: 26843701248, Parts: []Partition{{Mount: "/"}}}, {Name: "xvdc", Size: 26843545600}}
	got, err := Assign(disks, []uint64{26843545600, 26843545600})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Name != "xvda" || got[1].Name != "xvdc" {
		t.Fatalf("got %s then %s", got[0].Name, got[1].Name)
	}
	if _, err := Assign([]Disk{{Name: "sda", Size: 100 + 17<<20}}, []uint64{100}); err == nil {
		t.Fatal("a disk 17 MiB larger is another disk")
	}
}

func TestWithoutConfigDiskDropsOnlyTheDiskWithTheLabel(t *testing.T) {
	dir := t.TempDir()
	plain, config := filepath.Join(dir, "sda"), filepath.Join(dir, "sdb")
	if err := os.WriteFile(plain, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, vfat16("config-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := WithoutConfigDisk([]Disk{{Name: "sda", Path: plain, Size: 64 << 20}, {Name: "sdb", Path: config, Size: 64 << 20}}, guestlink.OpenSource)
	if err != nil || len(got) != 1 || got[0].Name != "sda" {
		t.Fatalf("got %v, %v", got, err)
	}
}
