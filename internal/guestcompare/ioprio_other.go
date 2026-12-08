//go:build !linux

package guestcompare

// WithLowIOPriority runs f; outside Linux there is no I/O priority to lower.
func WithLowIOPriority(f func() error) error { return f() }
