package moves

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"net/url"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const (
	hvPassword = "s3cr3t-hyperv-password"
	hvRoot     = `C:\Hyper-V\Virtual Hard Disks`
)

type fakeHyperV struct {
	vm    hyperv.VM
	err   error
	asked []string
}

func (f *fakeHyperV) DescribeVM(_ context.Context, name string) (hyperv.VM, error) {
	f.asked = append(f.asked, name)
	return f.vm, f.err
}
func (f *fakeHyperV) Stop(context.Context, string, bool, time.Duration) error { return nil }
func (f *fakeHyperV) Start(context.Context, string) error                     { return nil }
func (f *fakeHyperV) ListVMs(context.Context) ([]hyperv.VMSummary, error)     { return nil, nil }
func (f *fakeHyperV) ShareRoot(_ context.Context, name string) (string, error) {
	if name != "VMShare" {
		return "", help.Errorf("hyperv-share-not-found", name)
	}
	return hvRoot, nil
}

func linuxVM() hyperv.VM {
	return hyperv.VM{Name: "Web 01", ID: "id", State: "Off", Generation: 2, CPUs: 3, MemoryMB: 8192,
		Disks: []hyperv.Disk{
			{Path: hvRoot + `\web01\web01.vhdx`, Format: "vhdx", SizeBytes: 40 * gib, Controller: "SCSI 0", Location: 0, Boot: true},
			{Path: hvRoot + `\web01\data.vhd`, Format: "vhd", SizeBytes: 20 * gib, Controller: "SCSI 0", Location: 1},
		},
		NICs: []hyperv.NIC{{MAC: "00:15:5d:01:02:03", IPs: []string{"fe80::1", "10.1.0.50"}}}}
}

func hvEnv() map[string]string {
	e := map[string]string{"HYPERV_URL": "https://hv.example:5986/wsman", "HYPERV_USERNAME": "Administrator", "HYPERV_PASSWORD": hvPassword,
		"HYPERV_SHARE": `\\hv.example\VMShare`}
	for k, v := range testEnv {
		e[k] = v
	}
	return e
}

func hvHarness(vm hyperv.VM) (*harness, *fakeHyperV, Deps) {
	h := &harness{dir: "", vpc: &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}}}
	f := &fakeHyperV{vm: vm}
	d := hvDeps(h, f, hvEnv())
	return h, f, d
}

func hvDeps(h *harness, f *fakeHyperV, env map[string]string) Deps {
	d := Deps{Getenv: func(k string) string { return env[k] },
		NewVPC:     func(string, string) (VPC, error) { return h.vpc, nil },
		NewHyperV:  func(hyperv.Config) (HyperV, error) { return f, nil },
		NewEngine:  nil,
		Reader:     func() []byte { return nil },
		Locks:      Locks{},
		HTTPClient: nil}
	return d
}

func hvRequest() ProposeRequest {
	return ProposeRequest{Source: plan.SourceHyperV, VM: "Web 01", Subnet: "sn-1", StockImage: "ibm-ubuntu-24-04-3-minimal-amd64-2"}
}

func hvCodes(err error) []string {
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

func hasCode(codes []string, want string) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}

func TestProposeHyperVBuildsThePlan(t *testing.T) {
	_, f, d := hvHarness(linuxVM())
	p, warns, err := d.Propose(context.Background(), hvRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceHyperV || p.Mode != plan.ModeCold || p.HyperV == nil || p.HyperV.VM != "Web 01" || p.HyperV.Host != "hv.example" ||
		p.HyperV.StopSource || p.HyperV.AllowTurnOff || f.asked[0] != "Web 01" {
		t.Fatalf("plan %+v hyperv %+v", p, p.HyperV)
	}
	if p.VM.MoRef != "" || p.Backup != nil || p.OVA != nil || p.Target.Zone != "eu-de-3" || p.Target.Subnet != "v2v-sn" || p.Target.Name != "web-01" {
		t.Fatalf("target %+v vm %+v", p.Target, p.VM)
	}
	// no address was given, so the new server takes the one the host reports for the VM
	if p.Target.IP != "10.1.0.50" {
		t.Fatalf("ip %q", p.Target.IP)
	}
	if p.Guest.Family != "linux" || p.Guest.Firmware != "efi" || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" {
		t.Fatalf("guest %+v", p.Guest)
	}
	if p.Target.Profile != "bx3d-4x20" {
		t.Fatalf("profile %q", p.Target.Profile)
	}
	if len(p.Disks) != 2 || p.Disks[0].Name != "web01.vhdx" || p.Disks[0].Role != plan.RoleBoot || p.Disks[0].CapacityGB != 40 || p.Disks[0].SourcePath != "web01/web01.vhdx" ||
		p.Disks[1].Name != "data.vhd" || p.Disks[1].Role != plan.RoleData || p.Disks[1].CapacityGB != 20 || p.Disks[1].SourcePath != "web01/data.vhd" {
		t.Fatalf("disks %+v", p.Disks)
	}
	if !hasCode(warnCodes(warns), "plan-hyperv-address-unchecked") {
		t.Fatalf("warnings %+v", warns)
	}
}

