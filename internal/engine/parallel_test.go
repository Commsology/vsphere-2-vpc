// Copied from veeam-vpc-restore@14e0e58 internal/engine/parallel_test.go; changed: the held call is StartInPlace, each move has its own fake worker, the ledger is read from the record.

package engine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// Two moves run by one engine at the same time must share nothing: their servers, volumes, keys,
// ledgers and records are all their own (spec 5.6, issue 20).
func TestTwoMovesAtOnceShareNothing(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.uniqueWorkerIPs = true
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return &fakeWorker{w: w, ip: ip} }
	hold := make(chan struct{})
	w.mu.Lock()
	w.block["StartInPlace"] = hold // each move stops here until both have arrived
	w.mu.Unlock()

	plans := map[string]plan.Plan{"ra": testPlan(), "rb": testPlan()}
	for id, p := range plans {
		p.Target.Name = "moved-" + id
		plans[id] = p
	}
	var wg sync.WaitGroup
	recs := map[string]store.Record{}
	errs := map[string]error{}
	var mu sync.Mutex
	for _, id := range []string{"ra", "rb"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := e.Move(context.Background(), plans[id], Options{ID: id})
			mu.Lock()
			recs[id], errs[id] = rec, err
			mu.Unlock()
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for w.count("StartInPlace") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the two moves did not reach the conversion together; calls: %v", w.calls)
		}
		time.Sleep(time.Millisecond)
	}
	close(hold)
	wg.Wait()

	for _, id := range []string{"ra", "rb"} {
		if errs[id] != nil || recs[id].Outcome.Status != store.StatusSucceeded {
			t.Fatalf("move %s: %v %+v", id, errs[id], recs[id])
		}
	}
	// every temporary resource carries its own move's id, and only the two moved servers are left
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	for _, id := range []string{"ra", "rb"} {
		other := map[string]string{"ra": "rb", "rb": "ra"}[id]
		got, err := w.st.LoadRecord(id)
		if err != nil || len(got.Ledger.Entries) == 0 {
			t.Fatalf("record of %s: %v %+v", id, err, got)
		}
		for _, en := range got.Ledger.Entries {
			if strings.Contains(en.Name, "-"+other+"-") || strings.HasSuffix(en.Name, "-"+other) || en.Name == "moved-"+other {
				t.Errorf("ledger of %s lists %s %q, which belongs to %s", id, en.Type, en.Name, other)
			}
			if en.Type != "instance" || en.Name != "moved-"+id {
				if !strings.HasPrefix(en.Name, "v2v-t-"+id+"-") {
					t.Errorf("ledger of %s: %s %q is not named from the move id", id, en.Type, en.Name)
				}
			}
		}
	}
}
