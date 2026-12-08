package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// bareMetalLister is the bare metal calls of a region's client, which the profile list needs beyond VPCLister.
type bareMetalLister interface {
	BareMetalProfiles(ctx context.Context) ([]vpc.BareMetalProfile, error)
	BareMetalCapacity(ctx context.Context, zone string) ([]string, error)
	BareMetalProfilePrice(ctx context.Context, profile string) vpc.Price
}

// driveGroup is a group of drives of one size on a bare metal profile.
type driveGroup struct {
	Count     int    `json:"count"`
	SizeGB    int    `json:"sizeGB"`
	Interface string `json:"interface,omitempty"`
}

// bareMetalProfile is a bare metal profile as the plan page offers it: what it has, where it has capacity now, and
// what an hour and a day of it cost. A price the catalog does not give is left out, with the reason.
type bareMetalProfile struct {
	Name      string       `json:"name"`
	Family    string       `json:"family,omitempty"`
	Cores     int          `json:"cores"`
	MemoryGB  int          `json:"memoryGB"`
	Boot      driveGroup   `json:"boot"`
	Secondary []driveGroup `json:"secondary"`
	// CapacityZones are the zones of the region that have capacity for the profile now.
	CapacityZones []string `json:"capacityZones"`
	// CapacityInZone is whether the zone in the query has capacity; left out when the call names no zone.
	CapacityInZone *bool    `json:"capacityInZone,omitempty"`
	PriceKnown     bool     `json:"priceKnown"`
	PriceWhy       string   `json:"priceWhy,omitempty"`
	USDPerHour     *float64 `json:"usdPerHour,omitempty"`
	USDPerDay      *float64 `json:"usdPerDay,omitempty"`
}

func groupOf(d vpc.BareMetalDrives) driveGroup {
	return driveGroup{Count: d.Count, SizeGB: d.SizeGB, Interface: d.Interface}
}

// vpcBareMetalProfiles lists the region's bare metal profiles with capacity and price (GET /vpc/bare-metal-profiles).
func (s *Server) vpcBareMetalProfiles(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lister(w, r)
	if !ok {
		return
	}
	bm, ok := l.(bareMetalLister)
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "bm-not-available", "plan a virtual server target, or tell v2vd's administrator")
		return
	}
	ctx := r.Context()
	profiles, err := bm.BareMetalProfiles(ctx)
	if err != nil {
		s.vpcFailed(w, err)
		return
	}
	zone := r.URL.Query().Get("zone")
	zones, err := l.Zones(ctx)
	if err != nil {
		s.vpcFailed(w, err)
		return
	}
	names := make([]string, 0, len(zones)+1)
	for _, z := range zones {
		names = append(names, z.Name)
	}
	if zone != "" && !slices.Contains(names, zone) {
		names = append(names, zone)
	}
	slices.Sort(names)
	have := map[string][]string{}
	for _, z := range names {
		list, err := bm.BareMetalCapacity(ctx, z)
		if err != nil {
			s.vpcFailed(w, err)
			return
		}
		have[z] = list
	}
	out := make([]bareMetalProfile, 0, len(profiles))
	for _, p := range profiles {
		item := bareMetalProfile{Name: p.Name, Family: p.Family, Cores: p.Cores, MemoryGB: p.MemoryGB, Boot: groupOf(p.Boot),
			Secondary: []driveGroup{}, CapacityZones: []string{}}
		for _, d := range p.Secondary {
			item.Secondary = append(item.Secondary, groupOf(d))
		}
		for _, z := range names {
			if slices.Contains(have[z], p.Name) {
				item.CapacityZones = append(item.CapacityZones, z)
			}
		}
		if zone != "" {
			in := slices.Contains(item.CapacityZones, zone)
			item.CapacityInZone = &in
		}
		price := bm.BareMetalProfilePrice(ctx, p.Name)
		if item.PriceKnown = price.Known; price.Known {
			hour, day := price.USDPerHour, price.USDPerHour*24
			item.USDPerHour, item.USDPerDay = &hour, &day
		} else {
			item.PriceWhy = price.Reason()
		}
		out = append(out, item)
	}
	s.writeJSON(w, http.StatusOK, out)
}
