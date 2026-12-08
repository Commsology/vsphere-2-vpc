//go:build !linux

package guesttrack

import "errors"

// ErrNotSupported is what the tracker returns on a system that is not Linux.
var ErrNotSupported = errors.New("the eBPF change tracker is not supported on this system")

type unsupported struct{}

// NewKernel returns a Kernel that refuses every call: the tracker runs only on Linux.
func NewKernel() Kernel { return unsupported{} }

func (unsupported) Attach(string, Layout, []Disk) (Session, error) { return nil, ErrNotSupported }
func (unsupported) Resume(string) (Session, error)                 { return nil, ErrNotSupported }
func (unsupported) Remove(string) error                            { return ErrNotSupported }
