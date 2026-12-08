package moves

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const ocToken = "sha256~s3cr3t-cluster-token"

type fakeOCPV struct {
	vm    ocpv.VM
	err   error
	asked [][2]string
	list  []ocpv.VMSummary
	cfg   ocpv.Config
}

func (f *fakeOCPV) DescribeVM(_ context.Context, ns, name string) (ocpv.VM, error) {
	f.asked = append(f.asked, [2]string{ns, name})
	return f.vm, f.err
}
func (f *fakeOCPV) ListVMs(context.Context, string) ([]ocpv.VMSummary, error) { return f.list, f.err }

// the calls of a move are not made by these tests
func (f *fakeOCPV) Stop(context.Context, string, string, bool) error { return nil }
func (f *fakeOCPV) WaitStopped(context.Context, string, string, time.Duration) error {
	return nil
}
func (f *fakeOCPV) Start(context.Context, string, string, string, bool) error  { return nil }
func (f *fakeOCPV) CreateExport(context.Context, string, string, string) error { return nil }
func (f *fakeOCPV) WaitExportReady(context.Context, string, string, time.Duration) error {
	return nil
}
func (f *fakeOCPV) ExportLinks(context.Context, string, string) (ocpv.ExportLinks, error) {
	return ocpv.ExportLinks{}, nil
}
func (f *fakeOCPV) DeleteExport(context.Context, string, string) error { return nil }

// ocVM is a stopped VM with an EFI bootloader, a boot DataVolume (bootOrder 1) listed second, a data PVC, and a guest
// agent report that was kept from the last run.
func ocVM() ocpv.VM {
	return ocpv.VM{Namespace: "v2v-b17", Name: "web01", Status: "Stopped", RunStrategy: "Halted", Firmware: "efi", CPUs: 3, MemoryMB: 8192,
		Disks: []ocpv.Disk{
			{Name: "data", Kind: ocpv.KindPVC, Claim: "web01-data", SizeBytes: 20 * gib},
			{Name: "rootdisk", Kind: ocpv.KindDataVolume, Claim: "web01-root", SizeBytes: 40 * gib, BootOrder: 1},
			{Name: "cloudinitdisk", Kind: ocpv.KindOther},
		},
		NICs: []ocpv.NIC{{Name: "default", MAC: "02:ab:cd:00:00:01"}, {Name: "second", MAC: "02:ab:cd:00:00:02", IPs: []string{"10.1.0.88"}}}}
}

func ocEnv() map[string]string {
	e := map[string]string{"OCPV_API_URL": "https://api.sno.example:6443", "OCPV_TOKEN": ocToken}
	for k, v := range testEnv {
		e[k] = v
	}
	return e
}

func ocDeps(vm ocpv.VM) (*fakeOCPV, Deps) {
	h := &harness{vpc: &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}}}
	f := &fakeOCPV{vm: vm}
	env := ocEnv()
	d := Deps{Getenv: func(k string) string { return env[k] },
		NewVPC: func(string, string) (VPC, error) { return h.vpc, nil },
		NewOCPV: func(cfg ocpv.Config) (OCPV, error) {
			f.cfg = cfg
			return f, nil
		},
		Reader: func() []byte { return nil }}
	return f, d
}

func ocRequest() ProposeRequest {
	return ProposeRequest{Source: plan.SourceOCPV, Namespace: "v2v-b17", VM: "web01", Subnet: "sn-1", StockImage: "ibm-ubuntu-24-04-3-minimal-amd64-2"}
}

func ocCodes(err error) []string {
	var out []string
	if r, ok := err.(help.Refusals); ok {
		for _, m := range r {
			out = append(out, m.Code)
		}
	} else if err != nil {
		out = append(out, help.CodeOf(err))
	}
	return out
}

func ocHas(codes []string, want string) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}

func ocWarn(ms []help.Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Code)
	}
	return out
}

