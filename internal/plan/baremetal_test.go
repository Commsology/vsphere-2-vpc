package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// bmPlan is a bare metal plan that passes every static check: an Ubuntu 24.04 guest with a boot disk and one data
// disk, on a profile with two drives.
func bmPlan() Plan {
	return Plan{
		Version: 1,
		VM:      Source{Name: "web1"},
		Guest:   Guest{Family: "linux", OS: "ubuntu", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"},
		Target: Target{
			Kind: TargetBareMetal, Profile: "mx3d-metal-24x192", StockImage: "ibm-ubuntu-24-04-1-minimal-amd64-3",
			BareMetal: &BareMetalTarget{Disks: []BareMetalDisk{{DiskKey: 2000, Drive: 0, DriveGB: 480}, {DiskKey: 2001, Drive: 1, DriveGB: 7680}}},
		},
		Disks: []Disk{
			{Key: 2000, Name: "disk0", Role: RoleBoot, SizeBytes: 100 * gib, CapacityGB: 100, DatastoreType: DatastoreNFS},
			{Key: 2001, Name: "disk1", Role: RoleData, SizeBytes: 50 * gib, CapacityGB: 50, DatastoreType: DatastoreNFS},
		},
		Mode: ModeCold,
	}
}

func wantCode(t *testing.T, p Plan, code string) {
	t.Helper()
	for _, e := range p.Check("10.0.0.0/24") {
		if help.CodeOf(e) == code {
			return
		}
	}
	t.Errorf("want refusal %s, got %v", code, codesOf(p.Check("10.0.0.0/24")))
}

func wantNoCode(t *testing.T, p Plan, code string) {
	t.Helper()
	for _, e := range p.Check("10.0.0.0/24") {
		if help.CodeOf(e) == code {
			t.Errorf("unexpected refusal %s: %v", code, e)
		}
	}
}

func TestAValidBareMetalPlanIsNotRefused(t *testing.T) {
	if errs := bmPlan().Check("10.0.0.0/24"); len(errs) != 0 {
		t.Fatalf("refused: %v", errs)
	}
}

func TestBareMetalFieldsRoundTripThroughYAMLAndUnknownFieldsAreRefused(t *testing.T) {
	p := bmPlan()
	h := 6
	p.Target.BareMetal.KeepFailedHours = &h
	p.Target.BareMetal.NICDriver = NICNewerKernel
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: bare-metal", "bareMetal:", "nicDriver: newer-kernel", "keepFailedHours: 6", "diskKey: 2000", "driveGB: 480"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("YAML lacks %q:\n%s", want, b)
		}
	}
	got, err := Parse(b)
	if err != nil || got.Target.Kind != TargetBareMetal || *got.Target.BareMetal.KeepFailedHours != 6 {
		t.Fatalf("round trip: %+v %v", got.Target, err)
	}
	if _, err := Parse(append(b, []byte("target2: x\n")...)); err == nil {
		t.Error("an unknown field was accepted")
	}
	if _, err := Parse([]byte("version: 1\ntarget:\n  kind: bare-metal\n  bareMetal:\n    bogus: 1\n")); err == nil {
		t.Error("an unknown bareMetal field was accepted")
	}
}

func TestBareMetalDefaults(t *testing.T) {
	var b BareMetalTarget
	if b.NICDriverMode() != NICSameKernel || b.KeepFailed() != 2 || b.BiosToUEFIMode() != BiosRefuse {
		t.Errorf("defaults: %q %d %q", b.NICDriverMode(), b.KeepFailed(), b.BiosToUEFIMode())
	}
	zero := 0
	b.KeepFailedHours = &zero
	if b.KeepFailed() != 0 {
		t.Error("0 hours must stay 0")
	}
	if !(Target{}).IsVSI() || (Target{}).IsBareMetal() || !(Target{Kind: TargetBareMetal}).IsBareMetal() {
		t.Error("an empty kind is a virtual server target")
	}
}

func TestUnknownTargetKindIsRefused(t *testing.T) {
	p := bmPlan()
	p.Target.Kind = "metal"
	wantCode(t, p, "plan-target-kind-unknown")
}

func TestBareMetalBlockOnAVirtualServerPlanIsRefused(t *testing.T) {
	p := bmPlan()
	p.Target.Kind = ""
	wantCode(t, p, "bm-block-on-vsi-target")
}

