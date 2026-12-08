package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func goodClassicPlan(kind string) Plan {
	return Plan{
		Version: 1,
		Kind:    kind,
		VM:      Source{Name: "web01", NICs: []NIC{{Key: 0, Label: "eth0", MAC: "06:aa:00:00:00:01", IPs: []string{"10.118.0.10"}, Carried: true}, {Key: 1, Label: "eth1", MAC: "06:aa:00:00:00:02", IPs: []string{"203.0.113.10"}}}},
		Classic: &Classic{ID: 1001, Hostname: "web01.example.test", Datacenter: "fra02", Cores: 4, MemoryMB: 8192, OS: "Ubuntu 22.04-64 Minimal for VSI",
			PrivateIP: "10.118.0.10", PublicIP: "203.0.113.10", PrivateVLAN: 1101, PublicVLAN: 1102, PortRedundancy: true, PowerState: "on",
			NetworkStorage: []ClassicStorage{{Kind: "block", ID: 55, Name: "SL02SEL000000-1", CapacityGB: 500}}, AcceptNetworkStorageLeft: true},
		Guest: Guest{Family: "linux", OSSystem: "ubuntu", OSVersion: "22.04", Firmware: "bios"},
		Target: Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn", IP: "10.250.0.20",
			Name: "web01", Profile: "bx3d-2x10", StockImage: "ibm-ubuntu-22-04-5-minimal-amd64-1"},
		Worker: Worker{Profile: "bx2-4x16", Image: "ibm-ubuntu-24-04-5-minimal-amd64-2", BootGB: 50},
		Disks: []Disk{
			{Name: "device-0", SizeBytes: 25 * gib, Role: RoleBoot, CapacityGB: 25, VolumeProfile: "general-purpose"},
			{Name: "device-2", SizeBytes: 100 * gib, Role: RoleData, CapacityGB: 100, VolumeProfile: "general-purpose"},
		},
		Mode: ModeCold,
	}
}

func TestClassicPlanChecks(t *testing.T) {
	for _, kind := range []string{SourceClassicVSI, SourceClassicBM} {
		if errs := goodClassicPlan(kind).Check("10.250.0.0/24"); len(errs) != 0 {
			t.Fatalf("a good %s plan was refused: %v", kind, errs)
		}
	}
	for name, tc := range map[string]struct {
		edit func(*Plan)
		code string
	}{
		"no block":       {func(p *Plan) { p.Classic = nil }, "plan-no-classic"},
		"no id":          {func(p *Plan) { p.Classic.ID = 0 }, "plan-no-classic"},
		"warm":           {func(p *Plan) { p.Mode = ModeWarm }, "plan-classic-cold-only"},
		"names a vm":     {func(p *Plan) { p.VM.MoRef = "vm-9" }, "plan-classic-names-vm"},
		"names a backup": {func(p *Plan) { p.Backup = &Backup{} }, "plan-classic-names-other-source"},
		"names an ova":   {func(p *Plan) { p.OVA = &OVA{URL: "https://x/a.ova"} }, "plan-classic-names-other-source"},
		"names hyperv":   {func(p *Plan) { p.HyperV = &HyperV{VM: "x"} }, "plan-classic-names-other-source"},
		"names ocpv":     {func(p *Plan) { p.OCPV = &OCPV{Namespace: "a", VM: "b"} }, "plan-classic-names-other-source"},
		"no boot":        {func(p *Plan) { p.Disks[0].Role = RoleData }, "boot-disk-count"},
	} {
		p := goodClassicPlan(SourceClassicVSI)
		tc.edit(&p)
		found := false
		for _, e := range p.Check("10.250.0.0/24") {
			found = found || help.CodeOf(e) == tc.code
		}
		if !found {
			t.Errorf("%s: want %s, got %v", name, tc.code, ovaCodes(p.Check("10.250.0.0/24")))
		}
	}
}

func TestClassicPlanWarnsTheMACChanges(t *testing.T) {
	var codes []string
	for _, w := range goodClassicPlan(SourceClassicBM).Warnings() {
		codes = append(codes, w.Code)
	}
	if !contains(codes, "plan-mac-changes") {
		t.Fatalf("%v", codes)
	}
}

