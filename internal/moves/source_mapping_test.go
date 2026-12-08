package moves

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// netVCenter is a named vCenter whose VM has the network cards of twoNICs.
type netVCenter struct{ namedVCenter }

func (f *netVCenter) Describe(ctx context.Context, moref string) (source.VMInfo, error) {
	info, err := f.namedVCenter.Describe(ctx, moref)
	info.NICs = twoNICs
	return info, err
}

func sourceMappingDeps(t *testing.T, m mapping.Mapping) (*several, Deps, *[]string) {
	t.Helper()
	s := newSeveral(t)
	s.vpc.regionSubnets = []vpc.Subnet{
		{ID: "sn-1", Name: "v2v-sn", VPC: "v2v-vpc"},
		{ID: "sn-paris", Name: "v2v-paris-sn", VPC: "v2v-vpc"},
		{ID: "sn-plan", Name: "v2v-plan-sn", VPC: "v2v-vpc"},
	}
	if err := mapping.NewStore(s.dir).Save(m); err != nil {
		t.Fatal(err)
	}
	d := s.deps()
	d.NewSource = func(_ context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
		return &netVCenter{namedVCenter{url: cfg.URL}}, nil
	}
	var logged []string
	d.Log = func(line string) { logged = append(logged, line) }
	return s, d, &logged
}

func parisMapping() mapping.Mapping {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "sdp", "ds2": "sdp"}
	m.Sources = map[string]mapping.Tables{"paris-vc": {
		Networks:   map[string]string{"VM Network": "v2v-paris-sn"},
		Datastores: map[string]string{"ds2": "5iops-tier"},
	}}
	return m
}

func TestAVMFromParisTakesTheSourcesNetworkAndDatastoreAndOneFromLondonTakesTheSharedOnes(t *testing.T) {
	s, d, _ := sourceMappingDeps(t, parisMapping())
	req := mappedRequest()
	req.SourceName = "paris-vc"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if s.vpc.lookedUp != "sn-paris" || p.Disks[1].VolumeProfile != "5iops-tier" || p.Disks[0].VolumeProfile != "sdp" {
		t.Fatalf("paris: subnet looked up %q, disks %+v", s.vpc.lookedUp, p.Disks)
	}
	if p.Target.ResourceGroup != "mapped-rg" || len(p.Target.Tags) != 1 || p.Target.Tags[0] != "project:mapped" {
		t.Fatalf("resource group and tags stay shared: %+v", p.Target)
	}
	req.SourceName = "london-vc"
	if p, _, err = d.Propose(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if s.vpc.lookedUp != "sn-1" || p.Disks[1].VolumeProfile != "sdp" {
		t.Fatalf("london: subnet looked up %q, disks %+v", s.vpc.lookedUp, p.Disks)
	}
	req.SourceName = ""
	if _, _, err = d.Propose(context.Background(), req); err != nil || s.vpc.lookedUp != "sn-1" {
		t.Fatalf("the default source: subnet %q, err %v", s.vpc.lookedUp, err)
	}
}

func TestAPlanValueBeatsTheSourcesBlockAndTheSharedTable(t *testing.T) {
	s, d, _ := sourceMappingDeps(t, parisMapping())
	req := mappedRequest()
	req.SourceName, req.Subnet = "paris-vc", "v2v-plan-sn"
	if _, _, err := d.Propose(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if s.vpc.lookedUp != "sn-plan" {
		t.Fatalf("subnet looked up %q, want the request's", s.vpc.lookedUp)
	}
}

func TestAMappingWithNoSourcesBlockGivesTheSameProposalForEverySource(t *testing.T) {
	m := parisMapping()
	m.Sources = nil
	s, d, logged := sourceMappingDeps(t, m)
	req := mappedRequest()
	req.SourceName = "paris-vc"
	if _, _, err := d.Propose(context.Background(), req); err != nil || s.vpc.lookedUp != "sn-1" || len(*logged) != 0 {
		t.Fatalf("subnet %q, err %v, log %v", s.vpc.lookedUp, err, *logged)
	}
}

func TestABlockForARemovedSourceIsIgnoredWithAWarningInTheLog(t *testing.T) {
	m := parisMapping()
	m.Sources["rome-vc"] = mapping.Tables{Networks: map[string]string{"VM Network": "v2v-paris-sn"}}
	s, d, logged := sourceMappingDeps(t, m)
	req := mappedRequest()
	req.SourceName = "london-vc"
	if _, _, err := d.Propose(context.Background(), req); err != nil || s.vpc.lookedUp != "sn-1" {
		t.Fatalf("subnet %q, err %v", s.vpc.lookedUp, err)
	}
	if len(*logged) != 1 || !strings.Contains((*logged)[0], "rome-vc") || !strings.Contains((*logged)[0], "lab") {
		t.Fatalf("log = %q", *logged)
	}
	if strings.Contains((*logged)[0], "paris-vc") {
		t.Fatalf("the warning names a source that is still configured: %q", *logged)
	}
}

func TestCheckMappingSourcesRefusesASourceNotConfiguredAndNamesIt(t *testing.T) {
	_, d, _ := sourceMappingDeps(t, parisMapping())
	if err := d.CheckMappingSources(parisMapping()); err != nil {
		t.Fatal(err)
	}
	m := parisMapping()
	m.Sources["rome-vc"] = mapping.Tables{}
	err := d.CheckMappingSources(m)
	if help.CodeOf(err) != "mapping-source-unknown" || !strings.Contains(err.Error(), "rome-vc") {
		t.Fatalf("err = %v", err)
	}
	m.Sources = nil
	if err := (Deps{}).CheckMappingSources(m); err != nil {
		t.Fatalf("a mapping with no block needs no source: %v", err)
	}
}
