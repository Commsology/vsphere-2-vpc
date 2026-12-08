// Copied from veeam-vpc-restore@14e0e58 internal/engine/nameclash_test.go; changed: Move instead of Restore, cold-move step names, the record's Outcome.

package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func addExistingServer(w *world, name string) string {
	id := w.vpc.next("inst")
	w.vpc.mu.Lock()
	w.vpc.insts[id] = &finst{id: id, name: name, ip: "10.0.0.9", kind: "existing"}
	w.vpc.mu.Unlock()
	return id
}

// A name taken between step 1 and step 9 makes VPC refuse the create. The server that owns the name is not the
// helper's, so the tidy-up must leave it alone (issue 187).
func TestANameTakenAtStep9LeavesTheExistingServerUntouched(t *testing.T) {
	w, e := newWorld(t)
	var existing string
	w.vpc.onCreate = func(call string) {
		if call == "CreateTarget" {
			existing = addExistingServer(w, testPlan().Target.Name)
		}
	}
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "9-vsi" {
		t.Fatalf("err %v, failed step %q", err, rec.Outcome.FailedStep)
	}
	if !strings.Contains(rec.Outcome.Error, "already exists") {
		t.Fatalf("the failure must say the name is taken: %s", rec.Outcome.Error)
	}
	w.vpc.mu.Lock()
	_, ok := w.vpc.insts[existing]
	w.vpc.mu.Unlock()
	if !ok {
		t.Fatal("the existing server was deleted")
	}
	if n := w.count("DeleteInstance:existing"); n != 0 {
		t.Fatalf("DeleteInstance ran on the existing server: %v", w.calls)
	}
}

func TestATargetNameInUseIsRefusedInStep1BeforeAnythingIsCreated(t *testing.T) {
	w, e := newWorld(t)
	existing := addExistingServer(w, testPlan().Target.Name)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" || help.CodeOf(err) != "target-name-in-use" {
		t.Fatalf("err %v, code %q, failed step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
	}
	for _, c := range []string{"CreateKey", "CreateWorker", "CreateStockInstance", "CreateTarget"} {
		if w.count(c) != 0 {
			t.Fatalf("%s ran after the refusal: %v", c, w.calls)
		}
	}
	if len(w.vpc.insts) != 1 || w.vpc.insts[existing] == nil {
		t.Fatalf("the existing server must be the only server: %v", w.vpc.insts)
	}
}

func TestAVolumeNameInUseIsRefusedInStep1BeforeAnythingIsCreated(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.addVol("v2v-t-r1-boot", 10, false)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" || help.CodeOf(err) != "volume-name-in-use" {
		t.Fatalf("err %v, code %q, failed step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
	}
	if w.count("CreateKey") != 0 || w.count("CreateWorker") != 0 {
		t.Fatalf("something was created: %v", w.calls)
	}
	if len(w.vpc.vols) != 1 {
		t.Fatalf("the existing volume must be the only volume: %v", w.vpc.vols)
	}
}
