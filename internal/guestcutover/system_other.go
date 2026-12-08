//go:build !linux

package guestcutover

import "errors"

// NewSystem is not available here: the stop of a source by freezing its filesystems is built for Linux only.
func NewSystem(final Final, allow []string) (*Cutover, error) {
	return nil, errors.New("the freeze and power-off of the final pass are built for Linux only")
}

// LinuxFreezer cannot freeze anything here; the agent's check of a used-block list (guestcopy.Verified) then reads the
// partition whole.
type LinuxFreezer struct{}

// Freeze fails: only Linux has FIFREEZE.
func (*LinuxFreezer) Freeze(Mount) error { return errors.New("filesystems are frozen on Linux only") }

// Thaw does nothing: nothing was frozen.
func (*LinuxFreezer) Thaw(Mount) error { return nil }