func warnCodes(ms []help.Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Code)
	}
	return out
}

func TestProposeHyperVFirmwareFollowsTheGeneration(t *testing.T) {
	vm := linuxVM()
	vm.Generation = 1
	_, _, d := hvHarness(vm)
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil || p.Guest.Firmware != "bios" {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeHyperVTheBootDiskIsTheFirstOnTheBootOrder(t *testing.T) {
	vm := linuxVM()
	vm.Disks[0].Boot, vm.Disks[1].Boot = false, true
	_, _, d := hvHarness(vm)
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil || p.Disks[1].Role != plan.RoleBoot || p.Disks[0].Role != plan.RoleData {
		t.Fatalf("%v %+v", err, p.Disks)
	}
	// the request can name another boot disk
	req := hvRequest()
	req.BootDisk = "web01.vhdx"
	p, _, err = d.Propose(context.Background(), req)
	if err != nil || p.Disks[0].Role != plan.RoleBoot {
		t.Fatalf("%v %+v", err, p.Disks)
	}
}

func TestProposeHyperVTwoDisksWithTheSameFileNameGetDifferentNames(t *testing.T) {
	vm := linuxVM()
	vm.Disks[1].Path = hvRoot + `\other\web01.vhdx`
	vm.Disks[1].Format = "vhdx"
	_, _, d := hvHarness(vm)
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil || p.Disks[0].Name == p.Disks[1].Name {
		t.Fatalf("%v %+v", err, p.Disks)
	}
}

func TestProposeHyperVAGivenAddressWinsOverTheReportedOne(t *testing.T) {
	_, _, d := hvHarness(linuxVM())
	req := hvRequest()
	req.IP = "10.1.0.77"
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Target.IP != "10.1.0.77" {
		t.Fatalf("%v %q", err, p.Target.IP)
	}
}

func TestProposeHyperVNeedsAnAddressWhenTheHostReportsNone(t *testing.T) {
	vm := linuxVM()
	vm.NICs = []hyperv.NIC{{MAC: "00:15:5d:01:02:03"}}
	_, _, d := hvHarness(vm)
	_, _, err := d.Propose(context.Background(), hvRequest())
	if !hasCode(hvCodes(err), "plan-hyperv-needs-ip") {
		t.Fatalf("%v", err)
	}
}

func TestProposeHyperVGuestOSFromTheKVPExchange(t *testing.T) {
	for _, tc := range []struct{ name, system, version, family, image string }{
		{"Ubuntu 22.04.3 LTS", "ubuntu", "22.04", "linux", "ibm-ubuntu-22-04-5-minimal-amd64-1"},
		{"Windows Server 2019 Datacenter", "windows-server", "2019", "windows", "ibm-windows-server-2019-full-standard-amd64-9"},
		{"Windows Server 2022 Standard Evaluation", "windows-server", "2022", "windows", "ibm-windows-server-2022-full-standard-amd64-9"},
		{"Red Hat Enterprise Linux 9.3 (Plow)", "rhel", "9", "linux", "ibm-redhat-9-4-minimal-amd64-1"},
		{"Debian GNU/Linux 12 (bookworm)", "debian", "12", "linux", "ibm-debian-12-9-minimal-amd64-1"},
	} {
		vm := linuxVM()
		vm.State, vm.GuestOSName, vm.GuestOSVersion, vm.GuestOSMajor = "Running", tc.name, "10.0.17763", "10"
		vm.Disks[0].SizeBytes = 120 * gib
		h, _, d := hvHarness(vm)
		h.vpc.images = []vpc.Image{{Name: tc.image}, {Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}}
		req := hvRequest()
		req.StockImage, req.StopSource = "", true
		p, _, err := d.Propose(context.Background(), req)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if p.Guest.OSSystem != tc.system || p.Guest.OSVersion != tc.version || p.Guest.Family != tc.family || p.Target.StockImage != tc.image {
			t.Errorf("%s: guest %+v stock image %q", tc.name, p.Guest, p.Target.StockImage)
		}
	}
}

func TestProposeHyperVAnUnknownVersionAsksForAStockImage(t *testing.T) {
	vm := linuxVM()
	vm.State, vm.GuestOSName, vm.GuestOSVersion = "Running", "Ubuntu", "5.15.0-97-generic"
	_, _, d := hvHarness(vm)
	req := hvRequest()
	req.StockImage, req.StopSource = "", true
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "guest-os-version-unknown" || !strings.Contains(err.Error(), "--stock-image") {
		t.Fatalf("%v", err)
	}
}

func TestProposeHyperVAStoppedVMReportsNoGuestSoTheOperatorNamesTheImage(t *testing.T) {
	_, _, d := hvHarness(linuxVM())
	req := hvRequest()
	req.StockImage = ""
	_, _, err := d.Propose(context.Background(), req)
	if !hasCode(hvCodes(err), "hyperv-guest-os-unknown") || !strings.Contains(err.Error(), "--stock-image") {
		t.Fatalf("%v", err)
	}
	// named, the stock image says the system
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeHyperVRunningVMNeedsStopSource(t *testing.T) {
	vm := linuxVM()
	vm.State = "Running"
	_, _, d := hvHarness(vm)
	_, _, err := d.Propose(context.Background(), hvRequest())
	if !hasCode(hvCodes(err), "hyperv-vm-running") || !strings.Contains(err.Error(), "--stop-source") {
		t.Fatalf("%v", err)
	}
	req := hvRequest()
	req.StopSource, req.AllowTurnOff = true, true
	p, warns, err := d.Propose(context.Background(), req)
	if err != nil || !p.HyperV.StopSource || !p.HyperV.AllowTurnOff || !hasCode(warnCodes(warns), "plan-hyperv-stops-source") {
		t.Fatalf("%v %+v %v", err, p.HyperV, warns)
	}
}

func TestProposeHyperVRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*hyperv.VM, *ProposeRequest)
		code string
	}{
		"saved":        {func(v *hyperv.VM, _ *ProposeRequest) { v.State = "Saved" }, "hyperv-vm-state"},
		"paused":       {func(v *hyperv.VM, r *ProposeRequest) { v.State = "Paused"; r.StopSource = true }, "hyperv-vm-state"},
		"checkpoints":  {func(v *hyperv.VM, _ *ProposeRequest) { v.HasCheckpoints = true }, "hyperv-checkpoints"},
		"outside":      {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].Path = `D:\elsewhere\data.vhd` }, "hyperv-disk-outside-share"},
		"prefix only":  {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].Path = hvRoot + `-other\data.vhd` }, "hyperv-disk-outside-share"},
		"pass-through": {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].PassThrough, v.Disks[1].Path = true, "" }, "hyperv-pass-through-disk"},
		"shared":       {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].Shared = true }, "hyperv-shared-disk"},
		"differencing": {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].Parent = hvRoot + `\base.vhdx` }, "hyperv-differencing-disk"},
		"no disks":     {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks = nil }, "hyperv-no-disks"},
		"generation 3": {func(v *hyperv.VM, _ *ProposeRequest) { v.Generation = 3 }, "hyperv-generation-unsupported"},
		"disk format":  {func(v *hyperv.VM, _ *ProposeRequest) { v.Disks[1].Format = ""; v.Disks[1].Path = hvRoot + `\x.img` }, "hyperv-disk-format-unknown"},
		"warm":         {func(_ *hyperv.VM, r *ProposeRequest) { r.Warm = true }, "move-warm-needs-vsphere"},
		"turn off":     {func(_ *hyperv.VM, r *ProposeRequest) { r.AllowTurnOff = true }, "plan-hyperv-turnoff-needs-stop"},
		"no name":      {func(_ *hyperv.VM, r *ProposeRequest) { r.VM = "" }, "hyperv-vm-name-invalid"},
		"13 data": {func(v *hyperv.VM, _ *ProposeRequest) {
			for i := 0; i < 13; i++ {
				v.Disks = append(v.Disks, hyperv.Disk{Path: fmt.Sprintf(`%s\web01\d%d.vhdx`, hvRoot, i), Format: "vhdx", SizeBytes: 10 * gib, Controller: "SCSI 1", Location: i})
			}
		}, "plan-data-disks-over-12"},
	} {
		vm := linuxVM()
		req := hvRequest()
		tc.edit(&vm, &req)
		_, _, d := hvHarness(vm)
		_, _, err := d.Propose(context.Background(), req)
		if !hasCode(hvCodes(err), tc.code) {
			t.Errorf("%s: want %s, got %v", name, tc.code, err)
		}
	}
}