func TestBareMetalGuestNotProved(t *testing.T) {
	for _, g := range [][2]string{{"debian", "13"}, {"rhel", "8"}, {"sles", "15"}, {"centos-stream", "9"}, {"", ""}} {
		p := bmPlan()
		p.Guest.OSSystem, p.Guest.OSVersion = g[0], g[1]
		wantCode(t, p, "bm-guest-not-proved")
	}
	p := bmPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "rocky", "9"
	wantNoCode(t, p, "bm-guest-not-proved")
}

func TestBareMetalWindowsIsRefusedAsWindowsOnly(t *testing.T) {
	p := bmPlan()
	p.Guest.Family, p.Guest.OSSystem, p.Guest.OSVersion = "windows", "windows-server", "2022"
	wantCode(t, p, "bm-windows-not-supported")
	wantNoCode(t, p, "bm-guest-not-proved")
}

func TestBareMetalDiskSizes(t *testing.T) {
	p := bmPlan()
	p.Disks[0].SizeBytes = 448 * gib
	wantCode(t, p, "bm-boot-disk-too-large")
	p = bmPlan()
	p.Disks[0].SizeBytes = 447 * gib
	wantNoCode(t, p, "bm-boot-disk-too-large")
	p = bmPlan()
	p.Disks[1].SizeBytes = 7200 * gib
	wantCode(t, p, "bm-data-disk-too-large")
	p = bmPlan()
	p.Disks[1].SizeBytes = 7000 * gib
	wantNoCode(t, p, "bm-data-disk-too-large")
}

func TestBareMetalTooFewDrives(t *testing.T) {
	p := bmPlan()
	p.Target.BareMetal.Disks = p.Target.BareMetal.Disks[:1]
	wantCode(t, p, "bm-too-few-drives")
	p = bmPlan()
	p.Target.BareMetal.Disks[1].Drive = 0
	wantCode(t, p, "bm-too-few-drives")
	p = bmPlan()
	p.Target.BareMetal = nil
	wantCode(t, p, "bm-too-few-drives")
}

func TestBareMetalBootDiskOnlyNeedsNoSecondaryDrive(t *testing.T) {
	p := bmPlan()
	p.Disks = p.Disks[:1]
	p.Target.BareMetal.Disks = p.Target.BareMetal.Disks[:1]
	if errs := p.Check("10.0.0.0/24"); len(errs) != 0 {
		t.Fatalf("refused: %v", errs)
	}
}

func TestBareMetalEncryptedSecureBootAndSource(t *testing.T) {
	p := bmPlan()
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_A"}}
	wantCode(t, p, "bm-encrypted-not-proved")
	p = bmPlan()
	p.Target.SecureBoot = true
	wantCode(t, p, "bm-secure-boot-not-proved")
	wantNoCode(t, bmPlan(), "bm-source-not-vsphere")
}

// An OVA file, a Hyper-V VM and an OpenShift Virtualization VM may go onto a bare metal server (spec 15.2, 17, 18); Veeam may
// not yet, and the refusal names the kinds that may.
func TestBareMetalTakesOVAHyperVAndOpenShiftSourcesAndStillRefusesVeeam(t *testing.T) {
	for _, kind := range []string{SourceVeeam} {
		p := bmPlan()
		p.Kind = kind
		wantCode(t, p, "bm-source-not-vsphere")
		if BareMetalSource(kind) {
			t.Errorf("BareMetalSource(%s) is true", kind)
		}
		msg := help.New("bm-source-not-vsphere", kind, BareMetalSourceList()).Message
		if !strings.Contains(msg, "vsphere") || !strings.Contains(msg, "ova") || !strings.Contains(msg, "hyperv") || !strings.Contains(msg, "ocpv") || strings.Contains(msg, "EXTRA") || !strings.Contains(msg, kind) {
			t.Errorf("the refusal for %s does not say which sources are allowed: %s", kind, msg)
		}
	}
	for name, p := range map[string]Plan{"ova": bmOVAPlan(), "hyperv": bmHyperVPlan(), "ocpv": bmOCPVPlan()} {
		wantNoCode(t, p, "bm-source-not-vsphere")
		if errs := p.Check("10.0.0.0/24"); len(errs) != 0 {
			t.Fatalf("a %s plan onto bare metal was refused: %v", name, errs)
		}
	}
}

