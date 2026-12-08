package moves

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// clKey is an obvious fake Classic key; no test uses a real one.
const clKey = "fake-classic-key-do-not-print-4471"

type fakeClassic struct {
	server classic.Server
	err    error
	byName map[string]int
	asked  []string
	cfg    classic.Config
}

func (f *fakeClassic) ResolveID(_ context.Context, _ classic.Kind, ref string) (int, error) {
	f.asked = append(f.asked, "resolve "+ref)
	if f.err != nil {
		return 0, f.err
	}
	if id, ok := f.byName[ref]; ok {
		return id, nil
	}
	var id int
	if _, err := fmt.Sscanf(ref, "%d", &id); err != nil {
		return 0, help.Errorf("classic-not-found", ref)
	}
	return id, nil
}

func (f *fakeClassic) Describe(_ context.Context, k classic.Kind, id int) (classic.Server, error) {
	f.asked = append(f.asked, fmt.Sprintf("describe %s %d", k, id))
	return f.server, f.err
}

func clServer() classic.Server {
	return classic.Server{ID: 1001, Kind: classic.VirtualServer, Hostname: "web01", Domain: "example.test", Datacenter: "fra02", Cores: 4, MemoryMB: 8192,
		OS: "Ubuntu 22.04-64 Minimal for VSI", OSCode: "UBUNTU_22_64",
		PrivateIP: "10.118.0.10", PublicIP: "203.0.113.10", PrivateVLAN: 1101, PublicVLAN: 1102, PowerState: classic.PowerOn, RootPasswordRecorded: true,
		Disks: []classic.Disk{{Device: "0", Name: "web01-boot", SizeBytes: 25 * gib}, {Device: "1", Name: "web01-swap", SizeBytes: 2 * gib},
			{Device: "2", Name: "web01-data", SizeBytes: 100 * gib}, {Device: "3", Name: "web01-metadata", SizeBytes: 64 << 20, Metadata: true}},
		NICs:    []classic.NIC{{Port: 1, MAC: "06:AA:00:00:00:02", IP: "203.0.113.10"}, {Port: 0, MAC: "06:aa:00:00:00:01", IP: "10.118.0.10", Private: true}},
		Storage: []classic.Storage{{Kind: classic.StorageBlock, ID: 55, Name: "SL02SEL000000-1", CapacityGB: 500, Address: "10.1.2.3"}}}
}

func clEnv() map[string]string {
	e := map[string]string{"CLASSIC_API_KEY": clKey}
	for k, v := range testEnv {
		e[k] = v
	}
	return e
}

func clDeps(s classic.Server) (*fakeClassic, Deps) {
	h := &harness{vpc: &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.250.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}}}
	f := &fakeClassic{server: s, byName: map[string]int{"web01": 1001}}
	env := clEnv()
	d := Deps{Getenv: func(k string) string { return env[k] },
		NewVPC: func(string, string) (VPC, error) { return h.vpc, nil },
		NewClassic: func(cfg classic.Config) (Classic, error) {
			f.cfg = cfg
			return f, nil
		},
		Reader: func() []byte { return nil }}
	return f, d
}

func clRequest(source string) ProposeRequest {
	return ProposeRequest{Source: source, VM: "1001", Subnet: "sn-1", StockImage: "ibm-ubuntu-22-04-5-minimal-amd64-1", AcceptNetworkStorageLeft: true}
}

