package batch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// fakeDeps proposes a plan for each VM it knows, applying the request's mapping the way a mapping fills what the
// request leaves empty, and refuses the VMs in refuse.
type fakeDeps struct {
	reqs    []moves.ProposeRequest
	refuse  map[string]error
	checked []plan.Plan
	checkOf map[string]error // by target name
	// sourceOf, when set, is the source each plan means
	sourceOf func(plan.Plan) (*store.SourceRef, error)
	// set is the set of sources in force; nil holds none
	set *sources.Set
}

func (f *fakeDeps) Propose(_ context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	f.reqs = append(f.reqs, r)
	if err := f.refuse[r.VM]; err != nil {
		return plan.Plan{}, nil, err
	}
	p := vspherePlan(r.VM, 1)
	if r.Name != "" {
		p.Target.Name = r.Name
	}
	p.Target.IP = r.IP
	p.Target.Subnet = "sn-" + r.Mapping
	if r.Subnet != "" {
		p.Target.Subnet = r.Subnet
	}
	if r.Warm {
		p.Mode = plan.ModeWarm
	}
	return p, []help.Message{help.New("batch-invalid", "warned "+r.VM)}, nil
}

func (f *fakeDeps) SourceOf(p plan.Plan) (*store.SourceRef, error) {
	if f.sourceOf == nil {
		return nil, nil
	}
	return f.sourceOf(p)
}

func (f *fakeDeps) SourceSet() *sources.Set { return f.set }

func (f *fakeDeps) CheckPlan(_ context.Context, p plan.Plan) ([]help.Message, error) {
	f.checked = append(f.checked, p)
	return nil, f.checkOf[p.Target.Name]
}

func vspherePlan(vm string, disks int) plan.Plan {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold}
	p.VM = plan.Source{VCenter: "vc1", MoRef: "vm-" + vm, Name: vm}
	p.Target = plan.Target{Region: "eu-de", VPC: "vpc1", Name: vm}
	for i := 0; i < disks; i++ {
		p.Disks = append(p.Disks, plan.Disk{})
	}
	return p
}

func noFile(string) (plan.Plan, error) { return plan.Plan{}, errors.New("no file") }

func refusals(t *testing.T, err error) help.Refusals {
	t.Helper()
	var r help.Refusals
	if !errors.As(err, &r) {
		t.Fatalf("want refusals, got %v", err)
	}
	return r
}

