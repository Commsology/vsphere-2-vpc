//go:build live

// Copied from veeam-vpc-restore@14e0e58 internal/vpc/ipcheck_live_test.go; changed: none.

package vpc

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"testing"
	"time"
)

// TestLiveFixedIPCheck reads one real subnet (read-only; nothing is created) and runs CheckFixedIP on three
// addresses. Run: IC_API_KEY=... go test -tags live -run TestLiveFixedIPCheck -v ./internal/vpc
// Set LIVE_REGION, LIVE_VPC and LIVE_SUBNET to choose the subnet and LIVE_HELD_IP to an address known to be in use.
func TestLiveFixedIPCheck(t *testing.T) {
	key := os.Getenv("IC_API_KEY")
	if key == "" {
		t.Skip("IC_API_KEY is not set")
	}
	region, vpcName, subnet, held := os.Getenv("LIVE_REGION"), os.Getenv("LIVE_VPC"), os.Getenv("LIVE_SUBNET"), os.Getenv("LIVE_HELD_IP")
	c, err := NewSDKClient(key, region, Endpoints{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	sa, err := c.SubnetAddresses(ctx, vpcName, subnet)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("subnet %s range %s: %d reserved IPs\n", sa.Name, sa.CIDR, len(sa.Reserved))
	for _, r := range sa.Reserved {
		fmt.Printf("  %-15s %-40s held by: %s\n", r.Address, r.Name, orNothing(r.Holder))
	}
	prefix := netip.MustParsePrefix(sa.CIDR)
	inUse := map[string]bool{}
	for _, r := range sa.Reserved {
		inUse[r.Address] = true
	}
	free := ""
	for a := prefix.Addr().Next().Next().Next().Next(); prefix.Contains(a); a = a.Next() {
		if !inUse[a.String()] && CheckFixedIP(a.String(), sa) == nil {
			free = a.String()
			break
		}
	}
	for _, tc := range []struct{ what, ip string }{{"free address", free}, {"address in use", held}, {"address outside the range", "192.0.2.10"}} {
		err := CheckFixedIP(tc.ip, sa)
		verdict := "ACCEPTED"
		if err != nil {
			verdict = "REFUSED: " + err.Error()
		}
		fmt.Printf("%s %s -> %s\n", tc.what, tc.ip, verdict)
	}
}

func orNothing(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}
