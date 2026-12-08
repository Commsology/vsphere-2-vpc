//go:build !linux

package guestcopy

// Fsmap has no kernel to ask outside Linux, so every filesystem is read whole.
type Fsmap struct{}

// Used implements FSMapper.
func (Fsmap) Used(Partition) ([]Extent, error) { return nil, noFsmap("this system is not Linux") }
