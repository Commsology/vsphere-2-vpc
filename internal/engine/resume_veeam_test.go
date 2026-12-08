package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// veeamRecordStopped runs the restore steps of a Veeam move in id up to and including the step named last, saves the
// record as the control side left it, and returns the run so a test can shape the record further.
func veeamRecordStopped(t *testing.T, id, last string) (*veeamWorld, *Engine, *run) {
	t.Helper()
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	r := newRun(e, context.Background(), Options{}, id)
	r.kind, r.sd = plan.SourceVeeam, restoreSteps
	r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	for _, s := range r.stepList() {
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			t.Fatalf("step %s: %v", s.name, err)
		}
		if s.name == last {
			return w, e, r
		}
	}
	t.Fatalf("no step %s", last)
	return nil, nil, nil
}

// failStep records the step named as failed, as the live run would on an error in it.
func failStep(t *testing.T, r *run, name string) {
	t.Helper()
	if err := r.step(name, func() error { return errors.New("it failed") }); err == nil {
		t.Fatal("setup: the step must fail")
	}
}

func setStep(r *run, name string) {
	r.mu.Lock()
	r.rec.Step = name
	r.mu.Unlock()
	r.save()
}

func requestCancel(t *testing.T, w *veeamWorld, id string) {
	t.Helper()
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
}

// serverKept checks that the move's new server, its boot volume and its reserved address are all still there.
func serverKept(t *testing.T, w *veeamWorld, rec store.Record, id string) {
	t.Helper()
	if w.vpc.target() == nil || w.vpc.byName("v2v-t-"+id+"-boot") == nil {
		t.Fatalf("the server and its volumes must stay: %v", w.calls)
	}
	if w.vpc.reservedIPs() == nil {
		t.Fatal("the reserved address stays with the server")
	}
	if rec.Outcome.TargetInstanceID == "" {
		t.Fatalf("the record must still name the server: %+v", rec.Outcome)
	}
}

// nothingLeft checks that the move left nothing for an operator to remove by hand.
func nothingLeft(t *testing.T, w *veeamWorld, rec store.Record) {
	t.Helper()
	if w.vbr.openMounts() != 0 {
		t.Fatalf("publish still open: %v", w.calls)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 || w.vpc.target() != nil || w.vpc.reservedIPs() != nil {
		t.Fatalf("left behind: %v target %v ips %v", lo, w.vpc.target(), w.vpc.reservedIPs())
	}
	if rec.Outcome.TargetInstanceID != "" || rec.Outcome.TargetIP != "" {
		t.Fatalf("the record names a server that was removed: %+v", rec.Outcome)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("ledger entry not removed: %+v", en)
		}
	}
}

// C1: a restart with a cancel pending, in the finish step after confirm passed, keeps the server and finishes the move.
func TestResumeWithCancelAfterConfirmPassedKeepsTheServer(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "vc1", stepConfirm)
	setStep(r, stepFinish)
	requestCancel(t, w, "vc1")
	rec, err := e.Resume(context.Background(), "vc1", Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusSucceeded || rec.Outcome.ErrorCode != "" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	serverKept(t, w, rec, "vc1")
	if w.vbr.openMounts() != 0 {
		t.Fatalf("publish still open: %v", w.calls)
	}
	noVSphereCalls(t, w.world)
}

// I1: a restart after step 10 ended but before step 11 started keeps the server: confirm passed by the step record.
func TestResumeBetweenConfirmAndFinishKeepsTheServer(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "restart"
		if cancel {
			name = "restart with cancel"
		}
		t.Run(name, func(t *testing.T) {
			w, e, _ := veeamRecordStopped(t, "vi1", stepConfirm)
			if cancel {
				requestCancel(t, w, "vi1")
			}
			rec, err := e.Resume(context.Background(), "vi1", Options{})
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			if rec.Outcome.Status != store.StatusSucceeded || rec.Outcome.ErrorCode != "" || rec.Outcome.FailedStep != "" {
				t.Fatalf("outcome %+v", rec.Outcome)
			}
			serverKept(t, w, rec, "vi1")
		})
	}
}

// A finish step that failed and saved its error, then the process died before the outcome was saved: confirm passed,
// so the working server stays and the move ends failed in its finish step, as the live run would have ended it.
func TestResumeAfterAFailedFinishKeepsTheServer(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "vf2", stepConfirm)
	failStep(t, r, stepFinish)
	rec, err := e.Resume(context.Background(), "vf2", Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != stepFinish || rec.Outcome.ErrorCode == "veeam-move-interrupted" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	serverKept(t, w, rec, "vf2")
}

