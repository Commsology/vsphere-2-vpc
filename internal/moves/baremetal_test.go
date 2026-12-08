package moves

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// bmVPC is the fake VPC with the bare metal calls a plan check makes: profiles, capacity per zone, images, the server
// count, prices and the security group judgement for the worker's subnet. The calls a plan check never makes are left
// to the nil vpc.BareMetal and panic.
type bmVPC struct {
	*fakeVPC
	vpc.BareMetal
	profiles []vpc.BareMetalProfile
	capacity map[string][]string
	images   []vpc.BareMetalImage
	servers  int
	// existing are the servers FindBareMetal and GetBareMetal know; reserved are the subnet's reserved addresses
	existing []vpc.BareMetalServer
	reserved []vpc.ReservedIP
	prices   map[string]vpc.Price // by profile, or "licence:" and the line
	admit    vpc.Admit
	admitErr error
	// what the fake was asked
	calls      int
	zonesAsked []string
	groups     []string
	cidr       string
}

func (b *bmVPC) BareMetalProfiles(context.Context) ([]vpc.BareMetalProfile, error) {
	b.calls++
	return b.profiles, nil
}

func (b *bmVPC) BareMetalCapacity(_ context.Context, zone string) ([]string, error) {
	b.calls++
	b.zonesAsked = append(b.zonesAsked, zone)
	return b.capacity[zone], nil
}

func (b *bmVPC) FindBareMetal(_ context.Context, name string) (string, bool, error) {
	for _, s := range b.existing {
		if s.Name == name {
			return s.ID, true, nil
		}
	}
	return "", false, nil
}

func (b *bmVPC) GetBareMetal(_ context.Context, id string) (vpc.BareMetalServer, error) {
	for _, s := range b.existing {
		if s.ID == id {
			return s, nil
		}
	}
	return vpc.BareMetalServer{}, fmt.Errorf("read bare metal server %s: %w", id, vpc.ErrBareMetalNotFound)
}

func (b *bmVPC) SubnetAddresses(ctx context.Context, v, subnet string) (vpc.SubnetAddresses, error) {
	a, err := b.fakeVPC.SubnetAddresses(ctx, v, subnet)
	a.Reserved = b.reserved
	return a, err
}

func (b *bmVPC) BareMetalImages(context.Context) ([]vpc.BareMetalImage, error) {
	b.calls++
	return b.images, nil
}

func (b *bmVPC) CountBareMetalServers(context.Context) (int, error) {
	b.calls++
	return b.servers, nil
}

func (b *bmVPC) BareMetalProfilePrice(_ context.Context, profile string) vpc.Price {
	b.calls++
	if p, ok := b.prices[profile]; ok {
		return p
	}
	return vpc.Price{Why: "the catalog has no price for " + profile}
}

func (b *bmVPC) BareMetalLicencePrice(_ context.Context, _, line string) vpc.Price {
	b.calls++
	if p, ok := b.prices["licence:"+line]; ok {
		return p
	}
	return vpc.Price{Why: "the catalog has no line " + line}
}

func (b *bmVPC) SSHAdmittedFromRange(_ context.Context, _ string, groups []string, cidr string) (vpc.Admit, error) {
	b.calls++
	b.groups, b.cidr = groups, cidr
	return b.admit, b.admitErr
}

const (
	bmProfile = "mx3d-metal-16x128"
	bmUbuntu  = "ibm-ubuntu-24-04-5-minimal-amd64-3"
	bmRHEL    = "ibm-redhat-9-8-minimal-amd64-5"
)

func newBMVPC() *bmVPC {
	zones := []string{"eu-de-1", "eu-de-2", "eu-de-3"}
	return &bmVPC{
		profiles: []vpc.BareMetalProfile{
			{Name: "mx3-metal-16x128", Cores: 8, MemoryGB: 128, Boot: vpc.BareMetalDrives{Count: 1, SizeGB: 480, Interface: "nvme"}, Zones: zones},
			{Name: bmProfile, Cores: 8, MemoryGB: 128, Boot: vpc.BareMetalDrives{Count: 1, SizeGB: 480, Interface: "nvme"},
				Secondary: []vpc.BareMetalDrives{{Count: 2, SizeGB: 3200, Interface: "nvme"}}, Zones: zones},
			{Name: "cx3d-metal-48x128", Cores: 24, MemoryGB: 128, Boot: vpc.BareMetalDrives{Count: 1, SizeGB: 480, Interface: "nvme"},
				Secondary: []vpc.BareMetalDrives{{Count: 4, SizeGB: 1600, Interface: "nvme"}}, Zones: zones},
		},
		capacity: map[string][]string{"eu-de-3": {"mx3-metal-16x128", bmProfile}, "eu-de-1": {"cx3d-metal-48x128", bmProfile}},
		images: []vpc.BareMetalImage{
			{Name: bmUbuntu, AllowedUse: "true"},
			{Name: "ibm-ubuntu-24-04-6-minimal-amd64-1", AllowedUse: "enable_secure_boot == true"},
			{Name: bmRHEL, AllowedUse: "true"},
		},
		servers: 3,
		prices:  map[string]vpc.Price{bmProfile: {USDPerHour: 3.1, Known: true}, "licence:rhelOS": {USDPerHour: 0.13332, Known: true}},
		admit:   vpc.AdmitYes,
	}
}

