package vpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/gorilla/websocket"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// bmAPI is a VPC API that answers the bare metal calls from canned answers and records the requests it gets.
type bmAPI struct {
	t   *testing.T
	mux *http.ServeMux
	mu  sync.Mutex
	// requests are "METHOD path?query" in order; bodies holds the JSON body of each request by that key.
	requests []string
	bodies   map[string]map[string]any
}

func newBMAPI(t *testing.T) (*bmAPI, *SDKClient) {
	t.Helper()
	a := &bmAPI{t: t, mux: http.NewServeMux(), bodies: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		key := r.Method + " " + r.URL.Path
		a.mu.Lock()
		a.requests = append(a.requests, key+"?"+r.URL.RawQuery)
		if len(b) > 0 {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			a.bodies[key] = m
		}
		a.mu.Unlock()
		a.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.PollInterval = time.Millisecond
	return a, c
}

func (a *bmAPI) handle(pattern string, f func(w http.ResponseWriter, r *http.Request)) {
	a.mux.HandleFunc(pattern, f)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (a *bmAPI) count(prefix string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, r := range a.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func TestBareMetalProfilesReadCoresMemoryAndDrivesFromTheAPI(t *testing.T) {
	a, c := newBMAPI(t)
	profile := func(name string, disks []map[string]any) map[string]any {
		return map[string]any{
			"name": name, "family": "balanced",
			"cpu_core_count":                       map[string]any{"type": "fixed", "value": 8},
			"memory":                               map[string]any{"type": "fixed", "value": 128},
			"disks":                                disks,
			"zones":                                []map[string]any{{"name": "eu-de-1"}, {"name": "eu-de-2"}},
			"virtual_network_interfaces_supported": map[string]any{"type": "fixed", "value": true},
		}
	}
	boot := map[string]any{"quantity": map[string]any{"type": "fixed", "value": 1}, "size": map[string]any{"type": "fixed", "value": 480},
		"supported_interface_types": map[string]any{"default": "nvme", "type": "enum", "values": []string{"nvme"}}}
	extra := map[string]any{"quantity": map[string]any{"type": "enum", "default": 4, "values": []int{4, 8}}, "size": map[string]any{"type": "enum", "default": 3200, "values": []int{3200, 7680}},
		"supported_interface_types": map[string]any{"default": "nvme", "type": "enum", "values": []string{"nvme"}}}
	a.handle("/v1/bare_metal_server/profiles", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("start") == "" {
			reply(w, 200, map[string]any{"profiles": []any{profile("mx3-metal-16x128", []map[string]any{boot})},
				"next": map[string]any{"href": "http://x/v1/bare_metal_server/profiles?start=p2&limit=50"}})
			return
		}
		if r.URL.Query().Get("start") != "p2" {
			t.Errorf("start = %q", r.URL.Query().Get("start"))
		}
		reply(w, 200, map[string]any{"profiles": []any{profile("mx3d-metal-16x128", []map[string]any{boot, extra})}})
	})
	got, err := c.BareMetalProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "mx3-metal-16x128" || got[1].Name != "mx3d-metal-16x128" {
		t.Fatalf("profiles %+v", got)
	}
	p := got[0]
	if p.Cores != 8 || p.MemoryGB != 128 || p.Boot.SizeGB != 480 || p.Boot.Interface != "nvme" || p.Boot.Count != 1 || len(p.Secondary) != 0 {
		t.Errorf("mx3 = %+v", p)
	}
	if len(p.Zones) != 2 || p.Zones[0] != "eu-de-1" {
		t.Errorf("zones %v", p.Zones)
	}
	d := got[1]
	if len(d.Secondary) != 1 || d.Secondary[0].Count != 4 || d.Secondary[0].SizeGB != 3200 || d.Secondary[0].Interface != "nvme" {
		t.Errorf("mx3d secondary = %+v", d.Secondary)
	}
}

func TestBareMetalCapacityAsksForTheZoneAndPages(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_server/capacities", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("zone.name") != "eu-de-1" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("start") == "" {
			reply(w, 200, map[string]any{"capacities": []any{map[string]any{"profile": map[string]any{"name": "mx3-metal-16x128"}, "zone": map[string]any{"name": "eu-de-1"}}},
				"next": map[string]any{"href": "http://x/v1/bare_metal_server/capacities?start=c2"}})
			return
		}
		reply(w, 200, map[string]any{"capacities": []any{map[string]any{"profile": map[string]any{"name": "mx3d-metal-16x128"}, "zone": map[string]any{"name": "eu-de-1"}}}})
	})
	got, err := c.BareMetalCapacity(context.Background(), "eu-de-1")
	if err != nil || len(got) != 2 || got[0] != "mx3-metal-16x128" || got[1] != "mx3d-metal-16x128" {
		t.Fatalf("%v %v", got, err)
	}
}