// bmHyperVPlan is bmPlan with a Hyper-V source: disks named by file, mapped to drives by name, the VM stopped by the tool.
func bmHyperVPlan() Plan {
	p := bmPlan()
	p.Kind = SourceHyperV
	p.VM = Source{Name: "web1"}
	p.HyperV = &HyperV{VM: "web1", Host: "hv.example", StopSource: true}
	p.Target.IP = "10.0.0.50"
	p.Disks = []Disk{
		{Name: "web1.vhdx", Role: RoleBoot, SizeBytes: 100 * gib, CapacityGB: 100, SourcePath: "web1/web1.vhdx"},
		{Name: "data.vhdx", Role: RoleData, SizeBytes: 50 * gib, CapacityGB: 50, SourcePath: "web1/data.vhdx"},
	}
	p.Target.BareMetal.Disks = []BareMetalDisk{{Disk: "web1.vhdx", Drive: 0, DriveGB: 480}, {Disk: "data.vhdx", Drive: 1, DriveGB: 7680}}
	return p
}

// A Hyper-V plan on bare metal keeps the guest refusals and the cold only rule, and is not held to virtual server volume limits.
func TestAHyperVPlanOnBareMetalKeepsTheGuestRefusalsAndIsColdOnly(t *testing.T) {
	p := bmHyperVPlan()
	p.Guest.Family, p.Guest.OS = "windows", "Microsoft Windows Server 2022"
	p.Guest.OSSystem, p.Guest.OSVersion = "windows-server", "2022"
	wantCode(t, p, "bm-windows-not-supported")
	p = bmHyperVPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "", ""
	wantCode(t, p, "bm-guest-not-proved")
	p = bmHyperVPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "ubuntu", "18.04"
	wantCode(t, p, "bm-guest-not-proved")
	p = bmHyperVPlan()
	p.Mode = ModeWarm
	wantCode(t, p, "plan-hyperv-cold-only")
	p = bmHyperVPlan()
	p.Disks[0].CapacityGB, p.Disks[0].SizeBytes, p.Disks[0].VolumeProfile = 400, 400*gib, "general-purpose"
	p.Disks[1].CapacityGB, p.Disks[1].SizeBytes, p.Disks[1].VolumeProfile = 1, 1*gib, "sdp"
	wantNoCode(t, p, "plan-boot-over-250-needs-sdp")
	wantNoCode(t, p, "plan-volume-below-profile-minimum")
}

// bmOCPVPlan is bmPlan with an OpenShift Virtualization source: disks named by the VM's volume names, mapped to drives by name,
// the VM stopped by the tool.
func bmOCPVPlan() Plan {
	p := bmPlan()
	p.Kind = SourceOCPV
	p.VM = Source{Name: "web1"}
	p.OCPV = &OCPV{Namespace: "apps", VM: "web1", StopSource: true}
	p.Target.IP = "10.0.0.50"
	p.Disks = []Disk{
		{Name: "rootdisk", Role: RoleBoot, SizeBytes: 100 * gib, CapacityGB: 100},
		{Name: "datadisk", Role: RoleData, SizeBytes: 50 * gib, CapacityGB: 50},
	}
	p.Target.BareMetal.Disks = []BareMetalDisk{{Disk: "rootdisk", Drive: 0, DriveGB: 480}, {Disk: "datadisk", Drive: 1, DriveGB: 7680}}
	return p
}

// An OpenShift Virtualization plan on bare metal keeps the guest refusals and the cold only rule, and is not held to virtual
// server volume limits.
func TestAnOCPVPlanOnBareMetalKeepsTheGuestRefusalsAndIsColdOnly(t *testing.T) {
	p := bmOCPVPlan()
	p.Guest.Family, p.Guest.OS = "windows", "Microsoft Windows Server 2022"
	p.Guest.OSSystem, p.Guest.OSVersion = "windows-server", "2022"
	wantCode(t, p, "bm-windows-not-supported")
	p = bmOCPVPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "", ""
	wantCode(t, p, "bm-guest-not-proved")
	p = bmOCPVPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "ubuntu", "18.04"
	wantCode(t, p, "bm-guest-not-proved")
	p = bmOCPVPlan()
	p.Mode = ModeWarm
	wantCode(t, p, "plan-ocpv-cold-only")
	p = bmOCPVPlan()
	p.Disks[0].CapacityGB, p.Disks[0].SizeBytes, p.Disks[0].VolumeProfile = 400, 400*gib, "general-purpose"
	p.Disks[1].CapacityGB, p.Disks[1].SizeBytes, p.Disks[1].VolumeProfile = 1, 1*gib, "sdp"
	wantNoCode(t, p, "plan-boot-over-250-needs-sdp")
	wantNoCode(t, p, "plan-volume-below-profile-minimum")
}