// bmHarness is the harness whose VPC client is b.
func bmHarness(t *testing.T, b *bmVPC) (*harness, Deps) {
	t.Helper()
	h := newHarness(t)
	b.fakeVPC = h.vpc
	d := h.deps()
	d.NewVPC = func(string, string) (VPC, error) { return b, nil }
	return h, d
}

func bmRequest() ProposeRequest {
	req := proposeRequest()
	req.TargetKind = plan.TargetBareMetal
	req.Profile = bmProfile
	return req
}

func refusal(t *testing.T, err error, code string) help.Message {
	t.Helper()
	var r help.Refusals
	if errors.As(err, &r) {
		for _, m := range r {
			if m.Code == code {
				return m
			}
		}
	}
	t.Fatalf("want refusal %s, got %v", code, err)
	return help.Message{}
}

func warning(ws []help.Message, code string) (help.Message, bool) {
	for _, w := range ws {
		if w.Code == code {
			return w, true
		}
	}
	return help.Message{}, false
}

func mustContain(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%q lacks %q", text, w)
		}
	}
}

func TestBareMetalProposeWithNoProfileListsTheProfilesWithCapacityInTheSubnetsZone(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.Profile = ""
	_, _, err := d.Propose(context.Background(), req)
	m := refusal(t, err, "bm-profile-required")
	mustContain(t, m.Message, "eu-de-3", bmProfile, "8 cores", "128 GiB", "1 x 480 GB", "2 x 3200 GB", "USD 3.10 an hour",
		"mx3-metal-16x128", "price unknown")
	if strings.Contains(m.Message, "cx3d") {
		t.Errorf("a profile without capacity in eu-de-3 is listed: %q", m.Message)
	}
}

