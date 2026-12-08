// Copied from veeam-vpc-restore@14e0e58 internal/vpc/volume_test.go; changed: none.

package vpc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
)

// volumeAPI is a fake VPC that holds one volume and records each PATCH body.
type volumeAPI struct {
	mu      sync.Mutex
	vol     map[string]any
	patches []map[string]any
	getsTil int // reads that still show "updating"
}

func newVolumeAPI(t *testing.T) (*volumeAPI, *SDKClient) {
	t.Helper()
	f := &volumeAPI{vol: map[string]any{"id": "vol-1", "name": "v", "status": "available", "capacity": 100, "iops": 3000, "bandwidth": 393,
		"profile": map[string]any{"name": "general-purpose"}, "volume_attachments": []any{}}}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/volumes/vol-1", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			json.Unmarshal(b, &m)
			f.patches = append(f.patches, m)
			f.vol["status"] = "updating"
			f.getsTil = 2
		} else if f.getsTil > 0 {
			f.getsTil--
			if f.getsTil == 0 {
				f.vol["status"] = "available"
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(f.vol)
	})
	mux.HandleFunc("/v1/instance/profiles/bx2-4x16", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"name":"bx2-4x16","family":"balanced","bandwidth":{"type":"fixed","value":8000}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.PollInterval = time.Millisecond
	return f, c
}

func TestVolumeProtoCarriesIOPSAndBandwidthOnlyWhenSet(t *testing.T) {
	p := volumeProto(VolumeSpec{Name: "a", CapacityGB: 100, Profile: "sdp", IOPS: 30000, BandwidthMbps: 8192})
	if p.Iops == nil || *p.Iops != 30000 || p.Bandwidth == nil || *p.Bandwidth != 8192 {
		t.Fatalf("sdp proto: iops %v bandwidth %v", p.Iops, p.Bandwidth)
	}
	p = volumeProto(VolumeSpec{Name: "a", CapacityGB: 100, Profile: "10iops-tier"})
	if p.Iops != nil || p.Bandwidth != nil {
		t.Fatalf("tiered proto must not set iops or bandwidth: %v %v", p.Iops, p.Bandwidth)
	}
}

func TestSetVolumeProfileSendsOnlyTheProfile(t *testing.T) {
	f, c := newVolumeAPI(t)
	if err := c.SetVolumeProfile(context.Background(), "vol-1", "general-purpose"); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 1 || len(f.patches[0]) != 1 {
		t.Fatalf("patches %v", f.patches)
	}
	if pr, _ := f.patches[0]["profile"].(map[string]any); pr["name"] != "general-purpose" {
		t.Fatalf("patch %v", f.patches[0])
	}
}

func TestSetVolumeIOPSAndBandwidthAreSeparateRequests(t *testing.T) {
	f, c := newVolumeAPI(t)
	ctx := context.Background()
	if err := c.SetVolumeIOPS(ctx, "vol-1", 3000); err != nil {
		t.Fatal(err)
	}
	if err := c.SetVolumeBandwidth(ctx, "vol-1", 1000); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 2 || f.patches[0]["iops"] != float64(3000) || len(f.patches[0]) != 1 || f.patches[1]["bandwidth"] != float64(1000) || len(f.patches[1]) != 1 {
		t.Fatalf("patches %v", f.patches)
	}
}

func TestGetVolumeAndWaitVolumeAvailable(t *testing.T) {
	_, c := newVolumeAPI(t)
	ctx := context.Background()
	if err := c.SetVolumeProfile(ctx, "vol-1", "10iops-tier"); err != nil {
		t.Fatal(err)
	}
	st, err := c.GetVolume(ctx, "vol-1")
	if err != nil || st.Status != "updating" && st.Status != "available" {
		t.Fatalf("state %+v %v", st, err)
	}
	if err := c.WaitVolumeAvailable(ctx, "vol-1", time.Second); err != nil {
		t.Fatal(err)
	}
	st, _ = c.GetVolume(ctx, "vol-1")
	if st.Status != "available" || st.IOPS != 3000 || st.BandwidthMbps != 393 || st.Profile != "general-purpose" {
		t.Fatalf("state %+v", st)
	}
}

func TestWaitVolumeAvailableTimesOutNamingTheVolume(t *testing.T) {
	f, c := newVolumeAPI(t)
	f.vol["status"] = "updating"
	f.getsTil = 1000
	err := c.WaitVolumeAvailable(context.Background(), "vol-1", 20*time.Millisecond)
	var te *TimeoutError
	if err == nil || !asTimeout(err, &te) || te.What != "volume vol-1 to be available" {
		t.Fatalf("err %v", err)
	}
}

