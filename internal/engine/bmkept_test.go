package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// failedBMMove runs a bare metal move whose confirm step fails, with a clock the test holds still.
func failedBMMove(t *testing.T, p plan.Plan) (*bmWorld, *Engine, store.Record, *time.Time) {
	t.Helper()
	w, e := newBMWorld(t)
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e.d.Now = func() time.Time { return clock }
	w.probeErr = help.Errorf("target-not-answering", "x", "y", "z")
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	return w, e, rec, &clock
}

// A server that failed its confirm step is stopped at once, before the source can be restarted, kept stopped, and
// given a deletion time keepFailedHours ahead (D132).
func TestBareMetalFailedConfirmStopsAndKeepsTheServerWithADeadline(t *testing.T) {
	w, _, rec, clock := failedBMMove(t, bmTestPlan())
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	if s, _ := w.bm.server("bm-1"); s == nil || s.status != "stopped" {
		t.Fatalf("server %+v, want stopped", s)
	}
	if w.index("DeleteBareMetal") >= 0 {
		t.Fatalf("the server was deleted: %v", w.calls)
	}
	mustBefore(t, w.world, "StopBareMetal", "DeleteInstance:worker")
	if rec.Outcome.Status != store.StatusFellBack || rec.BareMetal == nil {
		t.Fatalf("outcome %+v record %+v", rec.Outcome, rec.BareMetal)
	}
	if want := clock.Add(2 * time.Hour); !rec.BareMetal.DeleteAt.Equal(want) || !rec.BareMetal.FailedAt.Equal(*clock) {
		t.Fatalf("failed %v delete at %v, want %v", rec.BareMetal.FailedAt, rec.BareMetal.DeleteAt, want)
	}
	kept := map[string]int{}
	for _, en := range rec.Ledger.Entries {
		if en.State == store.EntryKept {
			kept[en.Type]++
		}
	}
	// the server and the target's reserved address stay; the worker's address, the worker and the key are tidied
	if kept[store.LedgerBareMetalServer] != 1 || kept["reserved-ip"] != 1 || len(kept) != 2 {
		t.Fatalf("kept entries %v in %+v", kept, rec.Ledger.Entries)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind %v (the reserved address is bound to the kept server)", left)
	}
}

func TestBareMetalFailedConfirmUsesThePlansKeepFailedHours(t *testing.T) {
	p := bmTestPlan()
	h := 5
	p.Target.BareMetal.KeepFailedHours = &h
	_, _, rec, clock := failedBMMove(t, p)
	if want := clock.Add(5 * time.Hour); !rec.BareMetal.DeleteAt.Equal(want) {
		t.Fatalf("delete at %v, want %v", rec.BareMetal.DeleteAt, want)
	}
}

func TestBareMetalFailedConfirmWithNoKeepTimeDeletesAtOnce(t *testing.T) {
	p := bmTestPlan()
	h := 0
	p.Target.BareMetal.KeepFailedHours = &h
	w, _, rec, _ := failedBMMove(t, p)
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if rec.BareMetal != nil && !rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("deadline %v", rec.BareMetal.DeleteAt)
	}
}

// A server that cannot be stopped is not kept: with the source restarted it could run beside it.
func TestBareMetalFailedConfirmDeletesAServerItCannotStop(t *testing.T) {
	w, e := newBMWorld(t)
	w.probeErr = help.Errorf("target-not-answering", "x", "y", "z")
	w.fail["StopBareMetal"] = help.Errorf("bm-not-available")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil {
		t.Fatal("no error")
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "stop") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

// The deadline is in the record, so a new control process sees it: not due before the time, due at it.
func TestKeptServerIsDueAtItsTimeAfterARestart(t *testing.T) {
	w, e, rec, clock := failedBMMove(t, bmTestPlan())
	e2 := New(e.d) // v2vd restarted: a new engine on the same store
	loaded, err := e2.d.Store.LoadRecord(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if KeptDue(loaded, clock.Add(119*time.Minute)) {
		t.Fatal("due too early")
	}
	if !KeptDue(loaded, clock.Add(2*time.Hour)) || !KeptDue(loaded, clock.Add(30*time.Hour)) {
		t.Fatal("not due at or after the deadline")
	}
	if err := e2.Release(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind %v", left)
	}
	done, _ := e2.d.Store.LoadRecord(rec.ID)
	if !done.BareMetal.DeleteAt.IsZero() || done.BareMetal.Deleted.IsZero() || KeptDue(done, clock.Add(48*time.Hour)) {
		t.Fatalf("record after release %+v", done.BareMetal)
	}
}

// A server whose confirm passed, a running move and an ordinary move are never due.
func TestKeptDueNeverNamesAServerThatPassedItsConfirm(t *testing.T) {
	w, e := newBMWorld(t)
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	_ = w
	far := time.Now().Add(1000 * time.Hour)
	if KeptDue(rec, far) {
		t.Fatal("a succeeded move is due")
	}
	// even a record carrying a stale deadline: the confirm passed, so the server is the move's result
	rec.BareMetal.DeleteAt = time.Now().Add(-time.Hour)
	if KeptDue(rec, far) {
		t.Fatal("a move whose confirm passed is due")
	}
}

func TestKeepFailedExtendsTheDeadlineUpToTwentyFourHoursFromTheFailure(t *testing.T) {
	_, e, rec, clock := failedBMMove(t, bmTestPlan())
	*clock = clock.Add(time.Hour)
	out, err := e.KeepFailed(context.Background(), rec.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := clock.Add(10 * time.Hour); !out.BareMetal.DeleteAt.Equal(want) {
		t.Fatalf("delete at %v, want %v", out.BareMetal.DeleteAt, want)
	}
	loaded, _ := e.d.Store.LoadRecord(rec.ID)
	if !loaded.BareMetal.DeleteAt.Equal(out.BareMetal.DeleteAt) {
		t.Fatal("the new deadline is not saved")
	}
	// 1 hour in, 23 hours is the most that stays within 24 hours of the failure
	if _, err := e.KeepFailed(context.Background(), rec.ID, 24); help.CodeOf(err) != "bm-keep-limit" {
		t.Fatalf("24 hours from now: %v", err)
	}
	if _, err := e.KeepFailed(context.Background(), rec.ID, 23); err != nil {
		t.Fatalf("23 hours from now: %v", err)
	}
	if _, err := e.KeepFailed(context.Background(), rec.ID, 0); help.CodeOf(err) != "bm-keep-limit" {
		t.Fatalf("0 hours: %v", err)
	}
}

func TestKeepFailedRefusesAMoveWithNoKeptServer(t *testing.T) {
	w, e := newBMWorld(t)
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	_ = w
	if _, err := e.KeepFailed(context.Background(), rec.ID, 3); help.CodeOf(err) != "bm-keep-not-kept" {
		t.Fatalf("%v", err)
	}
}

// A failure at the restart step may have booted the guest, so that server is stopped and kept too.
func TestBareMetalFailedRestartKeepsTheServerStopped(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["RestartBareMetal"] = help.Errorf("bm-not-available")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if s, _ := w.bm.server("bm-1"); s == nil || s.status != "stopped" || rec.BareMetal.DeleteAt.IsZero() {
		t.Fatalf("server %+v record %+v", s, rec.BareMetal)
	}
}