func TestBareMetalProposeFillsTheImageAndEachDiskItsDriveFromTheProfile(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	p, warnings, err := d.Propose(context.Background(), bmRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Target.IsBareMetal() || p.Target.Profile != bmProfile || p.Target.BareMetal == nil {
		t.Fatalf("target %+v", p.Target)
	}
	// the newest Ubuntu 24.04 image allowed on bare metal without secure boot, chosen by system and version
	if p.Target.StockImage != bmUbuntu {
		t.Fatalf("stock image %q", p.Target.StockImage)
	}
	want := []plan.BareMetalDisk{{Disk: "Hard disk 1", DiskKey: 2000, Drive: 0, DriveGB: 480}, {Disk: "Hard disk 2", DiskKey: 2001, Drive: 1, DriveGB: 3200}}
	if !slices.Equal(p.Target.BareMetal.Disks, want) {
		t.Fatalf("disks %+v, want %+v", p.Target.BareMetal.Disks, want)
	}
	cost, ok := warning(warnings, "note-bm-cost")
	if !ok {
		t.Fatalf("no cost note in %v", warnings)
	}
	mustContain(t, cost.Message, bmProfile, "USD 3.10 an hour")
	if strings.Contains(cost.Message, "a day") {
		t.Errorf("a cold plan is given a cost per day: %q", cost.Message)
	}
	if _, ok := warning(warnings, "note-bm-storage-unmanaged"); !ok {
		t.Errorf("the plan's own warnings are lost: %v", warnings)
	}
	if !slices.Contains(b.zonesAsked, "eu-de-3") {
		t.Errorf("capacity in the subnet's zone was not asked: %v", b.zonesAsked)
	}
}

func TestBareMetalCostNoteGivesAWarmPlanItsCostPerDay(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.Warm = true
	_, warnings, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	cost, _ := warning(warnings, "note-bm-cost")
	mustContain(t, cost.Message, "USD 74.40 a day")
}

func TestBareMetalCostNoteSaysAnUnreadablePriceIsUnknownAndDoesNotRefuse(t *testing.T) {
	b := newBMVPC()
	b.prices = nil
	_, d := bmHarness(t, b)
	_, warnings, err := d.Propose(context.Background(), bmRequest())
	if err != nil {
		t.Fatal(err)
	}
	cost, ok := warning(warnings, "note-bm-cost")
	if !ok {
		t.Fatalf("no cost note in %v", warnings)
	}
	mustContain(t, cost.Message, "unknown", "the catalog has no price for "+bmProfile)
}

func TestBareMetalProposeRefusesAProfileTheRegionDoesNotHave(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.Profile = "bx2-4x16"
	_, _, err := d.Propose(context.Background(), req)
	mustContain(t, refusal(t, err, "bm-profile-unknown").Message, "bx2-4x16", "eu-de", bmProfile)
}

func TestBareMetalProposeRefusesAProfileWithoutCapacityInTheZoneAndNamesTheZonesThatHaveIt(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.Profile = "cx3d-metal-48x128"
	_, _, err := d.Propose(context.Background(), req)
	m := refusal(t, err, "bm-no-capacity-in-zone")
	mustContain(t, m.Message, "cx3d-metal-48x128", "eu-de-3", "eu-de-1")
	if strings.Contains(m.Message, "eu-de-2") {
		t.Errorf("a zone without capacity is named: %q", m.Message)
	}

	b.capacity["eu-de-1"] = nil
	_, _, err = d.Propose(context.Background(), req)
	mustContain(t, refusal(t, err, "bm-no-capacity-in-zone").Message, "no zone")
}

func TestBareMetalProposeGivesADataDiskNoDriveWhenTheProfileHasNone(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.Profile = "mx3-metal-16x128"
	_, _, err := d.Propose(context.Background(), req)
	if codes := refusalCodes(err); !strings.Contains(codes, "bm-too-few-drives") {
		t.Fatalf("codes %v", codes)
	}
}

func runningBareMetal(id string, ordered bool) store.Record {
	rec := store.Record{ID: id, Outcome: store.Outcome{Status: store.StatusRunning},
		Plan: plan.Plan{Target: plan.Target{Region: "eu-de", Kind: plan.TargetBareMetal}}}
	if ordered {
		rec.Ledger.Entries = []store.Entry{{Type: store.LedgerBareMetalServer, Name: "v2v-" + id + "-bm", ID: "bm-" + id, State: store.EntryCreated}}
	}
	return rec
}

func TestBareMetalAccountLimitCountsListedServersAndMovesThatHaveNotOrderedYet(t *testing.T) {
	b := newBMVPC()
	b.servers = 24
	h, d := bmHarness(t, b)
	if _, _, err := d.Propose(context.Background(), bmRequest()); err != nil {
		t.Fatalf("24 servers leave room for one: %v", err)
	}
	// a move that has ordered its server is in VPC's count already
	saveRecord(t, h.dir, runningBareMetal("m1", true))
	// a finished move and a virtual server move hold no server
	done := runningBareMetal("m2", false)
	done.Outcome.Status = store.StatusFailed
	saveRecord(t, h.dir, done)
	saveRecord(t, h.dir, store.Record{ID: "m3", Outcome: store.Outcome{Status: store.StatusRunning}, Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}})
	if _, _, err := d.Propose(context.Background(), bmRequest()); err != nil {
		t.Fatalf("no move is waiting to order: %v", err)
	}
	saveRecord(t, h.dir, runningBareMetal("m4", false))
	_, _, err := d.Propose(context.Background(), bmRequest())
	mustContain(t, refusal(t, err, "bm-account-limit").Message, "24", "1", "25")
}

func TestBareMetalRoomIsTheLimitLessListedServersAndWaitingMoves(t *testing.T) {
	b := newBMVPC()
	b.servers = 20
	h, d := bmHarness(t, b)
	saveRecord(t, h.dir, runningBareMetal("m1", false))
	room, err := d.BareMetalRoom(context.Background(), "eu-de")
	if err != nil || room != 4 {
		t.Fatalf("room %d %v", room, err)
	}
}

// proposeBMGuest proposes a bare metal plan for a guest that vCenter reports as id and config.
func proposeBMGuest(t *testing.T, b *bmVPC, id, config, licence string) (plan.Plan, error) {
	t.Helper()
	_, d := bmHarness(t, b)
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &guestSource{fakeSource: &fakeSource{}, id: id, config: config}, nil
	}
	req := bmRequest()
	req.Licence = licence
	p, _, err := d.Propose(context.Background(), req)
	return p, err
}

