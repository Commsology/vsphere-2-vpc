package engine

import (
	"context"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// A cancel that lands while VPC is making a resource must not lose the resource: the create call is not cancelled with
// the move, so its id reaches the record and the tidy-up deletes the resource by id (#123).
func TestCancelDuringEachCreateCallKeepsTheResourceForTheTidyUp(t *testing.T) {
	cold := testPlan()
	cold.Target.IP = "10.0.0.20"
	cases := []struct {
		name     string
		veeam    bool
		call     string
		typ, rec string
	}{
		{"cold reserved ip", false, "ReserveIP", "reserved-ip", "v2v-t-r1-ip"},
		{"cold worker", false, "CreateWorker", "instance", "v2v-t-r1-worker"},
		{"cold stock server", false, "CreateStockInstance", "instance", "v2v-t-r1-tmp"},
		{"cold attachment", false, "AttachVolume", "", ""},
		{"cold target server", false, "CreateTarget", "instance", "app01-moved"},
		{"veeam reserved ip", true, "ReserveIP", "reserved-ip", "v2v-t-r1-ip"},
		{"veeam worker", true, "CreateWorker", "instance", "v2v-t-r1-worker"},
		{"veeam stock server", true, "CreateStockInstance", "instance", "v2v-t-r1-tmp"},
		{"veeam attachment", true, "AttachVolume", "", ""},
		{"veeam target server", true, "CreateTarget", "instance", "app01-moved"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var (
				w *world
				e *Engine
				p plan.Plan
			)
			if c.veeam {
				p = veeamPlan()
				var vw *veeamWorld
				vw, e = newVeeamWorld(t, p)
				w = vw.world
			} else {
				p = cold
				w, e = newWorld(t)
			}
			ctx, cancel := context.WithCancel(context.Background())
			fired := false
			w.vpc.onCreate = func(call string) {
				if call == c.call && !fired {
					fired = true
					cancel()
				}
			}
			rec, err := e.Move(ctx, p, Options{})
			if !fired {
				t.Fatalf("the call %s never ran: %v", c.call, w.calls)
			}
			// once the new server exists the fakes' waits do not look at the context, so that move may finish; the
			// real waits do
			if c.call != "CreateTarget" && (err == nil || rec.Outcome.ErrorCode != "move-cancelled") {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			if c.typ != "" {
				if en, ok := findLedger(rec.Ledger, c.typ, c.rec); !ok || en.ID == "" {
					t.Errorf("the record must hold the id of %s %s: %+v", c.typ, c.rec, rec.Ledger.Entries)
				}
			} else if len(rec.Attachments) == 0 {
				t.Errorf("the record must hold the attachment id: %+v", rec.Attachments)
			}
			if lo := w.vpc.leftovers(); len(lo) != 0 {
				t.Fatalf("left behind in VPC: %v", lo)
			}
			for _, en := range rec.Ledger.Entries {
				if en.State != store.EntryDeleted && en.State != store.EntryKept {
					t.Errorf("ledger entry not closed: %+v", en)
				}
			}
		})
	}
}

// A create call that VPC never answers ends at its own limit, whatever the move's context does.
func TestACreateCallThatHangsEndsAtItsOwnLimit(t *testing.T) {
	w, e := newWorld(t)
	e.d.Timeouts.ServerCreate = 30 * time.Millisecond
	w.vpc.hang = map[string]bool{"CreateWorker": true}
	start := time.Now()
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the create call was not bounded")
	}
}
