package guestcutover

import (
	"slices"
	"strings"
	"testing"
)

const mountinfo = `22 28 0:21 / /sys rw,nosuid shared:7 - sysfs sysfs rw
23 28 0:22 / /proc rw,nosuid shared:13 - proc proc rw
28 1 253:0 / / rw,relatime shared:1 - xfs /dev/mapper/rl-root rw
31 28 8:1 / /boot rw,relatime shared:30 - xfs /dev/sda1 rw
32 31 8:2 / /boot/efi rw,relatime shared:32 - vfat /dev/sda2 rw
40 28 253:2 / /var rw,relatime shared:35 - ext4 /dev/mapper/rl-var rw
41 40 253:3 / /var/lib/db rw,relatime shared:36 - ext4 /dev/mapper/rl-db rw
42 28 253:3 /sub /srv/bind rw,relatime shared:36 - ext4 /dev/mapper/rl-db rw
43 28 0:40 / /data rw,relatime - btrfs /dev/sdb rw
44 28 0:41 /snap /data/snap rw,relatime - btrfs /dev/sdb rw
50 28 0:30 / /dev/shm rw,nosuid shared:5 - tmpfs tmpfs rw
51 28 0:31 / /run rw,nosuid shared:6 - tmpfs tmpfs rw
52 28 0:50 / /mnt/nfs rw,relatime - nfs4 srv:/x rw
53 28 7:0 / /snapmnt rw,relatime - squashfs /dev/loop0 ro
54 28 0:60 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw
`

func TestSelectMountsFreezesRealFilesystemsLeavesFirstAndTheRootLast(t *testing.T) {
	got, _ := SelectMounts(strings.NewReader(mountinfo))
	var paths []string
	for _, m := range got {
		paths = append(paths, m.Path)
	}
	want := []string{"/var/lib/db", "/boot", "/data", "/var", "/"}
	if !slices.Equal(paths, want) {
		t.Fatalf("got %v want %v", paths, want)
	}
}

func TestSelectMountsFreezesOneSuperblockOnceWhateverItsBindMountsAndSubvolumes(t *testing.T) {
	got, _ := SelectMounts(strings.NewReader(mountinfo))
	for _, m := range got {
		if m.Path == "/srv/bind" || m.Path == "/data/snap" {
			t.Fatalf("%s shares a filesystem that is frozen through another mount", m.Path)
		}
	}
}

func TestSelectMountsSaysWhyAFilesystemOnADiskIsLeftOut(t *testing.T) {
	_, skipped := SelectMounts(strings.NewReader(mountinfo))
	var found bool
	for _, s := range skipped {
		if s.Path == "/boot/efi" && s.FSType == "vfat" && s.Reason != "" {
			found = true
		}
		if s.Path == "/proc" || s.Path == "/run" || s.Path == "/mnt/nfs" {
			t.Fatalf("%s is not on a local disk and should not be listed: %+v", s.Path, s)
		}
	}
	if !found {
		t.Fatalf("the EFI partition should be listed as not frozen: %+v", skipped)
	}
}

func TestSelectMountsReadsAnEscapedPath(t *testing.T) {
	got, _ := SelectMounts(strings.NewReader("30 1 8:3 / /mnt/my\\040disk rw - ext4 /dev/sdc rw\n28 1 8:1 / / rw - ext4 /dev/sda1 rw\n"))
	if len(got) != 2 || got[0].Path != "/mnt/my disk" {
		t.Fatalf("got %+v", got)
	}
}

func TestSelectMountsKeepsTheRootEvenWhenItsDeviceIsAlsoMountedDeeper(t *testing.T) {
	got, _ := SelectMounts(strings.NewReader("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:1 /x /deep/bind rw - ext4 /dev/sda1 rw\n"))
	if len(got) != 1 || got[0].Path != "/" {
		t.Fatalf("got %+v", got)
	}
}