func TestBareMetalLicenceIBMForRHELIsRefusedUntilTheRHELImageCanRunFromRAM(t *testing.T) {
	_, err := proposeBMGuest(t, newBMVPC(), "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", plan.LicenceIBM)
	mustContain(t, refusal(t, err, "bm-licence-no-image").Message, "Red Hat Enterprise Linux 9", "run from RAM", "keep")
	if codes := refusalCodes(err); strings.Contains(codes, "bm-image-not-allowed") {
		t.Errorf("one reason is given twice: %v", codes)
	}

	b := newBMVPC()
	b.images = b.images[:2]
	_, err = proposeBMGuest(t, b, "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", plan.LicenceIBM)
	mustContain(t, refusal(t, err, "bm-licence-no-image").Message, "Red Hat Enterprise Linux 9", "no image")
}

func TestBareMetalLicenceKeepForRHELOrdersTheUbuntuImage(t *testing.T) {
	p, err := proposeBMGuest(t, newBMVPC(), "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", plan.LicenceKeep)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.StockImage != bmUbuntu || p.Guest.LicenceMode() != plan.LicenceKeep {
		t.Fatalf("image %q licence %q", p.Target.StockImage, p.Guest.Licence)
	}
}

func TestBareMetalProposeRefusesWhenNoUbuntuImageIsAllowedOnBareMetal(t *testing.T) {
	b := newBMVPC()
	b.images = b.images[1:]
	_, d := bmHarness(t, b)
	_, _, err := d.Propose(context.Background(), bmRequest())
	if help.CodeOf(err) != "plan-no-image-found" {
		t.Fatalf("err %v", err)
	}
	mustContain(t, err.Error(), "Ubuntu 24.04", "bare metal")
}

func TestBareMetalSSHFromTheWorkersSubnetIsCheckedAgainstTheServersGroups(t *testing.T) {
	b := newBMVPC()
	b.admit = vpc.AdmitNo
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.SecurityGroups = []string{"v2v-app"}
	_, _, err := d.Propose(context.Background(), req)
	mustContain(t, refusal(t, err, "bm-ssh-from-worker-blocked").Message, "v2v-app", "10.1.0.0/24", "22")
	if !slices.Equal(b.groups, []string{"v2v-app"}) || b.cidr != "10.1.0.0/24" {
		t.Fatalf("asked for %v from %q", b.groups, b.cidr)
	}

	b.admit = vpc.AdmitUnknown
	_, warnings, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := warning(warnings, "bm-ssh-from-worker-unconfirmed"); !ok {
		t.Fatalf("no warning in %v", warnings)
	}
}

func TestBareMetalSSHCheckUsesTheWorkerSubnetSetting(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	d.Getenv = func(k string) string {
		if k == WorkerSubnetSetting {
			return "v2v-workers"
		}
		return testEnv[k]
	}
	if _, _, err := d.Propose(context.Background(), bmRequest()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.addressesOf, "v2v-workers") {
		t.Fatalf("the worker subnet was not read: %v", b.addressesOf)
	}
	if b.groups != nil {
		t.Fatalf("no group named means the default group, asked for %v", b.groups)
	}
}

func proposedBM(t *testing.T, b *bmVPC) (Deps, plan.Plan) {
	t.Helper()
	_, d := bmHarness(t, b)
	p, _, err := d.Propose(context.Background(), bmRequest())
	if err != nil {
		t.Fatal(err)
	}
	return d, p
}

func TestBareMetalCheckPlanPassesTheProposedPlan(t *testing.T) {
	d, p := proposedBM(t, newBMVPC())
	warnings, err := d.CheckPlan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := warning(warnings, "note-bm-cost"); !ok {
		t.Fatalf("no cost note in %v", warnings)
	}
}

func TestBareMetalCheckPlanRefusesADriveSizeThatIsUnknownOrNotTheProfiles(t *testing.T) {
	d, p := proposedBM(t, newBMVPC())
	p.Target.BareMetal.Disks[0].DriveGB = 0
	_, err := d.CheckPlan(context.Background(), p)
	mustContain(t, refusal(t, err, "bm-drive-size-unknown").Message, "drive 0", "480")

	p.Target.BareMetal.Disks[0].DriveGB = 9999
	_, err = d.CheckPlan(context.Background(), p)
	mustContain(t, refusal(t, err, "bm-drive-size-differs").Message, "9999", "480", bmProfile)
}

