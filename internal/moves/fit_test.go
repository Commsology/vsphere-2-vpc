package moves

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func fitPlan(vc, moref, name string, disks int) plan.Plan {
	p := plan.Plan{Version: 1}
	p.VM = plan.Source{VCenter: vc, MoRef: moref, Name: name}
	p.Target = plan.Target{Region: "eu-de", VPC: "v", Subnet: "s", Name: name}
	p.Disks = make([]plan.Disk, disks)
	return p
}

func TestCheckFitRefusesTheSameServerTheSameVMAndTooManyConnections(t *testing.T) {
	run := []RunningMove{{ID: "m1", Plan: fitPlan("vc", "vm-1", "a", 5), Live: true}}
	for _, c := range []struct {
		name string
		p    plan.Plan
		code string
	}{
		{"same name", fitPlan("vc", "vm-2", "a", 1), "move-target-in-use"},
		{"same vm", fitPlan("vc", "vm-1", "b", 1), "move-vm-in-use"},
		{"over 48", fitPlan("vc", "vm-3", "c", 2), "nfc-connections-over-limit"},
	} {
		if err := CheckFit(nil, RunningMove{Plan: c.p}, run); help.CodeOf(err) != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := CheckFit(nil, RunningMove{Plan: fitPlan("vc", "vm-3", "c", 1)}, run); err != nil {
		t.Errorf("40+8 fits: %v", err)
	}
	if err := CheckFit(nil, RunningMove{Plan: fitPlan("other", "vm-3", "c", 6)}, run); err != nil {
		t.Errorf("another vCenter: %v", err)
	}
}

func TestCheckWaveAddsTheWaveToWhatRunningMovesHold(t *testing.T) {
	run := []RunningMove{{ID: "m1", Plan: fitPlan("vc", "vm-1", "a", 1), Live: true}}
	wave := []plan.Plan{fitPlan("vc", "vm-2", "b", 3), fitPlan("vc", "vm-3", "c", 3)}
	if errs := CheckWave(nil, asMoves(wave), run); len(errs) != 1 || help.CodeOf(errs[0]) != "batch-nfc-over-limit" {
		t.Fatalf("%v", errs)
	}
	if errs := CheckWave(nil, asMoves(wave), nil); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
}

func ovaFitPlan(name string, disks int) plan.Plan {
	p := fitPlan("", "", name, disks)
	p.Kind = plan.SourceOVA
	p.OVA = &plan.OVA{URL: "https://s3.example/b/" + name + ".ova?sig=SECRETSIG123"}
	return p
}

// An OVA is read by the worker over HTTPS: it holds no NFC connection, and two OVA moves have no vCenter or machine in
// common, so only the server name and the address can make them clash.
func TestAnOVAMoveHoldsNoNFCConnectionsAndIsNotTheSameVMAsAnotherOVAMove(t *testing.T) {
	run := []RunningMove{{ID: "m1", Plan: ovaFitPlan("a", 12), Live: true}, {ID: "m2", Plan: fitPlan("vc", "vm-1", "x", 5), Live: true}}
	if err := CheckFit(nil, RunningMove{Plan: ovaFitPlan("b", 12)}, run); err != nil {
		t.Errorf("a second OVA move: %v", err)
	}
	if err := CheckFit(nil, RunningMove{Plan: fitPlan("vc", "vm-3", "c", 1)}, run[:1]); err != nil {
		t.Errorf("a vSphere move beside an OVA move: %v", err)
	}
	if err := CheckFit(nil, RunningMove{Plan: ovaFitPlan("a", 1)}, run); help.CodeOf(err) != "move-target-in-use" {
		t.Errorf("the same server name must still clash: %v", err)
	}
	if SameVM(ovaFitPlan("a", 1), ovaFitPlan("b", 1)) {
		t.Error("two OVA plans are not the same machine")
	}
	if errs := CheckWave(nil, asMoves([]plan.Plan{ovaFitPlan("a", 12), ovaFitPlan("b", 12)}), nil); len(errs) != 0 {
		t.Errorf("a wave of OVA moves: %v", errs)
	}
}

func ref(name, kind, address string) *store.SourceRef {
	return &store.SourceRef{Name: name, Kind: kind, Address: address}
}

func vcMove(id, name, moref string, disks int, src *store.SourceRef) RunningMove {
	p := fitPlan(src.Address, moref, name, disks)
	return RunningMove{ID: id, Plan: p, Source: src, Live: true}
}

func vbrMove(id, machine string, src *store.SourceRef) RunningMove {
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam}
	p.Backup = &plan.Backup{Machine: machine}
	p.Target = plan.Target{Region: "eu-de", VPC: "v", Subnet: "s", Name: id}
	return RunningMove{ID: id, Plan: p, Source: src, Live: true}
}

