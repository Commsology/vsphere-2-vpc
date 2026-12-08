package engine

import (
	"context"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// reusedStillThere says that the warm world's reused server was not deleted and is in the given status.
func reusedStillThere(t *testing.T, bw *bmWarmWorld, status string) {
	t.Helper()
	if bw.index("DeleteBareMetal") >= 0 {
		t.Fatalf("the tool deleted a server it did not order: %v", bw.calls)
	}
	s, err := bw.bm.server(reusedID)
	if err != nil || s.status != status {
		t.Fatalf("the reused server is %+v (%v), want %s", s, err, status)
	}
}

// A warm move on a reused server reinitializes it once, copies for as long as it takes, and leaves it running.
func TestBareMetalWarmMoveReusesAServerAndKeepsIt(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bm.seed(reusedName, "10.0.0.50", "stopped")
	p := bmWarmPlan()
	p.Target.BareMetal.ReuseServer = reusedName
	rec, err := bw.run(t, p, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.count("CreateBareMetal") != 0 || bw.count("ReinitializeBareMetal") != 1 {
		t.Fatalf("calls %v", bw.calls)
	}
	reusedStillThere(t, bw, "running")
	if rec.BareMetal == nil || !rec.BareMetal.Reused || rec.BareMetal.ServerID != reusedID {
		t.Fatalf("record %+v", rec.BareMetal)
	}
}

// A v2vd that is asked to end while a warm move copies resumes it from its record; the resume finds the reused server
// by the id the record holds, attaches its drives again, and neither reinitializes nor deletes it.
func TestBareMetalWarmMoveOnAReusedServerIsResumed(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bm.seed(reusedName, "10.0.0.50", "stopped")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	bw.src.onSnapshot = nil
	bw.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			cancel(ErrTerminated)
		}
	}
	p := bmWarmPlan()
	p.Target.BareMetal.ReuseServer = reusedName
	if _, err := bw.runCtx(ctx, p, Options{}); err == nil {
		t.Fatal("the move was not left running")
	}
	reusedStillThere(t, bw, "running")
	bw.wk.onStart = nil
	bw.src.onSnapshot = func(k int) {
		if k == 2 {
			bw.request(t, "switchover")
		}
	}
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, bw.warmWorld, rec, err)
	if bw.count("ReinitializeBareMetal") != 1 || bw.count("CreateBareMetal") != 0 || rec.Outcome.TargetInstanceID != reusedID {
		t.Fatalf("outcome %+v calls %v", rec.Outcome, bw.calls)
	}
	reusedStillThere(t, bw, "running")
}

// A warm move that v2vd finds after its stop falls back from its record: the VM is powered on, and the reused server is
// stopped, never deleted.
func TestBareMetalWarmMoveOnAReusedServerStoppedAfterTheStopFallsBackOnResume(t *testing.T) {
	bw := newBMWarmWorld(t)
	bw.bm.seed(reusedName, "10.0.0.50", "stopped")
	ch := make(chan struct{})
	bw.mu.Lock()
	bw.block["WriteHead"] = ch
	bw.mu.Unlock()
	p := bmWarmPlan()
	p.Target.BareMetal.ReuseServer = reusedName
	go bw.runCtx(withDeadline(t), p, Options{})
	deadline := time.Now().Add(10 * time.Second)
	for bw.index("WriteHead") < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the conversion: %v", bw.calls)
		}
		time.Sleep(time.Millisecond)
	}
	bw.mu.Lock()
	delete(bw.block, "WriteHead")
	bw.mu.Unlock()
	rec, err := bw.e.Resume(withDeadline(t), warmID, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if bw.powerOns() != 1 {
		t.Fatalf("the VM must be powered on: %v", bw.calls)
	}
	reusedStillThere(t, bw, "stopped")
	mustBefore(t, bw.world, "StopBareMetal", "PowerOn")
}