func TestClassicPlanRoundTripsThroughYAML(t *testing.T) {
	b, err := Marshal(goodClassicPlan(SourceClassicBM))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{"source: classic-bm", "id: 1001", "datacenter: fra02", "cores: 4", "memoryMB: 8192", "privateVLAN: 1101", "publicVLAN: 1102",
		"portRedundancy: true", "powerState: \"on\"", "privateIP: 10.118.0.10", "publicIP: 203.0.113.10", "kind: block", "capacityGB: 500"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	back, err := Parse(b)
	if err != nil || back.Classic == nil || back.Classic.ID != 1001 || back.SourceKind() != SourceClassicBM || len(back.Classic.NetworkStorage) != 1 {
		t.Fatalf("%v %+v", err, back.Classic)
	}
}

func TestClassicCardMACsSplitsTheCardsByTheirLabel(t *testing.T) {
	p := goodClassicPlan(SourceClassicBM)
	p.VM.NICs = []NIC{
		{Key: 0, Label: "private", MAC: "06:AA:00:00:00:01", Carried: true},
		{Key: 1, Label: "private", MAC: "06:aa:00:00:00:02"},
		{Key: 2, Label: "public", MAC: "06:aa:00:00:00:03"},
		{Key: 3, Label: "backup", MAC: "06:aa:00:00:00:04"},
	}
	private, public := p.ClassicCardMACs()
	if strings.Join(private, " ") != "06:aa:00:00:00:01 06:aa:00:00:00:02" || strings.Join(public, " ") != "06:aa:00:00:00:03" {
		t.Fatalf("%v %v", private, public)
	}
}

func classicCodes(p Plan, cidr string) []string { return ovaCodes(p.Check(cidr)) }

func classicRefusal(t *testing.T, p Plan, cidr, code string) string {
	t.Helper()
	for _, e := range p.Check(cidr) {
		if help.CodeOf(e) == code {
			return e.Error()
		}
	}
	t.Fatalf("want %s, got %v", code, classicCodes(p, cidr))
	return ""
}

func classicBareMetalPlan(kind string) Plan {
	p := goodClassicPlan(kind)
	p.Target.Kind = TargetBareMetal
	p.Target.BareMetal = &BareMetalTarget{Disks: []BareMetalDisk{{Disk: "device-0", Drive: 0, DriveGB: 480}, {Disk: "device-2", Drive: 1, DriveGB: 480}}}
	return p
}

func TestClassicNetworkStorageNeedsTheOwnersWordThatItStaysBehind(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Classic.AcceptNetworkStorageLeft = false
	msg := classicRefusal(t, p, "10.250.0.0/24", "classic-network-storage")
	for _, want := range []string{"SL02SEL000000-1", "acceptNetworkStorageLeft: true"} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in %q", want, msg)
		}
	}
	p.Classic.AcceptNetworkStorageLeft = true
	if contains(classicCodes(p, "10.250.0.0/24"), "classic-network-storage") {
		t.Error("an accepted plan was refused")
	}
	p.Classic.AcceptNetworkStorageLeft = false
	p.Classic.NetworkStorage = nil
	if contains(classicCodes(p, "10.250.0.0/24"), "classic-network-storage") {
		t.Error("a server with no attached storage was refused")
	}
}

func TestClassicAddressCannotMove(t *testing.T) {
	for name, edit := range map[string]func(*Plan){
		"asked to keep":     func(p *Plan) { p.Classic.KeepAddress = true },
		"target is private": func(p *Plan) { p.Target.IP = p.Classic.PrivateIP },
		"target is public":  func(p *Plan) { p.Target.IP = p.Classic.PublicIP },
	} {
		p := goodClassicPlan(SourceClassicVSI)
		edit(&p)
		msg := classicRefusal(t, p, "0.0.0.0/0", "classic-address-cannot-move")
		if !strings.Contains(msg, "10.118.0.10") || !strings.Contains(msg, "203.0.113.10") {
			t.Errorf("%s: the message does not show both Classic addresses: %q", name, msg)
		}
	}
	if contains(classicCodes(goodClassicPlan(SourceClassicVSI), "10.250.0.0/24"), "classic-address-cannot-move") {
		t.Error("a plan with a new address was refused")
	}
}

