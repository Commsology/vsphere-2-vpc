package vsphere

import (
	"strings"
	"testing"

	"github.com/vmware/govmomi/vim25/types"
)

func TestDiskBlockers(t *testing.T) {
	file := types.VirtualDeviceFileBackingInfo{FileName: "[ds] vm/vm.vmdk"}
	cases := []struct {
		name        string
		backing     types.BaseVirtualDeviceBackingInfo
		wantBacking string
		wantBlocker string // a word the reason must hold; "" means none
	}{
		{"flat persistent", &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "persistent"}, "flat", ""},
		{"flat independent", &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "independent_persistent"}, "flat", "independent"},
		{"flat independent nonpersistent", &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "independent_nonpersistent"}, "flat", "independent"},
		{"sesparse", &types.VirtualDiskSeSparseBackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "persistent"}, "sesparse", ""},
		{"rdm virtual", &types.VirtualDiskRawDiskMappingVer1BackingInfo{VirtualDeviceFileBackingInfo: file, CompatibilityMode: "virtualMode", DiskMode: "persistent"}, "rdm-virtual", ""},
		{"rdm physical", &types.VirtualDiskRawDiskMappingVer1BackingInfo{VirtualDeviceFileBackingInfo: file, CompatibilityMode: "physicalMode", DiskMode: "independent_persistent"}, "rdm-physical", "physical-mode RDM"},
		{"flat multi-writer", &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "persistent", Sharing: "sharingMultiWriter"}, "flat", "shared"},
		{"flat not shared", &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: file, DiskMode: "persistent", Sharing: "sharingNone"}, "flat", ""},
		{"pmem", &types.VirtualDiskLocalPMemBackingInfo{VirtualDeviceFileBackingInfo: file}, "VirtualDiskLocalPMemBackingInfo", "cannot copy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := toDisk(&types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2000, Backing: c.backing}, CapacityInKB: 4}, nil)
			if d.Backing != c.wantBacking {
				t.Errorf("backing = %q, want %q", d.Backing, c.wantBacking)
			}
			if c.wantBlocker == "" && d.Blocker != "" {
				t.Errorf("blocker = %q, want none", d.Blocker)
			}
			if c.wantBlocker != "" && !strings.Contains(d.Blocker, c.wantBlocker) {
				t.Errorf("blocker = %q, want one about %q", d.Blocker, c.wantBlocker)
			}
			if d.CapacityBytes != 4096 {
				t.Errorf("capacity = %d, want 4096 from capacityInKB", d.CapacityBytes)
			}
		})
	}
}
