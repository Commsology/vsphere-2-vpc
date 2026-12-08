package vsphere

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// HostAddresses returns each ESXi host's name and the IPv4 address of its
// management network card, as vCenter's own inventory reports them.
//
// The NFC ticket names the host to connect to, usually by a DNS name that
// resolves only inside the customer's VMware environment. A VVM host cannot
// resolve it, so the reader connects to the address given here instead. A host
// that reports no usable address is left out of the answer, and never guessed.
func (c *Client) HostAddresses(ctx context.Context) (map[string]string, error) {
	m := view.NewManager(c.c)
	v, err := m.CreateContainerView(ctx, c.c.ServiceContent.RootFolder, []string{"HostSystem"}, true)
	if err != nil {
		return nil, fmt.Errorf("vsphere: list the ESXi hosts: %w", err)
	}
	defer func() { _ = v.Destroy(ctx) }()
	var hosts []mo.HostSystem
	if err := v.Retrieve(ctx, []string{"HostSystem"}, []string{"name", "config.network.vnic", "config.virtualNicManagerInfo"}, &hosts); err != nil {
		return nil, fmt.Errorf("vsphere: read the ESXi hosts: %w", err)
	}
	out := make(map[string]string, len(hosts))
	for _, h := range hosts {
		if ip := managementAddress(h.Config); ip != "" {
			out[h.Name] = ip
		}
	}
	return out, nil
}

// managementAddress picks the IPv4 address of the card vCenter marks for
// management. Without that mark it takes vmk0, which is where ESXi puts it by
// default. It returns "" when there is none, or when the card has no fixed
// address.
func managementAddress(cfg *types.HostConfigInfo) string {
	if cfg == nil {
		return ""
	}
	if info := cfg.VirtualNicManagerInfo; info != nil {
		for _, nc := range info.NetConfig {
			if nc.NicType != "management" {
				continue
			}
			for _, sel := range nc.SelectedVnic {
				for _, cand := range nc.CandidateVnic {
					// The selected entry is the card type, a dot, then the card's key.
					if sel == cand.Key || strings.HasSuffix(sel, "."+cand.Key) || strings.HasSuffix(sel, "."+cand.Device) {
						if ip := ipv4Of(cand.Spec.Ip); ip != "" {
							return ip
						}
					}
				}
			}
		}
	}
	if cfg.Network != nil {
		for _, nic := range cfg.Network.Vnic {
			if nic.Device == "vmk0" {
				return ipv4Of(nic.Spec.Ip)
			}
		}
	}
	return ""
}

// ipv4Of is the card's IPv4 address, or "" for a missing address or anything that
// is not an IPv4 address. A card on DHCP reports the address it holds.
func ipv4Of(ip *types.HostIpConfig) string {
	if ip == nil || ip.IpAddress == "" {
		return ""
	}
	a, err := netip.ParseAddr(ip.IpAddress)
	if err != nil || !a.Is4() {
		return ""
	}
	return a.String()
}
