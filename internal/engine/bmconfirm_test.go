package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func savedBMConsole(t *testing.T, w *bmWorld, id string) (string, error) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.st.Dir(), "moves", id, store.ConsoleFile))
	return string(b), err
}

func hasNote(rec store.Record, code string) bool {
	for _, n := range rec.Notes {
		if strings.Contains(n, code) {
			return true
		}
	}
	return false
}

// A server that answers SSH passes; the console is saved even though nothing failed, and the record says that the
// login prompt and the ionic load were seen (D130).
func TestBareMetalConfirmSavesTheConsoleOnSuccessAndRecordsWhatItSaw(t *testing.T) {
	w, e := newBMWorld(t)
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	saved, rerr := savedBMConsole(t, w, rec.ID)
	if rerr != nil || !strings.Contains(saved, "login:") {
		t.Fatalf("console not saved on success: %v %q", rerr, saved)
	}
	if rec.BareMetal == nil || !rec.BareMetal.PromptSeen || !rec.BareMetal.DriverLoadSeen {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	if hasNote(rec, "serial console") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

// A server that answers but showed no prompt passes with a note, and the record says no prompt was seen.
func TestBareMetalConfirmPassesWithANoteWhenTheConsoleShowedNoPrompt(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOut = "system> console 1\n"
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if !hasNote(rec, "no login prompt") || rec.BareMetal.PromptSeen || rec.BareMetal.DriverLoadSeen {
		t.Fatalf("notes %v record %+v", rec.Notes, rec.BareMetal)
	}
	if _, rerr := savedBMConsole(t, w, rec.ID); rerr != nil {
		t.Fatalf("console not saved: %v", rerr)
	}
}

// A prompt that prints a moment after SSH answers is still seen, within the bounded wait.
func TestBareMetalConfirmWaitsBrieflyForALatePrompt(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOut = "system> console 1\n"
	w.consoleLater, w.consoleLaterAfter = "app01 login: ", 2
	e.d.Timeouts.Console = time.Second
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || !rec.BareMetal.PromptSeen || hasNote(rec, "no login prompt") {
		t.Fatalf("err %v notes %v record %+v", err, rec.Notes, rec.BareMetal)
	}
}

// The wait for a prompt is bounded by the console time limit, so a console that never shows one cannot hold the move.
func TestBareMetalConfirmWaitForAPromptIsBounded(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOut = "system> console 1\n"
	e.d.Timeouts.Console = 30 * time.Millisecond
	e.d.Timeouts.Poll = 5 * time.Millisecond
	start := time.Now()
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || !hasNote(rec, "no login prompt") {
		t.Fatalf("err %v notes %v", err, rec.Notes)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the move took %v", time.Since(start))
	}
}

// A console that cannot be opened is a note, not a failure: SSH decides, and nothing is saved.
func TestBareMetalConfirmPassesWhenTheConsoleCannotBeOpened(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOpenErr = errors.New("console in use")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if !hasNote(rec, "note-bm-console-not-opened") && !hasNote(rec, "could not be opened") {
		t.Fatalf("notes %v", rec.Notes)
	}
	if hasNote(rec, "no login prompt") {
		t.Fatalf("a console that was never open must not claim it showed no prompt: %v", rec.Notes)
	}
	if _, rerr := savedBMConsole(t, w, rec.ID); !os.IsNotExist(rerr) {
		t.Fatalf("a console file exists: %v", rerr)
	}
}

// The saved console has the secret filter applied, on success as on failure.
func TestBareMetalSavedConsoleIsFiltered(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOut = "app01 login: key s3cr3t"
	e.d.Redact = func(s string) string { return strings.ReplaceAll(s, "s3cr3t", "****") }
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := savedBMConsole(t, w, rec.ID)
	if strings.Contains(saved, "s3cr3t") || !strings.Contains(saved, "key ****") {
		t.Fatalf("saved %q", saved)
	}
}

// A failed confirm records what the console showed as well.
func TestBareMetalFailedConfirmRecordsWhatTheConsoleSaw(t *testing.T) {
	w, e := newBMWorld(t)
	w.consoleOut = "system> console 1\n[ 4.1] ionic probe\nGRUB\n"
	w.probeErr = errors.New("connection refused")
	rec, _ := e.Move(context.Background(), bmTestPlan(), Options{})
	if rec.Outcome.ErrorCode != "target-not-answering" || rec.BareMetal == nil || rec.BareMetal.PromptSeen || !rec.BareMetal.DriverLoadSeen {
		t.Fatalf("outcome %+v record %+v", rec.Outcome, rec.BareMetal)
	}
	if hasNote(rec, "no login prompt") {
		t.Fatalf("a failed confirm needs no prompt note: %v", rec.Notes)
	}
}
