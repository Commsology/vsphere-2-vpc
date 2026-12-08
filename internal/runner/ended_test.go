package runner

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// MoveEnded is called after a move's job leaves the runner, so v2vd can drop a source being removed when its last
// move ends (spec 3.4a).
func TestMoveEndedIsCalledAfterAJobEnds(t *testing.T) {
	h := setup(t, 0)
	var calls atomic.Int32
	var runningAtCall atomic.Bool
	h.r.cfg.MoveEnded = func() {
		runningAtCall.Store(h.r.Running("m1"))
		calls.Add(1)
	}
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 1), "x"); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	h.fm.release("m1")
	waitEnded(t, h.r, "m1")
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 || runningAtCall.Load() {
		t.Fatalf("calls %d, the job still listed %v", calls.Load(), runningAtCall.Load())
	}
}

func TestMoveEndedIsCalledAfterACancelEndsAMoveFromItsRecord(t *testing.T) {
	h := setup(t, 0)
	var calls atomic.Int32
	h.r.cfg.MoveEnded = func() { calls.Add(1) }
	runningRecord(t, h.st, "gone", testPlan("a", "vm-1", "", 1))
	if _, err := h.r.Cancel(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls %d", calls.Load())
	}
}
