// Copied from veeam-vpc-restore@14e0e58 internal/vpc/ipcheck_test.go; changed: import path.

package vpc

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func workersSubnet() SubnetAddresses {
	return SubnetAddresses{
		Name: "workers",
		CIDR: "10.250.0.0/24",
		Reserved: []ReservedIP{
			{Address: "10.250.0.180", Name: "vbr-ip", Holder: "network interface of instance vbr-server"},
			{Address: "10.250.0.200", Name: "spare"},
		},
	}
}

func TestCheckFixedIP(t *testing.T) {
	cases := []struct {
		name, ip string
		want     []string // all must appear in the refusal; empty means accepted
	}{
		{"a free address inside the range is accepted", "10.250.0.50", nil},
		{"the last usable address is accepted", "10.250.0.254", nil},
		{"text that is not an address", "10.250.0.x", []string{`"10.250.0.x"`, "not a valid IPv4 address"}},
		{"an IPv6 address", "fd00::5", []string{`"fd00::5"`, "not a valid IPv4 address"}},
		{"an address with a mask", "10.250.0.50/24", []string{`"10.250.0.50/24"`, "not a valid IPv4 address"}},
		{"an address outside the range", "10.251.0.5", []string{"10.251.0.5", "outside", "workers", "10.250.0.0/24"}},
		{"the network address", "10.250.0.0", []string{"10.250.0.0", "network address", "reserves"}},
		{"the gateway", "10.250.0.1", []string{"10.250.0.1", "gateway", "reserves"}},
		{"the second address VPC keeps", "10.250.0.2", []string{"10.250.0.2", "reserves"}},
		{"the third address VPC keeps", "10.250.0.3", []string{"10.250.0.3", "reserves"}},
		{"the broadcast address", "10.250.0.255", []string{"10.250.0.255", "broadcast", "reserves"}},
		{"an address held by a server", "10.250.0.180", []string{"10.250.0.180", "already held", "vbr-ip", "instance vbr-server"}},
		{"an address held by a reserved IP bound to nothing", "10.250.0.200", []string{"10.250.0.200", "already held", "spare"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckFixedIP(c.ip, workersSubnet())
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("want accepted, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("want a refusal, got none")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal %q lacks %q", err, w)
				}
			}
		})
	}
}

func TestCheckFixedIPInASmallSubnetReservesItsOwnEnds(t *testing.T) {
	s := SubnetAddresses{Name: "tiny", CIDR: "10.0.0.16/28"}
	for ip, ok := range map[string]bool{"10.0.0.16": false, "10.0.0.19": false, "10.0.0.20": true, "10.0.0.30": true, "10.0.0.31": false, "10.0.0.32": false} {
		if err := CheckFixedIP(ip, s); (err == nil) != ok {
			t.Errorf("%s: accepted=%v, err=%v", ip, err == nil, err)
		}
	}
}

func TestCheckFixedIPWithAnUnreadableRangeSaysSo(t *testing.T) {
	err := CheckFixedIP("10.0.0.5", SubnetAddresses{Name: "x", CIDR: "garbage"})
	if err == nil || !strings.Contains(err.Error(), "garbage") {
		t.Fatalf("%v", err)
	}
}

func TestEveryFixedIPRefusalCarriesItsCode(t *testing.T) {
	odd := SubnetAddresses{Name: "odd", CIDR: "not-a-range"}
	cases := []struct {
		code, ip string
		subnet   SubnetAddresses
	}{
		{"ip-not-ipv4", "10.250.0.x", workersSubnet()},
		{"ip-subnet-range-unreadable", "10.250.0.50", odd},
		{"ip-outside-subnet", "10.251.0.5", workersSubnet()},
		{"ip-is-network-address", "10.250.0.0", workersSubnet()},
		{"ip-is-gateway", "10.250.0.1", workersSubnet()},
		{"ip-reserved-first-four", "10.250.0.3", workersSubnet()},
		{"ip-is-broadcast", "10.250.0.255", workersSubnet()},
		{"ip-held-by-reserved-ip", "10.250.0.180", workersSubnet()},
		{"ip-held-by-unbound-reserved-ip", "10.250.0.200", workersSubnet()},
	}
	for _, c := range cases {
		if got := help.CodeOf(CheckFixedIP(c.ip, c.subnet)); got != c.code {
			t.Errorf("%s: code = %q", c.code, got)
		}
	}
}
