package guestcutover

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"golang.org/x/sys/unix"
)

// MountInfoPath is where the kernel lists the mounts.
const MountInfoPath = "/proc/self/mountinfo"

// The request numbers of FIFREEZE and FITHAW: _IOWR('X', 119, int) and _IOWR('X', 120, int) in linux/fs.h. golang.org/x/sys/unix
// does not define them. They are the same on amd64 and arm64.
const (
	fifreeze = 0xC0045877
	fithaw   = 0xC0045878
)

// LinuxFreezer freezes filesystems with the FIFREEZE and FITHAW ioctls on an open directory of each (fsfreeze(8)). It opens
// each mount point before it freezes it and keeps the descriptor open, so a thaw never has to look a path up on a frozen
// filesystem.
type LinuxFreezer struct {
	// MountInfo is the file to read the mounts from; empty means MountInfoPath.
	MountInfo string

	mu  sync.Mutex
	fds map[string]*os.File
}

// Mounts reads the mount table.
func (f *LinuxFreezer) Mounts() ([]Mount, []Skipped, error) {
	path := f.MountInfo
	if path == "" {
		path = MountInfoPath
	}
	r, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	m, s := SelectMounts(r)
	return m, s, nil
}

// Freeze freezes the filesystem mounted at m.Path. A filesystem that is already frozen (EBUSY), by another tool, is an
// error: thawing it later would undo that tool's freeze.
func (f *LinuxFreezer) Freeze(m Mount) error {
	d, err := os.OpenFile(m.Path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f.mu.Lock()
	if f.fds == nil {
		f.fds = map[string]*os.File{}
	}
	f.fds[m.Path] = d
	f.mu.Unlock()
	if err := unix.IoctlSetInt(int(d.Fd()), fifreeze, 0); err != nil {
		return err
	}
	return nil
}

// Thaw thaws the filesystem. One that is not frozen (EINVAL) is fine.
func (f *LinuxFreezer) Thaw(m Mount) error {
	f.mu.Lock()
	d := f.fds[m.Path]
	delete(f.fds, m.Path)
	f.mu.Unlock()
	if d == nil {
		var err error
		if d, err = os.OpenFile(m.Path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
			return err
		}
	}
	defer d.Close()
	if err := unix.IoctlSetInt(int(d.Fd()), fithaw, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return err
	}
	return nil
}

// linuxPower powers the machine off at once with the reboot system call: no sync, no shutdown scripts, no further write.
// Running a program such as systemctl here would read from a filesystem that is frozen and start services that write.
type linuxPower struct{}

func (linuxPower) PowerOff() error { return unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF) }

// RunNft runs nft with the arguments and the standard input, and returns its output in the error.
func RunNft(ctx context.Context, stdin string, args ...string) error {
	cmd := exec.CommandContext(ctx, "nft", args...)
	cmd.Stdin = bytes.NewBufferString(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft %v: %w: %s", args, err, bytes.TrimSpace(out))
	}
	return nil
}

// NewSystem is the Cutover for the running Linux system: nftables for the fence, FIFREEZE for the freeze, the reboot system
// call for the power-off. allow are the addresses the fence lets through (the worker's); final is the move's final pass.
func NewSystem(final Final, allow []string) (*Cutover, error) {
	return New(Config{Fence: NftFence{Run: RunNft}, Freezer: &LinuxFreezer{}, Power: linuxPower{}, Final: final, Hook: RunHook, Allow: allow}), nil
}