func bmImage(id, name, status, allowed string) map[string]any {
	return map[string]any{"id": id, "name": name, "status": status, "visibility": "public",
		"allowed_use":      map[string]any{"api_version": "2024-01-01", "bare_metal_server": allowed, "instance": "true"},
		"operating_system": map[string]any{"family": "Ubuntu Linux", "name": "ubuntu-24-04-amd64", "vendor": "Canonical", "version": "24.04 LTS Noble Numbat Minimal Install", "architecture": "amd64", "display_name": "Ubuntu Linux 24.04"}}
}

func TestBareMetalImagesPagePastTheFirstHundredAndKeepOnlyThoseAllowedOnBareMetal(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/images", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("visibility") != "public" || q.Get("limit") != "100" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		if q.Get("start") == "" {
			reply(w, 200, map[string]any{"images": []any{bmImage("i1", "ubuntu-24", "available", "true"), bmImage("i2", "vsi-only", "available", "false")},
				"next": map[string]any{"href": "http://x/v1/images?start=pg2&limit=100"}})
			return
		}
		reply(w, 200, map[string]any{"images": []any{bmImage("i3", "rhel-9", "available", "enable_secure_boot==false"), bmImage("i4", "pending", "pending", "true")}})
	})
	got, err := c.BareMetalImages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "i1" || got[1].ID != "i3" {
		t.Fatalf("images %+v", got)
	}
	if got[0].OS != "ubuntu-24-04-amd64" || got[0].Family != "Ubuntu Linux" || got[0].Version != "24.04 LTS Noble Numbat Minimal Install" || got[0].Architecture != "amd64" {
		t.Errorf("image fields %+v", got[0])
	}
	if got[1].AllowedUse != "enable_secure_boot==false" {
		t.Errorf("allowed use %q", got[1].AllowedUse)
	}
}

func TestCountBareMetalServersAddsUpEveryPage(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("start") == "" {
			reply(w, 200, map[string]any{"bare_metal_servers": []any{map[string]any{"id": "a"}, map[string]any{"id": "b"}},
				"next": map[string]any{"href": "http://x/v1/bare_metal_servers?start=n2"}})
			return
		}
		reply(w, 200, map[string]any{"bare_metal_servers": []any{map[string]any{"id": "c"}}})
	})
	n, err := c.CountBareMetalServers(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
}

// orderAPI adds what an order needs: the VPC, subnet, security groups and the create call.
func orderAPI(t *testing.T) (*bmAPI, *SDKClient) {
	a, c := newBMAPI(t)
	a.handle("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"vpcs": []any{map[string]any{"id": "vpc-1", "name": "lab-vpc", "resource_group": map[string]any{"id": "rg-1", "name": "rg"}}}})
	})
	a.handle("/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"subnets": []any{map[string]any{"id": "sn-1", "name": "workers"}}})
	})
	a.handle("/v1/security_groups", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"security_groups": []any{map[string]any{"id": "sg-1", "name": "v2v-sg"}}})
	})
	a.handle("/v1/bare_metal_servers", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 201, map[string]any{"id": "bm-1", "name": "v2v-bm", "status": "pending", "crn": "crn:v1:bluemix:public:is:eu-de-3:a/x::bare-metal-server:bm-1",
			"profile": map[string]any{"name": "mx3-metal-16x128"}, "zone": map[string]any{"name": "eu-de-3"},
			"primary_network_attachment": map[string]any{"id": "att-1", "primary_ip": map[string]any{"address": "10.1.0.50", "id": "rip-1"},
				"virtual_network_interface": map[string]any{"id": "vni-1"}}})
	})
	return a, c
}

func bmSpec() BareMetalSpec {
	return BareMetalSpec{Name: "v2v-bm", Profile: "mx3-metal-16x128", Image: "r010-11111111-2222-3333-4444-555555555555", KeyID: "key-1",
		Placement: Placement{Zone: "eu-de-3", ResourceGroup: "rg", VPC: "lab-vpc", Subnet: "workers", ReservedIPID: "rip-1", SecurityGroups: []string{"v2v-sg"}},
		Tags:      []string{"project:vsphere-2-vpc"}}
}

