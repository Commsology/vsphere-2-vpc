package engine

import (
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// passedRecord is a record of a move of plan p, warm or not, whose steps ran up to its finish step with every one
// ended without an error: the confirm step passed.
func passedRecord(p plan.Plan, warm bool) store.Record {
	rec := store.Record{ID: "m1", Plan: p}
	if warm {
		rec.Warm = &store.Warm{}
	}
	sd := stepSetOf(rec)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for _, n := range sd.order {
		rec.Steps = append(rec.Steps, store.Step{Name: n, Start: at, End: at})
		rec.Step = n
	}
	rec.Steps[len(rec.Steps)-1].End = time.Time{}
	return rec
}

func everyStepSet() map[string]store.Record {
	return map[string]store.Record{
		"cold virtual server": passedRecord(testPlan(), false),
		"warm virtual server": passedRecord(warmPlan(), true),
		"cold bare metal":     passedRecord(bmTestPlan(), false),
		"warm bare metal":     passedRecord(bmWarmPlan(), true),
	}
}

// Whether a move's confirm step passed is read from the move's own step set, so every kind of move is covered.
func TestConfirmPassedIsReadFromTheMovesOwnSteps(t *testing.T) {
	for name, rec := range everyStepSet() {
		t.Run(name, func(t *testing.T) {
			if !confirmPassed(rec) {
				t.Fatalf("a move in its finish step after its confirm passed: steps %v", stepNames(rec))
			}
			sd := stepSetOf(rec)
			failed := rec
			failed.Outcome.FailedStep = sd.finish
			if !confirmPassed(failed) {
				t.Fatal("a finish step that failed after the confirm passed")
			}
			// a confirm step that failed did not pass
			bad := rec
			bad.Steps = append([]store.Step(nil), rec.Steps...)
			ci := sd.index(sd.confirm)
			bad.Steps[ci].Err = "no answer"
			bad.Steps = bad.Steps[:ci+1]
			bad.Outcome.FailedStep = sd.confirm
			if confirmPassed(bad) {
				t.Fatal("a failed confirm step passed")
			}
			// a move that never reached its confirm step did not pass it
			early := rec
			early.Steps = rec.Steps[:ci]
			if confirmPassed(early) {
				t.Fatal("a move before its confirm step passed it")
			}
		})
	}
}

// A server whose confirm passed is never due for deletion as a kept failed server, whatever kind of move made it.
func TestKeptDueNeverNamesAPassedServerOfAnyMove(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for name, rec := range everyStepSet() {
		t.Run(name, func(t *testing.T) {
			rec.Outcome = store.Outcome{Status: store.StatusFellBack, FailedStep: stepSetOf(rec).finish}
			rec.BareMetal = &store.BareMetalRecord{DeleteAt: now.Add(-time.Hour)}
			if KeptDue(rec, now) {
				t.Fatal("a server that passed its confirm is due for deletion")
			}
		})
	}
}