func TestInstanceProfileBandwidth(t *testing.T) {
	_, c := newVolumeAPI(t)
	n, err := c.InstanceProfileBandwidth(context.Background(), "bx2-4x16")
	if err != nil || n != 8000 {
		t.Fatalf("bandwidth %d %v", n, err)
	}
}

func asTimeout(err error, te **TimeoutError) bool {
	t, ok := err.(*TimeoutError)
	*te = t
	return ok
}

func TestCreateWorkerSendsTheVolumeBandwidthShare(t *testing.T) {
	var body map[string]any
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"vpcs": []map[string]any{{"id": "vpc-1", "name": "lab-vpc", "resource_group": map[string]any{"id": "rg-1", "name": "rg"}}}})
	})
	mux.HandleFunc("/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"subnets": []map[string]any{{"id": "sn-1", "name": "workers", "zone": map[string]any{"name": "eu-de-3"}}}})
	})
	mux.HandleFunc("/v1/instances", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = nil
		json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{"id": "i-1", "name": "w", "status": "pending"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	spec := WorkerSpec{Name: "w", Image: "r010-3cea058f-0bfb-49b4-b2a2-881ed5881993", Profile: "bx2-4x16", KeyID: "k", BootGB: 50,
		Placement: Placement{Zone: "eu-de-3", ResourceGroup: "rg", VPC: "lab-vpc", Subnet: "workers"}, TotalVolumeBandwidthMbps: 6000}
	if _, err := c.CreateWorker(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if body["total_volume_bandwidth"] != float64(6000) {
		t.Fatalf("body %v", body)
	}
	spec.TotalVolumeBandwidthMbps = 0
	if _, err := c.CreateWorker(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, set := body["total_volume_bandwidth"]; set {
		t.Fatalf("a worker with no share asked for must not send one: %v", body)
	}
}

func TestExpandVolumeSendsOnlyTheCapacityAndGetVolumeReportsIt(t *testing.T) {
	f, c := newVolumeAPI(t)
	ctx := context.Background()
	if err := c.ExpandVolume(ctx, "vol-1", 150); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 1 || len(f.patches[0]) != 1 || f.patches[0]["capacity"] != float64(150) {
		t.Fatalf("patches %v", f.patches)
	}
	st, err := c.GetVolume(ctx, "vol-1")
	if err != nil || st.CapacityGB != 100 {
		t.Fatalf("GetVolume must report the capacity VPC holds (100 in this fake): %+v %v", st, err)
	}
}

func TestCreateWorkerWithScratchGBAddsADataVolumeThatIsDeletedWithTheWorker(t *testing.T) {
	var body map[string]any
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"vpcs": []map[string]any{{"id": "vpc-1", "name": "lab-vpc", "resource_group": map[string]any{"id": "rg-1", "name": "rg"}}}})
	})
	mux.HandleFunc("/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"subnets": []map[string]any{{"id": "sn-1", "name": "workers", "zone": map[string]any{"name": "eu-de-3"}}}})
	})
	mux.HandleFunc("/v1/instances", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = nil
		json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{"id": "i-1", "name": "w", "status": "pending"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	spec := WorkerSpec{Name: "w", Image: "r010-3cea058f-0bfb-49b4-b2a2-881ed5881993", Profile: "bx2-4x16", KeyID: "k", BootGB: 50, ScratchGB: 200,
		Placement: Placement{Zone: "eu-de-3", ResourceGroup: "rg", VPC: "lab-vpc", Subnet: "workers"}}
	if _, err := c.CreateWorker(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	atts, _ := body["volume_attachments"].([]any)
	if len(atts) != 1 {
		t.Fatalf("body %v", body)
	}
	att := atts[0].(map[string]any)
	vol := att["volume"].(map[string]any)
	if att["delete_volume_on_instance_delete"] != true || vol["capacity"] != float64(200) || vol["name"] != "w-scratch" ||
		vol["profile"].(map[string]any)["name"] != "general-purpose" {
		t.Fatalf("attachment %v", att)
	}
	spec.ScratchGB = 0
	if _, err := c.CreateWorker(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, set := body["volume_attachments"]; set {
		t.Fatalf("a worker with no scratch asked for must not send a volume: %v", body)
	}
}