func TestCreateBareMetalBindsTheReservedAddressToThePrimaryAttachmentsVirtualInterface(t *testing.T) {
	a, c := orderAPI(t)
	tagSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"results": []any{map[string]any{"resource_id": "crn", "is_error": false}}})
	}))
	defer tagSrv.Close()
	c.tagURL = tagSrv.URL
	got, err := c.CreateBareMetal(context.Background(), bmSpec())
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "bm-1" || got.PrimaryIP != "10.1.0.50" || got.PrimaryIPID != "rip-1" || got.CRN == "" || got.TagError != "" {
		t.Fatalf("server %+v", got)
	}
	b := a.bodies["POST /v1/bare_metal_servers"]
	if b == nil {
		t.Fatal("no create request")
	}
	str := func(m any, keys ...string) any {
		for _, k := range keys {
			mm, ok := m.(map[string]any)
			if !ok {
				return nil
			}
			m = mm[k]
		}
		return m
	}
	checks := map[string]any{
		"name":        str(b, "name"),
		"profile":     str(b, "profile", "name"),
		"zone":        str(b, "zone", "name"),
		"vpc":         str(b, "vpc", "id"),
		"rg":          str(b, "resource_group", "id"),
		"image":       str(b, "initialization", "image", "id"),
		"iface":       str(b, "primary_network_attachment", "interface_type"),
		"subnet":      str(b, "primary_network_attachment", "virtual_network_interface", "subnet", "id"),
		"reserved ip": str(b, "primary_network_attachment", "virtual_network_interface", "primary_ip", "id"),
		"sg":          str(b, "primary_network_attachment", "virtual_network_interface", "security_groups"),
	}
	want := map[string]any{"name": "v2v-bm", "profile": "mx3-metal-16x128", "zone": "eu-de-3", "vpc": "vpc-1", "rg": "rg-1",
		"image": "r010-11111111-2222-3333-4444-555555555555", "iface": "pci", "subnet": "sn-1", "reserved ip": "rip-1"}
	for k, w := range want {
		if checks[k] != w {
			t.Errorf("%s = %v, want %v", k, checks[k], w)
		}
	}
	if sgs, _ := checks["sg"].([]any); len(sgs) != 1 || str(sgs[0], "id") != "sg-1" {
		t.Errorf("security groups %v", checks["sg"])
	}
	if keys, _ := str(b, "initialization", "keys").([]any); len(keys) != 1 || str(keys[0], "id") != "key-1" {
		t.Errorf("keys %v", str(b, "initialization", "keys"))
	}
	for _, absent := range []string{"network_interfaces", "primary_network_interface", "network_attachments"} {
		if _, ok := b[absent]; ok {
			t.Errorf("the order carries %s", absent)
		}
	}
}

func TestCreateBareMetalReturnsTheServerAndTheTagFailureWhenTheProjectTagIsRefused(t *testing.T) {
	_, c := orderAPI(t)
	tagSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"results": []any{map[string]any{"resource_id": "crn", "is_error": true, "message": "not found"}}})
	}))
	defer tagSrv.Close()
	c.tagURL = tagSrv.URL
	got, err := c.CreateBareMetal(context.Background(), bmSpec())
	if err != nil {
		t.Fatalf("a refused tag must not fail the order: %v", err)
	}
	if got.ID != "bm-1" || !strings.Contains(got.TagError, "not found") {
		t.Fatalf("server %+v", got)
	}
}

func TestGetAndFindBareMetal(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm", "status": "running",
			"status_reasons":             []any{map[string]any{"code": "x", "message": "something"}},
			"disks":                      []any{map[string]any{"id": "d1", "name": "boot", "size": 480, "interface_type": "nvme"}, map[string]any{"id": "d2", "name": "data0", "size": 3200, "interface_type": "nvme"}},
			"primary_network_attachment": map[string]any{"id": "att-1", "primary_ip": map[string]any{"address": "10.1.0.50"}}})
	})
	a.handle("/v1/bare_metal_servers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") != "v2v-bm" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		reply(w, 200, map[string]any{"bare_metal_servers": []any{map[string]any{"id": "bm-1", "name": "v2v-bm"}}})
	})
	got, err := c.GetBareMetal(context.Background(), "bm-1")
	if err != nil || got.Status != "running" || got.PrimaryIP != "10.1.0.50" || len(got.Disks) != 2 || got.Disks[1].SizeGB != 3200 || got.Disks[1].Interface != "nvme" {
		t.Fatalf("%+v %v", got, err)
	}
	if len(got.StatusReasons) != 1 || got.StatusReasons[0] != "x: something" {
		t.Errorf("reasons %v", got.StatusReasons)
	}
	id, found, err := c.FindBareMetal(context.Background(), "v2v-bm")
	if err != nil || !found || id != "bm-1" {
		t.Fatalf("%q %v %v", id, found, err)
	}
}