func TestBareMetalCheckPlanRefusesADriveTheProfileDoesNotHave(t *testing.T) {
	d, p := proposedBM(t, newBMVPC())
	// the profile has two secondary drives, 1 and 2
	p.Target.BareMetal.Disks[1].Drive = 2
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("drive 2 is there: %v", err)
	}
	p.Target.BareMetal.Disks[1].Drive = 3
	_, err := d.CheckPlan(context.Background(), p)
	mustContain(t, refusal(t, err, "bm-too-few-drives").Message, "drive 3", bmProfile)
}

func TestBareMetalCheckPlanRefusesAStockImageNotAllowedOnBareMetal(t *testing.T) {
	d, p := proposedBM(t, newBMVPC())
	for _, img := range []string{"ibm-ubuntu-24-04-6-minimal-amd64-1", "ibm-ubuntu-24-04-3-minimal-amd64-2"} {
		p.Target.StockImage = img
		_, err := d.CheckPlan(context.Background(), p)
		mustContain(t, refusal(t, err, "bm-image-not-allowed").Message, img)
	}
}

func TestBareMetalCheckPlanRefusesAProfileWithoutCapacityAtMoveStart(t *testing.T) {
	b := newBMVPC()
	d, p := proposedBM(t, b)
	b.capacity["eu-de-3"] = []string{"mx3-metal-16x128"}
	_, err := d.CheckPlan(context.Background(), p)
	mustContain(t, refusal(t, err, "bm-no-capacity-in-zone").Message, "eu-de-1")
}

func TestBareMetalCheckPlanRefusesAPlanWithNoProfile(t *testing.T) {
	d, p := proposedBM(t, newBMVPC())
	p.Target.Profile = ""
	_, err := d.CheckPlan(context.Background(), p)
	refusal(t, err, "bm-profile-required")
}

// A VPC client without the bare metal calls cannot check a bare metal plan, so the plan is not passed unchecked.
func TestBareMetalPlanIsRefusedByAClientWithoutBareMetalCalls(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	_, _, err := d.Propose(context.Background(), bmRequest())
	if help.CodeOf(err) != "bm-not-available" {
		t.Fatalf("propose: %v", err)
	}
	_, p := proposedBM(t, newBMVPC())
	if _, err := d.CheckPlan(context.Background(), p); help.CodeOf(err) != "bm-not-available" {
		t.Fatalf("check: %v", err)
	}
}

func TestAVirtualServerPlanMakesNoBareMetalCall(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if b.calls != 0 {
		t.Fatalf("%d bare metal calls for a virtual server plan", b.calls)
	}
}

func TestBareMetalProposeRefusesVeeamAndSaysWhichSourcesItTakes(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	for _, source := range []string{plan.SourceVeeam} {
		req := bmRequest()
		req.Source = source
		_, _, err := d.Propose(context.Background(), req)
		m := refusal(t, err, "bm-source-not-vsphere")
		mustContain(t, m.Message, source, "hyperv", "ocpv", "ova", "vsphere")
	}
}

func TestBareMetalProposeAppliesTheRequestsDriverAndKeepChoices(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	hours := 6
	req.NICDriver, req.KeepFailedHours = plan.NICNewerKernel, &hours
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	bt := p.Target.BareMetal
	if bt.NICDriver != plan.NICNewerKernel || bt.KeepFailedHours == nil || *bt.KeepFailedHours != 6 {
		t.Fatalf("target %+v", bt)
	}
	// an empty request leaves both to their defaults, so the plan reads as before
	p, _, err = d.Propose(context.Background(), bmRequest())
	if err != nil {
		t.Fatal(err)
	}
	if bt := p.Target.BareMetal; bt.NICDriver != "" || bt.KeepFailedHours != nil {
		t.Fatalf("defaults were written: %+v", bt)
	}
}

func TestBareMetalProposeRefusesAnUnknownDriverChoiceAndTooManyKeepHours(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.NICDriver = "fancy"
	if _, _, err := d.Propose(context.Background(), req); err == nil {
		t.Fatal("an unknown nicDriver was accepted")
	}
	req = bmRequest()
	hours := 25
	req.KeepFailedHours = &hours
	if _, _, err := d.Propose(context.Background(), req); err == nil {
		t.Fatal("keepFailedHours over 24 was accepted")
	}
}

func TestBareMetalProposeMovesADiskToTheDriveTheRequestChooses(t *testing.T) {
	b := newBMVPC()
	_, d := bmHarness(t, b)
	req := bmRequest()
	req.BareMetalDrives = []plan.BareMetalDisk{{DiskKey: 2001, Drive: 2}}
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []plan.BareMetalDisk{{Disk: "Hard disk 1", DiskKey: 2000, Drive: 0, DriveGB: 480}, {Disk: "Hard disk 2", DiskKey: 2001, Drive: 2, DriveGB: 3200}}
	if !slices.Equal(p.Target.BareMetal.Disks, want) {
		t.Fatalf("disks %+v, want %+v", p.Target.BareMetal.Disks, want)
	}
	req.BareMetalDrives = []plan.BareMetalDisk{{DiskKey: 9999, Drive: 1}}
	if _, _, err := d.Propose(context.Background(), req); err == nil {
		t.Fatal("a drive choice for a disk the VM does not have was accepted")
	}
}

