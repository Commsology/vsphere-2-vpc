package vsphere

import (
	"testing"

	"github.com/vmware/govmomi/vim25/types"
)

func nic(key, ip string) types.HostVirtualNic {
	return types.HostVirtualNic{Key: key, Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{IpAddress: ip}}}
}

// The management network card is the one vCenter's own list marks, not the first.
func TestManagementAddressIsTheCardTheHostMarksForManagement(t *testing.T) {
	cfg := &types.HostConfigInfo{
		Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{nic("vmk1", "10.9.9.9"), nic("vmk0", "10.194.19.5")}},
		VirtualNicManagerInfo: &types.HostVirtualNicManagerInfo{NetConfig: []types.VirtualNicManagerNetConfig{
			{NicType: "vmotion", SelectedVnic: []string{"vmotion.vmk1"}, CandidateVnic: []types.HostVirtualNic{nic("vmk1", "10.9.9.9")}},
			// The selected list is the card type, a dot, then the card's key: the form
			// vCenter and ESXi report (checked against the simulator).
			{NicType: "management", SelectedVnic: []string{"management.vmk0"}, CandidateVnic: []types.HostVirtualNic{nic("vmk0", "10.194.19.5")}},
		}},
	}
	if got := managementAddress(cfg); got != "10.194.19.5" {
		t.Fatalf("got %q", got)
	}
}

func TestManagementAddressFallsBackToVmk0WhenTheHostMarksNone(t *testing.T) {
	cfg := &types.HostConfigInfo{Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{
		{Device: "vmk1", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{IpAddress: "10.9.9.9"}}},
		{Device: "vmk0", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{IpAddress: "10.194.19.22"}}},
	}}}
	if got := managementAddress(cfg); got != "10.194.19.22" {
		t.Fatalf("got %q", got)
	}
}

// A host that reports no usable address has none. It is never given a guess.
func TestManagementAddressIsEmptyWhenTheHostReportsNone(t *testing.T) {
	for name, cfg := range map[string]*types.HostConfigInfo{
		"no config":          nil,
		"no network":         {},
		"no ip":              {Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{{Device: "vmk0"}}}},
		"not an ip":          {Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{{Device: "vmk0", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{IpAddress: "esx.example"}}}}}},
		"dhcp, no lease yet": {Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{{Device: "vmk0", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{Dhcp: true}}}}}},
		"ipv6 only":          {Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{{Device: "vmk0", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{IpAddress: "fd00::5"}}}}}},
	} {
		if got := managementAddress(cfg); got != "" {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// A card on DHCP still reports the address it holds. Management on DHCP is common
// in a lab, and refusing it would leave those hosts with no address at all.
func TestManagementAddressIsTheAddressACardOnDHCPHolds(t *testing.T) {
	cfg := &types.HostConfigInfo{Network: &types.HostNetworkInfo{Vnic: []types.HostVirtualNic{
		{Device: "vmk0", Spec: types.HostVirtualNicSpec{Ip: &types.HostIpConfig{Dhcp: true, IpAddress: "10.194.19.33"}}},
	}}}
	if got := managementAddress(cfg); got != "10.194.19.33" {
		t.Fatalf("got %q", got)
	}
}
