package moves

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// nicSource is the fake vCenter source with chosen network cards.
type nicSource struct {
	*fakeSource
	nics []vsphere.NIC
}

func (n *nicSource) Describe(ctx context.Context, m string) (source.VMInfo, error) {
	info, err := n.fakeSource.Describe(ctx, m)
	info.NICs = n.nics
	return info, err
}

var twoNICs = []vsphere.NIC{
	{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:aa:00:01", IPs: []string{"10.9.0.5"}, Network: "Mgmt"},
	{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:aa:00:02", IPs: []string{"10.1.0.20"}, Network: "VM Network"},
}

func proposeMapped(t *testing.T, m *mapping.Mapping, req ProposeRequest) (plan.Plan, []help.Message, error) {
	t.Helper()
	h := newHarness(t)
	if m != nil {
		if err := mapping.NewStore(h.dir).Save(*m); err != nil {
			t.Fatal(err)
		}
	}
	d := h.deps()
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &nicSource{fakeSource: &fakeSource{}, nics: twoNICs}, nil
	}
	return d.Propose(context.Background(), req)
}

func mappedRequest() ProposeRequest {
	r := proposeRequest()
	r.Subnet, r.Mapping = "", "lab"
	return r
}

func labMapping() mapping.Mapping {
	return mapping.Mapping{Name: "lab", Networks: map[string]string{"VM Network": "v2v-sn"},
		Datastores:    map[string]string{"ds1": "sdp", "ds2": "5iops-tier"},
		ResourceGroup: "mapped-rg", Tags: []string{"project:mapped"}}
}

func hasWarning(w []help.Message, code string) bool {
	for _, m := range w {
		if m.Code == code {
			return true
		}
	}
	return false
}

func TestProposeTakesTheSubnetFromTheCarriedCardsNetwork(t *testing.T) {
	// the address 10.1.0.20 is on the second card, so its network, not the lowest card's, is looked up
	m := labMapping()
	p, _, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.Subnet != "v2v-sn" || p.Mapping != "lab" {
		t.Fatalf("target %+v mapping %q", p.Target, p.Mapping)
	}
}

func TestProposeTakesTheLowestCardsNetworkWithoutAnAddress(t *testing.T) {
	m := labMapping()
	m.Networks = map[string]string{"Mgmt": "v2v-sn"}
	req := mappedRequest()
	req.IP = ""
	if _, _, err := proposeMapped(t, &m, req); err != nil {
		t.Fatal(err)
	}
}

func TestProposeRequestSubnetBeatsTheMapping(t *testing.T) {
	m := labMapping()
	m.Networks = nil
	req := mappedRequest()
	req.Subnet = "sn-1"
	if _, _, err := proposeMapped(t, &m, req); err != nil {
		t.Fatalf("a subnet in the request needs no network in the mapping: %v", err)
	}
}

func TestProposeRefusesANetworkTheMappingLacks(t *testing.T) {
	m := labMapping()
	m.Networks = map[string]string{"Other": "v2v-sn"}
	_, _, err := proposeMapped(t, &m, mappedRequest())
	if help.CodeOf(err) != "mapping-network-missing" || !strings.Contains(err.Error(), "VM Network") || !strings.Contains(err.Error(), "lab") {
		t.Fatalf("err = %v", err)
	}
}

func TestProposeRefusesAMappingThatDoesNotExist(t *testing.T) {
	if _, _, err := proposeMapped(t, nil, mappedRequest()); help.CodeOf(err) != "mapping-not-found" {
		t.Fatalf("err = %v", err)
	}
}

func TestProposeTakesVolumeProfilesFromTheDatastores(t *testing.T) {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "sdp", "ds2": "sdp"}
	p, w, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Disks[0].VolumeProfile != "sdp" || p.Disks[1].VolumeProfile != "sdp" || p.Disks[1].CapacityGB != 21 {
		t.Fatalf("disks %+v", p.Disks)
	}
	if hasWarning(w, "mapping-datastore-missing") {
		t.Fatalf("warnings %v", w)
	}
}

