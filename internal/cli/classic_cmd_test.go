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

func TestPlanSourceClassicSendsItsFields(t *testing.T) {
	for _, source := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		h := newHarness(t)
		proposed := plan.Plan{Kind: source, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"},
			Classic: &plan.Classic{ID: 1001, Datacenter: "fra02"}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
		h.remote(func(w http.ResponseWriter, r *http.Request) {
			var req moves.ProposeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source != source || req.VM != "1001" || req.IP != "10.1.0.20" || req.Subnet != "sn-1" {
				t.Errorf("%v %+v", err, req)
			}
			jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
		})
		out := filepath.Join(h.dir, "cl.yaml")
		code, text := h.runRaw("plan", "--source", source, "--vm", "1001", "--ip", "10.1.0.20", "--subnet", "sn-1", "-o", out)
		if code != 0 || !strings.Contains(text, "wrote "+out) {
			t.Fatalf("%s: exit %d: %s", source, code, text)
		}
		got, err := plan.Load(out)
		if err != nil || got.Classic == nil || got.Classic.ID != 1001 || got.SourceKind() != source {
			t.Fatalf("%+v %v", got.Classic, err)
		}
	}
}

func TestPlanClassicOptions(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		args []string
		code string
	}{
		"restore point":             {[]string{"plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--restore-point", "latest"}, "plan-classic-takes-no-option"},
		"firmware":                  {[]string{"plan", "--source", "classic-bm", "--vm", "1001", "--subnet", "sn-1", "--firmware", "efi"}, "plan-classic-takes-no-option"},
		"malware":                   {[]string{"plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--malware-reason", "x"}, "plan-classic-takes-no-option"},
		"stop":                      {[]string{"plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--stop-source"}, "plan-hyperv-option-needs-hyperv"},
		"namespace":                 {[]string{"plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--namespace", "x"}, "plan-ocpv-option-needs-ocpv"},
		"ova":                       {[]string{"plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--ova", ovaSigned}, "plan-ova-option-needs-ova"},
		"storage on a vsphere plan": {[]string{"plan", "--vm", "vm-9", "--subnet", "sn-1", "--accept-network-storage-left"}, "plan-classic-option-needs-classic"},
	} {
		code, out := h.run(tc.args...)
		if code != 2 || !strings.Contains(out, tc.code) {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	for _, args := range [][]string{
		{"plan", "--source", "classic-vsi", "--subnet", "sn-1"},
		{"plan", "--source", "classic-bm", "--vm", "1001"},
	} {
		if code, out := h.run(args...); code == 0 || !strings.Contains(out, "cli-flag-missing") {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
}

func TestPlanClassicAcceptNetworkStorageLeftReachesTheRequest(t *testing.T) {
	h := newHarness(t)
	proposed := plan.Plan{Version: 1, Kind: plan.SourceClassicVSI, Mode: plan.ModeCold, Classic: &plan.Classic{ID: 1001, AcceptNetworkStorageLeft: true}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.AcceptNetworkStorageLeft {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
	})
	out := filepath.Join(h.dir, "cl.yaml")
	if code, text := h.runRaw("plan", "--source", "classic-vsi", "--vm", "1001", "--subnet", "sn-1", "--accept-network-storage-left", "-o", out); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
}

func TestPlanHelpSaysHowAClassicMoveIsStarted(t *testing.T) {
	h := newHarness(t)
	_, text := h.runRaw("plan", "--help")
	if strings.Contains(text, "does not yet start") {
		t.Errorf("the help of plan says a plan does not yet start a Classic move: %s", text)
	}
	if !strings.Contains(text, "Start it with v2v move start") {
		t.Errorf("the help of plan does not say how a Classic move is started: %s", text)
	}
}
