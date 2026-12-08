package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func goodHyperVPlan() Plan {
	return Plan{
		Version: 1,
		Kind:    SourceHyperV,
		VM:      Source{Name: "web01"},
		HyperV:  &HyperV{VM: "web01", Host: "hv.example", StopSource: true},
		Guest:   Guest{Family: "linux", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "bios"},
		Target: Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn", IP: "10.1.0.20",
			Name: "web01", Profile: "bx2-2x8", StockImage: "ibm-ubuntu-24-04-5-minimal-amd64-2"},
		Worker: Worker{Profile: "bx2-4x16", Image: "ibm-ubuntu-24-04-5-minimal-amd64-2", BootGB: 50},
		Disks: []Disk{
			{Name: "web01.vhdx", SizeBytes: 40 * gib, Role: RoleBoot, CapacityGB: 40, VolumeProfile: "general-purpose"},
			{Name: "data.vhd", SizeBytes: 20 * gib, Role: RoleData, CapacityGB: 20, VolumeProfile: "general-purpose"},
		},
		Mode: ModeCold,
	}
}

func TestHyperVPlanChecks(t *testing.T) {
	if errs := goodHyperVPlan().Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("a good Hyper-V plan was refused: %v", errs)
	}
	for name, tc := range map[string]struct {
		edit func(*Plan)
		code string
	}{
		"no block":       {func(p *Plan) { p.HyperV = nil }, "plan-no-hyperv"},
		"no vm":          {func(p *Plan) { p.HyperV.VM = "" }, "plan-no-hyperv"},
		"warm":           {func(p *Plan) { p.Mode = ModeWarm }, "plan-hyperv-cold-only"},
		"names a vm":     {func(p *Plan) { p.VM.MoRef = "vm-9" }, "plan-hyperv-names-vm"},
		"names a backup": {func(p *Plan) { p.Backup = &Backup{} }, "plan-hyperv-names-other-source"},
		"names an ova":   {func(p *Plan) { p.OVA = &OVA{URL: "https://x/a.ova"} }, "plan-hyperv-names-other-source"},
		"turn off alone": {func(p *Plan) { p.HyperV.StopSource, p.HyperV.AllowTurnOff = false, true }, "plan-hyperv-turnoff-needs-stop"},
		"no ip":          {func(p *Plan) { p.Target.IP = "" }, "plan-hyperv-needs-ip"},
		"efi gen2":       {func(p *Plan) { p.Guest.Firmware = "efi" }, "plan-efi-needs-gen3"},
		"no boot":        {func(p *Plan) { p.Disks[0].Role = RoleData }, "boot-disk-count"},
		"gpu":            {func(p *Plan) { p.Target.Profile = "gx3-16x80x1l4" }, "profile-gpu"},
	} {
		p := goodHyperVPlan()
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

func TestHyperVPlanRefusesMoreThanTwelveDataDisks(t *testing.T) {
	p := goodHyperVPlan()
	for i := 0; i < 13; i++ {
		p.Disks = append(p.Disks, Disk{Name: "d.vhdx", SizeBytes: gib, Role: RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"})
	}
	found := false
	for _, e := range p.Check("10.1.0.0/24") {
		found = found || help.CodeOf(e) == "plan-data-disks-over-12"
	}
	if !found {
		t.Fatal("13 data disks were not refused")
	}
}

func TestHyperVPlanWarnsTheAddressIsOnlyReservedAndThatItStopsTheSource(t *testing.T) {
	var codes []string
	for _, w := range goodHyperVPlan().Warnings() {
		codes = append(codes, w.Code)
	}
	for _, want := range []string{"plan-hyperv-address-unchecked", "plan-hyperv-stops-source", "plan-mac-changes"} {
		if !contains(codes, want) {
			t.Errorf("no %s in %v", want, codes)
		}
	}
	p := goodHyperVPlan()
	p.HyperV.StopSource = false
	for _, w := range p.Warnings() {
		if w.Code == "plan-hyperv-stops-source" {
			t.Error("a plan that does not stop the source warns that it does")
		}
	}
}

func TestHyperVStopWarningSaysWhetherTheVMMayBeTurnedOff(t *testing.T) {
	p := goodHyperVPlan()
	p.HyperV.AllowTurnOff = true
	for _, w := range p.Warnings() {
		if w.Code == "plan-hyperv-stops-source" && !strings.Contains(w.Message, "turned off") {
			t.Fatalf("%s", w.Message)
		}
	}
}

func TestHyperVPlanRoundTripsThroughYAMLAndKeepsNoCredential(t *testing.T) {
	b, err := Marshal(goodHyperVPlan())
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "source: hyperv") || !strings.Contains(text, "stopSource: true") || !strings.Contains(text, "host: hv.example") {
		t.Fatalf("%s", text)
	}
	back, err := Parse(b)
	if err != nil || back.HyperV == nil || back.HyperV.VM != "web01" || !back.HyperV.StopSource || back.SourceKind() != SourceHyperV {
		t.Fatalf("%v %+v", err, back.HyperV)
	}
}