func TestProposeOCPVBuildsThePlan(t *testing.T) {
	vm := ocVM()
	vm.NICs[0].IPs = []string{"fe80::1", "10.1.0.50"}
	f, d := ocDeps(vm)
	p, warns, err := d.Propose(context.Background(), ocRequest())
	if err != nil {
		t.Fatal(err)
	}
	if f.asked[0] != [2]string{"v2v-b17", "web01"} || f.cfg.Token != ocToken {
		t.Fatalf("asked %v cfg %+v", f.asked, f.cfg)
	}
	if p.SourceKind() != plan.SourceOCPV || p.Mode != plan.ModeCold || p.OCPV == nil || p.OCPV.Namespace != "v2v-b17" || p.OCPV.VM != "web01" || p.OCPV.StopSource {
		t.Fatalf("plan %+v ocpv %+v", p, p.OCPV)
	}
	if p.VM.MoRef != "" || p.VM.Name != "web01" || p.Target.Zone != "eu-de-3" || p.Target.Subnet != "v2v-sn" || p.Target.Name != "web01" {
		t.Fatalf("target %+v vm %+v", p.Target, p.VM)
	}
	// no address was given, so the new server takes the one the guest agent reports on the carried card (the first)
	if p.Target.IP != "10.1.0.50" {
		t.Fatalf("ip %q", p.Target.IP)
	}
	if len(p.VM.NICs) != 2 || !p.VM.NICs[0].Carried || p.VM.NICs[1].Carried || p.VM.NICs[0].MAC != "02:ab:cd:00:00:01" || p.VM.NICs[0].Label != "default" {
		t.Fatalf("nics %+v", p.VM.NICs)
	}
	if p.Guest.Family != "linux" || p.Guest.Firmware != "efi" || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" {
		t.Fatalf("guest %+v", p.Guest)
	}
	if p.Target.Profile != "bx3d-4x20" {
		t.Fatalf("profile %q (3 CPUs, 8 GiB, EFI)", p.Target.Profile)
	}
	// the cloud-init volume is not a disk to carry; the boot disk is the one with bootOrder 1, not the first listed
	if len(p.Disks) != 2 || p.Disks[0].Name != "data" || p.Disks[0].Role != plan.RoleData || p.Disks[0].CapacityGB != 20 ||
		p.Disks[1].Name != "rootdisk" || p.Disks[1].Role != plan.RoleBoot || p.Disks[1].CapacityGB != 40 {
		t.Fatalf("disks %+v", p.Disks)
	}
	if !ocHas(ocWarn(warns), "plan-ocpv-address-unchecked") {
		t.Fatalf("warnings %v", warns)
	}
}

func TestProposeOCPVBootDiskIsTheFirstWhenNoneHasABootOrder(t *testing.T) {
	vm := ocVM()
	vm.Disks[1].BootOrder = 0
	_, d := ocDeps(vm)
	req := ocRequest()
	req.IP = "10.1.0.77"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Disks[0].Role != plan.RoleBoot || p.Disks[1].Role != plan.RoleData {
		t.Fatalf("%v %+v", err, p.Disks)
	}
	// the lowest bootOrder wins when several have one
	vm.Disks[0].BootOrder, vm.Disks[1].BootOrder = 2, 3
	_, d = ocDeps(vm)
	p, _, err = d.Propose(context.Background(), req)
	if err != nil || p.Disks[0].Role != plan.RoleBoot {
		t.Fatalf("%v %+v", err, p.Disks)
	}
}

