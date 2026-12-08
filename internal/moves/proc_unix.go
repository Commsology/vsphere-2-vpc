//go:build !windows

package moves

import (
	"os"
	"strconv"
	"syscall"
)

// SignalMove asks the process running a move to cancel it: the move handles SIGINT as its context being cancelled.
func SignalMove(pid int) error { return syscall.Kill(pid, syscall.SIGINT) }

// processAlive says whether a process with this pid exists and may be signalled.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// LockPid writes pid to path and holds an exclusive lock on the file until release is called or the
// process ends, when the system drops the lock.
func LockPid(path string, pid int) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.WriteString(strconv.Itoa(pid) + "\n"); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		os.Remove(path)
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// PidFileHeld says whether a running move holds the lock on its pid file.
func PidFileHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return err == syscall.EWOULDBLOCK
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