func TestProposeKeepsTheMinimumSizeOfAMappedProfile(t *testing.T) {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "general-purpose", "ds2": "5iops-tier"}
	p, _, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if d := p.Disks[1]; d.VolumeProfile != "5iops-tier" || d.CapacityGB != 21 {
		t.Fatalf("data disk %+v", d)
	}
}

func TestProposeKeepsSDPForABootDiskOverTheMappedProfilesMaximum(t *testing.T) {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "general-purpose", "ds2": "general-purpose"}
	p, w, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Disks[0].CapacityGB != 300 || p.Disks[0].VolumeProfile != "sdp" || p.Disks[1].VolumeProfile != "general-purpose" {
		t.Fatalf("disks %+v", p.Disks)
	}
	if !hasWarning(w, "mapping-profile-not-used") {
		t.Fatalf("want a warning that the mapping's profile was not used: %v", w)
	}
}

func TestProposeWarnsOfADatastoreTheMappingLacks(t *testing.T) {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "sdp"}
	p, w, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Disks[1].VolumeProfile != "general-purpose" {
		t.Fatalf("an unmapped datastore keeps the default: %+v", p.Disks[1])
	}
	found := false
	for _, x := range w {
		if x.Code == "mapping-datastore-missing" && strings.Contains(x.Message, "ds2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings %v", w)
	}
}

func TestProposeTakesResourceGroupAndTagsFromTheMapping(t *testing.T) {
	m := labMapping()
	p, _, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.ResourceGroup != "mapped-rg" || len(p.Target.Tags) != 1 || p.Target.Tags[0] != "project:mapped" {
		t.Fatalf("target %+v", p.Target)
	}
}

func TestProposeRequestTagsBeatTheMappingsTags(t *testing.T) {
	m := labMapping()
	req := mappedRequest()
	req.Tags = []string{"owner:me"}
	p, _, err := proposeMapped(t, &m, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Target.Tags) != 1 || p.Target.Tags[0] != "owner:me" {
		t.Fatalf("tags %v", p.Target.Tags)
	}
}

func TestProposeWithoutAMappingRecordsNone(t *testing.T) {
	p, _, err := proposeMapped(t, nil, proposeRequest())
	if err != nil || p.Mapping != "" {
		t.Fatalf("%v %q", err, p.Mapping)
	}
	b, err := plan.Marshal(p)
	if err != nil || strings.Contains(string(b), "mapping:") {
		t.Fatalf("a plan with no mapping must not write the field: %s", b)
	}
}

func TestAPlanWrittenBeforeMappingsStillLoads(t *testing.T) {
	m := labMapping()
	p, _, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := plan.Marshal(p)
	if !strings.Contains(string(b), "mapping: lab") {
		t.Fatalf("plan file: %s", b)
	}
	old := strings.Replace(string(b), "mapping: lab\n", "", 1)
	got, err := plan.Parse([]byte(old))
	if err != nil || got.Mapping != "" {
		t.Fatalf("%v %q", err, got.Mapping)
	}
}

func TestProposeVeeamTakesOnlyResourceGroupAndTagsFromTheMapping(t *testing.T) {
	h := newVeeamHarness(t)
	m := labMapping()
	if err := mapping.NewStore(h.dir).Save(m); err != nil {
		t.Fatal(err)
	}
	req := veeamRequest()
	req.Mapping = "lab"
	p, _, err := h.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mapping != "lab" || p.Target.ResourceGroup != "mapped-rg" || len(p.Target.Tags) != 1 {
		t.Fatalf("plan %+v", p.Target)
	}
}

