package nbdagent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const sysBlock = "/sys/class/block"

// CheckDevice refuses anything that is not a whole-disk block device: a regular file, a character device, a
// partition, or a path with no entry in sysfs.
func CheckDevice(path string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	block := fi.Mode()&os.ModeDevice != 0 && fi.Mode()&os.ModeCharDevice == 0
	if err := wholeDisk(sysBlock, filepath.Base(real), block); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// wholeDisk checks one device name against a sysfs block directory. A partition has a "partition" file there.
func wholeDisk(sysfs, name string, isBlock bool) error {
	switch {
	case !isBlock:
		return errors.New("not a block device")
	case name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/'):
		return errors.New("not a plain device name")
	}
	if _, err := os.Stat(filepath.Join(sysfs, name)); err != nil {
		return errors.New("not a disk the kernel lists")
	}
	if _, err := os.Stat(filepath.Join(sysfs, name, "partition")); err == nil {
		return errors.New("a partition, not a whole disk")
	}
	return nil
}

// Prepare zeroes the first and the last MiB of every drive, so that neither the stock image's partition tables nor
// the guest's are valid until conversion (spec 3.5). It checks every drive before it writes any.
func Prepare(paths []string) error { return prepare(paths, CheckDevice) }

func prepare(paths []string, check func(string) error) error {
	if len(paths) == 0 {
		return errors.New("no drive named")
	}
	for _, p := range paths {
		if err := check(p); err != nil {
			return err
		}
	}
	for _, p := range paths {
		if err := zeroEnds(p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func zeroEnds(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size < 2*guardSize {
		return fmt.Errorf("the drive is %d bytes, under 2 MiB", size)
	}
	zero := make([]byte, guardSize)
	if _, err := f.WriteAt(zero, 0); err != nil {
		return err
	}
	if _, err := f.WriteAt(zero, size-guardSize); err != nil {
		return err
	}
	return f.Sync()
}
