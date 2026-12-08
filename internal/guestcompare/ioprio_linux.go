//go:build linux

package guestcompare

import (
	"runtime"

	"golang.org/x/sys/unix"
)

const (
	ioprioWhoProcess = 1
	// lowPriority is the best-effort class at its lowest level (class 2, level 7): behind every normal reader, but not
	// starved the way the idle class is on a busy disk.
	lowPriority = 2<<13 | 7
)

func ioprioGet() (int, error) {
	r, _, e := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, 0, 0)
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}

func ioprioSet(v int) error {
	if _, _, e := unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, 0, uintptr(v)); e != 0 {
		return e
	}
	return nil
}

// WithLowIOPriority runs f with the calling thread's I/O priority lowered, so the source keeps serving while it is read
// (spec 5), and puts the old priority back afterwards. Call Compare inside f. The priority belongs to one thread, so f
// is pinned to its thread.
func WithLowIOPriority(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	old, err := ioprioGet()
	if err != nil {
		return err
	}
	if err := ioprioSet(lowPriority); err != nil {
		return err
	}
	defer func() { _ = ioprioSet(old) }()
	return f()
}
