// Copied from veeam-vpc-restore@14e0e58 internal/plan/plan_test.go; changed: Propose is ProposeVeeam and writes a cold Veeam plan, the plan type is this repo's, Validate's rules are tested through Check, and the tests of the source field are new.

package plan

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const gib = int64(1) << 30

func goodVeeamPlan() Plan {
	return Plan{
		Version: 1,
		Kind:    SourceVeeam,
		VM:      Source{Name: "app01"},
		Backup: &Backup{
			Machine:      "app01",
			RestorePoint: RestorePoint{ID: "8574bac8", Type: "Full", MalwareStatus: "Clean", Scanned: true},
		},
		Guest: Guest{Family: "Linux", OS: "Ubuntu 24.04", BootLayout: "gpt-bios-efi"},
		Target: Target{
			Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn",
			Name: "app01-restored", Profile: "bx2-2x8", StockImage: "ibm-ubuntu-24-04-5-minimal-amd64-2",
		},
		Worker: Worker{Profile: "bx2-4x16", Image: "ibm-ubuntu-24-04-5-minimal-amd64-2", BootGB: 50},
		Disks: []Disk{
			{Name: "root", SizeBytes: 30 * gib, Role: RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose"},
			{Name: "data", SizeBytes: 5 * gib, Role: RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
		},
		Mode: ModeCold,
	}
}

func warningCodes(p Plan) []string {
	var codes []string
	for _, w := range p.Warnings() {
		codes = append(codes, w.Code)
	}
	return codes
}

func warningByCode(p Plan, code string) string {
	for _, w := range p.Warnings() {
		if w.Code == code {
			return w.Message
		}
	}
	return ""
}

func hasWarning(p Plan, code string) bool {
	for _, c := range warningCodes(p) {
		if c == code {
			return true
		}
	}
	return false
}

func TestExistingVSpherePlanUnchanged(t *testing.T) {
	for _, name := range []string{"vsphere-cold.yaml", "vsphere-warm.yaml"} {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.SourceKind() != SourceVSphere || p.Backup != nil || p.Kind != "" {
			t.Fatalf("%s: read as %q with backup %v", name, p.SourceKind(), p.Backup)
		}
		if errs := p.Check(subnetCIDR); len(errs) != 0 {
			t.Fatalf("%s refused: %v", name, errs)
		}
		if got := warningCodes(p); len(got) != 1 || got[0] != "plan-mac-changes" {
			t.Fatalf("%s warns: %v", name, got)
		}
		out, err := Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != string(b) {
			t.Fatalf("%s does not marshal byte for byte:\n%s", name, out)
		}
		// The refusals it had before are still its refusals.
		p.Target.Profile = "bx2-2x8"
		p.Guest.Firmware = "efi"
		if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-efi-needs-gen3") {
			t.Fatalf("%s: efi on bx2 not refused: %v", name, errs)
		}
	}
}

func TestEmptySourceIsVSphere(t *testing.T) {
	p := validPlan()
	if p.Kind != "" || p.SourceKind() != SourceVSphere {
		t.Fatalf("kind %q reads as %q", p.Kind, p.SourceKind())
	}
	p.Kind = SourceVSphere
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("source: vsphere refused: %v", errs)
	}
}

func TestUnknownSourceRefused(t *testing.T) {
	p := validPlan()
	p.Kind = "xen"
	errs := p.Check(subnetCIDR)
	if !hasCode(errs, "plan-source-unknown") {
		t.Fatalf("not refused: %v", errs)
	}
	if !strings.Contains(errs[0].Error(), `"xen"`) {
		t.Fatalf("does not name the source: %v", errs[0])
	}
}

func TestVeeamPlanIsAccepted(t *testing.T) {
	p := goodVeeamPlan()
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("refused: %v", errs)
	}
	if got := warningCodes(p); len(got) != 1 || got[0] != "plan-mac-changes" {
		t.Fatalf("warns: %v", got)
	}
}

func TestVeeamPlanYAMLRoundTrip(t *testing.T) {
	p := goodVeeamPlan()
	p.Backup.IgnoredDisks = []string{"DEV__dev_vdc"}
	p.Backup.BootDiskBasis = "the only restorable disk"
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "source: veeam") || !strings.Contains(string(b), "restorePoint:") {
		t.Fatalf("yaml:\n%s", b)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, b)
	}
	if !reflect.DeepEqual(p, got) {
		t.Fatalf("round trip differs:\n%+v\n%+v", p, got)
	}
}