func TestProposeHyperVNamesEveryRefusalAtOnce(t *testing.T) {
	vm := linuxVM()
	vm.HasCheckpoints = true
	vm.Disks[1].Shared = true
	vm.Disks[0].Parent = hvRoot + `\base.vhdx`
	_, _, d := hvHarness(vm)
	_, _, err := d.Propose(context.Background(), hvRequest())
	codes := hvCodes(err)
	for _, want := range []string{"hyperv-checkpoints", "hyperv-shared-disk"} {
		if !hasCode(codes, want) {
			t.Errorf("no %s in %v", want, codes)
		}
	}
	// with checkpoints the differencing disk is the checkpoint's, not a second reason
	if hasCode(codes, "hyperv-differencing-disk") {
		t.Errorf("a checkpoint's disk chain is reported twice: %v", codes)
	}
}

func TestProposeHyperVNeedsItsSettingsAndTheShare(t *testing.T) {
	h, f, _ := hvHarness(linuxVM())
	d := hvDeps(h, f, testEnv)
	_, _, err := d.Propose(context.Background(), hvRequest())
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "HYPERV_URL") {
		t.Fatalf("%v", err)
	}
	env := hvEnv()
	env["HYPERV_SHARE"] = `\\hv.example\Missing`
	_, _, err = hvDeps(h, f, env).Propose(context.Background(), hvRequest())
	if !hasCode(hvCodes(err), "hyperv-share-not-found") {
		t.Fatalf("%v", err)
	}
}

