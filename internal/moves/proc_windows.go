//go:build windows

package moves

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

func SignalMove(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(os.Interrupt)
}

func processAlive(pid int) bool {
	_, err := os.FindProcess(pid)
	return err == nil && !errors.Is(err, os.ErrProcessDone)
}

// LockPid writes pid to path. Windows has no advisory lock here, so PidFileHeld falls back to asking
// whether the process exists.
func LockPid(path string, pid int) (func(), error) {
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return func() { os.Remove(path) }, nil
}

func PidFileHeld(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && processAlive(pid)
}