func TestVeeamWarmRefused(t *testing.T) {
	p := goodVeeamPlan()
	p.Mode = ModeWarm
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-veeam-cold-only") {
		t.Fatalf("warm Veeam plan not refused: %v", errs)
	}
}

func TestVeeamPlanNamingAMorefRefused(t *testing.T) {
	p := goodVeeamPlan()
	p.VM.MoRef = "vm-42"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-veeam-names-vm") {
		t.Fatalf("moref not refused: %v", errs)
	}
}

func TestVSpherePlanWithBackupRefused(t *testing.T) {
	p := validPlan()
	p.Backup = &Backup{Machine: "app01", RestorePoint: RestorePoint{ID: "1"}}
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-vsphere-names-backup") {
		t.Fatalf("backup on a vSphere plan not refused: %v", errs)
	}
}

func TestVeeamPlanWithoutRestorePointRefused(t *testing.T) {
	p := goodVeeamPlan()
	p.Backup.RestorePoint.ID = ""
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-no-restore-point") {
		t.Fatalf("empty restore point not refused: %v", errs)
	}
	p.Backup = nil
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-no-restore-point") {
		t.Fatalf("no backup block not refused: %v", errs)
	}
}

func TestVeeamDiskWithKeyRefused(t *testing.T) {
	p := goodVeeamPlan()
	p.Disks[1].Key = 2001
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-veeam-disk-from-vcenter") {
		t.Fatalf("disk key not refused: %v", errs)
	}
	p = goodVeeamPlan()
	p.Disks[0].Datastore = "nfs1"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-veeam-disk-from-vcenter") {
		t.Fatalf("datastore not refused: %v", errs)
	}
}

func TestVeeamPlanAcceptsNoFirmwareOnBx2AndStillChecksTheBootLayout(t *testing.T) {
	p := goodVeeamPlan()
	p.Guest.BootLayout = ""
	p.Guest.Firmware = ""
	p.Target.Profile = "bx2-2x8"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("no firmware on bx2 refused: %v", errs)
	}
	// a firmware the operator gave is checked (#140); TestVeeamPlanRefusesAnEFIBackupOnASecondGenerationProfile
	p.Guest.Firmware = ""
	p.Guest.BootLayout = "gpt-efi"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "boot-layout-efi-on-bios-profile") {
		t.Fatalf("gpt-efi on bx2 not refused: %v", errs)
	}
}

func TestVeeamPlanChecksBootLayoutWhenSet(t *testing.T) {
	cases := []struct{ layout, profile, code string }{
		{"gpt-bios", "bx3d-2x10", "boot-layout-bios-on-uefi-profile"},
		{"gpt-bios", "bxf-2x8", "boot-layout-bios-on-uefi-profile"},
		{"gpt-bios", "bx2-2x8", ""},
		{"gpt-efi", "bx3d-2x10", ""},
		{"mbr", "bx3d-2x10", ""},
		{"gpt-bios-efi", "bx3d-2x10", ""},
		{"", "bx3d-2x10", ""},
		{"floppy", "bx2-2x8", "boot-layout-unrecognised"},
	}
	for _, c := range cases {
		p := goodVeeamPlan()
		p.Guest.BootLayout, p.Target.Profile = c.layout, c.profile
		errs := p.Check(subnetCIDR)
		switch {
		case c.code == "" && len(errs) != 0:
			t.Errorf("%s on %s refused: %v", c.layout, c.profile, errs)
		case c.code != "" && !hasCode(errs, c.code):
			t.Errorf("%s on %s: want %s, got %v", c.layout, c.profile, c.code, errs)
		}
	}
}

func TestVeeamFixedAddressWarns(t *testing.T) {
	p := goodVeeamPlan()
	p.Target.IP = "10.0.0.10"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("refused: %v", errs)
	}
	if !hasWarning(p, "plan-veeam-address-unchecked") {
		t.Fatalf("no warning: %v", warningCodes(p))
	}
	if m := warningByCode(p, "plan-veeam-address-unchecked"); !strings.Contains(m, "10.0.0.10") {
		t.Fatalf("warning does not name the address: %v", p.Warnings())
	}
	p.Target.IP = ""
	if hasWarning(p, "plan-veeam-address-unchecked") {
		t.Fatal("warns with no fixed address")
	}
}