func TestStopBareMetalIsHardAndWaitsForStopped(t *testing.T) {
	a, c := newBMAPI(t)
	var mu sync.Mutex
	gets := 0
	a.handle("/v1/bare_metal_servers/bm-1/stop", func(w http.ResponseWriter, r *http.Request) { reply(w, 204, nil) })
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gets++
		st := "running"
		if gets == 2 {
			st = "stopping"
		}
		if gets >= 3 {
			st = "stopped"
		}
		mu.Unlock()
		reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm", "status": st})
	})
	if err := c.StopBareMetal(context.Background(), "bm-1", time.Second); err != nil {
		t.Fatal(err)
	}
	if b := a.bodies["POST /v1/bare_metal_servers/bm-1/stop"]; b["type"] != "hard" {
		t.Fatalf("stop body %v", b)
	}
}

// A server that someone already stopped, or that is stopping, is not stopped again: VPC refuses that with
// server_status_conflict, which failed the recovery of a lost server (#413).
func TestStopBareMetalLeavesAServerThatIsStoppedOrStoppingAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status []string
	}{{"stopped", []string{"stopped"}}, {"stopping", []string{"stopping", "stopping", "stopped"}}} {
		t.Run(tc.name, func(t *testing.T) {
			a, c := newBMAPI(t)
			var mu sync.Mutex
			gets, stops := 0, 0
			a.handle("/v1/bare_metal_servers/bm-1/stop", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				stops++
				mu.Unlock()
				reply(w, 409, map[string]any{"errors": []any{map[string]any{"code": "server_status_conflict", "message": "not RUNNING"}}})
			})
			a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				st := tc.status[min(gets, len(tc.status)-1)]
				gets++
				mu.Unlock()
				reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm", "status": st})
			})
			if err := c.StopBareMetal(context.Background(), "bm-1", time.Second); err != nil {
				t.Fatal(err)
			}
			if stops != 0 {
				t.Errorf("a stop was sent %d times", stops)
			}
		})
	}
}

func TestRestartAndReinitializeBareMetal(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-1/restart", func(w http.ResponseWriter, r *http.Request) { reply(w, 204, nil) })
	a.handle("/v1/bare_metal_servers/bm-1/initialization", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method %s", r.Method)
		}
		reply(w, 200, map[string]any{"image": map[string]any{"id": "img"}, "keys": []any{}, "user_accounts": []any{}})
	})
	if err := c.RestartBareMetal(context.Background(), "bm-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.ReinitializeBareMetal(context.Background(), "bm-1", "r010-img", "key-1"); err != nil {
		t.Fatal(err)
	}
	b := a.bodies["PUT /v1/bare_metal_servers/bm-1/initialization"]
	img, _ := b["image"].(map[string]any)
	keys, _ := b["keys"].([]any)
	if img["id"] != "r010-img" || len(keys) != 1 || keys[0].(map[string]any)["id"] != "key-1" {
		t.Fatalf("body %v", b)
	}
}

// deleteAPI answers a server that is running, stops when asked, and refuses the first deletes with 409.
func deleteAPI(t *testing.T, refuse int) (*bmAPI, *SDKClient) {
	a, c := newBMAPI(t)
	var mu sync.Mutex
	status, deletes, gone := "running", 0, false
	a.handle("/v1/bare_metal_servers/bm-1/stop", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		status = "stopped"
		mu.Unlock()
		reply(w, 204, nil)
	})
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			deletes++
			if deletes <= refuse {
				reply(w, 409, map[string]any{"errors": []any{map[string]any{"code": "bare_metal_server_busy", "message": "not yet"}}})
				return
			}
			gone = true
			reply(w, 204, nil)
			return
		}
		if gone {
			reply(w, 404, map[string]any{"errors": []any{map[string]any{"code": "not_found", "message": "gone"}}})
			return
		}
		reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm-name", "status": status})
	})
	return a, c
}

func TestDeleteBareMetalStopsFirstThenDeletesAndRetriesARefusal(t *testing.T) {
	a, c := deleteAPI(t, 2)
	if err := c.DeleteBareMetal(context.Background(), "bm-1"); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range a.requests {
		if strings.HasPrefix(r, "POST /v1/bare_metal_servers/bm-1/stop") {
			order = append(order, "stop")
		}
		if strings.HasPrefix(r, "DELETE") {
			order = append(order, "delete")
		}
	}
	if strings.Join(order, ",") != "stop,delete,delete,delete" {
		t.Fatalf("order %v", order)
	}
}

