package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

func (e *env) withServers(t *testing.T, id string, entries ...store.Entry) {
	t.Helper()
	rec := e.runningRecord(t, id, false)
	rec.Ledger.Entries = entries
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleOfTheNewServerIsReadFromVPC(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "Ubuntu 24.04\napp01 login: "
	e.withServers(t, "c1",
		store.Entry{Type: "instance", Name: "v2v-c1-worker", ID: "wk-1", State: store.EntryDeleted},
		store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	rec := get(e.h, "/moves/c1/console")
	if rec.Code != 200 || rec.Body.String() != e.cloud.console || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %q %s", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	if len(e.cloud.consoled) != 1 || e.cloud.consoled[0] != "tg-1" {
		t.Fatalf("read servers %v", e.cloud.consoled)
	}
	if e.cloud.consoleMax != ConsoleMaxBytes+consoleMargin {
		t.Fatalf("the read was asked to keep %d bytes, so it is not bounded at the source", e.cloud.consoleMax)
	}
}

func TestConsoleOfTheWorkerIsReadOnRequest(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "worker up"
	e.withServers(t, "c1",
		store.Entry{Type: "instance", Name: "v2v-c1-worker", ID: "wk-1", State: store.EntryCreated},
		store.Entry{Type: "instance", Name: "c1", State: store.EntryPlanned})
	rec := get(e.h, "/moves/c1/console?server=worker")
	if rec.Code != 200 || rec.Body.String() != "worker up" || e.cloud.consoled[0] != "wk-1" {
		t.Fatalf("%d %q %v", rec.Code, rec.Body, e.cloud.consoled)
	}
}

func TestConsoleOfAnEndedMoveUsesTheRecordedTarget(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "done"
	rec := e.runningRecord(t, "c1", false)
	rec.Outcome.Status, rec.Outcome.TargetInstanceID = store.StatusSucceeded, "tg-9"
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if r := get(e.h, "/moves/c1/console"); r.Code != 200 || e.cloud.consoled[0] != "tg-9" {
		t.Fatalf("%d %v", r.Code, e.cloud.consoled)
	}
}

func TestConsoleNeedsAServerThatExists(t *testing.T) {
	e := newEnv(t, 0)
	e.withServers(t, "none")
	e.withServers(t, "planned", store.Entry{Type: "instance", Name: "planned", State: store.EntryPlanned})
	e.withServers(t, "gone", store.Entry{Type: "instance", Name: "gone", ID: "tg-1", State: store.EntryDeleted})
	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/moves/none/console", 409, "console-server-not-created"},
		{"/moves/planned/console", 409, "console-server-not-created"},
		{"/moves/gone/console", 410, "console-server-gone"},
		{"/moves/none/console?server=worker", 409, "console-server-not-created"},
		{"/moves/gone/console?server=other", 400, "console-server-invalid"},
		{"/moves/nope/console", 404, "move-not-found"},
	}
	for _, c := range cases {
		rec := get(e.h, c.path)
		if rec.Code != c.status {
			t.Errorf("%s: %d %s", c.path, rec.Code, rec.Body)
			continue
		}
		wantErrorCode(t, decodeError(t, rec), c.code)
	}
	if len(e.cloud.consoled) != 0 {
		t.Fatalf("the console was read for %v", e.cloud.consoled)
	}
}

func TestConsoleReadFailureIsAnswered502WithACode(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.consoleErr = errors.New("websocket closed")
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	rec := get(e.h, "/moves/c1/console")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "console-read-failed")
}

func TestConsoleIsRedactedThenCutToTheLast256KiB(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = strings.Repeat("é", ConsoleMaxBytes) + "key " + secretKey + " END"
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	rec := get(e.h, "/moves/c1/console")
	body := rec.Body.String()
	if rec.Code != 200 || len(body) > ConsoleMaxBytes || !strings.HasSuffix(body, "key **** END") || strings.Contains(body, secretKey) {
		t.Fatalf("%d len %d tail %q", rec.Code, len(body), body[max(0, len(body)-30):])
	}
	if !strings.HasPrefix(body, "é") || !utf8.ValidString(body) {
		t.Fatalf("cut inside a character")
	}
}

