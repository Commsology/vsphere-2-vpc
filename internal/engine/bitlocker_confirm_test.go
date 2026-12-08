package engine

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// blKey is a 48-digit recovery key as the key folder holds it, with hyphens.
const blKey = "111111-222222-333333-444444-555555-666666-777777-888888"

var blDigits = strings.ReplaceAll(blKey, "-", "")

func bitlockerPlan(mode string) plan.Plan {
	p := windowsPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "file:bitlocker-key", Kind: "bitlocker"}}
	p.Guest.BitLockerAfterMove = mode
	return p
}

func bitlockerWorld(t *testing.T) (*world, *Engine, *keyReads) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	w.probeClock = newClock()
	return w, e, withKeys(e, worker.KeyFile{Device: "all", Value: blKey})
}

// #314: after the new server starts, the confirm step types the recovery key at the VNC console, with the key read at
// that moment, and then waits for Windows to answer.
func TestConfirmTypesTheRecoveryKeyBeforeItWaitsForWindows(t *testing.T) {
	for _, mode := range []string{"", "keep", "suspend"} {
		w, e, _ := bitlockerWorld(t)
		w.answerAfterTypes = 1
		rec := moveOK(t, w, e, bitlockerPlan(mode))
		if len(w.vpc.typed) != 1 {
			t.Fatalf("%q: typed %v", mode, w.vpc.typed)
		}
		id, text, _ := strings.Cut(w.vpc.typed[0], "|")
		if text != blDigits {
			t.Errorf("%q: typed %q, want the 48 digits", mode, text)
		}
		if id == "" || id != w.vpc.target().id {
			t.Errorf("%q: typed at %q, not at the new server", mode, id)
		}
		// the first probe finds a server that does not answer (nothing is typed at one that does); typing follows, and the
		// probe that succeeds comes after it
		if last := lastIndexPrefix(w.calls, "Probe:"); last < w.index("TypeAtVNC") {
			t.Errorf("%q: the answering probe came before the typing: %v", mode, w.calls)
		}
		if rec.Outcome.Status != "succeeded" {
			t.Errorf("%q: outcome %+v", mode, rec.Outcome)
		}
		wantFix := mode
		if wantFix == "" {
			wantFix = "keep"
		}
		if w.worker.fixWinBitLocker != wantFix {
			t.Errorf("%q: the Windows fix got %q", mode, w.worker.fixWinBitLocker)
		}
	}
}

func TestConfirmReadsTheKeyAtTheTime(t *testing.T) {
	w, e, k := bitlockerWorld(t)
	w.answerAfterTypes = 1
	moveOK(t, w, e, bitlockerPlan("keep"))
	if k.n != 2 {
		t.Fatalf("the key is read at move start and again when it is typed, not %d times", k.n)
	}
}

func TestSuspendAndKeepSayWhatHappensNext(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.answerAfterTypes = 1
	rec := moveOK(t, w, e, bitlockerPlan("suspend"))
	notes := strings.Join(rec.Notes, "|")
	if !strings.Contains(notes, "activate.log") || !strings.Contains(notes, "suspend") {
		t.Errorf("notes: %s", notes)
	}
	w, e, _ = bitlockerWorld(t)
	w.answerAfterTypes = 1
	rec = moveOK(t, w, e, bitlockerPlan("keep"))
	notes = strings.Join(rec.Notes, "|")
	if !strings.Contains(notes, "every start") {
		t.Errorf("notes: %s", notes)
	}
}

func TestNothingIsTypedForAServerThatAlreadyAnswers(t *testing.T) {
	w, e, _ := bitlockerWorld(t) // no answerAfterTypes: the probe answers at once
	moveOK(t, w, e, bitlockerPlan("keep"))
	if len(w.vpc.typed) != 0 {
		t.Fatalf("typed into a server that was already up: %v", w.vpc.typed)
	}
}

func TestNothingIsTypedWithoutAWindowsBitLockerKey(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	moveOK(t, w, e, windowsPlan())
	p := bitlockerPlan("keep")
	p.Guest.DiskKeys[0].Kind = "luks"
	w2, e2, _ := bitlockerWorld(t)
	moveOK(t, w2, e2, p)
	w3, e3 := newWorld(t)
	withKeys(e3, worker.KeyFile{Device: "all", Value: blKey})
	lp := keyedPlan()
	lp.Guest.DiskKeys[0].Kind = "bitlocker"
	moveOK(t, w3, e3, lp)
	for _, x := range []*world{w, w2, w3} {
		if len(x.vpc.typed) != 0 {
			t.Fatalf("typed %v", x.vpc.typed)
		}
	}
}

// A first typing that did not get Windows going is repeated once.
func TestConfirmTypesOnceMoreWhenWindowsDoesNotAnswer(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.answerAfterTypes = 2
	moveOK(t, w, e, bitlockerPlan("keep"))
	if w.vpc.typedCount() != 2 {
		t.Fatalf("typed %d times", w.vpc.typedCount())
	}
}

func TestConfirmFailsClearlyWhenWindowsDoesNotAnswerAfterTheKeyWasTyped(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bitlockerPlan("suspend"), Options{ID: "b1"})
	if err == nil || help.CodeOf(err) != "bitlocker-key-typed-no-answer" || rec.Outcome.FailedStep != "10-confirm" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.vpc.typedCount() != 2 {
		t.Fatalf("typed %d times, want the first and one more", w.vpc.typedCount())
	}
	if !strings.Contains(err.Error(), "VNC console") || strings.Contains(err.Error(), "serial console") && !strings.Contains(err.Error(), "saved") {
		t.Errorf("message: %v", err)
	}
	noKeyIn(t, rec, err.Error())
}

