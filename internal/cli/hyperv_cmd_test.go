package cli

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func TestPlanSourceHyperVSendsItsFields(t *testing.T) {
	h := newHarness(t)
	proposed := plan.Plan{Kind: plan.SourceHyperV, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"},
		HyperV: &plan.HyperV{VM: "web01", Host: "hv.example", StopSource: true, AllowTurnOff: true}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source != plan.SourceHyperV || req.VM != "web01" || !req.StopSource || !req.AllowTurnOff ||
			req.IP != "10.1.0.20" || req.Subnet != "sn-1" || req.BootDisk != "web01.vhdx" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
	})
	out := filepath.Join(h.dir, "hv.yaml")
	code, text := h.runRaw("plan", "--source", "hyperv", "--vm", "web01", "--stop-source", "--allow-turn-off", "--ip", "10.1.0.20", "--subnet", "sn-1",
		"--boot-disk", "web01.vhdx", "-o", out)
	if code != 0 || !strings.Contains(text, "wrote "+out) {
		t.Fatalf("exit %d: %s", code, text)
	}
	got, err := plan.Load(out)
	if err != nil || got.HyperV == nil || got.HyperV.VM != "web01" || !got.HyperV.StopSource || !got.HyperV.AllowTurnOff {
		t.Fatalf("%+v %v", got.HyperV, err)
	}
}

func TestPlanHyperVOptionsAreRefusedOnTheOtherSources(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		args []string
		code string
	}{
		"stop on vsphere": {[]string{"plan", "--vm", "app01", "--subnet", "sn-1", "--stop-source"}, "plan-hyperv-option-needs-hyperv"},
		"turn off on ova": {[]string{"plan", "--source", "ova", "--ova", ovaSigned, "--subnet", "sn-1", "--ip", "10.1.0.20", "--allow-turn-off"}, "plan-hyperv-option-needs-hyperv"},
		"stop on veeam":   {[]string{"plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--stop-source"}, "plan-hyperv-option-needs-hyperv"},
		"ova on hyperv":   {[]string{"plan", "--source", "hyperv", "--vm", "web01", "--subnet", "sn-1", "--ova", ovaSigned}, "plan-ova-option-needs-ova"},
		"restore point":   {[]string{"plan", "--source", "hyperv", "--vm", "web01", "--subnet", "sn-1", "--restore-point", "latest"}, "plan-hyperv-takes-no-option"},
		"malware reason":  {[]string{"plan", "--source", "hyperv", "--vm", "web01", "--subnet", "sn-1", "--malware-reason", "x"}, "plan-hyperv-takes-no-option"},
		"firmware":        {[]string{"plan", "--source", "hyperv", "--vm", "web01", "--subnet", "sn-1", "--firmware", "efi"}, "plan-hyperv-takes-no-option"},
	} {
		code, out := h.run(tc.args...)
		if code != 2 || !strings.Contains(out, tc.code) {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	// a Hyper-V plan needs its VM and a subnet
	for _, args := range [][]string{
		{"plan", "--source", "hyperv", "--subnet", "sn-1"},
		{"plan", "--source", "hyperv", "--vm", "web01"},
	} {
		if code, out := h.run(args...); code == 0 || !strings.Contains(out, "cli-flag-missing") {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
}
