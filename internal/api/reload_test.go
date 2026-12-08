package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
)

// A reload during a batch check is not seen halfway (spec 3.4a): the set in force is swapped while the first entry
// connects to its source, and the second entry, which names no source, still goes to the default of the set the check
// began with.
func TestABatchCheckHoldsOneSetAcrossAReload(t *testing.T) {
	e := newEnv(t, 5)
	seen := e.withSeveralSources(t)
	e.held.Swap(loadSources(t, twoHostsTwoClusters, "hv-a", "hv-b", "ocp-a", "ocp-b"))
	e.hv.vm = hvTestVM("Running")
	e.oc.vm = ocTestVM("Stopped")
	connect := e.deps.Moves.NewHyperV
	swapped := false
	e.deps.Moves.NewHyperV = func(cfg hyperv.Config) (moves.HyperV, error) {
		if !swapped {
			swapped = true
			e.held.Swap(loadSources(t, onlyTheBs, "hv-b", "ocp-b"))
		}
		return connect(cfg)
	}
	e.h = New(e.deps)
	body := `{"vms":[{"vm":"web01","source":"hyperv","subnet":"sn-1","ip":"10.1.0.20","name":"t-hv","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2","stopSource":true},` +
		`{"vm":"web01","source":"ocpv","namespace":"v2v-b17","subnet":"sn-1","ip":"10.1.0.21","name":"t-oc","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2"}]}`
	rec := post(e.h, "/batches/check", body)
	if !swapped {
		t.Fatal("the reload did not happen during the check")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("check %d %s", rec.Code, rec.Body)
	}
	for _, c := range seen.ocps {
		if !strings.Contains(c.URL, "api.a.example") {
			t.Fatalf("the second entry used the set loaded during the check: %s", c.URL)
		}
	}
	if len(seen.ocps) == 0 {
		t.Fatal("the second entry did not connect")
	}
}