func TestClassicTargetAddressInClassicsBlocksIsRefused(t *testing.T) {
	for _, tc := range []struct {
		cidr, ip string
		refused  bool
	}{
		{"10.2.0.0/24", "10.2.0.20", true},
		{"10.201.0.0/24", "10.201.0.20", true},
		{"10.199.0.0/24", "10.199.0.20", true},
		{"10.254.9.0/24", "10.254.9.20", true},
		{"10.4.0.0/24", "10.4.0.20", false},
		{"10.250.0.0/24", "10.250.0.20", false},
		{"10.204.0.0/24", "10.204.0.20", false},
		{"10.254.9.0/24", "", true},
		{"10.250.0.0/24", "", false},
	} {
		p := goodClassicPlan(SourceClassicVSI)
		p.Target.IP = tc.ip
		got := contains(classicCodes(p, tc.cidr), "classic-address-in-classic-blocks")
		if got != tc.refused {
			t.Errorf("subnet %s address %q: refused %v, want %v", tc.cidr, tc.ip, got, tc.refused)
		}
	}
}

func TestClassicWindowsServerIsNotProvedForRescue(t *testing.T) {
	vsi := goodClassicPlan(SourceClassicVSI)
	vsi.Guest.Family, vsi.Guest.OSSystem, vsi.Guest.OSVersion = "windows", "windows-server", "2022"
	msg := classicRefusal(t, vsi, "10.250.0.0/24", "classic-rescue-not-proved")
	if !strings.Contains(msg, "readWay: image") {
		t.Errorf("a virtual server's message does not offer way I by name: %q", msg)
	}
	bm := goodClassicPlan(SourceClassicBM)
	bm.Guest.Family, bm.Guest.OSSystem, bm.Guest.OSVersion = "windows", "windows-server", "2022"
	msg = classicRefusal(t, bm, "10.250.0.0/24", "classic-rescue-not-proved")
	if strings.Contains(msg, "readWay") {
		t.Errorf("a bare metal server has no image capture way: %q", msg)
	}
	for _, kind := range []string{SourceClassicVSI, SourceClassicBM} {
		if contains(classicCodes(goodClassicPlan(kind), "10.250.0.0/24"), "classic-rescue-not-proved") {
			t.Errorf("a Linux %s plan was refused", kind)
		}
	}
}

func windowsImagePlan() Plan {
	p := goodClassicPlan(SourceClassicVSI)
	p.Guest.Family, p.Guest.OSSystem, p.Guest.OSVersion = "windows", "windows-server", "2022"
	p.Classic.ReadWay = ReadWayImage
	return p
}

func TestAWindowsVirtualServerPlanThatReadsByImageIsNotRefusedForRescue(t *testing.T) {
	if errs := windowsImagePlan().Check("10.250.0.0/24"); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
}

func TestReadWayIsRescueOrImageAndImageIsForAVirtualServerOnly(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Classic.ReadWay = "carrier-pigeon"
	if !contains(classicCodes(p, "10.250.0.0/24"), "classic-read-way-unknown") {
		t.Errorf("%v", classicCodes(p, "10.250.0.0/24"))
	}
	p.Classic.ReadWay = ReadWayRescue
	if errs := p.Check("10.250.0.0/24"); len(errs) != 0 {
		t.Errorf("%v", errs)
	}
	bm := windowsImagePlan()
	bm.Kind = SourceClassicBM
	if !contains(classicCodes(bm, "10.250.0.0/24"), "classic-image-vsi-only") {
		t.Errorf("%v", classicCodes(bm, "10.250.0.0/24"))
	}
}

func TestWayIRefusesADiskThatDoesNotFitTheWorkersScratchVolume(t *testing.T) {
	p := windowsImagePlan()
	p.Disks[1].SizeBytes, p.Disks[1].CapacityGB = 300*gib, 300
	if !contains(classicCodes(p, "10.250.0.0/24"), "classic-image-over-scratch") {
		t.Fatalf("%v", classicCodes(p, "10.250.0.0/24"))
	}
	p.Worker.ScratchGB = 400
	if contains(classicCodes(p, "10.250.0.0/24"), "classic-image-over-scratch") {
		t.Errorf("a 400 GB scratch volume was refused for a 300 GB disk")
	}
	r := goodClassicPlan(SourceClassicVSI)
	r.Disks[1].SizeBytes, r.Disks[1].CapacityGB = 300*gib, 300
	if contains(classicCodes(r, "10.250.0.0/24"), "classic-image-over-scratch") {
		t.Errorf("a plan that reads by rescue needs no scratch volume")
	}
}