func TestDeleteBareMetalInStatusFailedDeletesAtOnceWithNoStop(t *testing.T) {
	a, c := newBMAPI(t)
	var mu sync.Mutex
	gone := false
	a.handle("/v1/bare_metal_servers/bm-1/stop", func(w http.ResponseWriter, r *http.Request) {
		t.Error("a stop was sent to a failed server")
		reply(w, 204, nil)
	})
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			gone = true
			reply(w, 204, nil)
			return
		}
		if gone {
			reply(w, 404, map[string]any{"errors": []any{map[string]any{"code": "not_found", "message": "gone"}}})
			return
		}
		reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm-name", "status": "failed"})
	})
	if err := c.DeleteBareMetal(context.Background(), "bm-1"); err != nil {
		t.Fatal(err)
	}
	deletes := 0
	for _, r := range a.requests {
		if strings.HasPrefix(r, "DELETE") {
			deletes++
		}
	}
	if deletes != 1 {
		t.Fatalf("requests %v", a.requests)
	}
}

func TestDeleteBareMetalThatIsAlreadyGoneIsNotAnError(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 404, map[string]any{"errors": []any{map[string]any{"code": "not_found", "message": "gone"}}})
	})
	if err := c.DeleteBareMetal(context.Background(), "bm-1"); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteBareMetalGivesUpAfterTheTimeoutNamingTheServer(t *testing.T) {
	old := bmDeleteTimeout
	bmDeleteTimeout = 80 * time.Millisecond
	t.Cleanup(func() { bmDeleteTimeout = old })
	_, c := deleteAPI(t, 1<<30)
	err := c.DeleteBareMetal(context.Background(), "bm-1")
	if err == nil {
		t.Fatal("expected a failure")
	}
	if help.CodeOf(err) != "bm-delete-failed" || !strings.Contains(err.Error(), "v2v-bm-name") || !strings.Contains(err.Error(), "bm-1") {
		t.Fatalf("err = %v (code %q)", err, help.CodeOf(err))
	}
}

func TestWaitBareMetalGoneAndRunning(t *testing.T) {
	a, c := newBMAPI(t)
	var mu sync.Mutex
	gets := 0
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gets++
		n := gets
		mu.Unlock()
		switch {
		case n < 2:
			reply(w, 200, map[string]any{"id": "bm-1", "name": "n", "status": "starting"})
		case n < 4:
			reply(w, 200, map[string]any{"id": "bm-1", "name": "n", "status": "running"})
		default:
			reply(w, 404, map[string]any{"errors": []any{map[string]any{"code": "not_found", "message": "gone"}}})
		}
	})
	s, err := c.WaitBareMetalRunning(context.Background(), "bm-1", time.Second)
	if err != nil || s.Status != "running" {
		t.Fatalf("%+v %v", s, err)
	}
	if err := c.WaitBareMetalGone(context.Background(), "bm-1", time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestWaitBareMetalRunningStopsOnFailedState(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"id": "bm-1", "name": "n", "status": "failed", "status_reasons": []any{map[string]any{"code": "cannot_start_capacity", "message": "no capacity"}}})
	})
	_, err := c.WaitBareMetalRunning(context.Background(), "bm-1", time.Second)
	if err == nil || !strings.Contains(err.Error(), "cannot_start_capacity") {
		t.Fatalf("err = %v", err)
	}
}

// bmConsole is a console token endpoint pointing at a websocket that plays a management controller.
func bmConsole(t *testing.T, tokenStatus int, play func(c *websocket.Conn)) (*bmAPI, *SDKClient, *[]string) {
	a, c := newBMAPI(t)
	var mu sync.Mutex
	var received []string
	up := websocket.Upgrader{}
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		go func() {
			for {
				_, m, err := conn.ReadMessage()
				if err != nil {
					return
				}
				mu.Lock()
				received = append(received, string(m))
				mu.Unlock()
			}
		}()
		play(conn)
		time.Sleep(300 * time.Millisecond)
	}))
	t.Cleanup(ws.Close)
	a.handle("/v1/bare_metal_servers/bm-1/console_access_token", func(w http.ResponseWriter, r *http.Request) {
		if tokenStatus != 200 {
			reply(w, tokenStatus, map[string]any{"errors": []any{map[string]any{"code": "x", "message": "in use"}}})
			return
		}
		reply(w, 201, map[string]any{"access_token": "tok", "console_type": "serial", "href": "ws" + strings.TrimPrefix(ws.URL, "http"), "force": true})
	})
	return a, c, &received
}

