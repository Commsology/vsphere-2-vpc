package classiccopy

import (
	"fmt"
	"os/exec"
	"strings"
)

// Fsck checks the filesystem that a copy wrote, read-only, so that a list that left out a block the guest needs is found
// before the target is used. The real one runs e2fsck; the tests use a fake, so they need no root.
type Fsck interface {
	// Available says why a check cannot be made (a tool is missing), or is nil.
	Available() error
	// Check runs a read-only filesystem check on the length bytes at offset of the device or file target. A filesystem
	// that is not clean is an error.
	Check(target string, offset, length uint64) error
}

// ExecFsck is the worker's Fsck: a read-only loop device over the region, and `e2fsck -fn` on it. -n answers no to every
// repair, so nothing on the target changes; the exit code is 0 only for a clean filesystem.
type ExecFsck struct {
	Run  func(name string, args ...string) (string, error)
	Look func(file string) (string, error)
}

// NewFsck is the Fsck of the worker.
func NewFsck() Fsck { return &ExecFsck{Run: runCommand, Look: exec.LookPath} }

func runCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", name, err, headOf(string(out), 600))
	}
	return string(out), nil
}

// headOf is the first n bytes of s on one line: e2fsck lists what is wrong first.
func headOf(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// Available implements Fsck.
func (c *ExecFsck) Available() error {
	for _, tool := range []string{"e2fsck", "losetup"} {
		if _, err := c.Look(tool); err != nil {
			return fmt.Errorf("%s is not installed on the worker", tool)
		}
	}
	return nil
}

// Check implements Fsck.
func (c *ExecFsck) Check(target string, offset, length uint64) (err error) {
	out, err := c.Run("losetup", "--read-only", "--find", "--show", "--offset", fmt.Sprint(offset), "--sizelimit", fmt.Sprint(length), target)
	if err != nil {
		return err
	}
	dev := strings.TrimSpace(out)
	if !strings.HasPrefix(dev, "/dev/loop") {
		return fmt.Errorf("losetup gave %q, not a loop device", dev)
	}
	defer func() {
		if _, derr := c.Run("losetup", "-d", dev); derr != nil && err == nil {
			err = derr
		}
	}()
	_, err = c.Run("e2fsck", "-fn", dev)
	return err
}
