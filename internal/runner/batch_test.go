package runner

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func chk(wave int, p plan.Plan) batch.Checked {
	return batch.Checked{Entry: batch.Entry{VM: p.VM.Name, Wave: wave, Mode: p.Mode}, Plan: p}
}

func cold(name string) plan.Plan { return testPlan(name, "vm-"+name, "", 1) }

func warm(name string) plan.Plan {
	p := cold(name)
	p.Mode = plan.ModeWarm
	return p
}

// expectNoStart fails when a move starts within a short time.
func expectNoStart(t *testing.T, fm *fakeMover) {
	t.Helper()
	select {
	case id := <-fm.started:
		t.Fatalf("move %s started, want none", id)
	case <-time.After(150 * time.Millisecond):
	}
}

func entryState(t *testing.T, r *Runner, batchID string, index int) EntryView {
	t.Helper()
	v, err := r.Batch(batchID)
	if err != nil {
		t.Fatal(err)
	}
	return v.Entries[index-1]
}

func waitEntry(t *testing.T, r *Runner, batchID string, index int, state string) EntryView {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if e := entryState(t, r, batchID, index); e.State == state {
			return e
		} else if time.Now().After(deadline) {
			t.Fatalf("entry %d: want state %s, have %+v", index, state, e)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitRequest(t *testing.T, st *store.FileStore, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if ok, _ := st.Request(id, "switchover"); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no switchover request for %s", id)
		}
		time.Sleep(time.Millisecond)
	}
}

func noRequest(t *testing.T, st *store.FileStore, id string) {
	t.Helper()
	if ok, _ := st.Request(id, "switchover"); ok {
		t.Fatalf("switchover requested for %s too early", id)
	}
}

func TestBatchEntriesOverTheLimitWaitAndStartAsMovesEnd(t *testing.T) {
	h := setup(t, 2)
	id, err := h.r.StartBatch([]batch.Checked{chk(1, cold("a")), chk(1, cold("b")), chk(1, cold("c"))}, "neil")
	if err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1", "m2")
	expectNoStart(t, h.fm)
	if e := entryState(t, h.r, id, 3); e.State != store.BatchWaiting || e.MoveID != "" {
		t.Fatalf("entry 3 = %+v", e)
	}
	h.fm.release("m1")
	expectStarted(t, h.fm, "m3")
	e := waitEntry(t, h.r, id, 3, store.BatchStarted)
	if e.MoveID != "m3" || e.VM != "vm-c" || e.Wave != 1 || e.Mode != plan.ModeCold {
		t.Fatalf("entry 3 = %+v", e)
	}
	saved, err := h.st.LoadBatch(id)
	if err != nil || saved.StartedBy != "neil" || saved.Entries[2].MoveID != "m3" {
		t.Fatalf("saved %+v (%v)", saved, err)
	}
	if rec, _ := h.st.LoadRecord("m3"); rec.StartedBy != "neil" {
		t.Fatalf("move started by %q", rec.StartedBy)
	}
}

func TestBatchWaveTwoColdStartsOnlyAfterWaveOneEndedEvenIfAMoveFailed(t *testing.T) {
	h := setup(t, 10)
	id, err := h.r.StartBatch([]batch.Checked{chk(1, cold("a")), chk(1, cold("b")), chk(2, cold("c"))}, "")
	if err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1", "m2")
	h.fm.release("m2")
	waitStatus(t, h.st, "m2", store.StatusSucceeded)
	expectNoStart(t, h.fm)
	if _, err := h.r.Cancel(context.Background(), "m1"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, h.st, "m1", store.StatusFailed)
	expectStarted(t, h.fm, "m3")
	v, _ := h.r.Batch(id)
	if v.Entries[0].Status != store.StatusFailed || v.Entries[1].Status != store.StatusSucceeded {
		t.Fatalf("view %+v", v.Entries)
	}
}

func TestBatchWarmMovesOfEveryWaveCopyAtOnceAndSwitchOverWaveByWave(t *testing.T) {
	h := setup(t, 10)
	id, err := h.r.StartBatch([]batch.Checked{chk(1, warm("a")), chk(2, warm("b")), chk(2, cold("c"))}, "")
	if err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1", "m2")
	expectNoStart(t, h.fm) // the cold move of wave 2 waits for wave 1
	if err := h.r.SwitchoverBatch(id); err != nil {
		t.Fatal(err)
	}
	waitRequest(t, h.st, "m1")
	time.Sleep(100 * time.Millisecond)
	noRequest(t, h.st, "m2")
	h.fm.release("m1")
	waitRequest(t, h.st, "m2")
	expectStarted(t, h.fm, "m3")
}

func TestBatchSwitchoverNeedsAWarmEntry(t *testing.T) {
	h := setup(t, 10)
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, cold("a"))}, "")
	if err := h.r.SwitchoverBatch(id); help.CodeOf(err) != "batch-no-warm-moves" {
		t.Fatalf("err %v", err)
	}
	if err := h.r.SwitchoverBatch("nope"); help.CodeOf(err) != "batch-not-found" {
		t.Fatalf("err %v", err)
	}
}