func TestProposeKeepsAMappedProfileWhenTheSizeIsRaised(t *testing.T) {
	m := labMapping()
	m.Datastores = map[string]string{"ds1": "sdp", "ds2": "5iops-tier"}
	h := newHarness(t)
	if err := mapping.NewStore(h.dir).Save(m); err != nil {
		t.Fatal(err)
	}
	h.vpc.minGB = map[string]int{"ibm-ubuntu-24-04-3-minimal-amd64-2": 400}
	d := h.deps()
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &nicSource{fakeSource: &fakeSource{}, nics: twoNICs}, nil
	}
	p, _, err := d.Propose(context.Background(), mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.Disks[0].CapacityGB != 400 || p.Disks[0].VolumeProfile != "sdp" {
		t.Fatalf("boot %+v", p.Disks[0])
	}
}

func TestKeepProfileKeepsAFittingProfileAndFallsBackToTheDefault(t *testing.T) {
	if got := keepProfile("5iops-tier", plan.RoleData, 10); got != "5iops-tier" {
		t.Fatalf("data: %s", got)
	}
	if got := keepProfile("general-purpose", plan.RoleBoot, 300); got != "sdp" {
		t.Fatalf("boot over 250: %s", got)
	}
	if got := keepProfile("5iops-tier", plan.RoleBoot, 100); got != "5iops-tier" {
		t.Fatalf("boot: %s", got)
	}
}

func TestProposeResolvesAMappedSubnetNameAndAcceptsAnID(t *testing.T) {
	const id = "02c7-1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	for _, value := range []string{"v2v-sn", id} {
		m := labMapping()
		m.Networks = map[string]string{"VM Network": value}
		h := newHarness(t)
		h.vpc.subnet.ID = id
		h.vpc.regionSubnets = []vpc.Subnet{{ID: id, Name: "v2v-sn", VPC: "v2v-vpc"}, {ID: "02c7-other", Name: "other", VPC: "v2v-vpc"}}
		if err := mapping.NewStore(h.dir).Save(m); err != nil {
			t.Fatal(err)
		}
		d := h.deps()
		d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
			return &nicSource{fakeSource: &fakeSource{}, nics: twoNICs}, nil
		}
		if p, _, err := d.Propose(context.Background(), mappedRequest()); err != nil || p.Target.Subnet != "v2v-sn" {
			t.Fatalf("%s: %v %+v", value, err, p.Target)
		}
	}
}

func TestProposeRefusesAMappedSubnetNameNoSubnetHasOrManyHave(t *testing.T) {
	for _, c := range []struct {
		name, code string
		subnets    []vpc.Subnet
		want       []string
	}{
		{"none", "mapping-subnet-not-found", []vpc.Subnet{{ID: "02c7-x", Name: "other", VPC: "a"}}, []string{"v2v-sn", "lab"}},
		{"many", "mapping-subnet-ambiguous", []vpc.Subnet{{ID: "02c7-x", Name: "v2v-sn", VPC: "vpc-a"}, {ID: "02c7-y", Name: "v2v-sn", VPC: "vpc-b"}}, []string{"v2v-sn", "lab", "vpc-a", "vpc-b"}},
	} {
		m := labMapping()
		m.Networks = map[string]string{"VM Network": "v2v-sn"}
		h := newHarness(t)
		h.vpc.regionSubnets = c.subnets
		if err := mapping.NewStore(h.dir).Save(m); err != nil {
			t.Fatal(err)
		}
		d := h.deps()
		d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
			return &nicSource{fakeSource: &fakeSource{}, nics: twoNICs}, nil
		}
		_, _, err := d.Propose(context.Background(), mappedRequest())
		if help.CodeOf(err) != c.code {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Fatalf("%s: %q missing from %v", c.name, w, err)
			}
		}
	}
}