func TestProposeRefusesBareMetalChoicesOnAVirtualServerTarget(t *testing.T) {
	_, d := bmHarness(t, newBMVPC())
	req := bmRequest()
	req.TargetKind = ""
	req.NICDriver = plan.NICNewerKernel
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
}

// Issue #380: the RHEL path is built and waits only for a lab run; adding the image here is the one change that lets
// licence ibm order IBM's RHEL image.
func TestBareMetalLicenceIBMForRHELOrdersTheRHELImageOnceItCanRunFromRAM(t *testing.T) {
	ramProvedImages["rhel"] = true
	defer delete(ramProvedImages, "rhel")
	p, err := proposeBMGuest(t, newBMVPC(), "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", plan.LicenceIBM)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Target.StockImage, "ibm-redhat-9") {
		t.Fatalf("image %q", p.Target.StockImage)
	}
}

func TestPriceTextForAnUnknownPriceAlwaysGivesAReason(t *testing.T) {
	if got := priceText(vpc.Price{}); got != "price unknown: the catalog lists no price for this profile" {
		t.Fatalf("%q", got)
	}
}

func TestChooseDrivesFindsTheDiskByNameOrByKey(t *testing.T) {
	pr := vpc.BareMetalProfile{Boot: vpc.BareMetalDrives{SizeGB: 480}, Secondary: []vpc.BareMetalDrives{{SizeGB: 3200, Count: 2}}}
	mk := func() plan.Plan {
		p := plan.Plan{Target: plan.Target{BareMetal: &plan.BareMetalTarget{}}, Disks: []plan.Disk{{Key: 2000, Name: "disk0", Role: plan.RoleBoot}, {Key: 2001, Name: "disk1"}}}
		fillDrives(&p, pr)
		return p
	}
	for name, c := range map[string]plan.BareMetalDisk{"name": {Disk: "disk1", Drive: 2}, "key": {DiskKey: 2001, Drive: 2}} {
		p := mk()
		if err := chooseDrives(&p, pr, []plan.BareMetalDisk{c}); err != nil || p.Target.BareMetal.Disks[1].Drive != 2 {
			t.Errorf("%s: %v %+v", name, err, p.Target.BareMetal.Disks)
		}
	}
	p := mk()
	if err := chooseDrives(&p, pr, []plan.BareMetalDisk{{Disk: "nope", Drive: 1}}); err == nil {
		t.Error("a disk the VM does not have was accepted")
	}
}

// ---- reuse of an existing server (spec 16, issue #466) ----

// reusable is a server this tool made: stopped, on the plan's profile with the profile's drives, at the plan's address.
func reusable() vpc.BareMetalServer {
	return vpc.BareMetalServer{ID: "bm-srv-1", Name: "v2v-lab-bm", Status: "stopped", Profile: bmProfile, ResourceGroup: "vsphere-2-vpc-rg",
		PrimaryIP: "10.1.0.20", Disks: []vpc.BareMetalDisk{{Name: "boot", SizeGB: 480}, {Name: "d1", SizeGB: 3200}, {Name: "d2", SizeGB: 3200}}}
}

// reuseVPC is a bare metal fake that holds one reusable server and the reserved address it keeps.
func reuseVPC(mutate func(*vpc.BareMetalServer)) *bmVPC {
	b := newBMVPC()
	s := reusable()
	if mutate != nil {
		mutate(&s)
	}
	b.existing = []vpc.BareMetalServer{s}
	b.reserved = []vpc.ReservedIP{{Address: s.PrimaryIP, Name: "v2v-old-ip", Holder: s.Name}}
	return b
}

func reuseRequest(server string) ProposeRequest {
	req := bmRequest()
	req.ReuseServer = server
	return req
}

