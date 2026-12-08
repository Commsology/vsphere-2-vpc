package moves

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
)

const sharedReasonText = "a VPC volume attaches to one virtual server, so a shared disk cannot be carried"

// A disk whose sharing setting in vCenter is multi-writer is refused with the reason: a VPC volume attaches to one
// virtual server (spec 14.9). The reason follows the disk's sharing setting, not the words of the blocker.
func TestASharedDiskIsRefusedWithTheReason(t *testing.T) {
	cases := []struct {
		name, blocker string
		shared        bool
		wantReason    bool
	}{
		{"multi-writer", "a disk shared for multi-writer use cannot be snapshotted", true, true},
		{"multi-writer with another blocker", "an independent disk is left out of snapshots", true, true},
		{"independent disk", "an independent disk is left out of snapshots", false, false},
		{"blocker that says shared but the disk is not multi-writer", "the disk file is shared with app02", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			info := source.VMInfo{VM: vsphere.VM{Disks: []vsphere.Disk{{Key: 2000, Label: "Hard disk 2", Blocker: c.blocker}}}}
			if c.shared {
				info.SharedDisks = map[int32]bool{2000: true}
			}
			_, err := disksOf(info)
			if help.CodeOf(err) != "plan-disk-blocked" {
				t.Fatalf("code %q: %v", help.CodeOf(err), err)
			}
			if !strings.Contains(err.Error(), "Hard disk 2") || !strings.Contains(err.Error(), c.blocker) {
				t.Errorf("the message must name the disk and the blocker: %v", err)
			}
			if got := strings.Contains(err.Error(), sharedReasonText); got != c.wantReason {
				t.Errorf("reason present = %v, want %v: %v", got, c.wantReason, err)
			}
		})
	}
}
