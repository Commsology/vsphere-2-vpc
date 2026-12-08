package guestcopy

import (
	"context"
	"fmt"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// FirstCopy copies every disk of the guest in plan order. Disks are chosen by size and role: the Classic config disk
// is left out, and the rest are paired with the plan's sizes (planned), whatever the device names are today. Each disk
// is read through guestlink.OpenSource and sent with CopyDisk over the extents m reports as used.
func FirstCopy(ctx context.Context, s *Sender, disks []Disk, planned []uint64, m FSMapper) error {
	disks, err := WithoutConfigDisk(disks, guestlink.OpenSource)
	if err != nil {
		return err
	}
	ordered, err := Assign(disks, planned)
	if err != nil {
		return err
	}
	for i, d := range ordered {
		used, err := UsedExtents(d.Size, d.Parts, m)
		if err != nil {
			return fmt.Errorf("disk %s: %w", d.Name, err)
		}
		f, err := guestlink.OpenSource(d.Path)
		if err != nil {
			return err
		}
		err = s.CopyDisk(ctx, f, d.Size, uint8(i), used)
		f.Close()
		if err != nil {
			return fmt.Errorf("disk %s: %w", d.Name, err)
		}
	}
	return nil
}