func TestBareMetalReuseIsPlannedWithoutOrderingCapacityOrTheAccountLimit(t *testing.T) {
	b := reuseVPC(nil)
	b.servers = 25 // the account is full, which only stops an order
	b.capacity = nil
	_, d := bmHarness(t, b)
	p, warnings, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	if err != nil {
		t.Fatalf("a server that already exists needs no capacity and no room: %v", err)
	}
	if p.Target.BareMetal == nil || p.Target.BareMetal.ReuseServer != "v2v-lab-bm" || p.Target.BareMetal.ConfirmWipe {
		t.Fatalf("plan target %+v", p.Target.BareMetal)
	}
	note, ok := warning(warnings, "note-bm-reuse")
	if !ok {
		t.Fatalf("no reuse note in %v", warnings)
	}
	mustContain(t, note.Message, "v2v-lab-bm", bmProfile, "1 x 480 GB", "2 x 3200 GB", "USD 3.10 an hour", "already exists", "whether or not this move runs", "never deletes", "wait for capacity", "not minutes")
	if strings.Contains(note.Message, "ordering time") {
		t.Errorf("the note says reuse saves ordering time, which the lab run did not show: %s", note.Message)
	}
	if _, ok := warning(warnings, "note-bm-cost"); ok {
		t.Errorf("a reused server is given an order cost: %v", warnings)
	}
}

func TestBareMetalReuseFindsTheServerByIDToo(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(nil))
	p, _, err := d.Propose(context.Background(), reuseRequest("bm-srv-1"))
	if err != nil {
		t.Fatal(err)
	}
	// the plan holds the server's name whichever way it was named, so two plans for one server compare equal
	if got := p.Target.BareMetal.ReuseServer; got != "v2v-lab-bm" {
		t.Fatalf("the plan names the server %q, want its name", got)
	}
}

func TestBareMetalReuseOfAServerThatDoesNotExistIsRefused(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(nil))
	_, _, err := d.Propose(context.Background(), reuseRequest("v2v-nothing"))
	mustContain(t, refusal(t, err, "bm-reuse-not-found").Message, "v2v-nothing")
}

func TestBareMetalReuseOfAServerOfAnotherProfileIsRefused(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(func(s *vpc.BareMetalServer) { s.Profile = "mx3-metal-16x128" }))
	_, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	mustContain(t, refusal(t, err, "bm-reuse-wrong-profile").Message, "v2v-lab-bm", "mx3-metal-16x128", bmProfile)
}

func TestBareMetalReuseOfAServerWhoseDrivesAreTooSmallIsRefused(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(func(s *vpc.BareMetalServer) { s.Disks = s.Disks[:1] }))
	_, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	refusal(t, err, "bm-reuse-drives-too-small")
}

func TestBareMetalReuseAcceptsARunningServerAndRefusesAnyOtherStatus(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(func(s *vpc.BareMetalServer) { s.Status = "running" }))
	if _, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm")); err != nil {
		t.Fatalf("a running server is reused: %v", err)
	}
	for _, status := range []string{"pending", "starting", "stopping", "restarting", "failed", "deleting"} {
		_, d := bmHarness(t, reuseVPC(func(s *vpc.BareMetalServer) { s.Status = status }))
		_, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
		mustContain(t, refusal(t, err, "bm-reuse-busy").Message, "v2v-lab-bm", status)
	}
}

func TestBareMetalReuseOfAServerThisToolDidNotMakeNeedsConfirmWipe(t *testing.T) {
	for name, mutate := range map[string]func(*vpc.BareMetalServer){
		"name":           func(s *vpc.BareMetalServer) { s.Name = "prod-db" },
		"resource group": func(s *vpc.BareMetalServer) { s.ResourceGroup = "another-rg" },
	} {
		b := reuseVPC(mutate)
		_, d := bmHarness(t, b)
		_, _, err := d.Propose(context.Background(), reuseRequest(b.existing[0].Name))
		m := refusal(t, err, "bm-reuse-not-ours")
		mustContain(t, m.Message, b.existing[0].Name, "confirmWipe")
		req := reuseRequest(b.existing[0].Name)
		req.ConfirmWipe = true
		// a plan author alone cannot wipe a server the tool did not make: v2vd's administrator must allow it
		_, _, err = d.Propose(context.Background(), req)
		mustContain(t, refusal(t, err, "bm-reuse-not-ours").Message, "V2V_REUSE_ALLOW_UNOWNED")
		inner := d.Getenv
		d.Getenv = func(k string) string {
			if k == "V2V_REUSE_ALLOW_UNOWNED" {
				return "true"
			}
			return inner(k)
		}
		p, warnings, err := d.Propose(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: confirmWipe lets the move name it: %v", name, err)
		}
		if !p.Target.BareMetal.ConfirmWipe {
			t.Errorf("%s: the plan does not carry confirmWipe", name)
		}
		note, _ := warning(warnings, "note-bm-reuse")
		mustContain(t, note.Message, "did not make")
	}
}

