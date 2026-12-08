package plan

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const subnetCIDR = "10.0.0.0/24"

func validPlan() Plan {
	return Plan{
		Version: 1,
		VM:      Source{VCenter: "vc.example", MoRef: "vm-42", Name: "web1", Folder: "v2v-run"},
		Guest:   Guest{Family: "linux", OS: "ubuntu", Firmware: "bios"},
		Target: Target{
			Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "vsphere-2-vpc-rg", VPC: "v2v-vpc", Subnet: "v2v-sn",
			IP: "10.0.0.10", Name: "web1", Profile: "bx3d-2x10", StockImage: "ubuntu-24",
		},
		Worker: Worker{Profile: "bx2-4x16", Image: "ubuntu-24", BootGB: 50},
		Disks: []Disk{
			{Key: 2000, Name: "disk0", SizeBytes: 20 << 30, Role: RoleBoot, CapacityGB: 20, VolumeProfile: "general-purpose", Datastore: "nfs1", DatastoreType: "nfs"},
		},
		Mode: ModeCold,
	}
}

func hasCode(errs []error, code string) bool {
	for _, e := range errs {
		if h, ok := e.(interface{ HelpCode() string }); ok && h.HelpCode() == code {
			return true
		}
	}
	return false
}

func TestCheckAcceptsValidPlan(t *testing.T) {
	if errs := validPlan().Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("valid plan refused: %v", errs)
	}
}

func TestCheckRefusesThirteenDataDisks(t *testing.T) {
	p := validPlan()
	for i := 0; i < 13; i++ {
		p.Disks = append(p.Disks, Disk{Key: int32(2001 + i), Name: fmt.Sprintf("d%d", i), SizeBytes: 10 << 30, Role: RoleData, CapacityGB: 10, VolumeProfile: "general-purpose", Datastore: "nfs1", DatastoreType: "nfs"})
	}
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-data-disks-over-12") {
		t.Fatalf("13 data disks not refused: %v", errs)
	}
	p.Disks = p.Disks[:13] // boot + 12 data
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("12 data disks refused: %v", errs)
	}
}

func TestCheckRefusesEFIOnGen2Profile(t *testing.T) {
	p := validPlan()
	p.Guest.Firmware = "efi"
	p.Target.Profile = "bx2-2x8"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-efi-needs-gen3") {
		t.Fatalf("efi on bx2 not refused: %v", errs)
	}
	p.Target.Profile = "bx3d-2x10"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("efi on bx3d refused: %v", errs)
	}
	for _, prof := range []string{"cx3d-4x10", "mx3d-2x20", "gx3-16x80x1l4"} {
		p.Target.Profile = prof
		if errs := p.Check(subnetCIDR); len(errs) != 0 {
			t.Fatalf("efi on %s refused: %v", prof, errs)
		}
	}
	for _, prof := range []string{"cx2-2x4", "mx2-2x16"} {
		p.Target.Profile = prof
		if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-efi-needs-gen3") {
			t.Fatalf("efi on %s not refused: %v", prof, errs)
		}
	}
	p.Guest.Firmware = "bios"
	p.Target.Profile = "bx2-2x8"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("bios on bx2 refused: %v", errs)
	}
}

func TestCheckRefusesVSANDatastore(t *testing.T) {
	p := validPlan()
	p.Disks[0].DatastoreType = "vsan"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-datastore-vsan") {
		t.Fatalf("vsan not refused: %v", errs)
	}
	p.Disks[0].DatastoreType = "vmfs"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("vmfs refused: %v", errs)
	}
}

func TestCheckRefusesReservedIP(t *testing.T) {
	for _, ip := range []string{"10.0.0.0", "10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.255"} {
		p := validPlan()
		p.Target.IP = ip
		if errs := p.Check(subnetCIDR); len(errs) == 0 {
			t.Errorf("reserved address %s not refused", ip)
		}
	}
	p := validPlan()
	p.Target.IP = "10.0.0.4"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Errorf("10.0.0.4 refused: %v", errs)
	}
}

func TestCheckRefusesUnknownMode(t *testing.T) {
	for _, m := range []string{"", "live"} {
		p := validPlan()
		p.Mode = m
		if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-mode-unknown") {
			t.Errorf("mode %q not refused: %v", m, errs)
		}
	}
}

