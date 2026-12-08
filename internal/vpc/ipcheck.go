// Copied from veeam-vpc-restore@14e0e58 internal/vpc/ipcheck.go; changed: import path.

package vpc

import (
	"net/netip"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// ReservedIP is an address VPC already holds in a subnet. Holder says what it is bound to, in plain words, and is
// empty when the reserved IP is bound to nothing.
type ReservedIP struct {
	Address string
	Name    string
	Holder  string
}

// SubnetAddresses is what a fixed address is checked against: the subnet's range and the reserved IPs in it.
type SubnetAddresses struct {
	Name     string
	CIDR     string
	Reserved []ReservedIP
}

// Without is the same range with the reserved IPs that hold address ip left out. A move that reuses a bare metal server
// plans the address the server already holds, so that reservation is not in its way.
func (s SubnetAddresses) Without(ip string) SubnetAddresses {
	out := s
	out.Reserved = nil
	for _, r := range s.Reserved {
		if r.Address != ip {
			out.Reserved = append(out.Reserved, r)
		}
	}
	return out
}

// ParseFixedIP reads a fixed private address, or says in plain words why it is not one.
func ParseFixedIP(ip string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, help.Errorf("ip-not-ipv4", ip)
	}
	return addr, nil
}

// CheckFixedIP says why a fixed private address cannot be given to a server in the subnet, or returns nil.
// VPC reserves five addresses in every subnet: the network address, the gateway, the two after it, and the
// broadcast address (IBM's table of available addresses per subnet size is the block size minus five).
// Any address a reserved IP already holds is also refused.
func CheckFixedIP(ip string, s SubnetAddresses) error {
	addr, err := ParseFixedIP(ip)
	if err != nil {
		return err
	}
	prefix, err := netip.ParsePrefix(s.CIDR)
	if err != nil || !prefix.Addr().Is4() {
		return help.Errorf("ip-subnet-range-unreadable", s.Name, s.CIDR, ip)
	}
	prefix = prefix.Masked()
	if !prefix.Contains(addr) {
		return help.Errorf("ip-outside-subnet", ip, s.Name, s.CIDR)
	}
	first := prefix.Addr()
	switch addr {
	case first:
		return help.Errorf("ip-is-network-address", ip, s.Name)
	case first.Next():
		return help.Errorf("ip-is-gateway", ip, s.Name)
	case first.Next().Next(), first.Next().Next().Next():
		return help.Errorf("ip-reserved-first-four", ip, s.Name)
	}
	if addr == lastAddr(prefix) {
		return help.Errorf("ip-is-broadcast", ip, s.Name)
	}
	for _, r := range s.Reserved {
		if r.Address != ip {
			continue
		}
		if r.Holder != "" {
			return help.Errorf("ip-held-by-reserved-ip", ip, r.Name, s.Name, r.Holder)
		}
		return help.Errorf("ip-held-by-unbound-reserved-ip", ip, r.Name, s.Name)
	}
	return nil
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().As4()
	host := 32 - p.Bits()
	for i := 0; i < host; i++ {
		b[3-i/8] |= 1 << (i % 8)
	}
	return netip.AddrFrom4(b)
}

// FreeAddressFromTop gives the highest address of the subnet that a server may take, that no reserved IP holds and
// that avoid does not name. Guests that keep their address tend to sit low in the range, so a temporary server that
// takes from the top is the least likely to need an address another move wants. The second result is false when the
// range has no such address.
func FreeAddressFromTop(s SubnetAddresses, avoid map[string]bool) (string, bool) {
	prefix, err := netip.ParsePrefix(s.CIDR)
	if err != nil || !prefix.Addr().Is4() {
		return "", false
	}
	prefix = prefix.Masked()
	first := prefix.Addr().Next().Next().Next().Next() // the first four addresses are VPC's
	for a := lastAddr(prefix).Prev(); a.IsValid() && prefix.Contains(a) && a.Compare(first) >= 0; a = a.Prev() {
		if avoid[a.String()] || CheckFixedIP(a.String(), s) != nil {
			continue
		}
		return a.String(), true
	}
	return "", false
}
