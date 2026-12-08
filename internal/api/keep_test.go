package api

import (
	"context"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// KeepFailed is what the engine of a bare metal move offers; the fake answers as it does for a move with nothing kept.
func (f *fakeMover) KeepFailed(_ context.Context, id string, hours int) (store.Record, error) {
	if hours == 99 {
		return store.Record{}, help.Errorf("bm-keep-limit", id, "5")
	}
	f.keptHours = hours
	until := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	rec, err := f.st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	rec.BareMetal = &store.BareMetalRecord{DeleteAt: until}
	return rec, f.st.SaveRecord(rec)
}

func TestKeepMoveExtendsTheKeptServerAndAnswersTheRecord(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "k1", false)
	rec := post(e.h, "/moves/k1/keep", `{"hours":3}`)
	if rec.Code != 200 || e.fm.keptHours != 3 {
		t.Fatalf("status %d, hours %d: %s", rec.Code, e.fm.keptHours, rec.Body)
	}
	if got := decode[map[string]any](t, rec); got["bareMetal"] == nil {
		t.Fatalf("the answer has no bare metal part: %s", rec.Body)
	}
}

func TestKeepMoveRefusalsKeepTheirCodes(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "k1", false)
	if rec := post(e.h, "/moves/k1/keep", `{"hours":99}`); rec.Code != 422 || decodeError(t, rec).Code != "bm-keep-limit" {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if rec := post(e.h, "/moves/k1/keep", `{"hours":"x"}`); rec.Code != 400 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if rec := post(e.h, "/moves/nope/keep", `{"hours":2}`); rec.Code != 404 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