// Each vCenter holds 48 NFC connections of its own: a move on one is never refused for what the other holds, and a
// move over the limit is refused naming its source.
func TestEachVCenterHoldsItsOwnNFCConnections(t *testing.T) {
	london := ref("london-vc", "vcenter", "https://vc-london.example.com")
	paris := ref("paris-vc", "vcenter", "https://vc-paris.example.com")
	run := []RunningMove{vcMove("m1", "a", "vm-1", 6, london)}
	if err := CheckFit(nil, vcMove("", "b", "vm-2", 6, paris), run); err != nil {
		t.Fatalf("paris beside 48 on london: %v", err)
	}
	run = append(run, vcMove("m2", "b", "vm-2", 6, paris))
	err := CheckFit(nil, vcMove("", "c", "vm-3", 1, london), run)
	if help.CodeOf(err) != "nfc-connections-over-limit" || !strings.Contains(err.Error(), "london-vc") {
		t.Fatalf("a third move on london: %v", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Errorf("template arguments: %v", err)
	}
}

// Two names for one address are one server: they share one count, and the same moref through both is one VM.
func TestTwoNamesForOneAddressShareOneCountAndOneVM(t *testing.T) {
	a := ref("lab-a", "vcenter", "https://vc.example.com")
	b := ref("lab-b", "vcenter", "https://vc.example.com")
	first := vcMove("m1", "a", "vm-1", 6, a)
	first.Plan.VM.VCenter = "vc.example.com"
	second := vcMove("", "b", "vm-1", 1, b)
	second.Plan.VM.VCenter = "https://vc.example.com/sdk"
	err := CheckFit(nil, second, []RunningMove{first})
	if help.CodeOf(err) != "move-vm-in-use" || !strings.Contains(err.Error(), "lab-a") {
		t.Fatalf("the same VM through a second name: %v", err)
	}
	second.Plan.VM.MoRef = "vm-2"
	if err := CheckFit(nil, second, []RunningMove{first}); help.CodeOf(err) != "nfc-connections-over-limit" {
		t.Fatalf("one count for two names: %v", err)
	}
}

// The same moref on two vCenters is two VMs, so both may run.
func TestTheSameMorefOnTwoVCentersIsTwoVMs(t *testing.T) {
	london := ref("london-vc", "vcenter", "https://vc-london.example.com")
	paris := ref("paris-vc", "vcenter", "https://vc-paris.example.com")
	run := []RunningMove{vcMove("m1", "a", "vm-12", 1, london)}
	if err := CheckFit(nil, vcMove("", "b", "vm-12", 1, paris), run); err != nil {
		t.Fatalf("%v", err)
	}
	if SameMachine(nil, run[0], vcMove("", "b", "vm-12", 1, paris)) {
		t.Error("vm-12 on two vCenters is not one machine")
	}
}

// Each VBR server feeds two Veeam moves; a third on one is refused naming it, and the same machine name on two servers
// is two machines.
func TestEachVBRServerFeedsTwoMoves(t *testing.T) {
	one := ref("vbr-a", "vbr", "https://vbr-a.example.com:9419")
	two := ref("vbr-b", "vbr", "https://vbr-b.example.com:9419")
	run := []RunningMove{vbrMove("m1", "x", one), vbrMove("m2", "y", one), vbrMove("m3", "x", two)}
	if err := CheckFit(nil, vbrMove("m4", "y", two), run); err != nil {
		t.Fatalf("a second move on vbr-b: %v", err)
	}
	err := CheckFit(nil, vbrMove("m5", "z", one), run)
	if help.CodeOf(err) != "vbr-moves-at-limit" || !strings.Contains(err.Error(), "vbr-a") || strings.Contains(err.Error(), "%!") {
		t.Fatalf("a third move on vbr-a: %v", err)
	}
}

// A record made before sources were named has no source block. A vSphere one is keyed by its vm.vcenter and any other
// by the default source of its kind, so it still counts against the limits and the same-VM check.
func TestARecordWithoutASourceStillCounts(t *testing.T) {
	set := loadSetFrom(t, severalEnv(), `sources:
  - name: paris-vbr
    kind: vbr
    url: https://vbr-paris.example.com:9419
    insecureTls: true
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example.com/sdk
    thumbprint: AB:CD
`)
	pv, _ := set.Get("paris-vbr")
	vbr := ref(pv.Name, string(pv.Kind), pv.Address)
	old1, old2 := vbrMove("m1", "x", nil), vbrMove("m2", "y", nil)
	err := CheckFit(set, vbrMove("m3", "z", vbr), []RunningMove{old1, old2})
	if help.CodeOf(err) != "vbr-moves-at-limit" || !strings.Contains(err.Error(), "paris-vbr") {
		t.Fatalf("two old Veeam records on the default VBR: %v", err)
	}
	if err := CheckFit(set, vbrMove("m3", "x", vbr), []RunningMove{old1}); help.CodeOf(err) != "move-vm-in-use" {
		t.Fatalf("the same machine as an old record: %v", err)
	}
	london := ref("london-vc", "vcenter", "https://vc-london.example.com")
	old := vcMove("m4", "a", "vm-1", 6, london)
	old.Source, old.Plan.VM.VCenter = nil, "https://VC-London.example.com/sdk"
	if err := CheckFit(set, vcMove("", "b", "vm-2", 1, london), []RunningMove{old}); help.CodeOf(err) != "nfc-connections-over-limit" {
		t.Fatalf("an old vSphere record: %v", err)
	}
	if err := CheckFit(set, vcMove("", "b", "vm-1", 1, london), []RunningMove{old}); help.CodeOf(err) != "move-vm-in-use" {
		t.Fatalf("the same moref as an old vSphere record: %v", err)
	}
}

// A batch's first wave is checked per source address: each vCenter takes 48 of its own and each VBR two of its own,
// and every source over its limit is named in its own refusal.
func TestCheckWaveCountsEachSourceOnItsOwn(t *testing.T) {
	london := ref("london-vc", "vcenter", "https://vc-london.example.com")
	paris := ref("paris-vc", "vcenter", "https://vc-paris.example.com")
	one := ref("vbr-a", "vbr", "https://vbr-a.example.com")
	two := ref("vbr-b", "vbr", "https://vbr-b.example.com")
	wave := []RunningMove{
		vcMove("", "a", "vm-1", 3, london), vcMove("", "b", "vm-2", 3, london),
		vcMove("", "c", "vm-1", 6, paris),
		vbrMove("v1", "x", one), vbrMove("v2", "y", one), vbrMove("v3", "x", two), vbrMove("v4", "y", two),
	}
	if errs := CheckWave(nil, wave, nil); len(errs) != 0 {
		t.Fatalf("every source at its limit fits: %v", errs)
	}
	run := []RunningMove{vcMove("m1", "z", "vm-9", 1, paris), vbrMove("m2", "z", two)}
	errs := CheckWave(nil, wave, run)
	if len(errs) != 2 {
		t.Fatalf("%v", errs)
	}
	if help.CodeOf(errs[0]) != "batch-nfc-over-limit" || !strings.Contains(errs[0].Error(), "paris-vc") || strings.Contains(errs[0].Error(), "london-vc") {
		t.Errorf("%v", errs[0])
	}
	if help.CodeOf(errs[1]) != "batch-vbr-over-limit" || !strings.Contains(errs[1].Error(), "vbr-b") || strings.Contains(errs[1].Error(), "%!") {
		t.Errorf("%v", errs[1])
	}
}

func asMoves(ps []plan.Plan) []RunningMove {
	out := make([]RunningMove, len(ps))
	for i, p := range ps {
		out[i] = RunningMove{Plan: p}
	}
	return out
}

func reusePlan(name, server string) plan.Plan {
	p := fitPlan("vc", "vm-"+name, name, 1)
	p.Target.Kind = plan.TargetBareMetal
	p.Target.BareMetal = &plan.BareMetalTarget{ReuseServer: server}
	return p
}

// Two moves that name the same existing bare metal server would each wipe what the other copied.
func TestCheckFitRefusesASecondMoveThatReusesTheSameServer(t *testing.T) {
	run := []RunningMove{{ID: "m1", Plan: reusePlan("a", "v2v-lab-bm"), Live: true}}
	err := CheckFit(nil, RunningMove{Plan: reusePlan("b", "v2v-lab-bm")}, run)
	if help.CodeOf(err) != "bm-reuse-in-use" || !strings.Contains(err.Error(), "m1") || !strings.Contains(err.Error(), "v2v-lab-bm") {
		t.Fatalf("%v", err)
	}
	if err := CheckFit(nil, RunningMove{Plan: reusePlan("b", "v2v-other-bm")}, run); err != nil {
		t.Errorf("another server: %v", err)
	}
	other := reusePlan("b", "v2v-lab-bm")
	other.Target.Region = "us-south"
	if err := CheckFit(nil, RunningMove{Plan: other}, run); err != nil {
		t.Errorf("the same name in another region is another server: %v", err)
	}
	if err := CheckFit(nil, RunningMove{Plan: fitPlan("vc", "vm-c", "c", 1)}, run); err != nil {
		t.Errorf("a move that orders its own server: %v", err)
	}
}