func TestBareMetalConsoleTypesConsole1OnceAtThePromptThenOnlyReads(t *testing.T) {
	a, c, received := bmConsole(t, 200, func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("Lenovo XCC\r\nsyst"))
		time.Sleep(20 * time.Millisecond)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("em> "))
		time.Sleep(50 * time.Millisecond)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("Ubuntu 24.04 ttyS1\r\nv2v login: "))
		time.Sleep(20 * time.Millisecond)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("system> again\r\n")) // a second prompt must not be typed at
	})
	s, err := c.BareMetalConsole(context.Background(), "bm-1", true)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	out := s.Output()
	s.Close()
	if !strings.Contains(out, "v2v login: ") || !strings.Contains(out, "system> ") {
		t.Fatalf("output %q", out)
	}
	if len(*received) != 1 || (*received)[0] != "console 1\r" {
		t.Fatalf("typed %q", *received)
	}
	b := a.bodies["POST /v1/bare_metal_servers/bm-1/console_access_token"]
	if b["console_type"] != "serial" || b["force"] != true {
		t.Fatalf("token request %v", b)
	}
}

func TestBareMetalConsoleTypesNothingWhenThereIsNoPrompt(t *testing.T) {
	_, c, received := bmConsole(t, 200, func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("already on the host: login: "))
	})
	s, err := c.BareMetalConsole(context.Background(), "bm-1", false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	s.Close()
	if len(*received) != 0 {
		t.Fatalf("typed %q", *received)
	}
}

func TestBareMetalConsoleInUseIsErrConsoleInUse(t *testing.T) {
	_, c, _ := bmConsole(t, http.StatusConflict, func(*websocket.Conn) {})
	_, err := c.BareMetalConsole(context.Background(), "bm-1", false)
	if !errors.Is(err, ErrConsoleInUse) {
		t.Fatalf("err = %v", err)
	}
}

func TestBareMetalConsoleKeepsOnlyTheEndOfAFloodedConsole(t *testing.T) {
	_, c, _ := bmConsole(t, 200, func(conn *websocket.Conn) {
		msg := []byte(strings.Repeat("y", 8*1024))
		for i := 0; i < 160; i++ { // 1.3 MB
			if conn.WriteMessage(websocket.TextMessage, msg) != nil {
				return
			}
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte("login: "))
	})
	s, err := c.BareMetalConsole(context.Background(), "bm-1", false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	out := s.Output()
	s.Close()
	if len(out) > ConsoleKeepBytes || !strings.HasSuffix(out, "login: ") {
		t.Fatalf("kept %d bytes", len(out))
	}
}

// catalogAPI is a Global Catalog answering the plan, deployment and pricing reads for one profile.
func catalogAPI(t *testing.T, metrics []any) *SDKClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/is.bare-metal-server/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"resource_count": 2, "resources": []any{
			map[string]any{"id": "plan-other", "name": "mx3-metal-16x128-x", "kind": "plan"},
			map[string]any{"id": "plan-1", "name": "mx3-metal-16x128", "kind": "plan"}}})
	})
	mux.HandleFunc("/plan-1/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"resource_count": 2, "resources": []any{
			map[string]any{"id": "dep-us", "name": "mx3-metal-16x128-us-south", "kind": "deployment"},
			map[string]any{"id": "dep-de", "name": "mx3-metal-16x128-eu-de", "kind": "deployment"}}})
	})
	mux.HandleFunc("/dep-de/pricing", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"metrics": metrics})
	})
	mux.HandleFunc("/dep-us/pricing", func(w http.ResponseWriter, r *http.Request) { t.Error("read the wrong region") })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt("http://unused/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.catalogURL = srv.URL
	return c
}

func metric(id string, qty int, usd float64) map[string]any {
	return map[string]any{"metric_id": id, "part_ref": id, "charge_unit_quantity": qty, "amounts": []any{
		map[string]any{"country": "DEU", "currency": "EUR", "prices": []any{map[string]any{"quantity_tier": 1, "price": usd * 0.9}}},
		map[string]any{"country": "USA", "currency": "USD", "prices": []any{map[string]any{"quantity_tier": 1, "price": usd}}}}}
}

func TestBareMetalPricesComeFromTheRegionsDeploymentInUSDPerHour(t *testing.T) {
	c := catalogAPI(t, []any{metric("part-is.mx3-metal-16x128-other", 1, 9), metric("part-is.mx3-metal-16x128", 1, 2.5), metric("part-is.image.rhelOS", 1, 0.13332), metric("part-is.image.windowOS-BYOL", 1, 0)})
	p := c.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128")
	if !p.Known || p.USDPerHour != 2.5 {
		t.Fatalf("profile price %+v", p)
	}
	l := c.BareMetalLicencePrice(context.Background(), "mx3-metal-16x128", "rhelOS")
	if !l.Known || l.USDPerHour != 0.13332 {
		t.Fatalf("licence price %+v", l)
	}
	z := c.BareMetalLicencePrice(context.Background(), "mx3-metal-16x128", "windowOS-BYOL")
	if !z.Known || z.USDPerHour != 0 {
		t.Fatalf("a zero price is a known price: %+v", z)
	}
}