func TestProposeClassicVirtualServerBuildsThePlan(t *testing.T) {
	f, d := clDeps(clServer())
	p, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.asked, "|") != "resolve 1001|describe vsi 1001" || f.cfg.APIKey != clKey || f.cfg.URL != classic.DefaultURL {
		t.Fatalf("asked %v cfg url %q", f.asked, f.cfg.URL)
	}
	if p.SourceKind() != plan.SourceClassicVSI || p.Mode != plan.ModeCold || p.Classic == nil || p.VM.MoRef != "" || p.VM.Name != "web01" {
		t.Fatalf("plan %+v", p)
	}
	c := *p.Classic
	if c.ID != 1001 || c.Hostname != "web01.example.test" || c.Datacenter != "fra02" || c.Cores != 4 || c.MemoryMB != 8192 || c.OS != "Ubuntu 22.04-64 Minimal for VSI" ||
		c.PrivateIP != "10.118.0.10" || c.PublicIP != "203.0.113.10" || c.PrivateVLAN != 1101 || c.PublicVLAN != 1102 || c.PortRedundancy || c.PowerState != "on" {
		t.Fatalf("classic %+v", c)
	}
	if len(c.NetworkStorage) != 1 || c.NetworkStorage[0] != (plan.ClassicStorage{Kind: "block", ID: 55, Name: "SL02SEL000000-1", CapacityGB: 500}) {
		t.Fatalf("storage %+v", c.NetworkStorage)
	}
	// every disk except the 64 MB metadata disk, in Classic's order; the swap disk is copied, and its volume is raised to the 10 GB a VPC volume needs; device 0 is the boot disk, and its volume is one GB more than Classic reports because the real disk is a little larger
	if len(p.Disks) != 3 || p.Disks[0].Name != "device-0" || p.Disks[0].Role != plan.RoleBoot || p.Disks[0].CapacityGB != 26 || p.Disks[0].SizeBytes != 25*gib ||
		p.Disks[1].Name != "device-1" || p.Disks[1].Role != plan.RoleData || p.Disks[1].CapacityGB != 10 || p.Disks[1].SizeBytes != 2*gib || p.Disks[2].Name != "device-2" || p.Disks[2].CapacityGB != 100 {
		t.Fatalf("disks %+v", p.Disks)
	}
	// the private card comes first and is the one the move carries; no address was asked for, so the new server gets one
	if len(p.VM.NICs) != 2 || !p.VM.NICs[0].Carried || p.VM.NICs[0].Label != "private" || p.VM.NICs[0].MAC != "06:aa:00:00:00:01" ||
		p.VM.NICs[1].Carried || p.VM.NICs[1].Label != "public" || p.Target.IP != "" {
		t.Fatalf("nics %+v ip %q", p.VM.NICs, p.Target.IP)
	}
	if p.Guest.Family != "linux" || p.Guest.Firmware != "bios" || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "22.04" || p.Guest.OS != "Ubuntu 22.04-64 Minimal for VSI" {
		t.Fatalf("guest %+v", p.Guest)
	}
	if p.Target.Profile != "bx3d-4x20" || p.Target.Zone != "eu-de-3" || p.Target.Name != "web01" {
		t.Fatalf("target %+v", p.Target)
	}
	found := false
	for _, w := range warns {
		found = found || w.Code == "plan-mac-changes"
	}
	if !found {
		t.Fatalf("warnings %v", warns)
	}
}

func TestProposeClassicWarnsTheDoubleLicenceAndTheColdStop(t *testing.T) {
	_, d := clDeps(clServer())
	_, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, w := range warns {
		codes = append(codes, w.Code)
	}
	if !ocHas(codes, "note-classic-double-licence") || !ocHas(codes, "note-classic-cold-stop") {
		t.Fatalf("warnings %v", codes)
	}
}

func TestProposeClassicVirtualServerSaysItsBootVolumeIsOneGBLarger(t *testing.T) {
	_, d := clDeps(clServer())
	_, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if w.Code == "note-classic-boot-volume-larger" {
			if !strings.Contains(w.Message, "25 GB") || !strings.Contains(w.Message, "26 GB") {
				t.Fatalf("%s", w.Message)
			}
			return
		}
	}
	t.Fatalf("warnings %v", warns)
}

