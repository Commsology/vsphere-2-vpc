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

func TestPlanSourceOCPVSendsItsFields(t *testing.T) {
	h := newHarness(t)
	proposed := plan.Plan{Kind: plan.SourceOCPV, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"},
		OCPV: &plan.OCPV{Namespace: "v2v-b17", VM: "web01", StopSource: true}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source != plan.SourceOCPV || req.VM != "web01" || req.Namespace != "v2v-b17" || !req.StopSource ||
			req.AllowTurnOff || req.IP != "10.1.0.20" || req.Subnet != "sn-1" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
	})
	out := filepath.Join(h.dir, "oc.yaml")
	code, text := h.runRaw("plan", "--source", "ocpv", "--namespace", "v2v-b17", "--vm", "web01", "--stop-source", "--ip", "10.1.0.20", "--subnet", "sn-1", "-o", out)
	if code != 0 || !strings.Contains(text, "wrote "+out) {
		t.Fatalf("exit %d: %s", code, text)
	}
	got, err := plan.Load(out)
	if err != nil || got.OCPV == nil || got.OCPV.VM != "web01" || got.OCPV.Namespace != "v2v-b17" || !got.OCPV.StopSource {
		t.Fatalf("%+v %v", got.OCPV, err)
	}
}

func TestPlanOCPVOptions(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		args []string
		code string
	}{
		"namespace on vsphere": {[]string{"plan", "--vm", "app01", "--subnet", "sn-1", "--namespace", "x"}, "plan-ocpv-option-needs-ocpv"},
		"namespace on hyperv":  {[]string{"plan", "--source", "hyperv", "--vm", "web01", "--subnet", "sn-1", "--namespace", "x"}, "plan-ocpv-option-needs-ocpv"},
		"stop on vsphere":      {[]string{"plan", "--vm", "app01", "--subnet", "sn-1", "--stop-source"}, "plan-hyperv-option-needs-hyperv"},
		"turn off on ocpv":     {[]string{"plan", "--source", "ocpv", "--namespace", "x", "--vm", "web01", "--subnet", "sn-1", "--allow-turn-off"}, "plan-ocpv-takes-no-option"},
		"restore point":        {[]string{"plan", "--source", "ocpv", "--namespace", "x", "--vm", "web01", "--subnet", "sn-1", "--restore-point", "latest"}, "plan-ocpv-takes-no-option"},
		"firmware":             {[]string{"plan", "--source", "ocpv", "--namespace", "x", "--vm", "web01", "--subnet", "sn-1", "--firmware", "efi"}, "plan-ocpv-takes-no-option"},
		"ova":                  {[]string{"plan", "--source", "ocpv", "--namespace", "x", "--vm", "web01", "--subnet", "sn-1", "--ova", ovaSigned}, "plan-ova-option-needs-ova"},
	} {
		code, out := h.run(tc.args...)
		if code != 2 || !strings.Contains(out, tc.code) {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	for _, args := range [][]string{
		{"plan", "--source", "ocpv", "--vm", "web01", "--subnet", "sn-1"},
		{"plan", "--source", "ocpv", "--namespace", "x", "--subnet", "sn-1"},
		{"plan", "--source", "ocpv", "--namespace", "x", "--vm", "web01"},
	} {
		if code, out := h.run(args...); code == 0 || !strings.Contains(out, "cli-flag-missing") {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
}
