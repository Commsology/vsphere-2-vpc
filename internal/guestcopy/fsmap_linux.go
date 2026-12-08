//go:build linux

package guestcopy

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fsIocGetfsmap is FS_IOC_GETFSMAP, _IOWR('X', 59, struct fsmap_head), with the head 192 bytes without records.
const fsIocGetfsmap = 0xC0C0583B

// Fsmap lists a mounted filesystem's used extents with FS_IOC_GETFSMAP (kernel 4.12 and later, ext4 and XFS, run as root).
// Only the lab exercises the ioctl itself; the paging and the reading of records are tested against a fake.
type Fsmap struct{}

// Used implements FSMapper. It opens the mount point read-only.
func (Fsmap) Used(p Partition) ([]Extent, error) {
	fd, err := unix.Open(p.Mount, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, noFsmap("the mount point is not a plain directory") // a symlink, or gone: read the partition whole
	}
	d := os.NewFile(uintptr(fd), p.Mount)
	defer d.Close()
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Fstat(fd, &st) != nil || unix.Fstatfs(fd, &fs) != nil {
		return nil, noFsmap("the mount point cannot be examined")
	}
	if err := verifyMount(uint64(st.Dev), int64(fs.Type), p.Major, p.Minor); err != nil {
		return nil, err
	}
	ext, err := fsmapExtents(func(buf []byte) error {
		_, _, e := unix.Syscall(unix.SYS_IOCTL, d.Fd(), fsIocGetfsmap, uintptr(unsafe.Pointer(&buf[0])))
		if e != 0 {
			return e
		}
		return nil
	}, encodeDev(p.Major, p.Minor), 1024)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
		return nil, noFsmap("the kernel cannot list the extents of this filesystem (" + err.Error() + ")")
	}
	if used := (fs.Blocks - fs.Bfree) * uint64(fs.Bsize); err == nil && !listCoversUse(ext, used) {
		return nil, shortListError(listedBytes(ext), used) // a short list would leave used blocks as zeros on the volume (#656)
	}
	return ext, err
}

// verifyMount checks that the opened directory is on the partition's device and holds ext4 or XFS, so the ioctl lists the
// filesystem the partition holds and not whatever is mounted over its mount point. Any doubt is ErrNoFsmap.
func verifyMount(dev uint64, fsType int64, major, minor uint32) error {
	if dev != unix.Mkdev(major, minor) {
		return noFsmap("another device is mounted over the mount point")
	}
	if fsType != unix.EXT4_SUPER_MAGIC && fsType != unix.XFS_SUPER_MAGIC {
		return noFsmap("the mounted filesystem is not ext4 or XFS")
	}
	return nil
}