func TestProposeClassicBareMetalBootVolumeHasNoVirtualServerNote(t *testing.T) {
	s := clServer()
	s.Kind = classic.BareMetal
	f, d := clDeps(s)
	f.byName["web01"] = 1001
	req := clRequest(plan.SourceClassicBM)
	req.VM, req.StockImage, req.IP, req.Profile = "web01", "ibm-ubuntu-22-04-5-minimal-amd64-1", "10.250.0.30", "bx2-16x64"
	p, warns, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// a bare metal volume is the disk plus 0.1%, rounded up to a whole GiB: 26 GiB for a disk of 25 GiB
	if p.Disks[0].CapacityGB != 26 {
		t.Fatalf("%+v", p.Disks[0])
	}
	for _, w := range warns {
		if w.Code == "note-classic-boot-volume-larger" {
			t.Fatalf("%v", w)
		}
	}
}

func TestProposeClassicBareMetalServerBuildsThePlan(t *testing.T) {
	s := classic.Server{ID: 2002, Kind: classic.BareMetal, Hostname: "db01", Domain: "example.test", Datacenter: "fra02", Cores: 16, MemoryMB: 64 * 1024,
		OS: "Ubuntu 22.04-64 Minimal", OSCode: "UBUNTU_22_64", PrivateIP: "10.118.0.20", PublicIP: "203.0.113.20", PrivateVLAN: 1101, PublicVLAN: 1102,
		PortRedundancy: true, PowerState: classic.PowerOff, RootPasswordRecorded: true, Disks: []classic.Disk{{Device: "0", Name: "drive 0", SizeBytes: 960 * gib}},
		NICs: []classic.NIC{{Port: 2, MAC: "0c:c4:00:00:00:03", IP: "10.118.0.20", Private: true}}}
	f, d := clDeps(s)
	req := clRequest(plan.SourceClassicBM)
	req.VM, req.StockImage, req.IP, req.Profile = "db01", "ibm-ubuntu-22-04-5-minimal-amd64-1", "10.250.0.30", "bx2-16x64"
	f.byName["db01"] = 2002
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.asked, "|") != "resolve db01|describe bm 2002" || p.SourceKind() != plan.SourceClassicBM {
		t.Fatalf("asked %v kind %s", f.asked, p.SourceKind())
	}
	if p.Guest.Family != "linux" || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "22.04" || !p.Classic.PortRedundancy || p.Classic.PowerState != "off" ||
		p.Target.IP != "10.250.0.30" || p.Disks[0].Role != plan.RoleBoot || p.Disks[0].CapacityGB != 961 {
		t.Fatalf("%+v %+v", p.Guest, p.Classic)
	}
}

// A Windows virtual server is read by image capture: the plan says so, leaves out the swap disk and needs no recorded root
// password. A Windows bare metal server has no other way than rescue, so it is refused.
func TestProposeClassicReadsAWindowsVirtualServerByImageAndRefusesAWindowsBareMetalServer(t *testing.T) {
	s := clServer()
	s.OS, s.OSCode = "Windows Server 2022 Standard Edition (64 bit)", "WIN_2022-STD_64"
	s.RootPasswordRecorded = false
	s.Disks[1].Swap = true
	_, d := clDeps(s)
	req := clRequest(plan.SourceClassicVSI)
	req.StockImage = "ibm-windows-server-2022-full-standard-amd64-1"
	p, warns, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Classic.ReadsByImage() || len(p.Disks) != 2 || p.Disks[0].Name != "device-0" || p.Disks[1].Name != "device-2" || p.Worker.ScratchGB != plan.DefaultScratchGB {
		t.Fatalf("%+v %+v", p.Classic, p.Disks)
	}
	var swap bool
	for _, w := range warns {
		swap = swap || w.Code == "note-classic-swap-left"
	}
	if !swap {
		t.Errorf("no swap note in %v", warns)
	}
	_, d = clDeps(s)
	req = clRequest(plan.SourceClassicBM)
	req.StockImage = "ibm-windows-server-2022-full-standard-amd64-1"
	if _, _, err := d.Propose(context.Background(), req); err == nil {
		t.Fatal("a Windows bare metal server was accepted")
	}
}

func TestProposeClassicRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*classic.Server, *ProposeRequest, *fakeClassic)
		code string
	}{
		"no disks": {func(s *classic.Server, _ *ProposeRequest, _ *fakeClassic) {
			s.Disks = []classic.Disk{{Device: "3", Name: "m-metadata", SizeBytes: 64 << 20, Metadata: true}}
		}, "classic-no-disks"},
		"no size": {func(s *classic.Server, _ *ProposeRequest, _ *fakeClassic) { s.Disks[0].SizeBytes = 0 }, "classic-disk-size-unknown"},
		"stop":    {func(_ *classic.Server, r *ProposeRequest, _ *fakeClassic) { r.StopSource = true }, "plan-hyperv-option-needs-hyperv"},
		"ambiguous": {func(_ *classic.Server, _ *ProposeRequest, f *fakeClassic) {
			f.err = help.Errorf("classic-server-ambiguous", "web01", "1001, 1002")
		}, "classic-server-ambiguous"},
		"not found": {func(_ *classic.Server, r *ProposeRequest, _ *fakeClassic) { r.VM = "nobody" }, "classic-not-found"},
		"unknown system": {func(s *classic.Server, _ *ProposeRequest, _ *fakeClassic) {
			s.OS = "FreeBSD 13"
			s.OSCode = "FREEBSD"
		}, "guest-os-no-stock-image"},
		"permission missing": {func(_ *classic.Server, _ *ProposeRequest, f *fakeClassic) {
			f.err = help.Errorf("classic-access-denied", "api.softlayer.com", 403, "SoftLayer_Virtual_Guest/1001/getObject")
		}, "classic-permission-missing"},
		"no recorded password": {func(s *classic.Server, _ *ProposeRequest, _ *fakeClassic) { s.RootPasswordRecorded = false }, "classic-no-recorded-password"},
		"storage not accepted": {func(_ *classic.Server, r *ProposeRequest, _ *fakeClassic) { r.AcceptNetworkStorageLeft = false }, "classic-network-storage"},
		"keeps the address":    {func(_ *classic.Server, r *ProposeRequest, _ *fakeClassic) { r.IP = "10.118.0.10" }, "classic-address-cannot-move"},
		"13 data": {func(s *classic.Server, _ *ProposeRequest, _ *fakeClassic) {
			for i := 0; i < 13; i++ {
				s.Disks = append(s.Disks, classic.Disk{Device: fmt.Sprint(10 + i), Name: "d", SizeBytes: 10 * gib})
			}
		}, "plan-data-disks-over-12"},
	} {
		s := clServer()
		req := clRequest(plan.SourceClassicVSI)
		f, d := clDeps(s)
		tc.edit(&s, &req, f)
		f.server = s
		req.StockImage = ""
		if name == "unknown system" {
			req.StockImage = ""
		}
		_, _, err := d.Propose(context.Background(), req)
		if !ocHas(ocCodes(err), tc.code) {
			t.Errorf("%s: want %s, got %v", name, tc.code, err)
		}
	}
}

func TestProposeClassicNeedsItsSettings(t *testing.T) {
	_, d := clDeps(clServer())
	d.Getenv = func(k string) string { return testEnv[k] }
	_, _, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "CLASSIC_API_KEY") {
		t.Fatalf("%v", err)
	}
}

func TestProposeClassicNamesEveryRefusalAtOnce(t *testing.T) {
	s := clServer()
	s.Disks[0].SizeBytes = 0
	s.Disks[1].SizeBytes = 0
	_, d := clDeps(s)
	_, _, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	r, ok := err.(help.Refusals)
	if !ok || len(r) != 2 {
		t.Fatalf("%v", err)
	}
}

func TestNoClassicOutputShowsTheKey(t *testing.T) {
	_, d := clDeps(clServer())
	p, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	y, _ := plan.Marshal(p)
	j, _ := json.Marshal(p)
	w, _ := json.Marshal(warns)
	for _, text := range []string{string(y), string(j), string(w)} {
		if strings.Contains(text, clKey) {
			t.Fatalf("the key is in %s", text)
		}
	}
}

