//go:build linux

package guestcopy

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVerifyMountAcceptsOnlyTheRightDeviceAndExt4OrXFS(t *testing.T) {
	dev := unix.Mkdev(8, 1)
	cases := []struct {
		name   string
		dev    uint64
		fsType int64
		ok     bool
	}{
		{"ext4", dev, unix.EXT4_SUPER_MAGIC, true},
		{"xfs", dev, unix.XFS_SUPER_MAGIC, true},
		{"another device mounted over it", unix.Mkdev(8, 2), unix.EXT4_SUPER_MAGIC, false},
		{"btrfs", dev, unix.BTRFS_SUPER_MAGIC, false},
		{"tmpfs", dev, unix.TMPFS_MAGIC, false},
	}
	for _, c := range cases {
		err := verifyMount(c.dev, c.fsType, 8, 1)
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrNoFsmap)) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

func TestUsedRefusesAMountPointThatIsASymlink(t *testing.T) {
	dir := t.TempDir()
	link := dir + "/l"
	if err := unix.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := (Fsmap{}).Used(Partition{Mount: link, FSType: "ext4"}); !errors.Is(err, ErrNoFsmap) {
		t.Fatalf("got %v", err)
	}
}
