package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func TestSubnetByIDReadsZoneRangeVPCAndResourceGroup(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/subnets/sn-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "sn-1", "name": "v2v-sn", "ipv4_cidr_block": "10.1.0.0/24",
			"zone": map[string]any{"name": "eu-de-3"}, "vpc": map[string]any{"id": "vpc-1", "name": "v2v-vpc"},
			"resource_group": map[string]any{"id": "rg-1", "name": "vsphere-2-vpc-rg"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.SubnetByID(context.Background(), "sn-1")
	if err != nil {
		t.Fatal(err)
	}
	want := SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}
	if got != want {
		t.Fatalf("got %+v", got)
	}
}