// bmOVAPlan is bmPlan with an OVA source: disks named by file, mapped to drives by name.
func bmOVAPlan() Plan {
	p := bmPlan()
	p.Kind = SourceOVA
	p.VM = Source{Name: "web1"}
	p.OVA = &OVA{URL: "https://s3.eu-de.example/bucket/web1.ova", TotalFileBytes: 20 * gib, LargestDiskBytes: 10 * gib}
	p.Worker = Worker{ScratchGB: 100}
	p.Target.IP = "10.0.0.50"
	p.Disks = []Disk{
		{Name: "web1-disk1.vmdk", Role: RoleBoot, SizeBytes: 100 * gib, CapacityGB: 100},
		{Name: "web1-disk2.vmdk", Role: RoleData, SizeBytes: 50 * gib, CapacityGB: 50},
	}
	p.Target.BareMetal.Disks = []BareMetalDisk{{Disk: "web1-disk1.vmdk", Drive: 0, DriveGB: 480}, {Disk: "web1-disk2.vmdk", Drive: 1, DriveGB: 7680}}
	return p
}

// The volume limits, the 12 data disk limit and the generation of the profile are the virtual server's: a bare metal
// target is held to the drives instead (checkVSphere has the same exemptions).
func TestAnOVAPlanOnBareMetalIsNotHeldToVirtualServerVolumeLimits(t *testing.T) {
	p := bmOVAPlan()
	p.Disks[0].CapacityGB, p.Disks[0].SizeBytes, p.Disks[0].VolumeProfile = 400, 400*gib, "general-purpose"
	p.Disks[1].CapacityGB, p.Disks[1].SizeBytes, p.Disks[1].VolumeProfile = 1, 1*gib, "sdp"
	wantNoCode(t, p, "plan-boot-over-250-needs-sdp")
	wantNoCode(t, p, "plan-volume-below-profile-minimum")
	p = bmOVAPlan()
	for i := 0; i < 13; i++ {
		name := "extra" + string(rune('a'+i)) + ".vmdk"
		p.Disks = append(p.Disks, Disk{Name: name, Role: RoleData, SizeBytes: gib, CapacityGB: 1})
		p.Target.BareMetal.Disks = append(p.Target.BareMetal.Disks, BareMetalDisk{Disk: name, Drive: 2 + i})
	}
	wantNoCode(t, p, "plan-data-disks-over-12")
	// the same plan on a virtual server is held to them
	v := bmOVAPlan()
	v.Target.Kind, v.Target.BareMetal = TargetVSI, nil
	v.Disks[0].CapacityGB, v.Disks[0].VolumeProfile = 400, "general-purpose"
	wantCode(t, v, "plan-boot-over-250-needs-sdp")
	// the OVA's own limits still hold: cold only, and the scratch limit
	w := bmOVAPlan()
	w.Mode = ModeWarm
	wantCode(t, w, "plan-ova-cold-only")
	// an OVA's BIOS guest on a bare metal profile needs no generation 3 profile; an EFI guest on one is fine too
	e := bmOVAPlan()
	e.Guest.Firmware = "efi"
	wantNoCode(t, e, "plan-efi-needs-gen3")
}

func TestAnOVAPlanOnBareMetalKeepsTheGuestRefusals(t *testing.T) {
	p := bmOVAPlan()
	p.Guest.Family, p.Guest.OS = "windows", "Microsoft Windows Server 2022"
	p.Guest.OSSystem, p.Guest.OSVersion = "windows-server", "2022"
	wantCode(t, p, "bm-windows-not-supported")
	p = bmOVAPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "", ""
	wantCode(t, p, "bm-guest-not-proved")
	p = bmOVAPlan()
	p.Target.SecureBoot = true
	wantCode(t, p, "bm-secure-boot-not-proved")
	p = bmOVAPlan()
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_A"}}
	wantCode(t, p, "bm-encrypted-not-proved")
}