func TestTheClassicKeyIsOneOfTheSecretValuesEveryFilterHides(t *testing.T) {
	t.Setenv("CLASSIC_API_KEY", clKey)
	if got := SecretFilter(os.Getenv, nil)("failed with " + clKey); strings.Contains(got, clKey) {
		t.Fatal(got)
	}
}

func TestAProposalFromANamedClassicAccountUsesThatAccountsKeyAndAddress(t *testing.T) {
	e := clEnv()
	delete(e, "CLASSIC_API_KEY")
	e[sources.FileVar] = "/etc/v2vd-sources.yaml"
	e[sources.LoginVar("acct-b", sources.TokenPart)] = "fake-acct-b-key"
	set := loadSetFrom(t, e, "sources:\n  - {name: acct-b, kind: classic, url: 'https://api.service.softlayer.com/rest/v3.1'}\n")
	f, d := clDeps(clServer())
	d.Getenv = func(k string) string { return e[k] }
	d.Sources = sources.NewHolder(set)
	req := clRequest(plan.SourceClassicVSI)
	req.SourceName = "acct-b"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if f.cfg.APIKey != "fake-acct-b-key" || f.cfg.URL != "https://api.service.softlayer.com/rest/v3.1" || p.SourceName != "" {
		t.Fatalf("cfg url %q sourceName %q", f.cfg.URL, p.SourceName)
	}
}

// fakeClassicAccount is a Classic account that can also control a server, as the real client can.
type fakeClassicAccount struct{ *fakeClassic }

func (fakeClassicAccount) PowerOffSoft(context.Context, classic.Kind, int) error { return nil }
func (fakeClassicAccount) PowerOff(context.Context, classic.Kind, int) error     { return nil }
func (fakeClassicAccount) PowerOn(context.Context, classic.Kind, int) error      { return nil }
func (fakeClassicAccount) StartRescue(context.Context, classic.Kind, int) error  { return nil }
func (fakeClassicAccount) EndRescue(context.Context, classic.Kind, int) error    { return nil }
func (fakeClassicAccount) RootPassword(context.Context, classic.Kind, int) ([]byte, error) {
	return nil, nil
}

func TestPrepareOfAClassicMoveBuildsTheClassicEngineFromTheAccountAndTheSetting(t *testing.T) {
	f, d := clDeps(clServer())
	d.NewClassic = func(cfg classic.Config) (Classic, error) { f.cfg = cfg; return fakeClassicAccount{f}, nil }
	var got *engine.ClassicSource
	d.NewClassicEngine = func(src *engine.ClassicSource, _ vpc.Client, _ *store.FileStore) Mover { got = src; return nil }
	for _, k := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		got = nil
		if _, err := d.Prepare(context.Background(), kindPlan(k), nil); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if got == nil || got.API == nil || got.Login == nil || got.AllowRescue != f.cfg.AllowRescue || !got.AllowRescue {
			t.Fatalf("%s: source %+v", k, got)
		}
	}
}

func TestPrepareOfAClassicMoveRefusesAnAccountThatCannotControlAServer(t *testing.T) {
	_, d := clDeps(clServer())
	d.NewClassicEngine = func(*engine.ClassicSource, vpc.Client, *store.FileStore) Mover { return nil }
	if _, err := d.Prepare(context.Background(), kindPlan(plan.SourceClassicVSI), nil); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("%v", err)
	}
}

func TestSameClassicServer(t *testing.T) {
	a := plan.Plan{Kind: plan.SourceClassicVSI, Classic: &plan.Classic{ID: 1}}
	b := plan.Plan{Kind: plan.SourceClassicVSI, Classic: &plan.Classic{ID: 1}}
	c := plan.Plan{Kind: plan.SourceClassicBM, Classic: &plan.Classic{ID: 1}}
	if !SameVM(a, b) || SameVM(a, c) || SameVM(a, plan.Plan{}) || SameVM(a, plan.Plan{Kind: plan.SourceClassicVSI, Classic: &plan.Classic{ID: 2}}) {
		t.Fatal("the same Classic server is the same kind and id")
	}
	if usesNFC(a) {
		t.Fatal("a Classic move holds no NFC connection")
	}
}

