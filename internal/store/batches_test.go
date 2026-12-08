package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

func TestSavedBatchesRoundTripAndListNewestFirst(t *testing.T) {
	dir := t.TempDir()
	st := NewFileStore(dir)
	t0 := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	a := SavedBatch{ID: "b1", Created: t0, StartedBy: "neil", Entries: []BatchEntry{
		{Index: 1, Wave: 1, Mode: plan.ModeCold, Plan: plan.Plan{Version: 1, VM: plan.Source{Name: "db01"}}, State: BatchWaiting},
		{Index: 2, Wave: 2, Mode: plan.ModeWarm, MoveID: "m7", State: BatchStarted}}}
	b := SavedBatch{ID: "b2", Created: t0.Add(time.Hour)}
	for _, sb := range []SavedBatch{a, b} {
		if err := st.SaveBatch(sb); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.LoadBatch("b1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "b1" || got.StartedBy != "neil" || len(got.Entries) != 2 || got.Entries[0].Plan.VM.Name != "db01" ||
		got.Entries[1].MoveID != "m7" || got.Entries[1].State != BatchStarted || !got.Created.Equal(t0) {
		t.Fatalf("loaded %+v", got)
	}
	list, err := st.ListBatches()
	if err != nil || len(list) != 2 || list[0].ID != "b2" {
		t.Fatalf("list %+v (%v)", list, err)
	}
	info, err := os.Stat(filepath.Join(dir, "batches", "b1.yaml"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file %v (%v)", info, err)
	}
}

func TestLoadBatchRefusesMissingAndBadIDs(t *testing.T) {
	st := NewFileStore(t.TempDir())
	if _, err := st.LoadBatch("nope"); err == nil {
		t.Fatal("a missing batch loaded")
	}
	if err := st.SaveBatch(SavedBatch{ID: "../x"}); err == nil {
		t.Fatal("a bad id was saved")
	}
	if list, err := st.ListBatches(); err != nil || len(list) != 0 {
		t.Fatalf("empty list %v (%v)", list, err)
	}
}
