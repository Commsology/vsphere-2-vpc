//go:build !linux

package ramenv

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

var errNotLinux = errors.New("kexec runs only on Linux")

func kexecFileLoad(_, _ *os.File, _ string) error { return errNotLinux }

// Exec starts the kernel Load gave; only on Linux.
func Exec() error { return errNotLinux }

func owner(fi fs.FileInfo) (uid, gid, major, minor uint32) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Uid, st.Gid, 0, 0
	}
	return 0, 0, 0, 0
}