func TestProposeClassicSaysWhichConfigurationDiskItLeftOut(t *testing.T) {
	s := clServer()
	s.Disks[3].Device = "7"
	_, d := clDeps(s)
	p, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Disks) != 3 {
		t.Fatalf("disks %+v", p.Disks)
	}
	for _, w := range warns {
		if w.Code == "note-classic-config-disk-left" {
			if !strings.Contains(w.Message, "device 7") || !strings.Contains(w.Message, "web01-metadata") || !strings.Contains(w.Message, "64 MB") {
				t.Fatalf("%s", w.Message)
			}
			return
		}
	}
	t.Fatalf("warnings %v", warns)
}

func TestProposeClassicHasNoConfigurationDiskNoteWhenThereIsNone(t *testing.T) {
	s := clServer()
	s.Disks = s.Disks[:3]
	_, d := clDeps(s)
	_, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if w.Code == "note-classic-config-disk-left" {
			t.Fatalf("%v", w)
		}
	}
}

func TestProposeClassicLeavesOutACDDeviceAndSaysSo(t *testing.T) {
	s := clServer()
	s.CDDevices = []string{"3"}
	_, d := clDeps(s)
	p, warns, err := d.Propose(context.Background(), clRequest(plan.SourceClassicVSI))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Disks) != 3 {
		t.Fatalf("disks %+v", p.Disks)
	}
	for _, w := range warns {
		if w.Code == "note-classic-cd-left" {
			if !strings.Contains(w.Message, "device 3") {
				t.Fatalf("%s", w.Message)
			}
			return
		}
	}
	t.Fatalf("warnings %v", warns)
}

type fakeImageAccount struct{ engine.ClassicImageAPI }

type fakeObjectStore struct{ engine.ClassicObjects }

func TestPrepareOfAClassicMoveGivesTheEngineTheImageCallsAndObjectStorageOnlyWhenTheyAreSet(t *testing.T) {
	f, d := clDeps(clServer())
	d.NewClassic = func(cfg classic.Config) (Classic, error) { f.cfg = cfg; return fakeClassicAccount{f}, nil }
	var gotKey, gotRegion, gotInstance, gotCOSKey string
	d.NewClassicImage = func(cfg classic.Config) (engine.ClassicImageAPI, error) {
		gotKey = cfg.COSAPIKey
		return fakeImageAccount{}, nil
	}
	d.NewObjectStore = func(region, instance, key string) (engine.ClassicObjects, error) {
		gotRegion, gotInstance, gotCOSKey = region, instance, key
		return fakeObjectStore{}, nil
	}
	var got *engine.ClassicSource
	d.NewClassicEngine = func(src *engine.ClassicSource, _ vpc.Client, _ *store.FileStore) Mover { got = src; return nil }
	p := kindPlan(plan.SourceClassicVSI)
	if _, err := d.Prepare(context.Background(), p, nil); err != nil || got == nil || got.Image != nil || got.Objects != nil {
		t.Fatalf("without the settings: %v %+v", err, got)
	}
	env := clEnv()
	env["CLASSIC_COS_INSTANCE"], env["CLASSIC_COS_API_KEY"] = "guid-1", "fake-cos-key-do-not-print"
	d.Getenv = func(k string) string { return env[k] }
	if _, err := d.Prepare(context.Background(), p, nil); err != nil || got.Image == nil || got.Objects == nil {
		t.Fatalf("with the settings: %v %+v", err, got)
	}
	if gotKey != "fake-cos-key-do-not-print" || gotInstance != "guid-1" || gotCOSKey != gotKey || gotRegion != p.Target.Region {
		t.Fatalf("%q %q %q %q", gotKey, gotInstance, gotCOSKey, gotRegion)
	}
}