func warmPlan() Plan {
	p := validPlan()
	p.Mode = ModeWarm
	w := WarmSettings{}.WithDefaults()
	p.Warm = &w
	p.Guest.ToolsRunning = true
	return p
}

func TestWarmDefaults(t *testing.T) {
	w := WarmSettings{}.WithDefaults()
	if w.IntervalMinutes != 60 || w.FinalPassMinutes != 5 || w.MaxCatchUpPasses != 8 || w.StopWaitMinutes != 10 {
		t.Fatalf("defaults: %+v", w)
	}
	kept := WarmSettings{IntervalMinutes: 30}.WithDefaults()
	if kept.IntervalMinutes != 30 || kept.StopWaitMinutes != 10 {
		t.Fatalf("a set value was changed or a blank one not defaulted: %+v", kept)
	}
	if errs := warmPlan().Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("warm plan refused: %v", errs)
	}
}

func TestWarmPlanWithoutSettingsUsesDefaults(t *testing.T) {
	p := warmPlan()
	p.Warm = nil
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("warm plan with no settings refused: %v", errs)
	}
}

func TestWarmSettingsOutOfRangeRefused(t *testing.T) {
	cases := []struct {
		name string
		w    WarmSettings
		want string
	}{
		{"interval 5", WarmSettings{IntervalMinutes: 5, FinalPassMinutes: 5, MaxCatchUpPasses: 8, StopWaitMinutes: 10}, "intervalMinutes"},
		{"final pass 0", WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 0, MaxCatchUpPasses: 8, StopWaitMinutes: 10}, "finalPassMinutes"},
		{"catch-up 21", WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 21, StopWaitMinutes: 10}, "maxCatchUpPasses"},
		{"stop wait 0", WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 8, StopWaitMinutes: 0}, "stopWaitMinutes"},
	}
	for _, c := range cases {
		p := warmPlan()
		w := c.w
		p.Warm = &w
		errs := p.Check(subnetCIDR)
		if !hasCode(errs, "plan-warm-setting-out-of-range") || !strings.Contains(fmt.Sprint(errs), c.want) {
			t.Errorf("%s: not refused naming %s: %v", c.name, c.want, errs)
		}
	}
}

func TestWarmWindowsWithoutToolsRefused(t *testing.T) {
	p := warmPlan()
	p.Guest.Family = "windows"
	p.Guest.ToolsRunning = false
	errs := p.Check(subnetCIDR)
	if !hasCode(errs, "plan-warm-windows-needs-tools") || !strings.Contains(fmt.Sprint(errs), "Tools is not running on web1") {
		t.Fatalf("not refused: %v", errs)
	}
	p.Guest.ToolsRunning = true
	if errs := p.Check(subnetCIDR); hasCode(errs, "plan-warm-windows-needs-tools") {
		t.Fatalf("refused with Tools running: %v", errs)
	}
	c := p
	c.Mode = ModeCold
	c.Warm = nil
	c.Guest.ToolsRunning = false
	if errs := c.Check(subnetCIDR); hasCode(errs, "plan-warm-windows-needs-tools") {
		t.Fatalf("a cold plan needs no Tools: %v", errs)
	}
}

func TestWarmLinuxWithoutToolsWarns(t *testing.T) {
	p := warmPlan()
	p.Guest.ToolsRunning = false
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("Linux without Tools refused: %v", errs)
	}
	if got := warningCodes(p); len(got) != 2 || got[0] != "plan-warm-linux-without-tools" || got[1] != "plan-mac-changes" {
		t.Fatalf("warnings: %v", got)
	}
	p.Guest.ToolsRunning = true
	if got := warningCodes(p); len(got) != 1 || got[0] != "plan-mac-changes" {
		t.Fatalf("warned with Tools running: %v", got)
	}
}

func TestLoadRoundTrip(t *testing.T) {
	want := validPlan()
	b, err := Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plan.yaml")
	if err := writeFile(path, b); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the plan:\n got %+v\nwant %+v", got, want)
	}
}

func TestLoadRefusesUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.yaml")
	if err := writeFile(path, []byte("version: 1\nbogus: 1\n")); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || help.FromError(err).Code != "plan-file-unreadable" || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown field: %v", err)
	}
}