func TestVeeamMalware(t *testing.T) {
	for _, status := range []string{"Infected", "Suspicious"} {
		p := goodVeeamPlan()
		p.Backup.RestorePoint.MalwareStatus = status
		errs := p.Check(subnetCIDR)
		if !hasCode(errs, "malware-reason-required") || !strings.Contains(errs[0].Error(), status) {
			t.Fatalf("%s without a reason: %v", status, errs)
		}
		p.Backup.Malware.Reason = "forensic copy, ticket 42"
		if errs := p.Check(subnetCIDR); len(errs) != 0 {
			t.Fatalf("%s with a reason refused: %v", status, errs)
		}
		if !hasWarning(p, "malware-restore-anyway") || !strings.Contains(p.Warnings()[0].Message, "ticket 42") {
			t.Fatalf("%s with a reason: %v", status, p.Warnings())
		}
	}
	p := goodVeeamPlan()
	p.Backup.RestorePoint.Scanned = false
	if !hasWarning(p, "restore-point-unscanned") {
		t.Fatalf("not scanned is not shown: %v", warningCodes(p))
	}
}

func TestVSphereWarningsUnchangedByVeeamRules(t *testing.T) {
	p := validPlan()
	p.Backup = nil
	p.Target.IP = "10.0.0.10"
	if got := warningCodes(p); len(got) != 1 || got[0] != "plan-mac-changes" {
		t.Fatalf("a vSphere cold plan with an address warns: %v", got)
	}
}

func TestVeeamDiskRules(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Plan)
		code   string
	}{
		{"no boot disk", func(p *Plan) { p.Disks[0].Role = RoleData }, "boot-disk-count"},
		{"two boot disks", func(p *Plan) { p.Disks[1].Role = RoleBoot }, "boot-disk-count"},
		{"no boot disk, basis says why", func(p *Plan) {
			p.Disks[0].Role = RoleData
			p.Backup.BootDiskBasis = "not determined: x"
		}, "boot-disk-count-undetermined"},
		{"boot over 250 GB on first generation", func(p *Plan) {
			p.Disks[0].SizeBytes, p.Disks[0].CapacityGB = 300*gib, 300
		}, "plan-boot-over-250-needs-sdp"},
	}
	for _, c := range cases {
		p := goodVeeamPlan()
		c.mutate(&p)
		if errs := p.Check(subnetCIDR); !hasCode(errs, c.code) {
			t.Errorf("%s: want %s, got %v", c.name, c.code, errs)
		}
	}
	p := goodVeeamPlan()
	p.Disks[0].SizeBytes, p.Disks[0].CapacityGB, p.Disks[0].VolumeProfile = 300*gib, 300, "sdp"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("boot over 250 GB on sdp refused: %v", errs)
	}
}

func TestProposeVeeamFromRestorePoint(t *testing.T) {
	rp := RestorePointInfo{ID: "8574bac8", Name: "vvr-p03c-ubuntu", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "Clean", Scanned: false}
	disks := []SourceDisk{
		{Name: "root", SizeBytes: 30 * gib},
		{Name: "data", SizeBytes: 5 * gib},
		{Name: "DEV__dev_vdc", SizeBytes: 376832}, // cloud-init disk (P-11)
	}
	ch := Choices{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn",
		Profile: "bx2-2x8", StockImage: "ubuntu-img", Worker: Worker{Profile: "bx2-4x16", Image: "ubuntu-img", BootGB: 50}}
	p := ProposeVeeam(rp, disks, ch)
	if p.SourceKind() != SourceVeeam || p.Kind != SourceVeeam || p.Mode != ModeCold || p.Version != 1 {
		t.Fatalf("a proposal is a cold Veeam plan: %+v", p)
	}
	if p.Backup == nil || p.Backup.Machine != "vvr-p03c-ubuntu" || p.Backup.RestorePoint.ID != "8574bac8" || p.Guest.Family != "Linux" {
		t.Fatalf("header wrong: %+v", p)
	}
	if p.VM.Name != "vvr-p03c-ubuntu" || p.VM.MoRef != "" || p.VM.VCenter != "" {
		t.Fatalf("vm: %+v", p.VM)
	}
	if len(p.Disks) != 2 || p.Disks[0].Role != RoleBoot || p.Disks[1].Role != RoleData {
		t.Fatalf("disks: %+v", p.Disks)
	}
	for _, d := range p.Disks {
		if d.Key != 0 || d.Datastore != "" || d.DatastoreType != "" {
			t.Fatalf("a Veeam disk has no vCenter identity: %+v", d)
		}
	}
	if p.Disks[0].CapacityGB != 30 || p.Disks[1].CapacityGB != 10 {
		t.Fatalf("capacity: data disk of 5 GiB must become 10 (VPC minimum): %+v", p.Disks)
	}
	if !reflect.DeepEqual(p.Backup.IgnoredDisks, []string{"DEV__dev_vdc"}) {
		t.Fatalf("ignored: %v", p.Backup.IgnoredDisks)
	}
	if p.Target.Name != "vvr-p03c-ubuntu-restored" || p.Target.Profile != "bx2-2x8" || p.Target.SecureBoot {
		t.Fatalf("target: %+v", p.Target)
	}
	if p.Backup.RestorePoint.Scanned {
		t.Fatal("never-scanned must carry through")
	}
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("a proposal is refused: %v", errs)
	}
}