func TestClassicServerLookupAnswersWhatTheDescribeCallReports(t *testing.T) {
	f, d := clDeps(clServer())
	v, err := d.ClassicServer(context.Background(), "", classic.VirtualServer, "web01")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.asked, "|") != "resolve web01|describe vsi 1001" {
		t.Fatalf("asked %v", f.asked)
	}
	want := ClassicServerView{ID: 1001, Hostname: "web01.example.test", Datacenter: "fra02", OS: "Ubuntu 22.04-64 Minimal for VSI", Cores: 4, MemoryMB: 8192,
		PowerState: "on", Disks: 3, DiskBytes: 127 * gib, NetworkStorage: 1, ReadWay: "rescue", RescueAllowed: true, RootPasswordRecorded: true}
	if v != want {
		t.Fatalf("view %+v want %+v", v, want)
	}
}

func TestClassicServerLookupSaysAWindowsServerIsReadByImageAndWhetherObjectStorageIsSet(t *testing.T) {
	s := clServer()
	s.OS, s.OSCode, s.RootPasswordRecorded = "Windows Server 2022 Standard Edition (64 bit)", "WIN_2022-STD_64", false
	_, d := clDeps(s)
	v, err := d.ClassicServer(context.Background(), "", classic.VirtualServer, "1001")
	if err != nil {
		t.Fatal(err)
	}
	if v.ReadWay != "image" || v.ObjectStorage || v.RootPasswordRecorded {
		t.Fatalf("view %+v", v)
	}
	env := clEnv()
	env["CLASSIC_COS_INSTANCE"], env["CLASSIC_COS_API_KEY"] = "guid-1", "cos-key"
	d.Getenv = func(k string) string { return env[k] }
	if v, err = d.ClassicServer(context.Background(), "", classic.VirtualServer, "1001"); err != nil || !v.ObjectStorage {
		t.Fatalf("view %+v err %v", v, err)
	}
}

func TestClassicServerLookupSaysWhenRescueIsForbidden(t *testing.T) {
	_, d := clDeps(clServer())
	env := clEnv()
	env["CLASSIC_ALLOW_RESCUE"] = "false"
	d.Getenv = func(k string) string { return env[k] }
	v, err := d.ClassicServer(context.Background(), "", classic.VirtualServer, "1001")
	if err != nil || v.RescueAllowed {
		t.Fatalf("view %+v err %v", v, err)
	}
}

func TestClassicServerLookupRefusesWhenNoClassicSourceIsSet(t *testing.T) {
	_, d := clDeps(clServer())
	d.Getenv = func(k string) string { return testEnv[k] }
	_, err := d.ClassicServer(context.Background(), "", classic.VirtualServer, "web01")
	if help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("err %v", err)
	}
}

// A warm Classic plan is an agent plan: the agent reads the running server, so the plan is warm, names no way of reading by
// rescue or image, and carries the warnings of an agent move and none of the cold stop (#633).
func TestProposeClassicWarmWritesAnAgentPlanWithItsOwnWarnings(t *testing.T) {
	for _, source := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		s := clServer()
		if source == plan.SourceClassicBM {
			s.Kind = classic.BareMetal
		}
		_, d := clDeps(s)
		req := clRequest(source)
		req.Warm = true
		p, warns, err := d.Propose(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if p.Mode != plan.ModeWarm || !p.IsAgent() || p.Classic.ReadWay != "" {
			t.Errorf("%s: mode %s source mode %q read way %q", source, p.Mode, p.SourceMode, p.Classic.ReadWay)
		}
		var codes []string
		for _, w := range warns {
			codes = append(codes, w.Code)
		}
		for _, want := range []string{"note-classic-double-licence", "note-classic-agent-stop"} {
			if !ocHas(codes, want) {
				t.Errorf("%s: no %s in %v", source, want, codes)
			}
		}
		for _, bad := range []string{"note-classic-cold-stop", "note-classic-image-stop", "note-classic-image-write-loss"} {
			if ocHas(codes, bad) {
				t.Errorf("%s: %s is on a warm agent plan: %v", source, bad, codes)
			}
		}
	}
}

func TestProposeClassicWarmLeavesTheConfigurationDiskOut(t *testing.T) {
	_, d := clDeps(clServer())
	req := clRequest(plan.SourceClassicVSI)
	req.Warm = true
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, dk := range p.Disks {
		if dk.Name == "device-3" {
			t.Fatalf("the configuration disk is in the plan: %+v", p.Disks)
		}
	}
}