func TestProposeOCPVFirmwareFollowsTheBootloader(t *testing.T) {
	vm := ocVM()
	vm.Firmware = "bios"
	_, d := ocDeps(vm)
	req := ocRequest()
	req.IP = "10.1.0.77"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Guest.Firmware != "bios" {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeOCPVAddress(t *testing.T) {
	vm := ocVM()
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, d := ocDeps(vm)
	req := ocRequest()
	req.IP = "10.1.0.77"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Target.IP != "10.1.0.77" {
		t.Fatalf("a given address wins: %v %q", err, p.Target.IP)
	}
	// the card that holds the given address is the one carried
	req.IP = "10.1.0.88"
	p, _, err = d.Propose(context.Background(), req)
	if err != nil || !p.VM.NICs[1].Carried || p.VM.NICs[0].Carried {
		t.Fatalf("%v %+v", err, p.VM.NICs)
	}
	// no address given, and none reported on the carried card (the second card's address does not count)
	vm = ocVM()
	_, d = ocDeps(vm)
	_, _, err = d.Propose(context.Background(), ocRequest())
	if !ocHas(ocCodes(err), "plan-ocpv-needs-ip") {
		t.Fatalf("%v", err)
	}
}

func TestProposeOCPVGuestOSFromTheGuestAgent(t *testing.T) {
	for _, tc := range []struct {
		id, versionID, name, pretty, system, version, family, image string
	}{
		{"ubuntu", "22.04", "Ubuntu", "Ubuntu 22.04.3 LTS", "ubuntu", "22.04", "linux", "ibm-ubuntu-22-04-5-minimal-amd64-1"},
		{"rhel", "9.4", "Red Hat Enterprise Linux", "Red Hat Enterprise Linux 9.4 (Plow)", "rhel", "9", "linux", "ibm-redhat-9-4-minimal-amd64-1"},
		{"debian", "12", "Debian GNU/Linux", "Debian GNU/Linux 12 (bookworm)", "debian", "12", "linux", "ibm-debian-12-9-minimal-amd64-1"},
		{"sles", "15.5", "SLES", "SUSE Linux Enterprise Server 15 SP5", "sles", "15", "linux", "ibm-sles-15-5-amd64-1"},
		{"mswindows", "2022", "Microsoft Windows", "Windows Server 2022 Standard", "windows-server", "2022", "windows", "ibm-windows-server-2022-full-standard-amd64-9"},
	} {
		vm := ocVM()
		vm.Status, vm.HasInstance = "Running", true
		vm.GuestID, vm.GuestVersionID, vm.GuestName, vm.GuestPrettyName = tc.id, tc.versionID, tc.name, tc.pretty
		vm.NICs[0].IPs = []string{"10.1.0.50"}
		vm.Disks[1].SizeBytes = 120 * gib
		f, d := ocDeps(vm)
		_ = f
		d.NewVPC = func(string, string) (VPC, error) {
			return &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "rg"},
				images: []vpc.Image{{Name: tc.image}, {Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}}}, nil
		}
		req := ocRequest()
		req.StockImage, req.StopSource = "", true
		p, _, err := d.Propose(context.Background(), req)
		if err != nil {
			t.Errorf("%s: %v", tc.id, err)
			continue
		}
		if p.Guest.OSSystem != tc.system || p.Guest.OSVersion != tc.version || p.Guest.Family != tc.family || p.Target.StockImage != tc.image {
			t.Errorf("%s: guest %+v stock image %q", tc.id, p.Guest, p.Target.StockImage)
		}
	}
}

func TestProposeOCPVAnUnknownVersionAsksForAStockImage(t *testing.T) {
	vm := ocVM()
	vm.Status, vm.HasInstance, vm.GuestID, vm.GuestName = "Running", true, "ubuntu", "Ubuntu"
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, d := ocDeps(vm)
	req := ocRequest()
	req.StockImage, req.StopSource = "", true
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "guest-os-version-unknown" || !strings.Contains(err.Error(), "--stock-image") {
		t.Fatalf("%v", err)
	}
}

