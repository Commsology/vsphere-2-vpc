package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// bmLister is a lister whose client also has the bare metal calls.
type bmLister struct {
	fakeLister
	profiles []vpc.BareMetalProfile
	capacity map[string][]string
	prices   map[string]vpc.Price
	capErr   error
}

func (b *bmLister) BareMetalProfiles(context.Context) ([]vpc.BareMetalProfile, error) {
	return b.profiles, b.err
}
func (b *bmLister) BareMetalCapacity(_ context.Context, zone string) ([]string, error) {
	return b.capacity[zone], b.capErr
}
func (b *bmLister) BareMetalProfilePrice(_ context.Context, p string) vpc.Price { return b.prices[p] }

func newBMLister() *bmLister {
	return &bmLister{
		profiles: []vpc.BareMetalProfile{
			{Name: "bx2-metal-96x384", Family: "balanced", Cores: 96, MemoryGB: 384, Boot: vpc.BareMetalDrives{Count: 2, SizeGB: 480, Interface: "sata"}},
			{Name: "mx3d-metal-16x128", Family: "memory", Cores: 16, MemoryGB: 128, Boot: vpc.BareMetalDrives{Count: 2, SizeGB: 480, Interface: "sata"},
				Secondary: []vpc.BareMetalDrives{{Count: 2, SizeGB: 7680, Interface: "nvme"}}},
		},
		capacity:   map[string][]string{"eu-de-2": {"mx3d-metal-16x128"}, "eu-de-3": {"mx3d-metal-16x128", "bx2-metal-96x384"}},
		fakeLister: fakeLister{region: "eu-de"},
		prices: map[string]vpc.Price{
			"mx3d-metal-16x128": {USDPerHour: 2.5, Known: true},
			"bx2-metal-96x384":  {Why: "the catalog has no price for it in eu-de"},
		},
	}
}

type bmProfile struct {
	Name      string                      `json:"name"`
	Cores     int                         `json:"cores"`
	MemoryGB  int                         `json:"memoryGB"`
	Boot      struct{ Count, SizeGB int } `json:"boot"`
	Secondary []struct {
		Count     int    `json:"count"`
		SizeGB    int    `json:"sizeGB"`
		Interface string `json:"interface"`
	} `json:"secondary"`
	CapacityZones []string `json:"capacityZones"`
	InZone        *bool    `json:"capacityInZone"`
	PriceKnown    bool     `json:"priceKnown"`
	PriceWhy      string   `json:"priceWhy"`
	USDPerHour    *float64 `json:"usdPerHour"`
	USDPerDay     *float64 `json:"usdPerDay"`
}

func TestBareMetalProfilesListCapacityAndPrice(t *testing.T) {
	e := newEnv(t, 0)
	f := newBMLister()
	e.deps.VPC = func(string) (VPCLister, error) { return f, nil }
	e.h = New(e.deps)
	rec := get(e.h, "/vpc/bare-metal-profiles?region=eu-de&zone=eu-de-2")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode[[]bmProfile](t, rec)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	big, small := got[0], got[1]
	if small.Name != "mx3d-metal-16x128" || small.Cores != 16 || small.MemoryGB != 128 || len(small.Secondary) != 1 || small.Secondary[0].SizeGB != 7680 || small.Secondary[0].Interface != "nvme" {
		t.Errorf("%+v", small)
	}
	if small.InZone == nil || !*small.InZone || strings.Join(small.CapacityZones, ",") != "eu-de-2,eu-de-3" {
		t.Errorf("capacity %+v", small)
	}
	if !small.PriceKnown || small.USDPerHour == nil || *small.USDPerHour != 2.5 || *small.USDPerDay != 60 {
		t.Errorf("price %+v", small)
	}
	if big.InZone == nil || *big.InZone || strings.Join(big.CapacityZones, ",") != "eu-de-3" {
		t.Errorf("capacity %+v", big)
	}
	if big.PriceKnown || big.USDPerHour != nil || big.USDPerDay != nil || big.PriceWhy == "" {
		t.Errorf("unknown price %+v", big)
	}
}

func TestBareMetalProfilesWithoutAZoneLeaveOutCapacityInZone(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.VPC = func(string) (VPCLister, error) { return newBMLister(), nil }
	e.h = New(e.deps)
	got := decode[[]bmProfile](t, get(e.h, "/vpc/bare-metal-profiles?region=eu-de"))
	if got[1].InZone != nil || len(got[1].CapacityZones) == 0 {
		t.Errorf("%+v", got[1])
	}
}

func TestBareMetalProfilesNeedARegionAndABareMetalClient(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{})
	rec := get(e.h, "/vpc/bare-metal-profiles?region=eu-de")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "bm-not-available")
	if rec := get(e.h, "/vpc/bare-metal-profiles?region=x"); rec.Code != http.StatusBadRequest {
		t.Errorf("%d", rec.Code)
	}
}

func TestBareMetalProfilesFailureIs502AndHidesSecrets(t *testing.T) {
	e := newEnv(t, 0)
	f := newBMLister()
	f.err = errors.New("refused with key " + secretKey)
	e.deps.VPC = func(string) (VPCLister, error) { return f, nil }
	e.h = New(e.deps)
	rec := get(e.h, "/vpc/bare-metal-profiles?region=eu-de")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), secretKey) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