func TestWayIWarnsOfTheWritesItLosesAndTheStopAndTheCost(t *testing.T) {
	p := windowsImagePlan()
	p.Disks = []Disk{{Name: "device-0", SizeBytes: 100_000_000_000, Role: RoleBoot, CapacityGB: 94, VolumeProfile: "general-purpose"}}
	warns := map[string]help.Message{}
	for _, w := range p.Warnings() {
		warns[w.Code] = w
	}
	if _, ok := warns["note-classic-cold-stop"]; ok {
		t.Error("the rescue stop note is on a plan that does not use rescue")
	}
	loss, ok := warns["note-classic-image-write-loss"]
	if !ok || !strings.Contains(loss.Message, "web01.example.test") || !strings.Contains(loss.Message, "lost") {
		t.Fatalf("write loss note %+v", loss)
	}
	stop, ok := warns["note-classic-image-stop"]
	if !ok || !strings.Contains(stop.Message, "100 GB") || !strings.Contains(stop.Message, "6 minutes") {
		t.Fatalf("stop note %+v", stop)
	}
	if _, ok := warns["note-classic-image-cost"]; !ok {
		t.Error("no cost note")
	}
	if _, ok := warns["note-classic-double-licence"]; !ok {
		t.Error("no double licence note")
	}
}

func TestReadWayRoundTripsThroughYAMLAndIsOmittedForRescue(t *testing.T) {
	b, err := Marshal(windowsImagePlan())
	if err != nil || !strings.Contains(string(b), "readWay: image") {
		t.Fatalf("%v\n%s", err, b)
	}
	b, _ = Marshal(goodClassicPlan(SourceClassicVSI))
	if strings.Contains(string(b), "readWay") {
		t.Fatalf("a rescue plan carries readWay:\n%s", b)
	}
}

func TestClassicPlanWarnsTheDoubleLicenceAndTheColdStop(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Disks = []Disk{{Name: "device-0", SizeBytes: 100_000_000_000, Role: RoleBoot, CapacityGB: 94, VolumeProfile: "general-purpose"}}
	warns := map[string]help.Message{}
	for _, w := range p.Warnings() {
		warns[w.Code] = w
	}
	lic, ok := warns["note-classic-double-licence"]
	if !ok || !strings.Contains(lic.Message, "web01.example.test") || !strings.Contains(lic.Message, "cancel") {
		t.Fatalf("double licence note %+v", lic)
	}
	stop, ok := warns["note-classic-cold-stop"]
	if !ok {
		t.Fatalf("no cold stop note in %v", warns)
	}
	for _, want := range []string{"64 MB/s", "up to 26 minutes", "224 MB/s", "up to 7 minutes", "if the whole disk is read", "mostly empty",
		"only used blocks are copied"} {
		if !strings.Contains(stop.Message, want) {
			t.Errorf("no %q in %q", want, stop.Message)
		}
	}
	p.Disks[0].SizeBytes = 4_000_000_000_000
	var big string
	for _, w := range p.Warnings() {
		if w.Code == "note-classic-cold-stop" {
			big = w.Message
		}
	}
	if !strings.Contains(big, "up to 17.4 hours") || !strings.Contains(big, "up to 5.0 hours") {
		t.Errorf("4 TB estimate: %q", big)
	}
}

// The spec rows that name an existing code apply to a Classic plan like any other.
func TestClassicPlanIsHeldToTheExistingDiskAndTargetLimits(t *testing.T) {
	bootBig := goodClassicPlan(SourceClassicVSI)
	bootBig.Disks[0].CapacityGB, bootBig.Disks[0].SizeBytes = 300, 300*gib
	if !contains(classicCodes(bootBig, "10.250.0.0/24"), "plan-boot-over-250-needs-sdp") {
		t.Errorf("a 300 GB boot volume was not refused: %v", classicCodes(bootBig, "10.250.0.0/24"))
	}
	many := goodClassicPlan(SourceClassicBM)
	for i := 0; i < 13; i++ {
		many.Disks = append(many.Disks, Disk{Name: "device-" + string(rune('a'+i)), SizeBytes: 10 * gib, Role: RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"})
	}
	if !contains(classicCodes(many, "10.250.0.0/24"), "plan-data-disks-over-12") {
		t.Errorf("14 data disks were not refused: %v", classicCodes(many, "10.250.0.0/24"))
	}
	for _, kind := range []string{SourceClassicVSI, SourceClassicBM} {
		win := classicBareMetalPlan(kind)
		win.Guest.Family, win.Guest.OSSystem, win.Guest.OSVersion = "windows", "windows-server", "2022"
		small := classicBareMetalPlan(kind)
		small.Target.BareMetal.Disks[0].DriveGB = 10
		for name, tc := range map[string]struct {
			p    Plan
			code string
		}{
			"windows onto bare metal":     {win, "bm-windows-not-supported"},
			"bios guest onto bare metal":  {classicBareMetalPlan(kind), "bm-no-efi-partition"},
			"drive too small":             {small, "bm-boot-disk-too-large"},
			"bare metal target not built": {classicBareMetalPlan(kind), "bm-source-not-vsphere"},
		} {
			if !contains(classicCodes(tc.p, "10.250.0.0/24"), tc.code) {
				t.Errorf("%s, %s: want %s, got %v", kind, name, tc.code, classicCodes(tc.p, "10.250.0.0/24"))
			}
		}
	}
	efi := classicBareMetalPlan(SourceClassicBM)
	efi.Guest.Firmware = "efi"
	if contains(classicCodes(efi, "10.250.0.0/24"), "bm-no-efi-partition") {
		t.Error("an EFI guest was refused for its firmware")
	}
}

func TestClassicPlanRoundTripsTheNewFields(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Classic.KeepAddress = true
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acceptNetworkStorageLeft: true", "keepAddress: true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %q in\n%s", want, b)
		}
	}
}