func TestProposeVeeamBigBootDiskUsesSDP(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"}, []SourceDisk{{Name: "root", SizeBytes: 300 * gib}}, Choices{Profile: "bx2-2x8"})
	if p.Disks[0].VolumeProfile != "sdp" {
		t.Fatalf("boot > 250 GB must propose sdp, got %q", p.Disks[0].VolumeProfile)
	}
	if errs := p.Check(subnetCIDR); hasCode(errs, "plan-boot-over-250-needs-sdp") {
		t.Fatalf("proposed sdp plan must not trip the sdp rule: %v", errs)
	}
}

func TestProposeVeeamWindowsBootVolumeIsAtLeast100GB(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Windows"}, []SourceDisk{{Name: "root", SizeBytes: 60 * gib}}, Choices{Profile: "bx2-2x8"})
	if p.Disks[0].CapacityGB != 100 {
		t.Fatalf("capacity %d", p.Disks[0].CapacityGB)
	}
}

func manyDisks(n int) []Disk {
	var ds []Disk
	for i := 0; i < n; i++ {
		role := RoleData
		if i == 0 {
			role = RoleBoot
		}
		ds = append(ds, Disk{Name: "d" + string(rune('a'+i)), SizeBytes: int64(10+i) * gib, Role: role, CapacityGB: 10 + i, VolumeProfile: "general-purpose"})
	}
	return ds
}

func bootNames(p Plan) []string {
	var out []string
	for _, d := range p.Disks {
		if d.Role == RoleBoot {
			out = append(out, d.Name)
		}
	}
	return out
}

func TestProposeVeeamBootDiskFromRealVBRShapes(t *testing.T) {
	cases := []struct {
		name  string
		disks []SourceDisk
		boot  []string
		basis string
	}{
		{"b16 kubevirt: data listed before root (named by role)",
			[]SourceDisk{{Name: "vvr-p03c-ubuntu-data1", SizeBytes: 5 * gib}, {Name: "vvr-p03c-ubuntu-root", SizeBytes: 30 * gib}},
			[]string{"vvr-p03c-ubuntu-root"}, "name"},
		{"agent backup: GUID disk beside DEV__ disks",
			[]SourceDisk{{Name: "DEV__dev_vdb", SizeBytes: 10 * gib}, {Name: "{67f4d30e-4904-4716-9a18-e4cadcc304dc}", SizeBytes: 100 * gib}},
			[]string{"{67f4d30e-4904-4716-9a18-e4cadcc304dc}"}, "agent"},
		{"controller position scsi0:0",
			[]SourceDisk{{Name: "scsi0:1", SizeBytes: 50 * gib}, {Name: "scsi0:0", SizeBytes: 20 * gib}},
			[]string{"scsi0:0"}, "controller"},
		{"one restorable disk",
			[]SourceDisk{{Name: "disk-a", SizeBytes: 20 * gib}, {Name: "tiny", SizeBytes: 400000}},
			[]string{"disk-a"}, "only"},
	}
	for _, c := range cases {
		p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"}, c.disks, Choices{Profile: "bx2-2x8"})
		if !reflect.DeepEqual(bootNames(p), c.boot) {
			t.Errorf("%s: boot = %v, want %v", c.name, bootNames(p), c.boot)
		}
		if !strings.Contains(strings.ToLower(p.Backup.BootDiskBasis), c.basis) {
			t.Errorf("%s: basis %q should mention %q", c.name, p.Backup.BootDiskBasis, c.basis)
		}
	}
}