func TestBareMetalNICDriver(t *testing.T) {
	deb := bmPlan()
	deb.Guest.OSSystem, deb.Guest.OSVersion = "debian", "12"
	wantCode(t, deb, "bm-nic-driver-needs-newer-kernel")
	deb.Target.BareMetal.NICDriver = NICNewerKernel
	wantNoCode(t, deb, "bm-nic-driver-needs-newer-kernel")
	wantNoCode(t, deb, "bm-nic-driver-missing")

	ub := bmPlan()
	ub.Target.BareMetal.NICDriver = NICRefuse
	wantCode(t, ub, "bm-nic-driver-missing")
	ub.Target.BareMetal.NICDriver = NICNewerKernel
	wantNoCode(t, ub, "bm-nic-driver-missing")

	rh := bmPlan()
	rh.Guest.OSSystem, rh.Guest.OSVersion = "rhel", "9"
	rh.Guest.Licence = LicenceIBM
	rh.Target.StockImage = "ibm-redhat-9-4-minimal-amd64-2"
	rh.Target.BareMetal.NICDriver = NICRefuse
	wantNoCode(t, rh, "bm-nic-driver-missing")
}

func TestBareMetalSettingsAreChecked(t *testing.T) {
	for _, h := range []int{-1, 25} {
		p := bmPlan()
		p.Target.BareMetal.KeepFailedHours = &h
		wantCode(t, p, "bm-keep-failed-hours-out-of-range")
	}
	for _, h := range []int{0, 2, 24} {
		p := bmPlan()
		p.Target.BareMetal.KeepFailedHours = &h
		wantNoCode(t, p, "bm-keep-failed-hours-out-of-range")
	}
	p := bmPlan()
	p.Target.BareMetal.BiosToUEFI = BiosConvert
	wantCode(t, p, "bm-bios-to-uefi-not-built")
	p = bmPlan()
	p.Target.BareMetal.BiosToUEFI = "maybe"
	wantCode(t, p, "bm-setting-value-unknown")
	p = bmPlan()
	p.Target.BareMetal.NICDriver = "maybe"
	wantCode(t, p, "bm-setting-value-unknown")
}

func TestBareMetalPlanSkipsVolumeOnlyLimits(t *testing.T) {
	p := bmPlan()
	p.Disks[0].CapacityGB = 400
	p.Disks[0].VolumeProfile = "general-purpose"
	p.Disks[0].SizeBytes = 400 * gib
	for _, code := range []string{"plan-boot-over-250-needs-sdp", "plan-volume-below-profile-minimum", "plan-efi-needs-gen3"} {
		wantNoCode(t, p, code)
	}
}

func TestBareMetalWarnings(t *testing.T) {
	var codes []string
	for _, w := range bmPlan().Warnings() {
		codes = append(codes, w.Code)
	}
	for _, want := range []string{"note-bm-storage-unmanaged", "note-bm-no-tags"} {
		if !contains(codes, want) {
			t.Errorf("no warning %s in %v", want, codes)
		}
	}
	for _, w := range (Plan{Mode: ModeCold}).Warnings() {
		if strings.HasPrefix(w.Code, "note-bm-") {
			t.Errorf("a virtual server plan got %s", w.Code)
		}
	}
}

func TestBareMetalOrderImage(t *testing.T) {
	cases := []struct {
		system, version, licence string
		want                     string
	}{
		{"rhel", "9", "ibm", "rhel 9"},
		{"rhel", "9", "", "rhel 9"},
		{"rhel", "9", "keep", "ubuntu 24.04"},
		{"sles", "15", "ibm", "sles 15"},
		{"sles", "16", "keep", "ubuntu 24.04"},
		{"debian", "12", "ibm", "ubuntu 24.04"},
		{"rocky", "9", "ibm", "ubuntu 24.04"},
		{"ubuntu", "22.04", "ibm", "ubuntu 24.04"},
	}
	for _, c := range cases {
		g := Guest{OSSystem: c.system, OSVersion: c.version, Licence: c.licence}
		o := BareMetalOrderImage(g)
		if got := o.System + " " + o.Version; got != c.want {
			t.Errorf("%v: ordered %q, want %q", c, got, c.want)
		}
	}
}

func rhelPlan(licence, image string, accept bool) Plan {
	p := bmPlan()
	p.Guest.OSSystem, p.Guest.OSVersion = "rhel", "9"
	p.Guest.Licence, p.Guest.AcceptDoubleCharge = licence, accept
	p.Target.StockImage = image
	return p
}