// A cancel pending on a move stopped in 9-vsi, before confirm, removes everything the move made.
func TestResumeWithCancelBeforeConfirmRemovesEverything(t *testing.T) {
	w, e, _ := veeamRecordStopped(t, "vc2", stepVSI)
	requestCancel(t, w, "vc2")
	rec, err := e.Resume(context.Background(), "vc2", Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	nothingLeft(t, w, rec)
	noVSphereCalls(t, w.world)
}

// The parked test: an interrupted finish step on a record whose FailedStep is already set.
func TestResumeOfAnInterruptedFinishWithAFailedStep(t *testing.T) {
	t.Run("confirm failed keeps the stopped server for release", func(t *testing.T) {
		w, e, r := veeamRecordStopped(t, "vp1", stepVSI)
		failStep(t, r, stepConfirm)
		r.stopTarget(r.rec.Plan)
		setStep(r, stepFinish)
		rec, err := e.Resume(context.Background(), "vp1", Options{})
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != stepConfirm {
			t.Fatalf("outcome %+v", rec.Outcome)
		}
		serverKept(t, w, rec, "vp1")
		if err := e.Release(context.Background(), "vp1"); err != nil {
			t.Fatalf("release: %v", err)
		}
		if w.vpc.target() != nil || len(w.vpc.leftovers()) != 0 || w.vpc.reservedIPs() != nil {
			t.Fatalf("release left: %v", w.vpc.leftovers())
		}
	})
	t.Run("confirm failed with a cancel pending removes everything", func(t *testing.T) {
		w, e, r := veeamRecordStopped(t, "vp2", stepVSI)
		failStep(t, r, stepConfirm)
		r.stopTarget(r.rec.Plan)
		setStep(r, stepFinish)
		requestCancel(t, w, "vp2")
		rec, err := e.Resume(context.Background(), "vp2", Options{})
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
			t.Fatalf("outcome %+v", rec.Outcome)
		}
		nothingLeft(t, w, rec)
	})
	t.Run("failed earlier removes everything", func(t *testing.T) {
		w, e, r := veeamRecordStopped(t, "vp3", stepRAttach)
		failStep(t, r, stepCopyConvert)
		setStep(r, stepFinish)
		rec, err := e.Resume(context.Background(), "vp3", Options{})
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != stepCopyConvert {
			t.Fatalf("outcome %+v", rec.Outcome)
		}
		nothingLeft(t, w, rec)
	})
}

// A restart after 10-confirm saved its failure but before 11-finish started removes the server, so the record must not
// keep target-not-answering, which tells the operator the server is stopped and kept.
func TestResumeAfterConfirmFailedBeforeFinishSaysInterrupted(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "vi2", stepVSI)
	failStep(t, r, stepConfirm)
	rec, err := e.Resume(context.Background(), "vi2", Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "veeam-move-interrupted" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	nothingLeft(t, w, rec)
}

// A cancelled move whose tidy-up fails ends with the tidy-up error, not with "the move was cancelled", which would hide
// a resource left behind (#122).
func TestACancelledVeeamMoveWhoseTidyUpFailsShowsTheTidyUpError(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.wk.states = []worker.ConvertStatus{{}}
	w.wk.onStatus = func() { w.fail["DeleteKey"] = errors.New("vpc said no"); cancel() }
	rec, err := e.Move(ctx, p, Options{})
	if err == nil {
		t.Fatal("want an error")
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "tidy-failed" || !strings.Contains(rec.Outcome.Error, "vpc said no") {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

func TestAResumedCancelWhoseTidyUpFailsShowsTheTidyUpError(t *testing.T) {
	w, e, _ := veeamRecordStopped(t, "vc9", stepVSI)
	requestCancel(t, w, "vc9")
	w.fail["DeleteKey"] = errors.New("vpc said no")
	rec, err := e.Resume(context.Background(), "vc9", Options{})
	if err == nil {
		t.Fatal("the tidy-up failed, so the resume must say so")
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "tidy-failed" || !strings.Contains(rec.Outcome.Error, "vpc said no") {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

// A restart after 10-confirm failed, with a tidy-up that also fails, must not keep target-not-answering: that text tells
// the operator the server is stopped and kept, and this move is removing it (#122).
func TestResumeAfterConfirmFailedWhoseTidyUpAlsoFailsShowsTheTidyUpError(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "vi3", stepVSI)
	failStep(t, r, stepConfirm)
	w.fail["DeleteKey"] = errors.New("vpc said no")
	rec, err := e.Resume(context.Background(), "vi3", Options{})
	if err == nil {
		t.Fatal("the tidy-up failed, so the resume must say so")
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "tidy-failed" || !strings.Contains(rec.Outcome.Error, "vpc said no") {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}