// When VBR and the disk names do not say which disk boots, the plan marks the largest disk as the boot disk and says
// so in the basis and in a warning, instead of refusing and asking for --boot-disk (#142). The check passes.
func TestProposeVeeamBootDiskNoSignalDefaultsToTheLargestWithANote(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "diskA", SizeBytes: 5 * gib}, {Name: "diskB", SizeBytes: 30 * gib}}, Choices{Profile: "bx2-2x8"})
	if got := bootNames(p); len(got) != 1 || got[0] != "diskB" {
		t.Fatalf("the largest disk is the default boot disk, got %v", got)
	}
	if !strings.Contains(p.Backup.BootDiskBasis, "largest") || !strings.Contains(p.Backup.BootDiskBasis, "does not say") {
		t.Fatalf("basis must say it is the largest and why: %q", p.Backup.BootDiskBasis)
	}
	if errs := p.Check(subnetCIDR); hasCode(errs, "boot-disk-count") || hasCode(errs, "boot-disk-count-undetermined") {
		t.Fatalf("a defaulted boot disk is not refused: %v", errs)
	}
	found := false
	for _, w := range p.Warnings() {
		found = found || w.Code == "plan-veeam-boot-disk-defaulted"
	}
	if !found {
		t.Fatalf("no warning that the boot disk was defaulted: %+v", p.Warnings())
	}
}

// A signal that names the boot disk is not replaced by the default, and says nothing about a default.
func TestProposeVeeamBootDiskASignalBeatsTheDefault(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "vm-root", SizeBytes: 5 * gib}, {Name: "vm-data", SizeBytes: 30 * gib}}, Choices{Profile: "bx2-2x8"})
	if got := bootNames(p); len(got) != 1 || got[0] != "vm-root" {
		t.Fatalf("boot %v", got)
	}
	for _, w := range p.Warnings() {
		if w.Code == "plan-veeam-boot-disk-defaulted" {
			t.Fatal("warned of a default when a signal chose the disk")
		}
	}
}

// Disks of the same largest size cannot be told apart by size, so the plan still refuses and says why.
func TestProposeVeeamBootDiskTiedLargestIsStillUndetermined(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "diskA", SizeBytes: 30 * gib}, {Name: "diskB", SizeBytes: 30 * gib}}, Choices{Profile: "bx2-2x8"})
	if got := bootNames(p); len(got) != 0 {
		t.Fatalf("tied disks must not be guessed between, got %v", got)
	}
	errs := p.Check(subnetCIDR)
	if !hasCode(errs, "boot-disk-count-undetermined") || !strings.Contains(errs[len(errs)-1].Error(), "same size") {
		t.Fatalf("check must refuse and repeat why: %v", errs)
	}
}

func TestProposeVeeamBootDiskTwoRoleNamesDefaultsToTheLargest(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "vm-root", SizeBytes: 5 * gib}, {Name: "vm-boot", SizeBytes: 30 * gib}}, Choices{Profile: "bx2-2x8"})
	if got := bootNames(p); len(got) != 1 || got[0] != "vm-boot" || !strings.Contains(p.Backup.BootDiskBasis, "largest") {
		t.Fatalf("two disks named for roles settle on the largest, with the basis saying so: %v %q", got, p.Backup.BootDiskBasis)
	}
}

func TestProposeVeeamTakesTheServerNameFromTheChoices(t *testing.T) {
	disks := []SourceDisk{{Name: "root", SizeBytes: 5 * gib}}
	if p := ProposeVeeam(RestorePointInfo{Name: "app01", GuestOSFamily: "Linux"}, disks, Choices{Name: "app01-drill"}); p.Target.Name != "app01-drill" {
		t.Fatalf("name %q", p.Target.Name)
	}
	if p := ProposeVeeam(RestorePointInfo{Name: "app01", GuestOSFamily: "Linux"}, disks, Choices{}); p.Target.Name != "app01-restored" {
		t.Fatalf("the default name changed: %q", p.Target.Name)
	}
}

func TestProposeVeeamMakesTheNamedDiskTheBootDisk(t *testing.T) {
	disks := []SourceDisk{{Name: "{aaaaaaaa-0000-0000-0000-000000000001}", SizeBytes: 5 * gib}, {Name: "{aaaaaaaa-0000-0000-0000-000000000002}", SizeBytes: 30 * gib}}
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"}, disks, Choices{Profile: "bx2-2x8", BootDisk: "{aaaaaaaa-0000-0000-0000-000000000002}"})
	if got := bootNames(p); len(got) != 1 || got[0] != "{aaaaaaaa-0000-0000-0000-000000000002}" {
		t.Fatalf("boot disks %v", got)
	}
	if !strings.Contains(p.Backup.BootDiskBasis, "--boot-disk") {
		t.Fatalf("basis %q", p.Backup.BootDiskBasis)
	}
	if errs := p.Check(subnetCIDR); hasCode(errs, "boot-disk-count") || hasCode(errs, "boot-disk-count-undetermined") {
		t.Fatalf("the boot disk is settled: %v", errs)
	}
}

