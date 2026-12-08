package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const testToken = "0123456789abcdef0123456789abcdef"

// crashedAt runs a move up to the start of a step and stops there, as if the control process had died: the record
// still says running, the resources and the saved key and token are in place, and nothing is tidied.
func crashedAt(t *testing.T, w *world, e *Engine, stop string) string {
	t.Helper()
	return crashedAtWith(t, w, e, testPlan(), stop)
}

func crashedAtWith(t *testing.T, w *world, e *Engine, p plan.Plan, stop string) string {
	t.Helper()
	e.d.NewKey = worker.NewKeyPair
	id := "rs1"
	r := newRun(e, context.Background(), Options{}, id)
	r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	for _, s := range r.stepList() {
		if s.name == stop {
			break
		}
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			t.Fatalf("step %s: %v", s.name, err)
		}
	}
	r.mu.Lock()
	r.rec.Step = stop
	r.rec.Steps = append(r.rec.Steps, store.Step{Name: stop, Start: time.Now().UTC()})
	r.mu.Unlock()
	r.save()
	if err := w.st.SaveToken(id, testToken); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestKeySavedWithMode0600AndDeletedAtTidy(t *testing.T) {
	w, e := newWorld(t)
	e.d.NewKey = worker.NewKeyPair
	sawKey := false
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker {
		p, _ := w.st.LogPath("r1", "worker.key")
		fi, err := os.Stat(p)
		sawKey = err == nil && fi.Mode().Perm() == 0o600
		return w.worker
	}
	if _, err := e.Move(context.Background(), testPlan(), Options{ID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if !sawKey {
		t.Error("the key was not saved with mode 0600 before the worker was dialled")
	}
	if _, err := w.st.LoadKey("r1"); err == nil {
		t.Error("the key is still saved after the tidy-up")
	}
	if _, err := w.st.LoadToken("r1"); err == nil {
		t.Error("the ticket token is still saved after the tidy-up")
	}
}

func TestResumeDuringCopyReadsReaderStatusAndDoesNotRestartReader(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepCopy)
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v\ncalls: %v", err, w.calls)
	}
	if n := w.count("StartReader"); n != 0 {
		t.Errorf("the readers were started again %d times", n)
	}
	if w.count("ReaderStatus:") == 0 {
		t.Error("the reader status was not read")
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if got := len(rec.Passes); got != 2 {
		t.Errorf("want a pass per disk, got %d", got)
	}
	n := 0
	for _, s := range rec.Steps {
		if s.Name == stepCopy {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the interrupted copy step must continue, not start a second entry; got %d", n)
	}
}

func TestResumeRestartsTicketForward(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepCopy)
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatal(err)
	}
	w.worker.mu.Lock()
	defer w.worker.mu.Unlock()
	if h := w.worker.handler; h != nil {
		status := func(token string) int {
			req := httptest.NewRequest(http.MethodGet, "/ticket", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			return rr.Code
		}
		if status(testToken) == http.StatusUnauthorized {
			t.Error("the forwarded handler refused the saved token")
		}
		if status("ffffffffffffffffffffffffffffffff") != http.StatusUnauthorized {
			t.Error("the forwarded handler accepted another token")
		}
	}
	if w.worker.forwarded != ticketPort || w.worker.handler == nil {
		t.Fatalf("forward port %d, handler %v", w.worker.forwarded, w.worker.handler)
	}
	if w.count("Forward") == 0 {
		t.Error("Forward was not called")
	}
}

func TestResumeDuringConvertDoesNotRestartConversion(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepConvert)
	rec, _ := w.st.LoadRecord(id)
	rec.ConvertStarted = true
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v\ncalls: %v", err, w.calls)
	}
	if w.count("StartInPlace") != 0 {
		t.Error("the conversion was started again")
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

func TestResumedConvertRewritesOnce(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	w.worker.netGuest = ifcfgGuest(macA)
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
	id := crashedAtWith(t, w, e, p, stepConvert)
	rec, _ := w.st.LoadRecord(id)
	rec.ConvertStarted = true
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	before := len(w.calls)
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v\ncalls: %v", err, w.calls)
	}
	reads, fixes := 0, 0
	for _, c := range w.calls[before:] {
		switch c {
		case "ReadGuestNet":
			reads++
		case "FixGuest":
			fixes++
		}
	}
	if reads != 1 || fixes != 1 || w.count("StartInPlace") != 0 {
		t.Fatalf("reads %d fixes %d: %v", reads, fixes, w.calls[before:])
	}
	if !writes(w.worker.fixNet, guestnet.RenameRulePath) || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("net %+v outcome %+v", w.worker.fixNet, rec.Outcome)
	}
}

