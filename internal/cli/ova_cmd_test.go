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

const ovaSigned = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRET123"

func TestPlanSourceOVASendsItsFields(t *testing.T) {
	h := newHarness(t)
	proposed := plan.Plan{Kind: plan.SourceOVA, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"}, OVA: &plan.OVA{URL: ovaSigned}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source != plan.SourceOVA || req.OVA != ovaSigned || req.SHA256 != strings.Repeat("ab", 32) ||
			req.IP != "10.1.0.20" || req.Subnet != "sn-1" || req.VM != "" || req.WorkerScratchGB != 300 || req.BootDisk != "disk2.vmdk" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
	})
	out := filepath.Join(h.dir, "ova.yaml")
	code, text := h.runRaw("plan", "--source", "ova", "--ova", ovaSigned, "--sha256", strings.Repeat("ab", 32), "--ip", "10.1.0.20", "--subnet", "sn-1",
		"--worker-scratch-gb", "300", "--boot-disk", "disk2.vmdk", "-o", out)
	if code != 0 || !strings.Contains(text, "wrote "+out) || strings.Contains(text, "SECRET123") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if got, err := plan.Load(out); err != nil || got.OVA == nil || got.OVA.URL != ovaSigned {
		t.Fatalf("the plan file must keep the URL: %+v %v", got.OVA, err)
	}
}

func TestPlanOVAOptionsAreRefusedOnTheOtherSources(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		args []string
		code string
	}{
		"ova on vsphere":     {[]string{"plan", "--vm", "app01", "--subnet", "sn-1", "--ova", ovaSigned}, "plan-ova-option-needs-ova"},
		"sha on veeam":       {[]string{"plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--sha256", "ab"}, "plan-ova-option-needs-ova"},
		"scratch on vsphere": {[]string{"plan", "--vm", "app01", "--subnet", "sn-1", "--worker-scratch-gb", "9"}, "plan-ova-option-needs-ova"},
		"vm on ova":          {[]string{"plan", "--source", "ova", "--ova", ovaSigned, "--vm", "app01", "--subnet", "sn-1", "--ip", "10.1.0.20"}, "plan-ova-takes-no-option"},
		"restore point":      {[]string{"plan", "--source", "ova", "--ova", ovaSigned, "--restore-point", "latest", "--subnet", "sn-1", "--ip", "10.1.0.20"}, "plan-ova-takes-no-option"},
		"firmware":           {[]string{"plan", "--source", "ova", "--ova", ovaSigned, "--firmware", "efi", "--subnet", "sn-1", "--ip", "10.1.0.20"}, "plan-ova-takes-no-option"},
	} {
		code, out := h.run(tc.args...)
		if code != 2 || !strings.Contains(out, tc.code) || strings.Contains(out, "SECRET123") {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	// an OVA plan needs its OVA and a subnet, and no VM
	for _, args := range [][]string{
		{"plan", "--source", "ova", "--subnet", "sn-1", "--ip", "10.1.0.20"},
		{"plan", "--source", "ova", "--ova", ovaSigned, "--ip", "10.1.0.20"},
	} {
		if code, out := h.run(args...); code == 0 || !strings.Contains(out, "cli-flag-missing") {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
}

// v2vd shows an OVA's address without its query. The plan file keeps the address the person gave, and the plan printed
// to the terminal does not show the query.
func TestPlanOVAKeepsTheQueryInTheFileAndNotOnTheTerminal(t *testing.T) {
	h := newHarness(t)
	shown := plan.Plan{Kind: plan.SourceOVA, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"}, OVA: &plan.OVA{URL: "https://s3.eu-de.example/bucket/web01.ova"}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: shown})
	})
	args := []string{"plan", "--source", "ova", "--ova", ovaSigned, "--ip", "10.1.0.20", "--subnet", "sn-1"}
	out := filepath.Join(h.dir, "ova.yaml")
	if code, text := h.runRaw(append(args, "-o", out)...); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	if got, err := plan.Load(out); err != nil || got.OVA.URL != ovaSigned {
		t.Fatalf("file %+v %v", got.OVA, err)
	}
	code, text := h.runRaw(append(args, "-o", "-")...)
	if code != 0 || strings.Contains(text, "SECRET123") || !strings.Contains(text, "ova-url-shown-without-query") || !strings.Contains(text, "web01.ova") {
		t.Fatalf("exit %d: %s", code, text)
	}
}