func TestResolveBootDiskListsTheDisksWhenTheNameIsWrong(t *testing.T) {
	disks := []SourceDisk{{Name: "diskA", SizeBytes: 5 * gib}, {Name: "diskB", SizeBytes: 30 * gib}, {Name: "tiny", SizeBytes: 400000}}
	if _, err := ResolveBootDisk("diskB", disks); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveBootDisk("diskZ", disks)
	if help.CodeOf(err) != "boot-disk-unknown" {
		t.Fatalf("code %q (%v)", help.CodeOf(err), err)
	}
	for _, want := range []string{"diskZ", "diskA", "diskB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "tiny") {
		t.Errorf("a disk under 1 GiB is not restored, so it is not a choice: %q", err)
	}
	if _, err := ResolveBootDisk("tiny", disks); help.CodeOf(err) != "boot-disk-unknown" {
		t.Fatalf("a disk that is not restored cannot be the boot disk: %v", err)
	}
}

func TestTheBootDiskRefusalListsTheDisksAndNamesTheFlag(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "diskA", SizeBytes: 30 * gib}, {Name: "diskB", SizeBytes: 30 * gib}}, Choices{Profile: "bx2-2x8"})
	errs := p.Check(subnetCIDR)
	if len(errs) == 0 {
		t.Fatal("want a refusal")
	}
	text := help.Refusals{help.FromError(errs[len(errs)-1])}.Error()
	for _, want := range []string{"diskA (30 GiB)", "diskB (30 GiB)", "--boot-disk"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	p = goodVeeamPlan()
	p.Disks[1].Role = RoleBoot
	errs = p.Check(subnetCIDR)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "--boot-disk") {
		t.Fatalf("two boot disks: %v", errs)
	}
}

func TestResolveBootDiskTakesANameLargestOrAPosition(t *testing.T) {
	disks := []SourceDisk{
		{Name: "tiny", SizeBytes: 1024},
		{Name: "{guid-a}", SizeBytes: 30 * gib},
		{Name: "{guid-b}", SizeBytes: 80 * gib},
		{Name: "{guid-c}", SizeBytes: 10 * gib},
	}
	cases := []struct{ spec, want string }{
		{"{guid-c}", "{guid-c}"},
		{"largest", "{guid-b}"},
		{"1", "{guid-a}"}, // positions count the restorable disks only, as the refusal lists them
		{"3", "{guid-c}"},
	}
	for _, c := range cases {
		got, err := ResolveBootDisk(c.spec, disks)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.spec, got, err, c.want)
		}
	}
	for _, spec := range []string{"0", "4", "nope"} {
		_, err := ResolveBootDisk(spec, disks)
		if help.CodeOf(err) != "boot-disk-unknown" || !strings.Contains(err.Error(), "1) {guid-a} (30 GiB)") {
			t.Errorf("%s: %v", spec, err)
		}
	}
}

func TestResolveBootDiskPrefersAnExactNameOverAPosition(t *testing.T) {
	disks := []SourceDisk{{Name: "2", SizeBytes: 30 * gib}, {Name: "x", SizeBytes: 40 * gib}}
	got, err := ResolveBootDisk("2", disks)
	if err != nil || got != "2" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestResolveBootDiskRefusesALargestThatTies(t *testing.T) {
	disks := []SourceDisk{{Name: "a", SizeBytes: 30 * gib}, {Name: "b", SizeBytes: 30 * gib}}
	_, err := ResolveBootDisk("largest", disks)
	if help.CodeOf(err) != "boot-disk-largest-tied" || !strings.Contains(err.Error(), "1) a (30 GiB)") {
		t.Fatalf("%v", err)
	}
}

func TestTheBootDiskRefusalsListDisksByPosition(t *testing.T) {
	p := goodVeeamPlan()
	p.Disks[1].Role = RoleBoot
	errs := p.Check(subnetCIDR)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "1) root (30 GiB), 2) data (5 GiB)") || !strings.Contains(errs[0].Error(), "largest") {
		t.Fatalf("%v", errs)
	}
}