func TestProposeClassicWarmRefusesAWindowsServerBecauseItsAgentIsNotBuilt(t *testing.T) {
	s := clServer()
	s.OS, s.OSCode = "Windows Server 2022 Standard Edition (64 bit)", "WIN_2022-STD_64"
	_, d := clDeps(s)
	req := clRequest(plan.SourceClassicVSI)
	req.Warm, req.StockImage = true, "ibm-windows-server-2022-full-standard-amd64-1"
	_, _, err := d.Propose(context.Background(), req)
	if !ocHas(ocCodes(err), "plan-agent-windows-not-built") {
		t.Fatalf("%v", err)
	}
}

// The lab server of #511 (a Classic bare metal server): two 4 TB drives behind one RAID 1 volume. The plan lists the one disk the system
// sees, in bytes of decimal GB, with a volume that holds the 4,000,225,165,312 bytes the rescue system shows, and says why.
func TestProposeClassicBareMetalRaidVolumeIsOneDiskWithAVolumeThatHoldsIt(t *testing.T) {
	s := classic.Server{ID: 1234567, Kind: classic.BareMetal, Hostname: "v2v-lab-lbm", Datacenter: "fra02", Cores: 48, MemoryMB: 384 * 1024,
		OS: "Ubuntu 22.04-64 Minimal", OSCode: "UBUNTU_22_64", PrivateIP: "10.118.0.20", PowerState: classic.PowerOff, RootPasswordRecorded: true, LayoutKnown: true,
		Disks:  []classic.Disk{{Device: "0", Name: "volume 0", SizeBytes: 4_000_000_000_000, Drives: 2, Raid: "RAID 1"}},
		Drives: []classic.Disk{{Device: "0", Name: "drive 0", SizeBytes: 4_000_000_000_000}, {Device: "1", Name: "drive 1", SizeBytes: 4_000_000_000_000}},
		NICs:   []classic.NIC{{Port: 2, MAC: "0c:c4:00:00:00:03", IP: "10.118.0.20", Private: true}}}
	f, d := clDeps(s)
	req := clRequest(plan.SourceClassicBM)
	req.VM, req.StockImage, req.IP, req.Profile = "v2v-lab-lbm", "ibm-ubuntu-22-04-5-minimal-amd64-1", "10.250.0.30", "bx2-16x64"
	f.byName["v2v-lab-lbm"] = 1234567
	p, warns, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Disks) != 1 || p.Disks[0].SizeBytes != 4_000_000_000_000 {
		t.Fatalf("disks %+v", p.Disks)
	}
	if got := int64(p.Disks[0].CapacityGB) << 30; got < 4_000_225_165_312 || p.Disks[0].CapacityGB > 3740 {
		t.Fatalf("volume %d GB holds %d bytes, want at least 4,000,225,165,312 and not much more", p.Disks[0].CapacityGB, got)
	}
	for _, w := range warns {
		if w.Code == "note-classic-raid" {
			for _, want := range []string{"RAID 1", "2 drives", "one disk", "plan file"} {
				if !strings.Contains(w.Message, want) {
					t.Errorf("no %q in %q", want, w.Message)
				}
			}
			return
		}
	}
	t.Fatalf("no note-classic-raid in %v", warns)
}

func TestProposeClassicBareMetalWithNoRaidVolumeHasNoRaidNote(t *testing.T) {
	s := clServer()
	s.Kind = classic.BareMetal
	f, d := clDeps(s)
	f.byName["web01"] = 1001
	req := clRequest(plan.SourceClassicBM)
	req.VM, req.StockImage, req.IP, req.Profile = "web01", "ibm-ubuntu-22-04-5-minimal-amd64-1", "10.250.0.30", "bx2-16x64"
	_, warns, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if w.Code == "note-classic-raid" {
			t.Fatalf("%v", w)
		}
	}
}