func TestBareMetalPriceDividesByTheChargeUnitQuantity(t *testing.T) {
	c := catalogAPI(t, []any{metric("part-is.mx3-metal-16x128", 100, 250)})
	if p := c.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128"); !p.Known || p.USDPerHour != 2.5 {
		t.Fatalf("%+v", p)
	}
}

func TestAnUnreadableBareMetalPriceIsAValueNotAnError(t *testing.T) {
	c := catalogAPI(t, []any{metric("part-is.something-else", 1, 1)})
	p := c.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128")
	if p.Known || p.Why == "" {
		t.Fatalf("missing metric: %+v", p)
	}
	if l := c.BareMetalLicencePrice(context.Background(), "mx3-metal-16x128", "rhelOS"); l.Known || l.Why == "" {
		t.Fatalf("missing licence line: %+v", l)
	}
	down, _ := newSDKClientAt("http://unused/v1", "eu-de", &core.NoAuthAuthenticator{})
	down.catalogURL = "http://127.0.0.1:1"
	if p := down.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128"); p.Known || p.Why == "" {
		t.Fatalf("catalog down: %+v", p)
	}
}

// A read for a person opens the console without taking it from another session, listens for the given time, keeps
// only the last max bytes, and types console 1 once at the controller prompt and nothing else.
func TestBareMetalConsoleTailListensThenReturnsTheEnd(t *testing.T) {
	a, c, received := bmConsole(t, 200, func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("system> "))
		time.Sleep(30 * time.Millisecond)
		_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", 100)+"v2v login: "))
	})
	out, err := c.BareMetalConsoleTail(context.Background(), "bm-1", 200*time.Millisecond, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 20 || !strings.HasSuffix(out, "v2v login: ") {
		t.Fatalf("output %q", out)
	}
	if len(*received) != 1 || (*received)[0] != "console 1\r" {
		t.Fatalf("typed %q", *received)
	}
	if b := a.bodies["POST /v1/bare_metal_servers/bm-1/console_access_token"]; b["force"] != false {
		t.Fatalf("token request %v: a read for a person must not take the console", b)
	}
}

func TestBareMetalConsoleTailEndsWithTheContext(t *testing.T) {
	_, c, _ := bmConsole(t, 200, func(*websocket.Conn) {})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.BareMetalConsoleTail(ctx, "bm-1", time.Minute, 0); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the read took %v", time.Since(start))
	}
}

func TestBareMetalConsoleTailInUseIsErrConsoleInUse(t *testing.T) {
	_, c, _ := bmConsole(t, http.StatusConflict, func(*websocket.Conn) {})
	if _, err := c.BareMetalConsoleTail(context.Background(), "bm-1", time.Millisecond, 0); !errors.Is(err, ErrConsoleInUse) {
		t.Fatalf("err = %v", err)
	}
}

// A price the catalog answers with an error is unknown with a short reason; the raw HTTP text and the address of the
// catalog never reach the reason.
func TestAnUnknownBareMetalPriceGivesAShortReasonNotRawCatalogText(t *testing.T) {
	raw := `{"code":404,"message":"Not Found: pricing for dep-de","trace":"abc"}`
	mux := http.NewServeMux()
	mux.HandleFunc("/is.bare-metal-server/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"resource_count": 1, "resources": []any{map[string]any{"id": "plan-1", "name": "mx3-metal-16x128", "kind": "plan"}}})
	})
	mux.HandleFunc("/plan-1/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"resource_count": 1, "resources": []any{map[string]any{"id": "dep-de", "name": "mx3-metal-16x128-eu-de", "kind": "deployment"}}})
	})
	mux.HandleFunc("/dep-de/pricing", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(raw))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := newSDKClientAt("http://unused/v1", "eu-de", &core.NoAuthAuthenticator{})
	c.catalogURL = srv.URL
	p := c.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128")
	if p.Known || p.Why != "the catalog lists no price for this profile in eu-de" {
		t.Fatalf("404 pricing: %+v", p)
	}

	down, _ := newSDKClientAt("http://unused/v1", "eu-de", &core.NoAuthAuthenticator{})
	down.catalogURL = "http://127.0.0.1:1"
	d := down.BareMetalProfilePrice(context.Background(), "mx3-metal-16x128")
	if d.Known || d.Why != "the catalog could not be read" {
		t.Fatalf("catalog down: %+v", d)
	}
	for _, bad := range []string{"404", "Not Found", "127.0.0.1", "dial", "{"} {
		if strings.Contains(p.Why+d.Why, bad) {
			t.Fatalf("reason shows raw text %q: %q %q", bad, p.Why, d.Why)
		}
	}
}