func TestAgentDiskKind(t *testing.T) {
	cases := map[string]string{
		"{67f4d30e-4904-4716-9a18-e4cadcc304dc}": DiskPartitioned,
		"DEV__dev_vdb":                           DiskWhole,
		"root":                                   "",
	}
	for name, want := range cases {
		if got := AgentDiskKind(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestProfileFamily(t *testing.T) {
	cases := map[string]string{"bx2-2x8": "gen2", "cx2d-4x8": "gen2", "bx3d-2x10": "gen3", "bxf-2x8": "flex", "gx3-16x80x1l4": "gpu", "": ""}
	for profile, want := range cases {
		if got := ProfileFamily(profile); got != want {
			t.Errorf("%q: %q, want %q", profile, got, want)
		}
	}
}

func TestCheckBootLayoutIsReusable(t *testing.T) {
	if err := CheckBootLayout("gpt-efi", "bx2-2x8"); err == nil {
		t.Fatal("gpt-efi on bx2 must be refused")
	}
	if err := CheckBootLayout("gpt-efi", "bx3d-2x10"); err != nil {
		t.Fatal(err)
	}
}

func TestVeeamPlanDiskLimit(t *testing.T) {
	p := goodVeeamPlan()
	p.Disks = manyDisks(13) // boot + 12 data
	if errs := p.Check(subnetCIDR); hasCode(errs, "plan-data-disks-over-12") {
		t.Fatalf("12 data disks refused: %v", errs)
	}
	p.Disks = manyDisks(14)
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-data-disks-over-12") {
		t.Fatalf("13 data disks not refused: %v", errs)
	}
}

// The helper's plan-time checks that need only what VBR and the plan already hold (#122).
func TestVeeamPlanRefusesAGPUProfile(t *testing.T) {
	p := goodVeeamPlan()
	p.Target.Profile = "gx3-16x80x1l4"
	if errs := p.Check(subnetCIDR); !hasCode(errs, "profile-gpu") {
		t.Fatalf("errs %v", errs)
	}
}

func TestVeeamPlanRefusesSecureBootThatIsNotConfirmed(t *testing.T) {
	p := goodVeeamPlan()
	p.Target.SecureBoot = true
	if errs := p.Check(subnetCIDR); !hasCode(errs, "secure-boot-unconfirmed") {
		t.Fatalf("errs %v", errs)
	}
	p.Target.SecureBootConfirmed = true
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("confirmed Secure Boot refused: %v", errs)
	}
}

func TestVeeamPlanRefusesAGuestFamilyThatIsNotLinuxOrWindows(t *testing.T) {
	for _, fam := range []string{"Mac", "", "Other"} {
		p := goodVeeamPlan()
		p.Guest.Family = fam
		if errs := p.Check(subnetCIDR); !hasCode(errs, "guest-family-unsupported") {
			t.Fatalf("family %q: errs %v", fam, errs)
		}
	}
	for _, fam := range []string{"Linux", "linux", "Windows", "windows"} {
		p := goodVeeamPlan()
		p.Guest.Family = fam
		if errs := p.Check(subnetCIDR); hasCode(errs, "guest-family-unsupported") {
			t.Fatalf("family %q refused: %v", fam, errs)
		}
	}
}

func TestVeeamPlanWarnsThatWarmSettingsAndDatastoreTypeAreIgnored(t *testing.T) {
	p := goodVeeamPlan()
	if hasWarning(p, "plan-veeam-warm-ignored") || hasWarning(p, "plan-veeam-datastore-type-ignored") {
		t.Fatalf("warns on a plain plan: %v", warningCodes(p))
	}
	p.Warm = &WarmSettings{IntervalMinutes: 30}
	p.Disks[1].DatastoreType = DatastoreVMFS
	if !hasWarning(p, "plan-veeam-warm-ignored") || !hasWarning(p, "plan-veeam-datastore-type-ignored") {
		t.Fatalf("no warning: %v", warningCodes(p))
	}
	for _, w := range p.Warnings() {
		if w.Code == "plan-veeam-datastore-type-ignored" && !strings.Contains(w.Message, "data") {
			t.Fatalf("the warning does not name the disk: %q", w.Message)
		}
	}
}

// VBR's REST API does not say a backup's firmware, so a Veeam plan holds it only when the operator gave it (#140).
// An EFI backup on a second-generation profile is refused at plan time, as B-6's Windows backup on bx2-4x16 failed
// at step 3 after nine minutes.
func TestVeeamPlanRefusesAnEFIBackupOnASecondGenerationProfile(t *testing.T) {
	for _, c := range []struct {
		firmware, profile, code string
	}{
		{"efi", "bx2-4x16", "plan-efi-needs-gen3"},
		{"efi", "bx3d-4x20", ""},
		{"bios", "bx2-4x16", ""},
		{"bios", "bx3d-4x20", ""},
		{"", "bx2-4x16", ""},
		{"uefi", "bx3d-4x20", "plan-firmware-unknown"},
	} {
		p := goodVeeamPlan()
		p.Guest.Firmware, p.Target.Profile = c.firmware, c.profile
		errs := p.Check(subnetCIDR)
		if c.code == "" && len(errs) != 0 || c.code != "" && !hasCode(errs, c.code) {
			t.Errorf("firmware %q on %s: want %q, got %v", c.firmware, c.profile, c.code, errs)
		}
	}
}

// A plan that holds neither the firmware nor a boot layout says so, naming what to do; one that holds either does not.
func TestVeeamPlanWarnsWhenItDoesNotKnowTheFirmware(t *testing.T) {
	p := goodVeeamPlan()
	p.Guest.BootLayout = ""
	if !containsCode(warningCodes(p), "plan-veeam-firmware-unknown") {
		t.Fatalf("no warning: %v", warningCodes(p))
	}
	p.Guest.Firmware = "efi"
	p.Target.Profile = "bx3d-2x10"
	if containsCode(warningCodes(p), "plan-veeam-firmware-unknown") {
		t.Fatal("warned although the plan holds the firmware")
	}
}

func containsCode(codes []string, want string) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}