func TestProposeOCPVNoAgentMeansTheOperatorNamesTheImage(t *testing.T) {
	vm := ocVM()
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, d := ocDeps(vm)
	req := ocRequest()
	req.StockImage = ""
	_, _, err := d.Propose(context.Background(), req)
	if !ocHas(ocCodes(err), "ocpv-guest-os-unknown") || !strings.Contains(err.Error(), "--stock-image") {
		t.Fatalf("%v", err)
	}
	p, _, err := d.Propose(context.Background(), ocRequest())
	if err != nil || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeOCPVRunningVMNeedsStopSource(t *testing.T) {
	vm := ocVM()
	vm.Status, vm.RunStrategy, vm.HasInstance = "Running", "Always", true
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, d := ocDeps(vm)
	_, _, err := d.Propose(context.Background(), ocRequest())
	if !ocHas(ocCodes(err), "ocpv-vm-running") || !strings.Contains(err.Error(), "--stop-source") {
		t.Fatalf("%v", err)
	}
	req := ocRequest()
	req.StopSource = true
	p, warns, err := d.Propose(context.Background(), req)
	if err != nil || !p.OCPV.StopSource || !ocHas(ocWarn(warns), "plan-ocpv-stops-source") {
		t.Fatalf("%v %+v %v", err, p.OCPV, warns)
	}
}

func TestProposeOCPVRefusals(t *testing.T) {
	kind := func(k string) func(*ocpv.VM, *ProposeRequest) {
		return func(v *ocpv.VM, _ *ProposeRequest) {
			v.Disks[0].Kind, v.Disks[0].Claim, v.Disks[0].SizeBytes = k, "", 0
		}
	}
	for name, tc := range map[string]struct {
		edit func(*ocpv.VM, *ProposeRequest)
		code string
	}{
		"paused":         {func(v *ocpv.VM, r *ProposeRequest) { v.Status = "Paused"; r.StopSource = true }, "ocpv-vm-state"},
		"starting":       {func(v *ocpv.VM, _ *ProposeRequest) { v.Status = "Starting" }, "ocpv-vm-state"},
		"container disk": {kind(ocpv.KindContainerDisk), "ocpv-volume-not-carried"},
		"host disk":      {kind(ocpv.KindHostDisk), "ocpv-volume-not-carried"},
		"empty disk":     {kind(ocpv.KindEmptyDisk), "ocpv-volume-not-carried"},
		"ephemeral":      {kind(ocpv.KindEphemeral), "ocpv-volume-not-carried"},
		"hotplug":        {func(v *ocpv.VM, _ *ProposeRequest) { v.Disks[0].Hotplug = true }, "ocpv-hotplug-volume"},
		"no size":        {func(v *ocpv.VM, _ *ProposeRequest) { v.Disks[0].SizeBytes = 0 }, "ocpv-disk-size-unknown"},
		"no disks":       {func(v *ocpv.VM, _ *ProposeRequest) { v.Disks = []ocpv.Disk{{Name: "ci", Kind: ocpv.KindOther}} }, "ocpv-no-disks"},
		"warm":           {func(_ *ocpv.VM, r *ProposeRequest) { r.Warm = true }, "move-warm-needs-vsphere"},
		"turn off":       {func(_ *ocpv.VM, r *ProposeRequest) { r.AllowTurnOff = true }, "plan-ocpv-takes-no-option"},
		"no namespace":   {func(_ *ocpv.VM, r *ProposeRequest) { r.Namespace = "" }, "ocpv-name-invalid"},
		"no name":        {func(_ *ocpv.VM, r *ProposeRequest) { r.VM = "" }, "ocpv-name-invalid"},
		"13 data": {func(v *ocpv.VM, _ *ProposeRequest) {
			for i := 0; i < 13; i++ {
				v.Disks = append(v.Disks, ocpv.Disk{Name: fmt.Sprintf("d%d", i), Kind: ocpv.KindPVC, Claim: fmt.Sprintf("d%d", i), SizeBytes: 10 * gib})
			}
		}, "plan-data-disks-over-12"},
	} {
		vm := ocVM()
		vm.NICs[0].IPs = []string{"10.1.0.50"}
		req := ocRequest()
		tc.edit(&vm, &req)
		_, d := ocDeps(vm)
		_, _, err := d.Propose(context.Background(), req)
		if !ocHas(ocCodes(err), tc.code) {
			t.Errorf("%s: want %s, got %v", name, tc.code, err)
		}
	}
}

func TestProposeOCPVRefusesInjectedNamesBeforeAskingTheCluster(t *testing.T) {
	for _, bad := range []string{"../kube-system", "a%2Fb", "a/b", "A", "x?y=1"} {
		f, d := ocDeps(ocVM())
		req := ocRequest()
		req.Namespace = bad
		if _, _, err := d.Propose(context.Background(), req); !ocHas(ocCodes(err), "ocpv-name-invalid") {
			t.Errorf("namespace %q: %v", bad, err)
		}
		req = ocRequest()
		req.VM = bad
		if _, _, err := d.Propose(context.Background(), req); !ocHas(ocCodes(err), "ocpv-name-invalid") {
			t.Errorf("vm %q: %v", bad, err)
		}
		if len(f.asked) != 0 {
			t.Errorf("%q reached the cluster", bad)
		}
	}
}

func TestProposeOCPVNamesEveryRefusalAtOnce(t *testing.T) {
	vm := ocVM()
	vm.Status = "Running"
	vm.Disks[0].Kind, vm.Disks[0].Claim = ocpv.KindContainerDisk, ""
	vm.Disks[1].Hotplug = true
	_, d := ocDeps(vm)
	_, _, err := d.Propose(context.Background(), ocRequest())
	codes := ocCodes(err)
	for _, want := range []string{"ocpv-vm-running", "ocpv-volume-not-carried", "ocpv-hotplug-volume"} {
		if !ocHas(codes, want) {
			t.Errorf("no %s in %v", want, codes)
		}
	}
}

func TestProposeOCPVNeedsItsSettings(t *testing.T) {
	_, d := ocDeps(ocVM())
	d.Getenv = func(k string) string { return testEnv[k] }
	_, _, err := d.Propose(context.Background(), ocRequest())
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "OCPV_API_URL") {
		t.Fatalf("%v", err)
	}
}