func TestProposeHyperVPassesTheHostsRefusalOn(t *testing.T) {
	_, f, d := hvHarness(linuxVM())
	f.err = help.Errorf("hyperv-vm-not-found", "Web 01")
	_, _, err := d.Propose(context.Background(), hvRequest())
	if help.CodeOf(err) != "hyperv-vm-not-found" {
		t.Fatalf("%v", err)
	}
}

func TestHyperVOptionsBelongToAHyperVPlan(t *testing.T) {
	h := newHarness(t)
	for _, edit := range []func(*ProposeRequest){func(r *ProposeRequest) { r.StopSource = true }, func(r *ProposeRequest) { r.AllowTurnOff = true }} {
		req := proposeRequest()
		edit(&req)
		_, _, err := h.deps().Propose(context.Background(), req)
		if !hasCode(hvCodes(err), "plan-hyperv-option-needs-hyperv") {
			t.Errorf("%v", err)
		}
	}
}

func TestNoHyperVOutputShowsThePassword(t *testing.T) {
	var seen []string
	// every refusal and the proposed plan
	for _, vm := range []hyperv.VM{linuxVM(), func() hyperv.VM { v := linuxVM(); v.HasCheckpoints = true; return v }(), func() hyperv.VM { v := linuxVM(); v.State = "Running"; return v }()} {
		_, _, d := hvHarness(vm)
		p, warns, err := d.Propose(context.Background(), hvRequest())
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
		if strings.Contains(s, hvPassword) {
			t.Fatalf("the password is in %q", s)
		}
	}
}

func TestPrepareBuildsTheHyperVEngineFromTheSettingsAndLogsInToNeitherVCenterNorVBR(t *testing.T) {
	h, f, d := hvHarness(linuxVM())
	env := hvEnv()
	env["HYPERV_SMB_NO_ENCRYPTION"] = "true"
	d.Getenv = func(k string) string { return env[k] }
	logins, hvEngines, others := 0, 0, 0
	var src *engine.HyperVSource
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) { logins++; return nil, nil }
	d.NewBackup = func(vbr.Config) (engine.Backup, error) { logins++; return nil, nil }
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewOVAEngine = func(vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewHyperVEngine = func(s *engine.HyperVSource, _ vpc.Client, _ *store.FileStore) Mover {
		hvEngines++
		src = s
		return fakeMover{}
	}
	_ = h
	m, err := d.Prepare(context.Background(), kindPlan(plan.SourceHyperV), nil)
	if err != nil || m == nil {
		t.Fatalf("got %v, %v", m, err)
	}
	if logins != 0 || others != 0 || hvEngines != 1 {
		t.Fatalf("logins %d, other engines %d, Hyper-V engines %d", logins, others, hvEngines)
	}
	if src == nil || src.Host != engine.HyperVHost(f) || src.Share != `\\hv.example\VMShare` || src.Username != "Administrator" || src.Password != hvPassword || !src.NoEncryption {
		t.Fatalf("source %+v", src)
	}
}

