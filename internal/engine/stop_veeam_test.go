package engine

import (
	"context"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// stopDuringCopy starts a Veeam move and asks the control process to end (SIGTERM) while the worker converts.
func stopDuringCopy(t *testing.T) (*veeamWorld, *Engine, store.Record, error) {
	t.Helper()
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	w.wk.states = []worker.ConvertStatus{{}}
	w.wk.onStatus = func() { cancel(ErrTerminated) }
	rec, err := e.Move(ctx, p, Options{ID: "s1"})
	return w, e, rec, err
}

// A stop of v2vd during a Veeam move (SIGTERM) does not hold the stop for the whole tidy-up (#143, D50). It withdraws
// the VBR publish at once and leaves the record running, as a hard kill does; the next start of v2vd (or move resume)
// removes the rest and ends the move as veeam-move-interrupted.
func TestAStopDuringAVeeamMoveWithdrawsThePublishAndLeavesTheRestForTheNextStart(t *testing.T) {
	w, e, rec, err := stopDuringCopy(t)
	if help.CodeOf(err) != "veeam-move-left-for-restart" {
		t.Fatalf("err = %v", err)
	}
	if rec.Outcome.Status != store.StatusRunning || rec.Step != stepCopyConvert {
		t.Fatalf("the record must be left running in its step: %+v step %s", rec.Outcome, rec.Step)
	}
	if w.vbr.openMounts() != 0 {
		t.Fatalf("VBR still presents the restore point after the stop: %v", w.calls)
	}
	if len(w.vpc.leftovers()) == 0 {
		t.Fatal("the stop removed the worker and the volumes, which the next start is to do")
	}
	if n := w.count("DeleteInstance:worker"); n != 0 {
		t.Fatalf("the stop deleted the worker %d times", n)
	}
	saved, lerr := w.st.LoadRecord("s1")
	if lerr != nil || saved.Outcome.Status != store.StatusRunning {
		t.Fatalf("saved record %+v %v", saved.Outcome, lerr)
	}

	// the next start: v2vd resumes the record
	rec, err = e.Resume(context.Background(), "s1", Options{ID: "s1"})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "veeam-move-interrupted" || rec.Outcome.FailedStep != stepCopyConvert {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	nothingLeft(t, w, rec)
}

// A hard kill leaves the record as a stop does, and the next start ends it the same way, so both end as
// veeam-move-interrupted and the guide's text is true for either.
func TestAHardKillDuringAVeeamMoveEndsAsInterruptedAtTheNextStart(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "k1", stepCopyConvert)
	if w.vbr.openMounts() != 1 {
		t.Fatal("setup: the backup is presented")
	}
	rec, err := e.Resume(context.Background(), "k1", Options{ID: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	_ = r
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "veeam-move-interrupted" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	nothingLeft(t, w, rec)
}

// A cancel request wins over a stop: the operator asked for the cancel, so the move is cancelled and tidied now.
func TestAStopWithACancelRequestStillCancelsAVeeamMove(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	w.wk.states = []worker.ConvertStatus{{}}
	w.wk.onStatus = func() {
		if err := w.st.SetRequest("s2", "cancel"); err != nil {
			t.Error(err)
		}
		cancel(ErrTerminated)
	}
	rec, _ := e.Move(ctx, p, Options{ID: "s2"})
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	nothingLeft(t, w, rec)
}

// A VBR that does not answer the withdrawal does not hold the stop beyond the limit. The entry stays open, so the next
// start withdraws it.
func TestAStopDoesNotWaitLongerThanTheLimitForVBRToWithdrawThePublish(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	e.d.Timeouts.Withdraw = 50 * time.Millisecond
	w.vbr.unpublishHook = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	w.wk.states = []worker.ConvertStatus{{}}
	w.wk.onStatus = func() { cancel(ErrTerminated) }
	done := make(chan struct{})
	var rec store.Record
	var err error
	go func() { rec, err = e.Move(ctx, p, Options{ID: "s3"}); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop is held by a VBR that does not answer")
	}
	if rec.Outcome.Status != store.StatusRunning || help.CodeOf(err) != "veeam-move-left-for-restart" {
		t.Fatalf("outcome %+v err %v", rec.Outcome, err)
	}
	// the next start withdraws it
	w.vbr.unpublishHook = nil
	rec, err = e.Resume(context.Background(), "s3", Options{ID: "s3"})
	if err != nil || rec.Outcome.ErrorCode != "veeam-move-interrupted" {
		t.Fatalf("resume: %v %+v", err, rec.Outcome)
	}
	nothingLeft(t, w, rec)
}

// A stop after the new server passed its confirm step never removes it (D50): the move ends as it would have, or is
// finished by the next start.
func TestAStopAfterTheServerPassedConfirmKeepsTheServer(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	e.d.Probe = func(context.Context, string) error { cancel(ErrTerminated); return nil }
	rec, _ := e.Move(ctx, p, Options{ID: "s4"})
	if rec.Outcome.Status == store.StatusRunning {
		var err error
		if rec, err = e.Resume(context.Background(), "s4", Options{ID: "s4"}); err != nil {
			t.Fatal(err)
		}
	}
	if rec.Outcome.ErrorCode == "move-cancelled" || w.vpc.target() == nil {
		t.Fatalf("the new server was removed: %+v", rec.Outcome)
	}
}