func TestProposeOCPVPassesTheClustersRefusalOn(t *testing.T) {
	f, d := ocDeps(ocVM())
	f.err = help.Errorf("ocpv-vm-not-found", "web01", "v2v-b17")
	_, _, err := d.Propose(context.Background(), ocRequest())
	if help.CodeOf(err) != "ocpv-vm-not-found" {
		t.Fatalf("%v", err)
	}
}

func TestOCPVOptionsBelongToTheirSources(t *testing.T) {
	h := newHarness(t)
	for name, edit := range map[string]func(*ProposeRequest){
		"stop on vsphere":      func(r *ProposeRequest) { r.StopSource = true },
		"namespace on vsphere": func(r *ProposeRequest) { r.Namespace = "x" },
	} {
		req := proposeRequest()
		edit(&req)
		_, _, err := h.deps().Propose(context.Background(), req)
		if !ocHas(ocCodes(err), "plan-hyperv-option-needs-hyperv") && !ocHas(ocCodes(err), "plan-ocpv-option-needs-ocpv") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNoOCPVOutputShowsTheToken(t *testing.T) {
	var seen []string
	for _, vm := range []ocpv.VM{
		func() ocpv.VM { v := ocVM(); v.NICs[0].IPs = []string{"10.1.0.50"}; return v }(),
		func() ocpv.VM { v := ocVM(); v.Status = "Running"; return v }(),
		func() ocpv.VM { v := ocVM(); v.Disks[0].Kind = ocpv.KindHostDisk; return v }(),
	} {
		_, d := ocDeps(vm)
		p, warns, err := d.Propose(context.Background(), ocRequest())
		if err != nil {
			seen = append(seen, err.Error())
		}
		b, _ := plan.Marshal(p)
		seen = append(seen, string(b))
		for _, w := range warns {
			seen = append(seen, w.Message)
		}
	}
	for _, s := range seen {
		if strings.Contains(s, ocToken) {
			t.Fatalf("the token is in %q", s)
		}
	}
}

func TestOCPVVMsAreListedByNameWithTheirState(t *testing.T) {
	f, d := ocDeps(ocVM())
	f.list = []ocpv.VMSummary{{Name: "b", Status: "Running", Firmware: "bios"}, {Name: "a", Status: "Stopped", Firmware: "efi"}}
	got, err := d.OCPVVMs(context.Background(), "", "v2v-b17")
	if err != nil || len(got) != 2 || got[0].Name != "a" || got[0].Firmware != "efi" || got[1].State != "Running" || got[1].Firmware != "bios" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := d.OCPVVMs(context.Background(), "", "../x"); help.CodeOf(err) != "ocpv-name-invalid" {
		t.Fatal(err)
	}
}

func TestPrepareOfAnOCPVMoveBuildsTheOpenShiftEngineWithTheClusterAndLogsInToNothingElse(t *testing.T) {
	f, d := ocDeps(ocVM())
	logins, engines, others := 0, 0, 0
	var src *engine.OCPVSource
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) { logins++; return nil, nil }
	d.NewBackup = func(vbr.Config) (engine.Backup, error) { logins++; return nil, nil }
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewOVAEngine = func(vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewOCPVEngine = func(s *engine.OCPVSource, _ vpc.Client, _ *store.FileStore) Mover {
		engines++
		src = s
		return fakeMover{}
	}
	if m, err := d.Prepare(context.Background(), kindPlan(plan.SourceOCPV), nil); err != nil || m == nil {
		t.Fatalf("got %v, %v", m, err)
	}
	if logins != 0 || others != 0 || engines != 1 {
		t.Fatalf("logins %d, other engines %d, OpenShift engines %d", logins, others, engines)
	}
	if src == nil || src.Cluster != engine.OCPVCluster(f) || src.Token != ocToken {
		t.Fatalf("source %+v", src)
	}
}

func TestPrepareOfAnOCPVMoveWithoutTheSettingsIsRefusedBeforeAnyEngineIsBuilt(t *testing.T) {
	_, d := ocDeps(ocVM())
	d.Getenv = func(k string) string { return testEnv[k] }
	d.NewOCPVEngine = func(*engine.OCPVSource, vpc.Client, *store.FileStore) Mover {
		t.Fatal("an engine was built")
		return nil
	}
	if _, err := d.Prepare(context.Background(), kindPlan(plan.SourceOCPV), nil); help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "OCPV_TOKEN") {
		t.Fatalf("%v", err)
	}
}

func TestEndingAnOCPVRecordUsesTheOpenShiftEngineWithTheClusterWhenItIsSetAndWithoutWhenNot(t *testing.T) {
	rec := store.Record{ID: "c1", Plan: plan.Plan{Kind: plan.SourceOCPV, OCPV: &plan.OCPV{Namespace: "n", VM: "web"}, Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}}
	f, d := ocDeps(ocVM())
	var got []*engine.OCPVSource
	d.NewOCPVEngine = func(s *engine.OCPVSource, _ vpc.Client, _ *store.FileStore) Mover {
		got = append(got, s)
		return fakeMover{}
	}
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
		t.Fatal("the vSphere engine was built")
		return nil
	}
	if _, err := d.recordEngine(rec, &fakeVPC{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] == nil || got[0].Cluster != engine.OCPVCluster(f) {
		t.Fatalf("with settings: %+v", got)
	}
	d.Getenv = func(string) string { return "" }
	if _, err := d.recordEngine(rec, &fakeVPC{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1] != nil {
		t.Fatalf("without settings: %+v", got)
	}
}

func TestTheSecretFilterOfAnOCPVMoveHidesTheClusterToken(t *testing.T) {
	t.Setenv("OCPV_TOKEN", ocToken)
	if got := SecretFilter(os.Getenv, nil)("failed with " + ocToken); strings.Contains(got, ocToken) {
		t.Fatal(got)
	}
}

func TestSameOCPVVM(t *testing.T) {
	a := plan.Plan{Kind: plan.SourceOCPV, OCPV: &plan.OCPV{Namespace: "n", VM: "v"}}
	b := plan.Plan{Kind: plan.SourceOCPV, OCPV: &plan.OCPV{Namespace: "n", VM: "v"}}
	c := plan.Plan{Kind: plan.SourceOCPV, OCPV: &plan.OCPV{Namespace: "other", VM: "v"}}
	if !SameVM(a, b) || SameVM(a, c) || SameVM(a, plan.Plan{}) {
		t.Fatal("the same OpenShift VM is the same namespace and name")
	}
	if usesNFC(a) {
		t.Fatal("an OpenShift move holds no NFC connection")
	}
}

func TestTheOCPVTokenIsOneOfTheSecretValuesEveryFilterHides(t *testing.T) {
	redact := Redactor(func(k string) string {
		if k == "OCPV_TOKEN" {
			return "sha256~t o/k"
		}
		return ""
	})
	for _, form := range []string{"sha256~t o/k", "sha256~t+o%2Fk", "sha256~t%20o%2Fk"} {
		if got := redact("x " + form + " y"); strings.Contains(got, form) || !strings.Contains(got, "****") {
			t.Errorf("form %q survived: %q", form, got)
		}
	}
}

func TestProposeOCPVTakesTheSubnetAsANameOrAnID(t *testing.T) {
	const id = "02c7-1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	for _, value := range []string{"v2v-sn", id} {
		f := &fakeVPC{subnet: vpc.SubnetDetail{ID: id, Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "rg"}}
		vm := ocVM()
		vm.NICs[0].IPs = []string{"10.1.0.50"}
		_, d := ocDeps(vm)
		d.NewVPC = func(string, string) (VPC, error) { return f, nil }
		req := ocRequest()
		req.Subnet = value
		if _, _, err := d.Propose(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if f.lookedUp != id {
			t.Fatalf("%s: the subnet was looked up as %q", value, f.lookedUp)
		}
	}
}