type pricedBM struct {
	BareMetal
	profile, licence Price
}

func (p pricedBM) BareMetalProfilePrice(context.Context, string) Price         { return p.profile }
func (p pricedBM) BareMetalLicencePrice(context.Context, string, string) Price { return p.licence }

func TestBareMetalHourlyKeepsTheReasonOfAnUnknownLicencePrice(t *testing.T) {
	h := BareMetalHourly(context.Background(), pricedBM{profile: Price{USDPerHour: 2, Known: true}, licence: Price{Why: "the catalog lists no price for the rhelOS licence in eu-de"}}, "mx3", "rhel")
	if h.Known || h.Why != "the catalog lists no price for the rhelOS licence in eu-de" {
		t.Fatalf("%+v", h)
	}
}

func TestAnUnknownPriceWithNoReasonStillHasOne(t *testing.T) {
	if got := (Price{}).Reason(); got != "the catalog lists no price for this profile" {
		t.Fatalf("%q", got)
	}
	if got := (Price{Why: "x"}).Reason(); got != "x" {
		t.Fatalf("%q", got)
	}
}

func TestGetBareMetalThatDoesNotExistIsErrBareMetalNotFound(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-gone", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 404, map[string]any{"errors": []any{map[string]any{"code": "not_found", "message": "gone"}}})
	})
	a.handle("/v1/bare_metal_servers/bm-bad", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 500, map[string]any{"errors": []any{map[string]any{"code": "internal_error", "message": "oops"}}})
	})
	if _, err := c.GetBareMetal(context.Background(), "bm-gone"); !errors.Is(err, ErrBareMetalNotFound) {
		t.Fatalf("a 404 is %v", err)
	}
	if _, err := c.GetBareMetal(context.Background(), "bm-bad"); err == nil || errors.Is(err, ErrBareMetalNotFound) {
		t.Fatalf("a server error is %v", err)
	}
}

func TestToBareMetalServerReadsTheResourceGroupName(t *testing.T) {
	a, c := newBMAPI(t)
	a.handle("/v1/bare_metal_servers/bm-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"id": "bm-1", "name": "v2v-bm", "status": "stopped", "resource_group": map[string]any{"id": "rg-id", "name": "vsphere-2-vpc-rg"}})
	})
	got, err := c.GetBareMetal(context.Background(), "bm-1")
	if err != nil || got.ResourceGroup != "vsphere-2-vpc-rg" {
		t.Fatalf("%+v %v", got, err)
	}
}

// fakeResolver answers FindBareMetal and GetBareMetal from a list.
type fakeResolver struct {
	BareMetal
	servers []BareMetalServer
	getErr  error
}

func (f fakeResolver) FindBareMetal(_ context.Context, name string) (string, bool, error) {
	for _, s := range f.servers {
		if s.Name == name {
			return s.ID, true, nil
		}
	}
	return "", false, nil
}

func (f fakeResolver) GetBareMetal(_ context.Context, id string) (BareMetalServer, error) {
	if f.getErr != nil {
		return BareMetalServer{}, f.getErr
	}
	for _, s := range f.servers {
		if s.ID == id {
			return s, nil
		}
	}
	return BareMetalServer{}, ErrBareMetalNotFound
}

func TestResolveBareMetalFindsAServerByNameThenById(t *testing.T) {
	f := fakeResolver{servers: []BareMetalServer{{ID: "bm-1", Name: "v2v-bm", Status: "stopped"}}}
	for _, ref := range []string{"v2v-bm", "bm-1"} {
		s, ok, err := ResolveBareMetal(context.Background(), f, ref)
		if err != nil || !ok || s.ID != "bm-1" {
			t.Errorf("%s: %+v %v %v", ref, s, ok, err)
		}
	}
	if _, ok, err := ResolveBareMetal(context.Background(), f, "nothing"); err != nil || ok {
		t.Errorf("a server that is not there: %v %v", ok, err)
	}
	boom := errors.New("network down")
	if _, ok, err := ResolveBareMetal(context.Background(), fakeResolver{getErr: boom}, "bm-1"); !errors.Is(err, boom) || ok {
		t.Errorf("another failure is not 'not found': %v %v", ok, err)
	}
}
