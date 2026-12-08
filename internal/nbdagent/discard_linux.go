package nbdagent

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// discardRange tells the drive that n bytes at off hold nothing (the BLKDISCARD ioctl).
func discardRange(path string, off, n int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	r := [2]uint64{uint64(off), uint64(n)}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.BLKDISCARD, uintptr(unsafe.Pointer(&r[0]))); e != 0 {
		return e
	}
	return nil
}