func TestResumeOfFinishedMoveRefused(t *testing.T) {
	w, e := newWorld(t)
	for _, status := range []string{store.StatusSucceeded, store.StatusFailed, store.StatusFellBack} {
		_ = w.st.SaveRecord(store.Record{ID: "done", Plan: testPlan(), Step: stepCopy, Outcome: store.Outcome{Status: status}})
		_ = w.st.SaveKey("done", []byte("k"))
		if _, err := e.Resume(context.Background(), "done", Options{}); help.CodeOf(err) != "resume-move-finished" {
			t.Errorf("%s: err %v", status, err)
		}
	}
	if w.count("") != 0 {
		t.Errorf("a refused resume must touch nothing: %v", w.calls)
	}
}

func TestResumeWithoutKeyRefused(t *testing.T) {
	w, e := newWorld(t)
	_ = w.st.SaveRecord(store.Record{ID: "nokey", Plan: testPlan(), Step: stepCopy, Outcome: store.Outcome{Status: store.StatusRunning}})
	if _, err := e.Resume(context.Background(), "nokey", Options{}); help.CodeOf(err) != "resume-key-missing" {
		t.Fatalf("err %v", err)
	}
	if w.count("") != 0 {
		t.Errorf("a refused resume must touch nothing: %v", w.calls)
	}
}

func TestResumeAtAStepItCannotContinueIsRefused(t *testing.T) {
	w, e := newWorld(t)
	_ = w.st.SaveRecord(store.Record{ID: "early", Plan: testPlan(), Step: stepVolumes, Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = w.st.SaveKey("early", []byte("k"))
	_, err := e.Resume(context.Background(), "early", Options{})
	if help.CodeOf(err) != "resume-step-not-resumable" {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(err.Error(), "v2v move cancel early") || strings.Contains(err.Error(), "v2v move resume") {
		t.Errorf("the refusal must say that move cancel ends the move by itself, not send the operator on to resume, which refuses an ended move: %v", err)
	}
}

func TestResumeWithoutTokenRefusedAndTouchesNothing(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepCopy)
	if err := w.st.DeleteToken(id); err != nil {
		t.Fatal(err)
	}
	before := len(w.calls)
	if _, err := e.Resume(context.Background(), id, Options{}); help.CodeOf(err) != "resume-key-missing" {
		t.Fatalf("err %v", err)
	}
	if len(w.calls) != before {
		t.Errorf("a refused resume must touch nothing: %v", w.calls[before:])
	}
	if rec, _ := w.st.LoadRecord(id); rec.Outcome.Status != store.StatusRunning {
		t.Errorf("the move must stay running: %+v", rec.Outcome)
	}
}

func TestResumeWithNoLiveWorkerRefusedAndTouchesNothing(t *testing.T) {
	w, e := newWorld(t)
	_ = w.st.SaveRecord(store.Record{ID: "nw", Plan: testPlan(), Step: stepCopy, Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = w.st.SaveKey("nw", []byte("k"))
	_ = w.st.SaveToken("nw", testToken)
	if _, err := e.Resume(context.Background(), "nw", Options{}); help.CodeOf(err) != "resume-worker-missing" {
		t.Fatalf("err %v", err)
	}
	if w.count("") != 0 {
		t.Errorf("a refused resume must touch nothing: %v", w.calls)
	}
}

func TestResumeWithCancelRequestTidiesAtAnyStep(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepVolumes)
	if len(w.vpc.leftovers()) == 0 {
		t.Fatal("the crashed move should hold resources")
	}
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind: %v", lo)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("not deleted: %+v", en)
		}
	}
}