func TestConfirmFailsClearlyWhenTheKeyCouldNotBeTyped(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.probeErr = errors.New("connection refused")
	w.vpc.typeErrs = []error{errors.New("VNC console: the screen did not settle")}
	rec, err := e.Move(context.Background(), bitlockerPlan("keep"), Options{ID: "b2"})
	if err == nil || help.CodeOf(err) != "bitlocker-key-not-typed" {
		t.Fatalf("err %v", err)
	}
	for _, want := range []string{"VNC console", "did not settle"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
	noKeyIn(t, rec, err.Error())
}

func TestConfirmFailsClearlyWhenTheKeyCannotBeRead(t *testing.T) {
	w, e, k := bitlockerWorld(t)
	w.probeErr = errors.New("connection refused")
	reads := 0
	var mu sync.Mutex
	e.d.ReadKeys = func(p plan.Plan) ([]worker.KeyFile, func(func(string) string) func(string) string, error) {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		keys, filter, err := k.read(p)
		if n > 1 {
			return nil, filter, help.Errorf("disk-key-unavailable", "all")
		}
		return keys, filter, err
	}
	_, err := e.Move(context.Background(), bitlockerPlan("keep"), Options{ID: "b3"})
	if help.CodeOf(err) != "bitlocker-key-not-typed" || w.vpc.typedCount() != 0 {
		t.Fatalf("err %v, typed %d", err, w.vpc.typedCount())
	}
}

// The key, with or without its hyphens, is in no record, note, warning, outcome or log line.
func TestRecoveryKeyIsInNoRecordOrLog(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.answerAfterTypes = 1
	log, text := logLines()
	rec, err := e.Move(context.Background(), bitlockerPlan("suspend"), Options{ID: "b4", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	noKeyIn(t, rec, text())
}

func TestTypingErrorsAreFilteredEvenIfTheClientEchoedTheKey(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.probeErr = errors.New("connection refused")
	w.vpc.typeErrs = []error{errors.New("typed " + blDigits + " and then failed")}
	log, text := logLines()
	rec, err := e.Move(context.Background(), bitlockerPlan("keep"), Options{ID: "b5", Log: log})
	if err == nil {
		t.Fatal("no error")
	}
	noKeyIn(t, rec, err.Error(), text())
}

func noKeyIn(t *testing.T, rec any, extra ...string) {
	t.Helper()
	b, _ := json.Marshal(rec)
	all := string(b) + strings.Join(extra, "\n")
	for _, bad := range []string{blKey, blDigits} {
		if strings.Contains(all, bad) {
			t.Fatalf("the recovery key (%q) is in a record, error or log:\n%s", bad, all)
		}
	}
	// a group of the key on its own is a leak too; but six digits inside a longer number (a copy rate computed from
	// timings, a time stamp) are not, so a group counts only when no digit or point touches it
	for _, group := range []string{"111111", "888888"} {
		if regexp.MustCompile(`(^|[^0-9.])` + group + `([^0-9.]|$)`).MatchString(all) {
			t.Fatalf("a group of the recovery key (%q) is in a record, error or log:\n%s", group, all)
		}
	}
}

func lastIndexPrefix(calls []string, prefix string) int {
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i], prefix) {
			return i
		}
	}
	return -1
}

// #299: a volume that was suspended on the source and opened with its clear key starts Windows with no recovery
// screen, so nothing is typed, even when the first polls find Windows still starting: the key typed then would go into
// the sign-in screen.
func TestNothingIsTypedForAVolumeOpenedWithItsClearKey(t *testing.T) {
	for _, mode := range []string{"keep", "suspend"} {
		w, e, _ := bitlockerWorld(t)
		w.worker.bootEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", true, "2.8.9"
		w.silentProbes = 4
		rec := moveOK(t, w, e, bitlockerPlan(mode))
		if len(w.vpc.typed) != 0 {
			t.Fatalf("%q: typed %v", mode, w.vpc.typed)
		}
		notes := strings.Join(rec.Notes, "|")
		if strings.Contains(notes, "typed the BitLocker recovery key") {
			t.Errorf("%q: notes say the key was typed: %s", mode, notes)
		}
		if mode == "keep" && (!strings.Contains(notes, "arrived with BitLocker protection suspended") || !strings.Contains(notes, "-RebootCount 0")) {
			t.Errorf("keep: notes: %s", notes)
		}
		if mode == "suspend" && !strings.Contains(notes, "activate.log") {
			t.Errorf("suspend: notes: %s", notes)
		}
	}
}

// Only the boot disk's volume decides whether the recovery screen shows: a suspended data volume does not stop the
// confirm step from typing the key for a boot volume whose protection is on.
func TestASuspendedDataVolumeDoesNotStopTheTyping(t *testing.T) {
	w, e, _ := bitlockerWorld(t)
	w.worker.bootEnc, w.worker.dataEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", "BitLocker", true, "2.8.9"
	w.worker.bootProtected = true
	w.answerAfterTypes = 1
	rec := moveOK(t, w, e, bitlockerPlan("keep"))
	if len(w.vpc.typed) != 1 || rec.BitLockerClearKey {
		t.Fatalf("typed %v, clear key %v", w.vpc.typed, rec.BitLockerClearKey)
	}
}

// A copy rate computed from timings can hold six of the key's digits in a row; that is not a leak, and the check must
// not fail on it (it did, now and then).
func TestNoKeyInIgnoresDigitsInsideALongerNumber(t *testing.T) {
	noKeyIn(t, map[string]any{"rate": 1864135111111.111, "at": "2026-12-05T10:38:05.888888Z"})
}