func TestConsoleNeedsALogin(t *testing.T) {
	e := newEnv(t, 0)
	if rec := call(e.h, "GET", "/moves/c1/console", "", ""); rec.Code != 401 {
		t.Fatalf("%d", rec.Code)
	}
}

// A read for a person only listens: it takes the console from no one and types nothing into the guest (#161).
func TestConsoleReadOnlyListens(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "boot"
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	if rec := get(e.h, "/moves/c1/console"); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if e.cloud.consoleOpt.Force || e.cloud.consoleOpt.Wake {
		t.Fatalf("the read forced or typed: %+v", e.cloud.consoleOpt)
	}
}

// Wake is a change to the guest, so it is a POST (which carries the CSRF token from the page); it sends a return
// and still takes the console from no one.
func TestConsoleWakeIsAPostThatSendsAReturn(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "app01 login: "
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	rec := post(e.h, "/moves/c1/console/wake", "")
	if rec.Code != 200 || rec.Body.String() != "app01 login: " {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !e.cloud.consoleOpt.Wake || e.cloud.consoleOpt.Force || e.cloud.consoleMax != ConsoleMaxBytes+consoleMargin {
		t.Fatalf("opt %+v", e.cloud.consoleOpt)
	}
	if rec := get(e.h, "/moves/c1/console/wake"); rec.Code == 200 {
		t.Fatalf("a GET woke the console")
	}
}

func TestConsoleHeldByAnotherSessionIs409WithAHelpCode(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.consoleErr = fmt.Errorf("connect to the serial console: %w", vpc.ErrConsoleInUse)
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	for _, rec := range []*httptest.ResponseRecorder{get(e.h, "/moves/c1/console"), post(e.h, "/moves/c1/console/wake", "")} {
		if rec.Code != http.StatusConflict {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		b := decodeError(t, rec)
		wantErrorCode(t, b, "console-in-use")
		if b.Help == "" {
			t.Fatal("no help link")
		}
	}
}

// The engine saves the console of a server that failed its confirm step before the server goes. ?copy=saved answers
// that copy, marked as saved, and reads nothing from VPC; without it, a server that is gone answers the saved copy and a
// server that still exists is read live, so a kept server started again by hand can be read (#161).
func TestConsoleOfAFailedMoveOffersTheSavedCopyAndALiveRead(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "live"
	save := func(state string) {
		rec := e.runningRecord(t, "c1", false)
		rec.Ledger.Entries = []store.Entry{{Type: "instance", Name: "c1", ID: "tg-1", State: state}}
		rec.Outcome.Status, rec.Outcome.FailedStep = store.StatusFailed, "10-confirm"
		if err := e.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveLog("c1", store.ConsoleFile, []byte("kernel panic "+secretKey)); err != nil {
			t.Fatal(err)
		}
	}
	wantSaved := func(r *httptest.ResponseRecorder) {
		t.Helper()
		if r.Code != 200 || r.Body.String() != "kernel panic ****" || r.Header().Get("X-Console-Saved") != "true" {
			t.Fatalf("%d %q %v", r.Code, r.Body, r.Header())
		}
	}
	// vSphere: the server was removed at fall-back
	save(store.EntryDeleted)
	wantSaved(get(e.h, "/moves/c1/console"))
	wantSaved(get(e.h, "/moves/c1/console?copy=saved"))
	if len(e.cloud.consoled) != 0 {
		t.Fatalf("VPC was read: %v", e.cloud.consoled)
	}
	// Veeam: the server was stopped and kept, and may have been started again
	save(store.EntryKept)
	wantSaved(get(e.h, "/moves/c1/console?copy=saved"))
	if len(e.cloud.consoled) != 0 {
		t.Fatalf("VPC was read: %v", e.cloud.consoled)
	}
	if r := get(e.h, "/moves/c1/console"); r.Code != 200 || r.Body.String() != "live" || r.Header().Get("X-Console-Saved") != "" {
		t.Fatalf("live: %d %q", r.Code, r.Body)
	}
	if r := get(e.h, "/moves/c1/console?copy=live"); r.Code != 200 || r.Body.String() != "live" {
		t.Fatalf("copy=live: %d %q", r.Code, r.Body)
	}
	// the worker's console was never saved
	if r := get(e.h, "/moves/c1/console?server=worker&copy=saved"); r.Code != http.StatusNotFound {
		t.Fatalf("worker saved copy: %d", r.Code)
	}
}

func TestConsoleSavedCopyThatDoesNotExistIs404(t *testing.T) {
	e := newEnv(t, 0)
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	r := get(e.h, "/moves/c1/console?copy=saved")
	if r.Code != http.StatusNotFound {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	wantErrorCode(t, decodeError(t, r), "console-not-saved")
	r = get(e.h, "/moves/c1/console?copy=other")
	if r.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	wantErrorCode(t, decodeError(t, r), "console-copy-invalid")
}

// A saved copy is not shown for a move that runs again, or that succeeded after a resume: the live console is read.
func TestConsoleSavedCopyIsNotShownForARunningOrSucceededMove(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.console = "live"
	for _, status := range []string{store.StatusRunning, store.StatusSucceeded} {
		rec := e.runningRecord(t, "c1", false)
		rec.Ledger.Entries = []store.Entry{{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept}}
		rec.Outcome.Status = status
		if err := e.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveLog("c1", store.ConsoleFile, []byte("old")); err != nil {
			t.Fatal(err)
		}
		if r := get(e.h, "/moves/c1/console"); r.Code != 200 || r.Body.String() != "live" || r.Header().Get("X-Console-Saved") != "" {
			t.Fatalf("%s: %d %q", status, r.Code, r.Body)
		}
	}
}

// A secret cut at the head of the read is not matched by the filter, so the partial first line is dropped before the
// filter runs, however much the filter shrinks the rest.
func TestConsoleDropsAPartialFirstLineBeforeTheFilter(t *testing.T) {
	e := newEnv(t, 0)
	head := secretKey[4:] + "\n"
	many := strings.Repeat("key "+secretKey+"\n", 2000) // the filter shrinks this by far more than the margin
	pad := strings.Repeat("p", ConsoleMaxBytes+consoleMargin-len(head)-len(many))
	e.cloud.console = head + pad + "\n" + many
	e.cloud.console = e.cloud.console[:ConsoleMaxBytes+consoleMargin]
	e.withServers(t, "c1", store.Entry{Type: "instance", Name: "c1", ID: "tg-1", State: store.EntryKept})
	body := get(e.h, "/moves/c1/console").Body.String()
	if strings.Contains(body, secretKey[4:]) {
		t.Fatal("part of a secret cut at the head showed")
	}
}

// A saved copy that reaches the limit is read back without its first line, which may hold part of a secret.
func TestConsoleSavedCopyDropsAPartialFirstLine(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.runningRecord(t, "c1", false)
	rec.Outcome.Status, rec.Outcome.FailedStep = store.StatusFailed, "10-confirm"
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	head := secretKey[4:] + "\n"
	text := head + strings.Repeat("x", ConsoleMaxBytes-len(head)-3) + "END"
	if err := e.st.SaveLog("c1", store.ConsoleFile, []byte(text)); err != nil {
		t.Fatal(err)
	}
	body := get(e.h, "/moves/c1/console").Body.String()
	if strings.Contains(body, secretKey[4:]) || !strings.HasSuffix(body, "END") {
		t.Fatalf("len %d starts %q", len(body), body[:min(20, len(body))])
	}
}

func (e *env) withBareMetalMove(t *testing.T, id string, status string, entries ...store.Entry) {
	t.Helper()
	rec := e.runningRecord(t, id, false)
	rec.Plan.Target.BareMetal = &plan.BareMetalTarget{}
	rec.Plan.Target.Kind = plan.TargetBareMetal
	rec.Outcome.Status = status
	rec.Ledger.Entries = entries
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
}

// The console of a bare metal move's server is read from its own console, with no wake and no force (D131).
func TestBareMetalConsoleIsReadFromTheServer(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.bmConsole = "app01 login: "
	e.withBareMetalMove(t, "b1", store.StatusRunning, store.Entry{Type: store.LedgerBareMetalServer, Name: "v2v-b1-b1", ID: "bm-1", State: store.EntryCreated})
	rec := get(e.h, "/moves/b1/console")
	if rec.Code != 200 || rec.Body.String() != "app01 login: " || len(e.cloud.bmConsoled) != 1 || e.cloud.bmConsoled[0] != "bm-1" {
		t.Fatalf("%d %q %v", rec.Code, rec.Body, e.cloud.bmConsoled)
	}
	if len(e.cloud.consoled) != 0 {
		t.Fatalf("the VSI console was read for %v", e.cloud.consoled)
	}
}

// While the confirm step holds the one session, a view answers console-in-use.
func TestBareMetalConsoleHeldByTheConfirmStepIs409(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.bmConsoleErr = fmt.Errorf("open the serial console: %w", vpc.ErrConsoleInUse)
	e.withBareMetalMove(t, "b1", store.StatusRunning, store.Entry{Type: store.LedgerBareMetalServer, Name: "v2v-b1-b1", ID: "bm-1", State: store.EntryCreated})
	rec := get(e.h, "/moves/b1/console")
	if rec.Code != 409 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "console-in-use")
}

// After the move ended, the copy saved in the confirm step is shown, even though the server still exists; ?copy=live
// reads the server.
func TestBareMetalConsoleShowsTheSavedCopyAfterTheMove(t *testing.T) {
	e := newEnv(t, 0)
	e.cloud.bmConsole = "live"
	e.withBareMetalMove(t, "b1", store.StatusSucceeded, store.Entry{Type: store.LedgerBareMetalServer, Name: "v2v-b1-b1", ID: "bm-1", State: store.EntryKept})
	if err := e.st.SaveLog("b1", store.ConsoleFile, []byte("saved boot\nlogin: ")); err != nil {
		t.Fatal(err)
	}
	rec := get(e.h, "/moves/b1/console")
	if rec.Code != 200 || rec.Body.String() != "saved boot\nlogin: " || rec.Header().Get("X-Console-Saved") != "true" || len(e.cloud.bmConsoled) != 0 {
		t.Fatalf("%d %q %v", rec.Code, rec.Body, rec.Header())
	}
	if rec := get(e.h, "/moves/b1/console?copy=live"); rec.Body.String() != "live" || len(e.cloud.bmConsoled) != 1 {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}

// Nothing is typed into a bare metal server's guest, so a wake is refused with a help code.
func TestBareMetalConsoleWakeIsRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.withBareMetalMove(t, "b1", store.StatusSucceeded, store.Entry{Type: store.LedgerBareMetalServer, Name: "v2v-b1-b1", ID: "bm-1", State: store.EntryKept})
	rec := post(e.h, "/moves/b1/console/wake", "")
	if rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "console-wake-bare-metal")
	if len(e.cloud.bmConsoled) != 0 {
		t.Fatal("the console was opened")
	}
}

// A bare metal server that was never ordered has no console yet.
func TestBareMetalConsoleBeforeTheOrderIs409(t *testing.T) {
	e := newEnv(t, 0)
	e.withBareMetalMove(t, "b1", store.StatusRunning)
	rec := get(e.h, "/moves/b1/console")
	if rec.Code != 409 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "console-server-not-created")
}