func TestBareMetalLicenceRule(t *testing.T) {
	const rhelImg = "ibm-redhat-9-4-minimal-amd64-2"
	const ubuntuImg = "ibm-ubuntu-24-04-1-minimal-amd64-3"
	wantNoCode(t, rhelPlan("ibm", rhelImg, false), "licence-ibm-needs-stock-image")
	wantCode(t, rhelPlan("ibm", ubuntuImg, false), "licence-ibm-needs-stock-image")
	wantCode(t, rhelPlan("ibm", "ibm-redhat-8-10-minimal-amd64-2", false), "licence-ibm-needs-stock-image")
	wantCode(t, rhelPlan("ibm", rhelImg+"-byol", false), "licence-ibm-needs-stock-image-not-byol")
	wantNoCode(t, rhelPlan("keep", ubuntuImg, false), "licence-keep-double-charge-refused")
	wantCode(t, rhelPlan("keep", rhelImg, false), "licence-keep-double-charge-refused")
	wantNoCode(t, rhelPlan("keep", rhelImg, true), "licence-keep-double-charge-refused")
	wantNoCode(t, rhelPlan("keep", rhelImg+"-byol", false), "licence-keep-double-charge-refused")
	// An image Propose has not filled in yet is not judged here.
	wantNoCode(t, rhelPlan("ibm", "", false), "licence-ibm-needs-stock-image")

	var warned bool
	for _, w := range rhelPlan("keep", rhelImg, true).Warnings() {
		warned = warned || w.Code == "licence-keep-double-charge-accepted"
	}
	if !warned {
		t.Error("an accepted double charge is not a warning")
	}
	wantCode(t, rhelPlan("sometimes", ubuntuImg, false), "licence-value-invalid")
}

func TestBareMetalSourcesAreOneNamedSet(t *testing.T) {
	if !BareMetalSource(SourceVSphere) || !BareMetalSource(SourceOVA) || !BareMetalSource(SourceHyperV) || !BareMetalSource(SourceOCPV) || BareMetalSource(SourceVeeam) || BareMetalSource("") {
		t.Error("only vSphere, OVA, Hyper-V and OpenShift Virtualization are allowed for now")
	}
}

// A plan saved with a device key only still loads, and each entry is given the name of the disk it maps (#461).
func TestParseGivesADriveEntrySavedWithAKeyOnlyTheDiskName(t *testing.T) {
	old := "version: 1\nvm: {name: web1}\ntarget:\n  kind: bare-metal\n  bareMetal:\n    disks:\n      - {diskKey: 2000, drive: 0}\n      - {diskKey: 2001, drive: 1}\n" +
		"disks:\n  - {key: 2000, name: disk0, role: boot}\n  - {key: 2001, name: disk1, role: data}\n"
	p, err := Parse([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	got := p.Target.BareMetal.Disks
	if got[0].Disk != "disk0" || got[1].Disk != "disk1" || got[0].DiskKey != 2000 {
		t.Fatalf("disks %+v", got)
	}
	out, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "disk: disk0") || !strings.Contains(string(out), "diskKey: 2000") {
		t.Errorf("a vSphere plan is written with the name and the key:\n%s", out)
	}
}

func TestBareMetalDiskMapsByNameThenByKey(t *testing.T) {
	d := Disk{Key: 7, Name: "a"}
	for name, c := range map[string]struct {
		m    BareMetalDisk
		want bool
	}{
		"name":                   {BareMetalDisk{Disk: "a"}, true},
		"name wins over the key": {BareMetalDisk{Disk: "b", DiskKey: 7}, false},
		"key only":               {BareMetalDisk{DiskKey: 7}, true},
		"other key":              {BareMetalDisk{DiskKey: 8}, false},
	} {
		if got := c.m.Maps(d); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Disks of a source that has no device key all have key 0; the mapping then goes by name alone.
func TestBareMetalDrivesMapByNameWhenEveryKeyIsZero(t *testing.T) {
	p := bmPlan()
	p.Disks[0].Key, p.Disks[1].Key = 0, 0
	p.Target.BareMetal.Disks = []BareMetalDisk{{Disk: "disk0", Drive: 0, DriveGB: 480}, {Disk: "disk1", Drive: 1, DriveGB: 7680}}
	wantNoCode(t, p, "bm-too-few-drives")
}

func TestBareMetalPlanRefusesTwoDisksWithOneName(t *testing.T) {
	p := bmPlan()
	p.Disks[1].Name = "disk0"
	wantCode(t, p, "bm-disk-name-duplicate")
}
