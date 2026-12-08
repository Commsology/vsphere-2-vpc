package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func TestRegionSubnetsAcrossVPCs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		if v := r.URL.Query().Get("vpc.id"); v != "" {
			t.Errorf("the region list must not filter by VPC: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("start") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"subnets": []map[string]any{
				{"id": "sn-1", "name": "workers", "ipv4_cidr_block": "10.1.0.0/24", "available_ipv4_address_count": 200,
					"zone": map[string]any{"name": "eu-de-3"}, "vpc": map[string]any{"id": "vpc-1", "name": "lab-vpc"},
					"resource_group": map[string]any{"id": "rg-1", "name": "vsphere-2-vpc-rg"}},
			}, "next": map[string]any{"href": "http://x/v1/subnets?start=p2"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"subnets": []map[string]any{
			{"id": "sn-2", "name": "apps", "ipv4_cidr_block": "10.2.0.0/24", "available_ipv4_address_count": 100,
				"zone": map[string]any{"name": "eu-de-1"}, "vpc": map[string]any{"id": "vpc-2", "name": "prod-vpc"}},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.RegionSubnets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Subnet{
		{ID: "sn-1", Name: "workers", Zone: "eu-de-3", CIDR: "10.1.0.0/24", AvailableIPs: 200, VPC: "lab-vpc", ResourceGroup: "vsphere-2-vpc-rg"},
		{ID: "sn-2", Name: "apps", Zone: "eu-de-1", CIDR: "10.2.0.0/24", AvailableIPs: 100, VPC: "prod-vpc"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	b, _ := json.Marshal(got[1])
	if string(b) != `{"id":"sn-2","name":"apps","zone":"eu-de-1","cidr":"10.2.0.0/24","availableIps":100,"vpc":"prod-vpc"}` {
		t.Fatalf("an empty resource group is left out: %s", b)
	}
}

func TestRegionSubnetsFailureKeepsTheCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"errors":[{"code":"boom","message":"down"}]}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if _, err := c.RegionSubnets(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