func TestProposeVeeamCarriesTheFirmwareTheOperatorGave(t *testing.T) {
	disks := []SourceDisk{{Name: "root", SizeBytes: 30 * gib}}
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Windows"}, disks, Choices{Profile: "bx3d-4x20", Firmware: "efi"})
	if p.Guest.Firmware != "efi" {
		t.Fatalf("firmware %q", p.Guest.Firmware)
	}
}

// The warning for an unknown firmware names the risk of the profile's generation: a UEFI backup fails at 3-present on
// a second-generation profile, and a GPT disk with only a BIOS boot partition fails on a third-generation one (#140).
// A BIOS backup on a third-generation profile is warned about too (P-05).
func TestVeeamPlanWarnsOfTheRiskOfTheProfilesGeneration(t *testing.T) {
	p := goodVeeamPlan()
	p.Guest.BootLayout = ""
	p.Target.Profile = "bx2-4x16"
	if !containsCode(warningCodes(p), "plan-veeam-firmware-unknown") || containsCode(warningCodes(p), "plan-veeam-firmware-unknown-gen3") {
		t.Fatalf("gen2, firmware unknown: %v", warningCodes(p))
	}
	m, _ := help.Lookup("plan-veeam-firmware-unknown")
	for _, want := range []string{"UEFI", "3-present", "Leave out --profile"} {
		if !strings.Contains(m.Template, want) {
			t.Errorf("the gen2 warning lacks %q: %s", want, m.Template)
		}
	}
	p.Target.Profile = "bx3d-4x20"
	if !containsCode(warningCodes(p), "plan-veeam-firmware-unknown-gen3") || containsCode(warningCodes(p), "plan-veeam-firmware-unknown") {
		t.Fatalf("gen3, firmware unknown: %v", warningCodes(p))
	}
	p.Guest.Firmware = "bios"
	if !containsCode(warningCodes(p), "plan-veeam-bios-on-gen3") {
		t.Fatalf("bios on gen3: %v", warningCodes(p))
	}
	p.Target.Profile = "bx2-4x16"
	if containsCode(warningCodes(p), "plan-veeam-bios-on-gen3") {
		t.Fatal("bios on gen2 warned")
	}
}

// When two disks match a boot signal, the default chooses between them, not among all disks.
func TestProposeVeeamBootDiskDefaultsToTheLargestOfTheMatchedDisks(t *testing.T) {
	p := ProposeVeeam(RestorePointInfo{GuestOSFamily: "Linux"},
		[]SourceDisk{{Name: "vm-root", SizeBytes: 5 * gib}, {Name: "vm-boot", SizeBytes: 30 * gib}, {Name: "vm-data", SizeBytes: 100 * gib}}, Choices{Profile: "bx2-2x8"})
	if got := bootNames(p); len(got) != 1 || got[0] != "vm-boot" {
		t.Fatalf("boot %v, want vm-boot, the larger of the two disks named for a role", got)
	}
}