func TestProposeTakesTheRequestSubnetAsANameOrAnID(t *testing.T) {
	const id = "02c7-1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	for _, value := range []string{"v2v-sn", id} {
		h := newHarness(t)
		h.vpc.subnet.ID = id
		h.vpc.regionSubnets = []vpc.Subnet{{ID: id, Name: "v2v-sn", VPC: "v2v-vpc"}, {ID: "02c7-other", Name: "other", VPC: "v2v-vpc"}}
		req := proposeRequest()
		req.Subnet = value
		if _, _, err := h.deps().Propose(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if h.vpc.lookedUp != id {
			t.Fatalf("%s: the subnet was looked up as %q", value, h.vpc.lookedUp)
		}
	}
}

func TestProposeRefusesARequestSubnetNameNoSubnetHasOrManyHave(t *testing.T) {
	for _, c := range []struct {
		name, code string
		subnets    []vpc.Subnet
		want       []string
	}{
		{"none", "subnet-not-found", []vpc.Subnet{{ID: "02c7-x", Name: "other", VPC: "a"}}, []string{"v2v-sn"}},
		{"many", "subnet-ambiguous", []vpc.Subnet{{ID: "02c7-x", Name: "v2v-sn", VPC: "vpc-a"}, {ID: "02c7-y", Name: "v2v-sn", VPC: "vpc-b"}}, []string{"v2v-sn", "vpc-a", "vpc-b"}},
	} {
		h := newHarness(t)
		h.vpc.regionSubnets = c.subnets
		req := proposeRequest()
		req.Subnet = "v2v-sn"
		_, _, err := h.deps().Propose(context.Background(), req)
		if help.CodeOf(err) != c.code {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Fatalf("%s: %q missing from %v", c.name, w, err)
			}
		}
	}
}

func TestProposeTakesSecurityGroupsAndSSHKeyFromTheMapping(t *testing.T) {
	m := labMapping()
	m.SecurityGroups, m.SSHKey = []string{"v2v-ssh"}, "v2v-key"
	p, _, err := proposeMapped(t, &m, mappedRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Target.SecurityGroups; len(got) != 1 || got[0] != "v2v-ssh" || p.Target.SSHKey != "v2v-key" {
		t.Fatalf("target %+v", p.Target)
	}
	if got := p.Worker.SecurityGroups; len(got) != 1 || got[0] != "v2v-ssh" {
		t.Fatalf("the worker takes the mapping's groups too: %+v", p.Worker)
	}
}

func TestProposeRequestGroupsAndKeyBeatTheMappings(t *testing.T) {
	m := labMapping()
	m.SecurityGroups, m.SSHKey = []string{"v2v-ssh"}, "v2v-key"
	req := mappedRequest()
	req.SecurityGroups, req.SSHKey = []string{"other"}, "other-key"
	p, _, err := proposeMapped(t, &m, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.SecurityGroups[0] != "other" || p.Worker.SecurityGroups[0] != "other" || p.Target.SSHKey != "other-key" || len(p.Target.SecurityGroups) != 1 {
		t.Fatalf("plan %+v %+v", p.Target, p.Worker)
	}
}

func TestProposeRequestWorkerGroupsBeatTheMappingsForTheWorkerOnly(t *testing.T) {
	m := labMapping()
	m.SecurityGroups = []string{"v2v-ssh"}
	req := mappedRequest()
	req.WorkerSecurityGroups = []string{"w"}
	p, _, err := proposeMapped(t, &m, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.SecurityGroups[0] != "v2v-ssh" || p.Worker.SecurityGroups[0] != "w" {
		t.Fatalf("plan %+v %+v", p.Target, p.Worker)
	}
}

func TestEveryPlanKindTakesSecurityGroupsAndKeyFromTheMapping(t *testing.T) {
	m := labMapping()
	m.SecurityGroups, m.SSHKey = []string{"v2v-ssh"}, "v2v-key"
	var p plan.Plan
	applyMappingTarget(&p, m, ProposeRequest{})
	if len(p.Target.SecurityGroups) != 1 || len(p.Worker.SecurityGroups) != 1 || p.Target.SSHKey != "v2v-key" {
		t.Fatalf("plan %+v %+v", p.Target, p.Worker)
	}
}