func TestBareMetalReuseNeedsThePlansAddressToBeTheServersOwn(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(nil))
	req := reuseRequest("v2v-lab-bm")
	req.IP = "10.1.0.77"
	_, _, err := d.Propose(context.Background(), req)
	mustContain(t, refusal(t, err, "bm-reuse-ip-mismatch").Message, "10.1.0.77", "10.1.0.20")
	req.IP = ""
	_, _, err = d.Propose(context.Background(), req)
	refusal(t, err, "bm-reuse-ip-mismatch")
}

func TestBareMetalReuseOfAServerAnotherRunningMoveReusesIsRefused(t *testing.T) {
	h, d := bmHarness(t, reuseVPC(nil))
	other := runningBareMetal("m1", false)
	other.Plan.Target.BareMetal = &plan.BareMetalTarget{ReuseServer: "bm-srv-1"} // the same server, named by its id
	saveRecord(t, h.dir, other)
	_, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	mustContain(t, refusal(t, err, "bm-reuse-in-use").Message, "v2v-lab-bm", "m1")

	// a move that ended holds nothing
	other.Outcome.Status = store.StatusFailed
	saveRecord(t, h.dir, other)
	if _, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm")); err != nil {
		t.Fatalf("a finished move is in the way: %v", err)
	}
}

func TestBareMetalReuseOfAServerARunningMoveOrderedItselfIsRefused(t *testing.T) {
	h, d := bmHarness(t, reuseVPC(nil))
	other := runningBareMetal("m1", true)
	other.BareMetal = &store.BareMetalRecord{ServerID: "bm-srv-1"} // it ordered the server; its plan has no reuseServer
	other.Plan.Target.BareMetal = &plan.BareMetalTarget{}
	saveRecord(t, h.dir, other)
	other.Plan.Target.IP = "10.1.0.99" // a different address than the reuse plan's
	saveRecord(t, h.dir, other)
	_, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	mustContain(t, refusal(t, err, "bm-reuse-in-use").Message, "v2v-lab-bm", "m1")
}

func TestBareMetalReuseOptionsNeedABareMetalTarget(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(nil))
	req := proposeRequest()
	req.ReuseServer = "v2v-lab-bm"
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
	req = proposeRequest()
	req.ConfirmWipe = true
	_, _, err = d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
}

func TestBareMetalReuseOfAHandWrittenPlanIsCheckedToo(t *testing.T) {
	b := reuseVPC(nil)
	_, d := bmHarness(t, b)
	p, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("the proposed plan is refused when it is checked again: %v", err)
	}
	b.existing[0].Status = "starting"
	_, err = d.CheckPlan(context.Background(), p)
	refusal(t, err, "bm-reuse-busy")
}

// A running move that reuses a server will never order one, so it is not waiting for room in the account.
func TestBareMetalAccountLimitDoesNotCountRunningMovesThatReuseAServer(t *testing.T) {
	b := newBMVPC()
	b.servers = 24
	h, d := bmHarness(t, b)
	reuse := runningBareMetal("m1", false)
	reuse.Plan.Target.BareMetal = &plan.BareMetalTarget{ReuseServer: "v2v-lab-bm"}
	saveRecord(t, h.dir, reuse)
	if _, _, err := d.Propose(context.Background(), bmRequest()); err != nil {
		t.Fatalf("a reuse move takes no room: %v", err)
	}
	room, err := d.BareMetalRoom(context.Background(), "eu-de")
	if err != nil || room != 1 {
		t.Fatalf("room %d %v", room, err)
	}
}

func TestBareMetalReusePlanStoresTheResolvedServerID(t *testing.T) {
	_, d := bmHarness(t, reuseVPC(nil))
	p, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Target.BareMetal.ReuseServerID; got != "bm-srv-1" {
		t.Fatalf("the plan holds server id %q", got)
	}
}

// A name can come to mean another server between the plan and the check; the plan holds the id it was made for.
func TestBareMetalReuseRefusesAServerThatIsNotTheOneThePlanWasMadeFor(t *testing.T) {
	b := reuseVPC(nil)
	_, d := bmHarness(t, b)
	p, _, err := d.Propose(context.Background(), reuseRequest("v2v-lab-bm"))
	if err != nil {
		t.Fatal(err)
	}
	b.existing[0].ID = "bm-srv-2" // the name now belongs to a new server
	_, err = d.CheckPlan(context.Background(), p)
	mustContain(t, refusal(t, err, "bm-reuse-not-ours").Message, "bm-srv-1", "bm-srv-2")
}