func TestPrepareOfAHyperVMoveWithoutTheSettingsIsSourceNotConfigured(t *testing.T) {
	h, _, d := hvHarness(linuxVM())
	d.Getenv = func(k string) string {
		if k == "IC_API_KEY" {
			return "key"
		}
		return ""
	}
	_ = h
	d.NewHyperVEngine = func(*engine.HyperVSource, vpc.Client, *store.FileStore) Mover {
		t.Fatal("an engine was built")
		return nil
	}
	_, err := d.Prepare(context.Background(), kindPlan(plan.SourceHyperV), nil)
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "HYPERV_SHARE") {
		t.Fatalf("%v", err)
	}
}

func TestACancelOfAHyperVMoveUsesTheHyperVEngineWithTheHostWhenItIsSetAndWithoutWhenNot(t *testing.T) {
	rec := store.Record{ID: "h1", Plan: plan.Plan{Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web"}, Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}}
	h, f, d := hvHarness(linuxVM())
	var got []*engine.HyperVSource
	d.NewHyperVEngine = func(s *engine.HyperVSource, _ vpc.Client, _ *store.FileStore) Mover {
		got = append(got, s)
		return fakeMover{}
	}
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
		t.Fatal("the vSphere engine was built")
		return nil
	}
	if _, err := d.recordEngine(rec, h.vpc); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] == nil || got[0].Host != engine.HyperVHost(f) || got[0].Password != hvPassword {
		t.Fatalf("with settings: %+v", got)
	}
	d.Getenv = func(string) string { return "" }
	if _, err := d.recordEngine(rec, h.vpc); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1] != nil {
		t.Fatalf("without settings the engine has no host, so a fall-back warns instead of starting the VM: %+v", got)
	}
}

func TestTheHyperVPasswordIsOneOfTheSecretValuesEveryFilterHides(t *testing.T) {
	redact := Redactor(func(k string) string {
		if k == "HYPERV_PASSWORD" {
			return "hv p/w"
		}
		return ""
	})
	for _, form := range []string{"hv p/w", url.QueryEscape("hv p/w"), url.PathEscape("hv p/w")} {
		if got := redact("x " + form + " y"); strings.Contains(got, form) || !strings.Contains(got, "****") {
			t.Errorf("form %q survived: %q", form, got)
		}
	}
	t.Setenv("HYPERV_PASSWORD", "hv-env-secret")
	if got := SecretFilter(os.Getenv, nil)("log hv-env-secret end"); strings.Contains(got, "hv-env-secret") {
		t.Fatalf("the filter keeps it: %q", got)
	}
}