func TestAWindowsClassicPlanTellsOfTheNewAdministratorPasswordAndTheClock(t *testing.T) {
	p := windowsImagePlan()
	got := map[string]help.Message{}
	for _, w := range p.Warnings() {
		got[w.Code] = w
	}
	for _, code := range []string{"note-classic-windows-password", "note-classic-windows-clock"} {
		if _, ok := got[code]; !ok {
			t.Errorf("no %s in %v", code, p.Warnings())
		}
	}
	p.Target.SSHKey = "winkey"
	if m := windowsClassicNotes(p)[0]; !strings.Contains(m.Message, "winkey") {
		t.Errorf("the note does not name the key: %v", m.Message)
	}
	for _, w := range goodClassicPlan(SourceClassicVSI).Warnings() {
		if strings.HasPrefix(w.Code, "note-classic-windows") {
			t.Errorf("a Linux plan has %s", w.Code)
		}
	}
}

func TestAWindowsClassicPlanWarnsThatTheServersSecurityGroupsMustLetTheControlServerReachRemoteDesktopOrWinRM(t *testing.T) {
	p := windowsImagePlan()
	p.Target.SecurityGroups = []string{"v2v-sg"}
	var got *help.Message
	for _, w := range p.Warnings() {
		if w.Code == "note-classic-windows-reach" {
			w := w
			got = &w
		}
	}
	if got == nil {
		t.Fatalf("no warning about ports 3389 and 5985 in %v", p.Warnings())
	}
	for _, want := range []string{"3389", "5985", "control server", "v2v-sg"} {
		if !strings.Contains(got.Message, want) {
			t.Errorf("the warning does not say %q: %s", want, got.Message)
		}
	}
	p.Target.SecurityGroups = nil
	for _, w := range p.Warnings() {
		if w.Code == "note-classic-windows-reach" && !strings.Contains(w.Message, "default security group") {
			t.Errorf("a plan with no group names the VPC's default group: %s", w.Message)
		}
	}
	for _, w := range goodClassicPlan(SourceClassicVSI).Warnings() {
		if w.Code == "note-classic-windows-reach" {
			t.Errorf("a Linux plan has %s", w.Code)
		}
	}
}

// A warm agent plan of a Classic server reads the running server, so it has no rescue stop and no image notes (#633).
func TestAClassicAgentPlanWarnsOfTheAgentStopAndNotTheColdStop(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Mode, p.SourceMode = ModeWarm, SourceModeAgent
	warns := map[string]help.Message{}
	for _, w := range p.Warnings() {
		warns[w.Code] = w
	}
	for _, bad := range []string{"note-classic-cold-stop", "note-classic-image-stop", "note-classic-image-write-loss", "note-classic-image-cost"} {
		if _, ok := warns[bad]; ok {
			t.Errorf("%s is on an agent plan", bad)
		}
	}
	if _, ok := warns["note-classic-double-licence"]; !ok {
		t.Error("no double licence note")
	}
	stop, ok := warns["note-classic-agent-stop"]
	if !ok || !strings.Contains(stop.Message, "web01.example.test") {
		t.Fatalf("agent stop note %+v", stop)
	}
	for _, bad := range []string{"rescue", "off for the whole"} {
		if strings.Contains(stop.Message, bad) {
			t.Errorf("%q in %q", bad, stop.Message)
		}
	}
}
