// Copied from veeam-vpc-restore@14e0e58 internal/vpc/list_test.go; changed: none.

package vpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func fakeVPCAPI(t *testing.T) *SDKClient {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/v1/regions/eu-de/zones", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"zones": []map[string]any{{"name": "eu-de-1"}, {"name": "eu-de-2"}, {"name": "eu-de-3"}}})
	})
	mux.HandleFunc("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"vpcs": []map[string]any{{"id": "vpc-1", "name": "lab-vpc", "resource_group": map[string]any{"id": "rg-1", "name": "rg"}}}})
	})
	mux.HandleFunc("/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("vpc.id") != "vpc-1" {
			t.Errorf("subnets not filtered by VPC: %s", r.URL.RawQuery)
		}
		reply(w, map[string]any{"subnets": []map[string]any{{"id": "sn-1", "name": "workers", "ipv4_cidr_block": "10.1.0.0/24",
			"available_ipv4_address_count": 200, "zone": map[string]any{"name": "eu-de-3"}}}})
	})
	mux.HandleFunc("/v1/subnets/sn-1/reserved_ips", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("start") == "" {
			reply(w, map[string]any{"reserved_ips": []map[string]any{
				{"address": "10.1.0.4", "name": "vbr-ip", "target": map[string]any{"id": "nic-1", "name": "primary", "resource_type": "network_interface"}},
			}, "next": map[string]any{"href": "http://x/v1/subnets/sn-1/reserved_ips?start=p2"}})
			return
		}
		reply(w, map[string]any{"reserved_ips": []map[string]any{
			{"address": "10.1.0.9", "name": "vni-ip", "target": map[string]any{"id": "vni-1", "name": "app-vni", "resource_type": "virtual_network_interface"}},
			{"address": "10.1.0.10", "name": "spare"},
		}})
	})
	mux.HandleFunc("/v1/instance/profiles", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("start") == "" {
			reply(w, map[string]any{"profiles": []map[string]any{{"name": "bx2-2x8", "family": "balanced"}},
				"next": map[string]any{"href": "http://x/v1/instance/profiles?start=p2"}})
			return
		}
		reply(w, map[string]any{"profiles": []map[string]any{{"name": "cx2-2x4", "family": "compute"}}})
	})
	mux.HandleFunc("/v1/security_groups", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"security_groups": []map[string]any{{"id": "sg-1", "name": "vbr-access"}}})
	})
	mux.HandleFunc("/v1/keys", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"keys": []map[string]any{{"id": "k-1", "name": "ops-rsa", "type": "rsa"}, {"id": "k-2", "name": "ops-ed", "type": "ed25519"}}})
	})
	mux.HandleFunc("/v1/images", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"images": []map[string]any{
			{"id": "r010-u", "name": "ibm-ubuntu-24-04-amd64-1", "status": "available", "operating_system": map[string]any{"family": "Ubuntu Linux", "name": "ubuntu-24-04-amd64"}},
			{"id": "r010-w", "name": "ibm-windows-server-2022-amd64-1", "status": "available", "operating_system": map[string]any{"family": "Windows Server", "name": "windows-server-2022-amd64"}},
			{"id": "r010-x", "name": "retired", "status": "deprecated", "operating_system": map[string]any{"family": "Ubuntu Linux", "name": "ubuntu-18-04-amd64"}},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSDKListsZonesSubnetsProfilesAndSecurityGroups(t *testing.T) {
	c := fakeVPCAPI(t)
	ctx := context.Background()
	zones, err := c.Zones(ctx)
	if err != nil || len(zones) != 3 || zones[2].Name != "eu-de-3" {
		t.Fatalf("zones %+v %v", zones, err)
	}
	subnets, err := c.Subnets(ctx, "lab-vpc")
	if err != nil || len(subnets) != 1 || subnets[0].Name != "workers" || subnets[0].Zone != "eu-de-3" || subnets[0].CIDR != "10.1.0.0/24" || subnets[0].AvailableIPs != 200 {
		t.Fatalf("subnets %+v %v", subnets, err)
	}
	profiles, err := c.Profiles(ctx)
	if err != nil || len(profiles) != 2 || profiles[1].Name != "cx2-2x4" || profiles[0].Family != "balanced" {
		t.Fatalf("profiles %+v %v", profiles, err)
	}
	sgs, err := c.SecurityGroups(ctx, "lab-vpc")
	if err != nil || len(sgs) != 1 || sgs[0].Name != "vbr-access" {
		t.Fatalf("security groups %+v %v", sgs, err)
	}
}

func TestSDKListUnknownVPCIsPlain(t *testing.T) {
	c := fakeVPCAPI(t)
	if _, err := c.Subnets(context.Background(), "nope"); err == nil {
		t.Fatal("want error for an unknown VPC")
	}
}

func TestSDKListsKeysWithTheirType(t *testing.T) {
	keys, err := fakeVPCAPI(t).Keys(context.Background())
	if err != nil || len(keys) != 2 || keys[0].Name != "ops-rsa" || keys[0].Type != "rsa" || keys[1].Type != "ed25519" {
		t.Fatalf("keys %+v %v", keys, err)
	}
}

func TestSDKListsAvailableImagesWithTheirOS(t *testing.T) {
	images, err := fakeVPCAPI(t).Images(context.Background())
	if err != nil || len(images) != 2 {
		t.Fatalf("images %+v %v", images, err)
	}
	if images[1].Name != "ibm-windows-server-2022-amd64-1" || images[1].OS != "Windows Server windows-server-2022-amd64" || images[0].OS != "Ubuntu Linux ubuntu-24-04-amd64" {
		t.Fatalf("images %+v", images)
	}
}

func TestSDKSubnetAddressesListsRangeAndEveryReservedIP(t *testing.T) {
	got, err := fakeVPCAPI(t).SubnetAddresses(context.Background(), "lab-vpc", "workers")
	if err != nil {
		t.Fatal(err)
	}
	want := SubnetAddresses{Name: "workers", CIDR: "10.1.0.0/24", Reserved: []ReservedIP{
		{Address: "10.1.0.4", Name: "vbr-ip", Holder: "network interface primary"},
		{Address: "10.1.0.9", Name: "vni-ip", Holder: "virtual network interface app-vni"},
		{Address: "10.1.0.10", Name: "spare"},
	}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestSDKSubnetAddressesOfAnUnknownSubnetIsPlain(t *testing.T) {
	_, err := fakeVPCAPI(t).SubnetAddresses(context.Background(), "lab-vpc", "nope")
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("%v", err)
	}
}

func TestSDKFindSecurityGroupMatchesByNameOrIDInTheVPC(t *testing.T) {
	c := fakeVPCAPI(t)
	ctx := context.Background()
	if ok, err := c.FindSecurityGroup(ctx, "lab-vpc", "vbr-access"); err != nil || !ok {
		t.Fatalf("by name: %v %v", ok, err)
	}
	if ok, err := c.FindSecurityGroup(ctx, "lab-vpc", "no-such-group"); err != nil || ok {
		t.Fatalf("missing: %v %v", ok, err)
	}
}