func TestParseTakesYAMLAndJSONAndDefaultsWaveAndMode(t *testing.T) {
	y := "mapping: lab\nmode: warm\nvms:\n  - vm: db01\n  - vm: app01\n    wave: 2\n    mode: cold\n    tags: [a:b]\n"
	for name, src := range map[string]string{
		"yaml": y,
		"json": `{"mapping":"lab","mode":"warm","vms":[{"vm":"db01"},{"vm":"app01","wave":2,"mode":"cold","tags":["a:b"]}]}`,
	} {
		b, err := Parse([]byte(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b.Mapping != "lab" || len(b.VMs) != 2 {
			t.Fatalf("%s: %+v", name, b)
		}
		if e := b.VMs[0]; e.Wave != 1 || e.Mode != "warm" {
			t.Fatalf("%s: first entry %+v", name, e)
		}
		if e := b.VMs[1]; e.Wave != 2 || e.Mode != "cold" || len(e.Tags) != 1 {
			t.Fatalf("%s: second entry %+v", name, e)
		}
	}
}

func TestModeDefaultsToColdWhenTheBatchNamesNone(t *testing.T) {
	b, err := Parse([]byte("vms:\n  - vm: db01\n"))
	if err != nil || b.VMs[0].Mode != "cold" {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestParseRefusesWhatItDoesNotKnow(t *testing.T) {
	for name, src := range map[string]string{
		"unknown field":    "vms:\n  - vm: db01\n    colour: red\n",
		"unknown top":      "vms:\n  - vm: db01\nspeed: 3\n",
		"json unknown":     `{"vms":[{"vm":"a","bogus":1}]}`,
		"no entries":       "mapping: lab\n",
		"wave negative":    "vms:\n  - vm: a\n    wave: -1\n",
		"bad mode":         "vms:\n  - vm: a\n    mode: hot\n",
		"bad batch mode":   "mode: hot\nvms:\n  - vm: a\n",
		"entry names none": "vms:\n  - wave: 1\n",
		"vm and plan":      "vms:\n  - vm: a\n    plan: a.yaml\n",
		"plan and ip":      "vms:\n  - plan: a.yaml\n    ip: 10.0.0.4\n",
	} {
		_, err := Parse([]byte(src))
		if err == nil || help.CodeOf(err) != "batch-invalid" {
			t.Errorf("%s: want batch-invalid, got %v", name, err)
		}
	}
}

func TestEntryValuesBeatTheMappingAndTheBatchMappingFillsTheRest(t *testing.T) {
	b, err := Parse([]byte("mapping: lab\nmode: warm\nvms:\n  - vm: a\n  - vm: b\n    subnet: own\n    mapping: other\n    mode: cold\n"))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDeps{}
	got, err := Check(context.Background(), d, b, nil, noFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.reqs[0].Mapping != "lab" || !d.reqs[0].Warm {
		t.Fatalf("first request %+v", d.reqs[0])
	}
	if d.reqs[1].Mapping != "other" || d.reqs[1].Subnet != "own" || d.reqs[1].Warm {
		t.Fatalf("second request %+v", d.reqs[1])
	}
	if got[1].Plan.Target.Subnet != "own" || got[0].Plan.Target.Subnet != "sn-lab" {
		t.Fatalf("subnets %q %q", got[0].Plan.Target.Subnet, got[1].Plan.Target.Subnet)
	}
	if len(got[0].Warnings) != 1 {
		t.Fatalf("warnings %v", got[0].Warnings)
	}
}

func TestAPlanEntryIsUsedAsItIsAndChecked(t *testing.T) {
	b, err := Parse([]byte("mapping: lab\nvms:\n  - plan: app.yaml\n    wave: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := vspherePlan("app", 1)
	p.Mode = plan.ModeWarm
	d := &fakeDeps{}
	var asked string
	got, err := Check(context.Background(), d, b, nil, func(path string) (plan.Plan, error) { asked = path; return p, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "app.yaml" || len(d.reqs) != 0 || len(d.checked) != 1 {
		t.Fatalf("asked %q, proposed %d, checked %d", asked, len(d.reqs), len(d.checked))
	}
	if got[0].Plan.Mapping != "" || got[0].Plan.Target.Subnet != "" || got[0].Entry.Mode != "warm" || got[0].Entry.Wave != 2 {
		t.Fatalf("%+v", got[0])
	}
}

func TestAPlanFileThatCannotBeReadRefusesTheBatchNamingTheEntry(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - plan: gone.yaml\n"))
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, func(string) (plan.Plan, error) {
		return plan.Plan{}, help.Errorf("plan-file-unreadable", "no such file")
	}, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-entry-refused" || !strings.Contains(r[0].Message, "entry 1 (gone.yaml)") {
		t.Fatalf("%v", r)
	}
}

func TestTheSameVMTwiceIsRefusedNamingBothEntries(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    name: one\n  - vm: b\n  - vm: a\n    name: two\n"))
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-duplicate-vm" || !strings.Contains(r[0].Message, "entries 1 (a) and 3 (a)") {
		t.Fatalf("%v", r)
	}
}

func TestTheSameServerNameInTheSameVPCIsRefused(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    name: web\n  - vm: b\n    name: web\n"))
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-duplicate-target" || !strings.Contains(r[0].Message, "entries 1 (a) and 2 (b)") || !strings.Contains(r[0].Message, "web") {
		t.Fatalf("%v", r)
	}
}

func TestTheSameAddressInTheSameSubnetIsRefused(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    subnet: s\n    ip: 10.0.0.9\n  - vm: b\n    subnet: s\n    ip: 10.0.0.9\n"))
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-duplicate-target" || !strings.Contains(r[0].Message, "10.0.0.9") {
		t.Fatalf("%v", r)
	}
}

func TestEveryRefusedEntryIsReportedTogether(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: bad1\n  - vm: ok\n  - vm: bad2\n"))
	d := &fakeDeps{refuse: map[string]error{
		"bad1": help.Refusals{help.New("plan-no-vpc"), help.New("plan-no-subnet")},
		"bad2": help.Errorf("vm-not-found", "bad2", "not in vCenter"),
	}}
	_, err := Check(context.Background(), d, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) != 3 {
		t.Fatalf("want 3 reasons, got %v", r)
	}
	for _, m := range r {
		if m.Code != "batch-entry-refused" {
			t.Fatalf("%v", m)
		}
	}
	text := r.Error()
	for _, want := range []string{"entry 1 (bad1)", "the plan names no VPC", "the plan names no subnet", "entry 3 (bad2)"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, text)
		}
	}
	if strings.Contains(text, "entry 2") {
		t.Errorf("entry 2 is fine: %q", text)
	}
}

func TestAnEntryRefusalAndABatchRefusalComeTogether(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    name: web\n  - vm: b\n    name: web\n  - vm: bad\n"))
	d := &fakeDeps{refuse: map[string]error{"bad": help.Errorf("vm-not-found", "bad", "x")}}
	_, err := Check(context.Background(), d, b, nil, noFile, nil)
	r := refusals(t, err)
	codes := []string{}
	for _, m := range r {
		codes = append(codes, m.Code)
	}
	if fmt.Sprint(codes) != "[batch-entry-refused batch-duplicate-target]" {
		t.Fatalf("%v", codes)
	}
}

func TestAnUncodedFailureStopsTheCheck(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n"))
	boom := errors.New("network down")
	_, err := Check(context.Background(), &fakeDeps{refuse: map[string]error{"a": boom}}, b, nil, noFile, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
}

// fourDisk makes the proposed plans of a, b, c ... have four disks each, 32 NFC connections.
type fatDeps struct{ fakeDeps }

func (f *fatDeps) Propose(ctx context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	p, w, err := f.fakeDeps.Propose(ctx, r)
	p.Disks = vspherePlan(r.VM, 3).Disks // 24 connections
	return p, w, err
}

func TestTheFirstWavesNFCConnectionsAndRunningMovesMustFit(t *testing.T) {
	// wave 1 holds two VMs of 24 connections: 48, which fits alone; a running move holding 8 makes 56
	src := "vms:\n  - vm: a\n  - vm: b\n  - vm: c\n    wave: 2\n"
	b, _ := Parse([]byte(src))
	if _, err := Check(context.Background(), &fatDeps{}, b, nil, noFile, nil); err != nil {
		t.Fatalf("wave 1 alone fits: %v", err)
	}
	running := []moves.RunningMove{{ID: "m1", Plan: vspherePlan("x", 1), Live: true}}
	_, err := Check(context.Background(), &fatDeps{}, b, running, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-nfc-over-limit" || !strings.Contains(r[0].Message, "48") || !strings.Contains(r[0].Message, "vc1") {
		t.Fatalf("%v", r)
	}
	// a running move on another vCenter, or one nobody holds, does not count
	other := vspherePlan("y", 1)
	other.VM.VCenter = "vc2"
	running = []moves.RunningMove{{ID: "m2", Plan: other, Live: true}, {ID: "m3", Plan: vspherePlan("z", 1), Live: false}}
	if _, err := Check(context.Background(), &fatDeps{}, b, running, noFile, nil); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestLaterWavesAreNotCountedAgainstTheNFCLimit(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n  - vm: b\n    wave: 2\n  - vm: c\n    wave: 2\n"))
	if _, err := Check(context.Background(), &fatDeps{}, b, nil, noFile, nil); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestARunningMoveOfTheSameVMOrServerRefusesTheEntryNamingTheMove(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n"))
	running := []moves.RunningMove{{ID: "m9", Plan: vspherePlan("a", 1), Live: true}}
	_, err := Check(context.Background(), &fakeDeps{}, b, running, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-entry-refused" || !strings.Contains(r[0].Message, "m9") || !strings.Contains(r[0].Message, "entry 1 (a)") {
		t.Fatalf("%v", r)
	}
}

func TestVeeamEntriesCountAgainstTheVBRLimit(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    source: veeam\n  - vm: b\n    source: veeam\n"))
	d := &veeamDeps{}
	running := []moves.RunningMove{{ID: "m1", Plan: veeamPlan("x"), Live: true}}
	_, err := Check(context.Background(), d, b, running, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-vbr-over-limit" {
		t.Fatalf("%v", r)
	}
	if _, err := Check(context.Background(), d, b, nil, noFile, nil); err != nil {
		t.Fatalf("two Veeam moves fit: %v", err)
	}
}

func veeamPlan(machine string) plan.Plan {
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold}
	p.Backup = &plan.Backup{Machine: machine}
	p.Target = plan.Target{Region: "eu-de", VPC: "vpc1", Name: machine}
	return p
}

type veeamDeps struct{ fakeDeps }

func (v *veeamDeps) Propose(_ context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	return veeamPlan(r.VM), nil, nil
}

func TestTheSameVeeamMachineTwiceIsRefused(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    source: veeam\n  - vm: a\n    source: veeam\n"))
	_, err := Check(context.Background(), &veeamDeps{}, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) < 1 || r[0].Code != "batch-duplicate-vm" {
		t.Fatalf("%v", r)
	}
}

func TestAnOVAEntryIsAcceptedAndTwoOVAEntriesAreNotTheSameMachine(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - plan: web.yaml\n  - plan: app.yaml\n"))
	web, app := vspherePlan("web", 1), vspherePlan("app", 1)
	for _, p := range []*plan.Plan{&web, &app} {
		p.Kind = plan.SourceOVA
		p.VM = plan.Source{Name: p.Target.Name}
	}
	plans := map[string]plan.Plan{"web.yaml": web, "app.yaml": app}
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, func(f string) (plan.Plan, error) { return plans[f], nil }, nil)
	if err != nil {
		t.Fatalf("%v", err)
	}
}

func TestAHyperVEntryIsAcceptedNowThatHyperVMovesRun(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - plan: web.yaml\n"))
	p := vspherePlan("web", 1)
	p.Kind = plan.SourceHyperV
	p.VM = plan.Source{Name: "web"}
	p.HyperV = &plan.HyperV{VM: "web", Host: "hv1"}
	_, err := Check(context.Background(), &fakeDeps{}, b, nil, func(string) (plan.Plan, error) { return p, nil }, nil)
	if err != nil {
		t.Fatalf("%v", err)
	}
}

func TestAnOpenShiftVirtualizationEntryPassesTheCheck(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - plan: web.yaml\n"))
	p := vspherePlan("web", 1)
	p.Kind = plan.SourceOCPV
	p.VM = plan.Source{Name: "web"}
	p.OCPV = &plan.OCPV{Namespace: "ns", VM: "web"}
	if _, err := Check(context.Background(), &fakeDeps{}, b, nil, func(string) (plan.Plan, error) { return p, nil }, nil); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestAClassicEntryIsRefusedInABatch(t *testing.T) {
	for _, kind := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		b, _ := Parse([]byte("vms:\n  - plan: web.yaml\n"))
		p := vspherePlan("web", 1)
		p.Kind = kind
		p.VM = plan.Source{Name: "web"}
		p.Classic = &plan.Classic{ID: 1001}
		_, err := Check(context.Background(), &fakeDeps{}, b, nil, func(string) (plan.Plan, error) { return p, nil }, nil)
		r := refusals(t, err)
		if len(r) != 1 || r[0].Code != "batch-entry-refused" || !strings.Contains(r[0].Message, help.Text("batch-classic-not-supported")) {
			t.Fatalf("%s: %v", kind, r)
		}
	}
}

func TestAnEntryCarriesTheNamespaceOfAnOpenShiftVM(t *testing.T) {
	b, err := Parse([]byte("vms:\n  - vm: web\n    source: ocpv\n    namespace: ns\n    stopSource: true\n    subnet: sn\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r := b.VMs[0].request("", ""); r.Namespace != "ns" || r.Source != plan.SourceOCPV || !r.StopSource {
		t.Fatalf("%+v", r)
	}
}

// #314: an entry can choose what happens to BitLocker after the move and say where its recovery key is read from.
func TestEntryCarriesTheBitLockerChoiceAndItsKeyReference(t *testing.T) {
	b, err := Parse([]byte("vms:\n  - vm: win01\n    bitlockerAfterMove: suspend\n    diskKeys:\n      - {device: all, from: \"file:bl-key\", kind: bitlocker}\n"))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDeps{}
	if _, err := Check(context.Background(), d, b, nil, noFile, nil); err != nil {
		t.Fatal(err)
	}
	r := d.reqs[0]
	if r.BitLockerAfterMove != "suspend" || len(r.DiskKeys) != 1 || r.DiskKeys[0].Kind != "bitlocker" || r.DiskKeys[0].From != "file:bl-key" {
		t.Fatalf("request %+v", r)
	}
}

// An entry names its source with sourceName; the batch's sourceName applies to every VM entry that names none, as the
// batch's mapping does. An OVA entry has no source and ignores both.
func TestAnEntryTakesItsOwnSourceNameThenTheBatchs(t *testing.T) {
	b, err := Parse([]byte("sourceName: paris-vc\nvms:\n  - vm: a\n  - vm: b\n    sourceName: london-vc\n  - vm: c\n    source: ova\n    sourceName: london-vc\n"))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDeps{}
	if _, err := Check(context.Background(), d, b, nil, noFile, nil); err != nil {
		t.Fatal(err)
	}
	if d.reqs[0].SourceName != "paris-vc" || d.reqs[1].SourceName != "london-vc" || d.reqs[2].SourceName != "" {
		t.Fatalf("source names %q %q %q", d.reqs[0].SourceName, d.reqs[1].SourceName, d.reqs[2].SourceName)
	}
}

func TestAPlanEntryTakesItsSourceFromItsPlanFile(t *testing.T) {
	if _, err := Parse([]byte("vms:\n  - plan: web.yaml\n    sourceName: paris-vc\n")); help.CodeOf(err) != "batch-invalid" {
		t.Fatalf("a plan entry that names a source: %v", err)
	}
}

// The batch keeps the source each entry's plan was checked against, so a later wave starts it there.
func TestACheckedEntryKeepsItsSource(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n  - vm: b\n"))
	d := &fakeDeps{sourceOf: func(p plan.Plan) (*store.SourceRef, error) {
		if p.VM.Name == "a" {
			return &store.SourceRef{Name: "ocp-a", Kind: "ocpv"}, nil
		}
		return nil, nil
	}}
	got, err := Check(context.Background(), d, b, nil, noFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].SourceName != "ocp-a" || got[1].SourceName != "" {
		t.Fatalf("sources %q %q", got[0].SourceName, got[1].SourceName)
	}
}

// sourcedDeps proposes each VM on the source its entry names: a vSphere VM of three disks (24 connections) whose
// vm.vcenter is that source's address, or a Veeam machine; SourceOf gives the source as a record keeps it.
type sourcedDeps struct{ fakeDeps }

func srcAddr(name string) string { return "https://" + name + ".example.com" }

func (s *sourcedDeps) Propose(_ context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	if r.Source == plan.SourceVeeam {
		p := veeamPlan(r.VM)
		p.SourceName, p.Target.Name = r.SourceName, r.VM+"-"+r.SourceName
		return p, nil, nil
	}
	p := vspherePlan(r.VM, 3)
	p.VM.VCenter = srcAddr(r.SourceName)
	p.SourceName, p.Target.Name = r.SourceName, r.VM+"-"+r.SourceName
	return p, nil, nil
}

func (s *sourcedDeps) SourceOf(p plan.Plan) (*store.SourceRef, error) {
	kind := "vcenter"
	if p.SourceKind() == plan.SourceVeeam {
		kind = "vbr"
	}
	return &store.SourceRef{Name: p.SourceName, Kind: kind, Address: srcAddr(p.SourceName)}, nil
}

// The first wave is checked per source: two vCenters each take 48 connections, and a running move on one refuses the
// wave naming that vCenter only; two VBR servers each take two Veeam moves.
func TestTheFirstWaveIsCheckedPerSource(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n    sourceName: london\n  - vm: b\n    sourceName: london\n" +
		"  - vm: c\n    sourceName: paris\n  - vm: d\n    sourceName: paris\n" +
		"  - vm: x\n    source: veeam\n    sourceName: vbr-a\n  - vm: y\n    source: veeam\n    sourceName: vbr-a\n" +
		"  - vm: x\n    source: veeam\n    sourceName: vbr-b\n  - vm: y\n    source: veeam\n    sourceName: vbr-b\n"))
	if _, err := Check(context.Background(), &sourcedDeps{}, b, nil, noFile, nil); err != nil {
		t.Fatalf("each source at its own limit fits, and machine x on two VBR servers is two machines: %v", err)
	}
	held := vspherePlan("z", 1)
	held.VM.VCenter = srcAddr("paris")
	running := []moves.RunningMove{
		{ID: "m1", Plan: held, Source: &store.SourceRef{Name: "paris", Kind: "vcenter", Address: srcAddr("paris")}, Live: true},
		{ID: "m2", Plan: veeamPlan("q"), Source: &store.SourceRef{Name: "vbr-b", Kind: "vbr", Address: srcAddr("vbr-b")}, Live: true},
	}
	r := refusals(t, func() error {
		_, err := Check(context.Background(), &sourcedDeps{}, b, running, noFile, nil)
		return err
	}())
	if len(r) != 2 || r[0].Code != "batch-nfc-over-limit" || !strings.Contains(r[0].Message, "paris") || strings.Contains(r[0].Message, "london") ||
		r[1].Code != "batch-vbr-over-limit" || !strings.Contains(r[1].Message, "vbr-b") {
		t.Fatalf("%v", r)
	}
}

// A running move of machine x on one VBR server does not refuse an entry of machine x on another.
func TestARunningMoveOnAnotherSourceIsNotTheSameVM(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: x\n    source: veeam\n    sourceName: vbr-a\n"))
	running := []moves.RunningMove{{ID: "m1", Plan: veeamPlan("x"), Source: &store.SourceRef{Name: "vbr-b", Kind: "vbr", Address: srcAddr("vbr-b")}}}
	if _, err := Check(context.Background(), &sourcedDeps{}, b, running, noFile, nil); err != nil {
		t.Fatalf("%v", err)
	}
	running[0].Source = &store.SourceRef{Name: "vbr-a2", Kind: "vbr", Address: srcAddr("vbr-a")}
	r := refusals(t, func() error {
		_, err := Check(context.Background(), &sourcedDeps{}, b, running, noFile, nil)
		return err
	}())
	if len(r) != 1 || r[0].Code != "batch-entry-refused" || !strings.Contains(r[0].Message, "m1") {
		t.Fatalf("a second name for the same address is the same VM: %v", r)
	}
}

// bmBatchDeps proposes a bare metal plan for each VM whose name starts with bm, and answers the room the account has
// for bare metal servers in each region.
type bmBatchDeps struct {
	fakeDeps
	room  map[string]int
	asked []string
}

func (f *bmBatchDeps) Propose(ctx context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	p, w, err := f.fakeDeps.Propose(ctx, r)
	if strings.HasPrefix(r.VM, "bm") {
		p.Target.Kind = plan.TargetBareMetal
	}
	return p, w, err
}

func (f *bmBatchDeps) BareMetalRoom(_ context.Context, region string) (int, error) {
	f.asked = append(f.asked, region)
	return f.room[region], nil
}

func TestTheBatchsBareMetalEntriesMustFitTheAccountTogetherBeforeAnyStarts(t *testing.T) {
	// two bare metal entries in different waves, and a virtual server that does not count
	b, _ := Parse([]byte("vms:\n  - vm: bm1\n  - vm: bm2\n    wave: 2\n  - vm: a\n"))
	d := &bmBatchDeps{room: map[string]int{"eu-de": 1}}
	_, err := Check(context.Background(), d, b, nil, noFile, nil)
	r := refusals(t, err)
	if len(r) != 1 || r[0].Code != "batch-bm-over-limit" || !strings.Contains(r[0].Message, "2 machines") || !strings.Contains(r[0].Message, "eu-de") {
		t.Fatalf("%v", r)
	}
	d.room["eu-de"] = 2
	if _, err := Check(context.Background(), d, b, nil, noFile, nil); err != nil {
		t.Fatalf("two fit in a room of two: %v", err)
	}
}

func TestABatchWithNoBareMetalEntryDoesNotAskForRoom(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: a\n  - vm: b\n"))
	d := &bmBatchDeps{}
	if _, err := Check(context.Background(), d, b, nil, noFile, nil); err != nil {
		t.Fatal(err)
	}
	if len(d.asked) != 0 {
		t.Fatalf("asked for room in %v", d.asked)
	}
}

func TestABareMetalBatchIsRefusedWhenTheRoomCannotBeCounted(t *testing.T) {
	b, _ := Parse([]byte("vms:\n  - vm: bm1\n"))
	_, err := Check(context.Background(), &fakeBMNoRoom{}, b, nil, noFile, nil)
	if r := refusals(t, err); len(r) != 1 || r[0].Code != "bm-not-available" {
		t.Fatalf("%v", r)
	}
}

// fakeBMNoRoom proposes bare metal plans and cannot count the account's room.
type fakeBMNoRoom struct{ fakeDeps }

func (f *fakeBMNoRoom) Propose(ctx context.Context, r moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	p, w, err := f.fakeDeps.Propose(ctx, r)
	p.Target.Kind = plan.TargetBareMetal
	return p, w, err
}

// Two entries that reuse the same existing bare metal server would wipe each other's copy.
func TestTwoEntriesThatReuseTheSameBareMetalServerAreRefused(t *testing.T) {
	reuse := func(vm, name, server string) Checked {
		p := plan.Plan{VM: plan.Source{Name: vm, MoRef: "vm-" + vm}}
		p.Target = plan.Target{Region: "eu-de", VPC: "v", Subnet: "s", Name: name, Kind: plan.TargetBareMetal,
			BareMetal: &plan.BareMetalTarget{ReuseServer: server}}
		return Checked{Entry: Entry{VM: vm}, Plan: p}
	}
	ok := []Checked{reuse("a", "one", "v2v-lab-bm"), reuse("b", "two", "v2v-lab-bm"), reuse("c", "three", "v2v-other-bm")}
	moving := make([]moves.RunningMove, len(ok))
	for i, c := range ok {
		moving[i] = moves.RunningMove{Plan: c.Plan}
	}
	r := wholeChecks(nil, ok, moving, []int{1, 2, 3})
	if len(r) != 1 || r[0].Code != "batch-duplicate-target" || !strings.Contains(r[0].Message, "entries 1 (a) and 2 (b)") || !strings.Contains(r[0].Message, "v2v-lab-bm") {
		t.Fatalf("%v", r)
	}
}

// An entry that reinitializes a server that exists orders none, so it takes none of the account's room.
func TestBatchEntriesThatReuseAServerTakeNoRoomForANewOne(t *testing.T) {
	p := plan.Plan{Target: plan.Target{Region: "eu-de", Kind: plan.TargetBareMetal, BareMetal: &plan.BareMetalTarget{ReuseServer: "v2v-lab-bm"}}}
	d := &bmBatchDeps{room: map[string]int{"eu-de": 0}}
	r, err := bareMetalRoom(context.Background(), d, []Checked{{Plan: p}})
	if err != nil || len(r) != 0 || len(d.asked) != 0 {
		t.Fatalf("refusals %v err %v asked %v", r, err, d.asked)
	}
}