func TestASingleMovesSwitchoverStillWorksInsideABatch(t *testing.T) {
	h := setup(t, 10)
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, warm("a")), chk(1, warm("b"))}, "")
	expectStarted(t, h.fm, "m1", "m2")
	if _, err := moves.Switchover(h.st, "m2"); err != nil {
		t.Fatal(err)
	}
	waitRequest(t, h.st, "m2")
	noRequest(t, h.st, "m1")
	waitEntry(t, h.r, id, 2, store.BatchStarted)
}

func TestCancelBatchStopsRunningMovesAndStartsNoMore(t *testing.T) {
	h := setup(t, 1)
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, cold("a")), chk(1, cold("b")), chk(2, cold("c"))}, "")
	expectStarted(t, h.fm, "m1")
	if err := h.r.CancelBatch(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, h.st, "m1", store.StatusFailed)
	waitEnded(t, h.r, "m1")
	expectNoStart(t, h.fm)
	v, _ := h.r.Batch(id)
	if v.Entries[0].State != store.BatchStarted || v.Entries[1].State != store.BatchCancelled || v.Entries[2].State != store.BatchCancelled || !v.Cancelled || !v.Finished {
		t.Fatalf("view %+v", v)
	}
}

func TestBatchEntryRefusedForAnotherReasonThanRoomFailsAndTheBatchContinues(t *testing.T) {
	h := setup(t, 10)
	if _, err := h.r.Start(plan.ModeCold, cold("a"), ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, cold("a")), chk(1, cold("b"))}, "")
	expectStarted(t, h.fm, "m2")
	e := waitEntry(t, h.r, id, 1, store.BatchFailed)
	if e.MoveID != "" || e.Reason == "" {
		t.Fatalf("entry %+v", e)
	}
	waitEntry(t, h.r, id, 2, store.BatchStarted)
}

func TestBatchesListNewestFirstAndAnUnknownBatchIsNotFound(t *testing.T) {
	h := setup(t, 10)
	a, _ := h.r.StartBatch([]batch.Checked{chk(1, cold("a"))}, "")
	time.Sleep(5 * time.Millisecond)
	b, _ := h.r.StartBatch([]batch.Checked{chk(1, cold("b"))}, "")
	vs, err := h.r.Batches()
	if err != nil || len(vs) != 2 || vs[0].ID != b || vs[1].ID != a {
		t.Fatalf("batches %+v (%v)", vs, err)
	}
	if _, err := h.r.Batch("nope"); help.CodeOf(err) != "batch-not-found" {
		t.Fatalf("err %v", err)
	}
	if _, err := h.r.StartBatch(nil, ""); help.CodeOf(err) != "batch-invalid" {
		t.Fatalf("empty batch: %v", err)
	}
}

func TestRestartResumesRunningMovesAndStartsWaitingEntriesLater(t *testing.T) {
	h := setup(t, 1)
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, warm("a")), chk(1, warm("b")), chk(2, cold("c"))}, "neil")
	expectStarted(t, h.fm, "m1")
	h.r.Terminate()
	h.r.Wait()
	if rec, _ := h.st.LoadRecord("m1"); rec.Outcome.Status != store.StatusRunning {
		t.Fatalf("m1 = %+v", rec.Outcome)
	}
	n := 0
	r2 := New(context.Background(), Config{Moves: h.deps, DataDir: h.dir, Limit: 1,
		NewID: func() string { n++; return fmt.Sprintf("r%d", n) }})
	t.Cleanup(func() { r2.Terminate(); r2.Wait() })
	if att := r2.ResumeAll(); len(att) != 0 {
		t.Fatalf("attention %+v", att)
	}
	expectStarted(t, h.fm, "m1")
	expectNoStart(t, h.fm)
	if e := entryState(t, r2, id, 2); e.State != store.BatchWaiting {
		t.Fatalf("entry 2 %+v", e)
	}
	h.fm.release("m1")
	expectStarted(t, h.fm, "r1")
	if e := waitEntry(t, r2, id, 2, store.BatchStarted); e.MoveID != "r1" {
		t.Fatalf("entry 2 %+v", e)
	}
	h.fm.release("r1")
	expectStarted(t, h.fm, "r2")
}

func TestTerminateWithWaitingBatchEntriesLeavesNoGoroutine(t *testing.T) {
	h := setup(t, 1)
	id, _ := h.r.StartBatch([]batch.Checked{chk(1, warm("a")), chk(1, warm("b"))}, "")
	expectStarted(t, h.fm, "m1")
	h.r.Terminate()
	done := make(chan struct{})
	go func() { h.r.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not return after Terminate")
	}
	expectNoStart(t, h.fm)
	if e := entryState(t, h.r, id, 2); e.State != store.BatchWaiting {
		t.Fatalf("entry 2 %+v", e)
	}
}
