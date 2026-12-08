package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func goodOCPVPlan() Plan {
	return Plan{
		Version: 1,
		Kind:    SourceOCPV,
		VM:      Source{Name: "web01", NICs: []NIC{{Key: 0, Label: "default", MAC: "02:ab:cd:00:00:01", Carried: true}}},
		OCPV:    &OCPV{Namespace: "v2v-b17", VM: "web01", StopSource: true},
		Guest:   Guest{Family: "linux", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"},
		Target: Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn", IP: "10.1.0.20",
			Name: "web01", Profile: "bx3d-2x10", StockImage: "ibm-ubuntu-24-04-5-minimal-amd64-2"},
		Worker: Worker{Profile: "bx2-4x16", Image: "ibm-ubuntu-24-04-5-minimal-amd64-2", BootGB: 50},
		Disks: []Disk{
			{Name: "rootdisk", SizeBytes: 40 * gib, Role: RoleBoot, CapacityGB: 40, VolumeProfile: "general-purpose"},
			{Name: "data", SizeBytes: 20 * gib, Role: RoleData, CapacityGB: 20, VolumeProfile: "general-purpose"},
		},
		Mode: ModeCold,
	}
}

func TestOCPVPlanChecks(t *testing.T) {
	if errs := goodOCPVPlan().Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("a good OpenShift Virtualization plan was refused: %v", errs)
	}
	for name, tc := range map[string]struct {
		edit func(*Plan)
		code string
	}{
		"no block":          {func(p *Plan) { p.OCPV = nil }, "plan-no-ocpv"},
		"no vm":             {func(p *Plan) { p.OCPV.VM = "" }, "plan-no-ocpv"},
		"no namespace":      {func(p *Plan) { p.OCPV.Namespace = "" }, "plan-no-ocpv"},
		"namespace not dns": {func(p *Plan) { p.OCPV.Namespace = "../kube-system" }, "plan-no-ocpv"},
		"vm not dns":        {func(p *Plan) { p.OCPV.VM = "Web01" }, "plan-no-ocpv"},
		"warm":              {func(p *Plan) { p.Mode = ModeWarm }, "plan-ocpv-cold-only"},
		"names a vm":        {func(p *Plan) { p.VM.MoRef = "vm-9" }, "plan-ocpv-names-vm"},
		"names a backup":    {func(p *Plan) { p.Backup = &Backup{} }, "plan-ocpv-names-other-source"},
		"names an ova":      {func(p *Plan) { p.OVA = &OVA{URL: "https://x/a.ova"} }, "plan-ocpv-names-other-source"},
		"names hyperv":      {func(p *Plan) { p.HyperV = &HyperV{VM: "x"} }, "plan-ocpv-names-other-source"},
		"no ip":             {func(p *Plan) { p.Target.IP = "" }, "plan-ocpv-needs-ip"},
		"efi gen2":          {func(p *Plan) { p.Target.Profile = "bx2-2x8" }, "plan-efi-needs-gen3"},
		"no boot":           {func(p *Plan) { p.Disks[0].Role = RoleData }, "boot-disk-count"},
	} {
		p := goodOCPVPlan()
		tc.edit(&p)
		found := false
		for _, e := range p.Check("10.1.0.0/24") {
			found = found || help.CodeOf(e) == tc.code
		}
		if !found {
			t.Errorf("%s: want %s, got %v", name, tc.code, ovaCodes(p.Check("10.1.0.0/24")))
		}
	}
}

func TestOCPVPlanRefusesMoreThanTwelveDataDisks(t *testing.T) {
	p := goodOCPVPlan()
	for i := 0; i < 13; i++ {
		p.Disks = append(p.Disks, Disk{Name: "d", SizeBytes: gib, Role: RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"})
	}
	found := false
	for _, e := range p.Check("10.1.0.0/24") {
		found = found || help.CodeOf(e) == "plan-data-disks-over-12"
	}
	if !found {
		t.Fatal("13 data disks were not refused")
	}
}

func TestOCPVPlanWarnsTheAddressIsOnlyReservedAndThatItStopsTheSource(t *testing.T) {
	var codes []string
	for _, w := range goodOCPVPlan().Warnings() {
		codes = append(codes, w.Code)
	}
	for _, want := range []string{"plan-ocpv-address-unchecked", "plan-ocpv-stops-source", "plan-mac-changes"} {
		if !contains(codes, want) {
			t.Errorf("no %s in %v", want, codes)
		}
	}
	p := goodOCPVPlan()
	p.OCPV.StopSource = false
	for _, w := range p.Warnings() {
		if w.Code == "plan-ocpv-stops-source" {
			t.Error("a plan that does not stop the source warns that it does")
		}
	}
}

func TestOCPVPlanRoundTripsThroughYAML(t *testing.T) {
	b, err := Marshal(goodOCPVPlan())
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "source: ocpv") || !strings.Contains(text, "stopSource: true") || !strings.Contains(text, "namespace: v2v-b17") {
		t.Fatalf("%s", text)
	}
	back, err := Parse(b)
	if err != nil || back.OCPV == nil || back.OCPV.VM != "web01" || back.OCPV.Namespace != "v2v-b17" || !back.OCPV.StopSource || back.SourceKind() != SourceOCPV {
		t.Fatalf("%v %+v", err, back.OCPV)
	}
}
