package ramenv

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func kexecFileLoad(k, i *os.File, cmdline string) error {
	return unix.KexecFileLoad(int(k.Fd()), int(i.Fd()), cmdline, 0)
}

// Exec starts the kernel Load gave, at once: it does not stop services or unmount anything, so the caller syncs first
// or uses systemd's kexec, which does both and then makes the same call.
func Exec() error { return unix.Reboot(unix.LINUX_REBOOT_CMD_KEXEC) }

func owner(fi fs.FileInfo) (uid, gid, major, minor uint32) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, 0
	}
	return st.Uid, st.Gid, unix.Major(st.Rdev), unix.Minor(st.Rdev)
}
