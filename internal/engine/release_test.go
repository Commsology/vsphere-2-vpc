package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func keptRecord(w *world, id, status string) store.Record {
	boot := w.vpc.addVol("v2v-t-"+id+"-boot", 30, false)
	data := w.vpc.addVol("v2v-t-"+id+"-data0", 10, false)
	return store.Record{ID: id, Plan: testPlan(), Outcome: store.Outcome{Status: status}, Ledger: store.Ledger{Entries: []store.Entry{
		{Type: "volume", Name: "v2v-t-" + id + "-boot", ID: boot.id, State: store.EntryKept},
		{Type: "volume", Name: "v2v-t-" + id + "-data0", ID: data.id, State: store.EntryKept},
	}}}
}

func TestReleaseDeletesKeptVolumesOfAFellBackMove(t *testing.T) {
	w, e := newWorld(t)
	if err := w.st.SaveRecord(keptRecord(w, "r9", store.StatusFellBack)); err != nil {
		t.Fatal(err)
	}
	if err := e.Release(context.Background(), "r9"); err != nil {
		t.Fatal(err)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	got, _ := w.st.LoadRecord("r9")
	for _, en := range got.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("not deleted: %+v", en)
		}
	}
}

func TestReleaseRefusesASucceededMoveAndLeavesItsServer(t *testing.T) {
	w, e := newWorld(t)
	if err := w.st.SaveRecord(keptRecord(w, "ok", store.StatusSucceeded)); err != nil {
		t.Fatal(err)
	}
	err := e.Release(context.Background(), "ok")
	if help.CodeOf(err) != "release-move-succeeded" {
		t.Fatalf("err %v", err)
	}
	if len(w.vpc.leftovers()) != 2 {
		t.Fatalf("nothing may be deleted: %v", w.vpc.leftovers())
	}
}

func TestReleaseRefusesARunningMove(t *testing.T) {
	w, e := newWorld(t)
	if err := w.st.SaveRecord(keptRecord(w, "run", store.StatusRunning)); err != nil {
		t.Fatal(err)
	}
	if err := e.Release(context.Background(), "run"); help.CodeOf(err) != "release-move-running" {
		t.Fatalf("err %v", err)
	}
}

func TestReleaseOfAMoveWithNothingKeptSaysSoAndSucceeds(t *testing.T) {
	w, e := newWorld(t)
	rec := keptRecord(w, "n", store.StatusFailed)
	rec.Ledger.Entries = nil
	_ = w.st.SaveRecord(rec)
	if err := e.Release(context.Background(), "n"); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRefusesAFailedMove(t *testing.T) {
	w, e := newWorld(t)
	if err := w.st.SaveRecord(keptRecord(w, "bad", store.StatusFailed)); err != nil {
		t.Fatal(err)
	}
	if err := e.Release(context.Background(), "bad"); help.CodeOf(err) != "release-move-not-fell-back" {
		t.Fatalf("err %v", err)
	}
	if len(w.vpc.leftovers()) != 2 {
		t.Fatalf("nothing may be deleted: %v", w.vpc.leftovers())
	}
}

// A move that falls back at step 10 stops the new server so it stops answering on the source's address, keeps it
// for diagnosis and says so; release still removes it (#63).
func TestFallBackAtStepTenStopsTheNewServerAndReleaseRemovesIt(t *testing.T) {
	w, e := newWorld(t)
	w.probeErr = context.DeadlineExceeded
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != stepConfirm {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StopInstance:target") != 1 || w.count("DeleteInstance:target") != 0 {
		t.Fatalf("the server is stopped, not deleted: %v", w.calls)
	}
	if !strings.Contains(strings.Join(rec.Notes, "|"), "stopped") {
		t.Fatalf("notes %v", rec.Notes)
	}
	if err := e.Release(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if w.count("DeleteInstance:target") != 1 {
		t.Fatalf("release removes the server: %v", w.calls)
	}
}

func TestAFailedStopIsOnlyAWarning(t *testing.T) {
	w, e := newWorld(t)
	w.probeErr = context.DeadlineExceeded
	w.fail["StopInstance:target"] = errors.New("vpc said no")
	rec, _ := e.Move(context.Background(), testPlan(), Options{})
	if rec.Outcome.Status != store.StatusFellBack || !strings.Contains(strings.Join(rec.Warnings, "|"), "vpc said no") {
		t.Fatalf("outcome %+v warnings %v", rec.Outcome, rec.Warnings)
	}
}

func TestAStepSevenFallBackHasNoServerToStop(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convErr = errors.New("conversion broke")
	_, _ = e.Move(context.Background(), testPlan(), Options{})
	if w.count("StopInstance") != 0 {
		t.Fatalf("no new server exists yet: %v", w.calls)
	}
}
