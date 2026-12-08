package store

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestRecordKeepsItsHookRunsAndOmitsThemWhenThereAreNone(t *testing.T) {
	s := NewFileStore(t.TempDir())
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	rec := Record{ID: "m1", Outcome: Outcome{Status: StatusRunning}}
	if err := s.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	p, _ := s.path("m1")
	if raw, _ := os.ReadFile(p); strings.Contains(string(raw), "hookRuns") {
		t.Fatalf("empty hook runs written: %s", raw)
	}
	rec.HookRuns = []HookRun{{Point: "afterAnswer", Name: "smoke", Start: t0, End: t0.Add(time.Second), ExitCode: 3, TimedOut: true}}
	if err := s.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadRecord("m1")
	if err != nil || len(got.HookRuns) != 1 || got.HookRuns[0] != rec.HookRuns[0] {
		t.Fatalf("%+v %v", got.HookRuns, err)
	}
}