func TestSameVMForHyperV(t *testing.T) {
	a := plan.Plan{Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web", Host: "hv1"}}
	b := plan.Plan{Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web", Host: "hv1"}}
	c := plan.Plan{Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web", Host: "hv2"}}
	v := plan.Plan{VM: plan.Source{VCenter: "vc", MoRef: "vm-1"}}
	if !SameVM(a, b) || SameVM(a, c) || SameVM(a, v) || SameVM(v, a) {
		t.Fatal("SameVM is wrong for Hyper-V plans")
	}
	if usesNFC(a) {
		t.Fatal("a Hyper-V move holds no NFC connection")
	}
}

func TestProposeHyperVMakesSourcePathsRelativeToTheShareFolderNotTheShareRoot(t *testing.T) {
	vm := linuxVM()
	vm.Disks = []hyperv.Disk{{Path: hvRoot + `\VMs\web01\web01.vhdx`, Format: "vhdx", SizeBytes: 40 * gib, Controller: "SCSI 0", Boot: true}}
	_, f, d := hvHarness(vm)
	_ = f
	env := hvEnv()
	env["HYPERV_SHARE"] = `\\hv.example\VMShare\VMs`
	d.Getenv = func(k string) string { return env[k] }
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(p.Disks) != 1 || p.Disks[0].SourcePath != "web01/web01.vhdx" {
		t.Fatalf("the engine puts the folder of HYPERV_SHARE in front of the source path, so the plan's path must not hold it: %+v", p.Disks)
	}
}

func TestACancelOfAHyperVMoveWhoseProcessIsGoneIsEndedByTheHyperVEngineUnderTheLock(t *testing.T) {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web"}, Target: plan.Target{Region: "eu-de"}}
	h, f, d := hvHarness(linuxVM())
	h.dir = t.TempDir()
	saveRecord(t, h.dir, store.Record{ID: "c1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
	d.Store = store.NewFileStore(h.dir)
	var locked, resumed bool
	d.Locks.Pid = func() int { return 1 }
	d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
	var src *engine.HyperVSource
	d.NewHyperVEngine = func(s *engine.HyperVSource, _ vpc.Client, _ *store.FileStore) Mover {
		src = s
		return coldEngine{t: t, locked: &locked, resumed: &resumed, outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, resumeOK: context.Canceled}
	}
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
		t.Fatal("the vSphere engine ended a Hyper-V move")
		return nil
	}
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		t.Fatal("vCenter was logged in to")
		return nil, nil
	}
	if _, err := d.CancelFromRecord(context.Background(), "c1", func(string) {}); err != nil {
		t.Fatalf("%v", err)
	}
	if !resumed || src == nil || src.Host != engine.HyperVHost(f) {
		t.Fatalf("resumed %v source %+v", resumed, src)
	}
}

// the host's KVP exchange gives a Linux guest's name and version in separate items, and the version is not in OSName
func TestProposeHyperVGuestOSJoinsALinuxNameAndMajorVersion(t *testing.T) {
	for _, tc := range []struct{ name, major, version, system, osVersion, image string }{
		{"Ubuntu", "24.04", "6.8.0-45-generic", "ubuntu", "24.04", "ibm-ubuntu-24-04-3-minimal-amd64-2"},
		{"Red Hat Enterprise Linux", "9", "5.14.0-427.el9.x86_64", "rhel", "9", "ibm-redhat-9-4-minimal-amd64-1"},
		{"Rocky Linux", "9.4", "5.14.0-427.el9.x86_64", "rocky", "9", "ibm-rocky-linux-9-4-minimal-amd64-1"},
	} {
		vm := linuxVM()
		vm.State, vm.GuestOSName, vm.GuestOSVersion, vm.GuestOSMajor = "Running", tc.name, tc.version, tc.major
		h, _, d := hvHarness(vm)
		h.vpc.images = []vpc.Image{{Name: tc.image}, {Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}}
		req := hvRequest()
		req.StockImage, req.StopSource = "", true
		p, _, err := d.Propose(context.Background(), req)
		if err != nil {
			t.Errorf("%s %s: %v", tc.name, tc.major, err)
			continue
		}
		if p.Guest.OSSystem != tc.system || p.Guest.OSVersion != tc.osVersion {
			t.Errorf("%s %s: guest %+v", tc.name, tc.major, p.Guest)
		}
	}
}

func TestHyperVSourceCarriesTheKerberosSettingsToTheWorkerOnlyForKerberos(t *testing.T) {
	d := Deps{NewHyperV: func(hyperv.Config) (HyperV, error) { return nil, nil }}
	cfg := hyperv.Config{URL: "https://hv.example.com:5986/wsman", Username: "svc", Password: "pw", Share: `\\hv.example.com\VMShare`}
	src, err := d.hypervSource(cfg)
	if err != nil || src.KrbRealm != "" || src.KrbConf != "" {
		t.Fatalf("a Basic source carries no Kerberos settings: %+v %v", src, err)
	}
	cfg.Auth, cfg.KrbRealm, cfg.KrbKDC, cfg.HostAddr = "kerberos", "CORP.EXAMPLE.COM", "dc1.corp.example.com", "10.250.108.70"
	src, err = d.hypervSource(cfg)
	if err != nil || src.KrbRealm != "CORP.EXAMPLE.COM" || src.KrbConf != hyperv.Krb5Conf("CORP.EXAMPLE.COM", "dc1.corp.example.com") || src.HostAddr != "10.250.108.70" {
		t.Fatalf("%+v %v", src, err)
	}
}
