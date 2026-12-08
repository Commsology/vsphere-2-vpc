package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const userToken = "tok-s3cr3t-user-token"

// fakeV2vd serves handler and records each call as "METHOD /path".
type fakeV2vd struct {
	mu    sync.Mutex
	calls []string
	auth  []string
}

func (f *fakeV2vd) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

// remote points the harness at a fake v2vd and returns it. handler sees the path under /api/v1.
func (h *harness) remote(handler func(w http.ResponseWriter, r *http.Request)) *fakeV2vd {
	h.t.Helper()
	f := &fakeV2vd{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, api.Prefix))
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		handler(w, r)
	}))
	h.t.Cleanup(srv.Close)
	h.env = map[string]string{"V2V_URL": srv.URL, "V2V_TOKEN": userToken}
	return f
}

func jsonAnswer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestNoURLAndNoLocalRefused(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	h.srcCalls = 0
	for _, args := range [][]string{
		{"plan", "--vm", "app01", "--subnet", "sn-1"},
		{"move", "start", "--cold", pf},
		{"move", "switchover", "m1"},
		{"move", "resume", "m1"},
		{"move", "status", "m1"},
		{"move", "cancel", "m1"},
		{"move", "release", "m1"},
		{"move", "export"},
	} {
		code, out := h.runRaw(args...)
		if code != ExitRefused || !strings.Contains(out, "V2V_URL") || !strings.Contains(out, "--local") {
			t.Errorf("v2v %s: exit %d: %s", strings.Join(args, " "), code, out)
		}
	}
	if len(h.mover.moved) != 0 || h.srcCalls != 0 {
		t.Fatalf("a move was made (%d) or vCenter was read (%d)", len(h.mover.moved), h.srcCalls)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "moves")); err == nil {
		t.Fatal("a refused command wrote a move folder")
	}
}

func TestLocalWinsOverTheURLWithANote(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(http.ResponseWriter, *http.Request) { t.Error("v2vd was called") })
	pf := h.planFile()
	code, out := h.run("move", "start", "--cold", pf)
	if code != 0 || f.called() != "" || len(h.mover.moved) != 1 || !strings.Contains(out, "--local") || !strings.Contains(out, "V2V_URL") {
		t.Fatalf("exit %d calls %q moved %d: %s", code, f.called(), len(h.mover.moved), out)
	}
}

func remotePlanFile(t *testing.T, h *harness, mode string) string {
	t.Helper()
	p := filepath.Join(h.dir, "remote-plan.yaml")
	b, err := plan.Marshal(plan.Plan{Mode: mode, VM: plan.Source{Name: "app01"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRemoteStartReturnsWithID(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req api.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Mode != "cold" || req.Plan == nil || req.Plan.VM.Name != "app01" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 202, store.Record{ID: "abcd1234", Outcome: store.Outcome{Status: store.StatusRunning}})
	})
	code, out := h.runRaw("move", "start", "--cold", remotePlanFile(t, h, plan.ModeCold))
	if code != 0 || !strings.Contains(out, "move abcd1234 started") || !strings.Contains(out, "v2v move status abcd1234") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if f.called() != "POST /moves" || f.auth[0] != "Bearer "+userToken {
		t.Fatalf("calls %q auth %q", f.called(), f.auth)
	}
	if len(h.mover.moved) != 0 || h.srcCalls != 0 {
		t.Fatal("a remote start ran a move or read vCenter in this process")
	}
}

func TestRemoteStartRefusesAModeThatDoesNotMatchThePlan(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(http.ResponseWriter, *http.Request) {})
	code, out := h.runRaw("move", "start", "--warm", remotePlanFile(t, h, plan.ModeCold))
	if code != ExitRefused || f.called() != "" || !strings.Contains(out, "move-mode-mismatch") {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), out)
	}
}

func TestRemoteStartWaitExitsOneWhenMoveFellBack(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonAnswer(w, 202, store.Record{ID: "m9", Outcome: store.Outcome{Status: store.StatusRunning}})
			return
		}
		end, _ := json.Marshal(store.Record{ID: "m9", Outcome: store.Outcome{Status: store.StatusFellBack, FailedStep: "9-convert", Error: "conversion failed"}})
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("event: log\ndata: \"copying disk d0\"\n\nevent: end\ndata: " + string(end) + "\n\n"))
	})
	code, out := h.runRaw("move", "start", "--cold", "--wait", remotePlanFile(t, h, plan.ModeCold))
	if code != 1 || f.called() != "POST /moves,GET /moves/m9/events" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), out)
	}
	for _, want := range []string{"move m9 started", "copying disk d0", "move m9 fell-back", "failed at step 9-convert", "v2v move release m9"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestRemoteStartWaitExitsZeroWhenMoveSucceeded(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonAnswer(w, 202, store.Record{ID: "m8", Outcome: store.Outcome{Status: store.StatusRunning}})
			return
		}
		end, _ := json.Marshal(store.Record{ID: "m8", Outcome: store.Outcome{Status: store.StatusSucceeded, TargetInstanceID: "i-1", TargetIP: "10.1.0.20"}})
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("event: end\ndata: " + string(end) + "\n\n"))
	})
	code, out := h.runRaw("move", "start", "--cold", "--wait", remotePlanFile(t, h, plan.ModeCold))
	if code != 0 || !strings.Contains(out, "the new server i-1 answers at 10.1.0.20") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestRemoteStatusPrintsSameTextAsLocal(t *testing.T) {
	h := newHarness(t)
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	saveRecord(t, h.dir, store.Record{ID: "s1", Started: t0, Step: "6-repeat", Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Passes: []store.Pass{
			{Disk: "d0", Bytes: 500, Start: t0, End: t0.Add(10 * time.Minute)},
			{Disk: "d0", Bytes: 1 << 20, Start: t0.Add(20 * time.Minute), End: t0.Add(24 * time.Minute)},
		},
		Steps:   []store.Step{{Name: "1-snapshot", Start: t0, End: t0.Add(time.Minute)}, {Name: "6-repeat", Start: t0.Add(2 * time.Minute), Err: "disk busy"}},
		Ledger:  store.Ledger{Entries: []store.Entry{{Type: "volume", Name: "v2v-s1-boot", ID: "vol-b", State: store.EntryKept}}},
		Warm:    &store.Warm{Passes: 2, NextPassAt: t0.Add(30 * time.Minute), LastRate: 2 << 20},
		Notes:   []string{"a note"},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	rec, err := store.NewFileStore(h.dir).LoadRecord("s1")
	if err != nil {
		t.Fatal(err)
	}
	_, local := h.run("move", "status", "s1")
	if !strings.Contains(local, "predicted stop") {
		t.Fatalf("the local text must hold a prediction for this test to mean anything:\n%s", local)
	}
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 200, api.MoveView{Record: rec, RunHere: true, Predicted: moves.PredictStop(rec)})
	})
	code, remote := h.runRaw("move", "status", "s1")
	if code != 0 || f.called() != "GET /moves/s1" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), remote)
	}
	if remote != local {
		t.Fatalf("remote text differs from local\nlocal:\n%s\nremote:\n%s", local, remote)
	}
}

func TestRemoteStatusShowsWhyV2vdDidNotContinueAMove(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		m := help.New("move-not-running", "x1", "running")
		jsonAnswer(w, 200, api.MoveView{Record: store.Record{ID: "x1", Outcome: store.Outcome{Status: store.StatusRunning}}, Attention: &m})
	})
	code, out := h.runRaw("move", "status", "x1")
	if code != 0 || !strings.Contains(out, "attention: "+m(t)) {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func m(t *testing.T) string { return help.Text("move-not-running", "x1", "running") }

func TestRemoteSwitchoverCancelResumeRelease(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 202, store.Record{ID: "m1", Outcome: store.Outcome{Status: store.StatusRunning}})
	})
	for _, c := range []struct{ verb, call, want string }{
		{"switchover", "POST /moves/m1/switchover", "switchover requested"},
		{"cancel", "POST /moves/m1/cancel", "cancel accepted"},
		{"resume", "POST /moves/m1/resume", "move m1 resumed"},
		{"release", "POST /moves/m1/release", "kept resources deleted"},
		{"release --publish-withdrawn", "POST /moves/m1/publish-withdrawn", "recorded as withdrawn"},
	} {
		f.calls = nil
		code, out := h.runRaw(append([]string{"move"}, append(strings.Fields(c.verb), "m1")...)...)
		if code != 0 || f.called() != c.call || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d calls %q: %s", c.verb, code, f.called(), out)
		}
	}
	if len(h.signals) != 0 || len(h.mover.moved)+len(h.mover.resumed)+len(h.mover.tidied) != 0 {
		t.Fatal("a remote command acted in this process")
	}
}

func TestRemoteErrorsKeepTheirCodeAndExitOne(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 404, map[string]string{"error": "there is no move with id zz", "next": "list them", "code": "move-not-found", "help": help.Link("move-not-found")})
	})
	code, out := h.runRaw("move", "status", "zz")
	if code != 1 || !strings.Contains(out, "there is no move with id zz") || !strings.Contains(out, "move-not-found") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestRemotePlanWritesProposedPlan(t *testing.T) {
	h := newHarness(t)
	proposed := plan.Plan{Mode: plan.ModeWarm, VM: plan.Source{Name: "app01"}, Target: plan.Target{Region: "eu-de", Profile: "bx3d-4x20", Name: "app-01"}}
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.VM != "app01" || req.Subnet != "sn-1" || !req.Warm || req.Region != "eu-de" || len(req.Tags) != 1 {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed, Warnings: []help.Message{help.New("move-needs-cold-or-warm")}})
	})
	out := filepath.Join(h.dir, "out.yaml")
	code, text := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1", "--warm", "--tag", "team:a", "-o", out)
	if code != 0 || f.called() != "POST /plans" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), text)
	}
	want, _ := plan.Marshal(proposed)
	got, err := os.ReadFile(out)
	if err != nil || string(got) != string(want) {
		t.Fatalf("plan file differs: %v\n%s", err, got)
	}
	if !strings.Contains(text, "wrote "+out) || !strings.Contains(text, "warning:") || h.srcCalls != 0 {
		t.Fatalf("%s (vCenter reads %d)", text, h.srcCalls)
	}
}

func TestRemotePlanRefusedExitsTwoWithEveryReasonAndWritesNoFile(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 422, map[string]any{"error": "the plan would be refused: a; b", "next": "fix", "code": "plan-no-zone", "help": "/h",
			"refusals": []help.Message{{Code: "plan-no-zone", Message: "reason one", Help: "/h1"}, {Code: "plan-no-vpc", Message: "reason two", Help: "/h2"}}})
	})
	out := filepath.Join(h.dir, "out.yaml")
	code, text := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1", "-o", out)
	if code != ExitRefused || !strings.Contains(text, "reason one") || !strings.Contains(text, "reason two") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a refused plan wrote a file")
	}
}

func TestRemoteStartRefusedPlanExitsTwo(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 422, map[string]any{"error": "the plan would be refused: reason one", "next": "fix", "code": "plan-no-zone", "help": "/h",
			"refusals": []help.Message{{Code: "plan-no-zone", Message: "reason one", Help: "/h1"}}})
	})
	code, text := h.runRaw("move", "start", "--cold", remotePlanFile(t, h, plan.ModeCold))
	if code != ExitRefused || !strings.Contains(text, "reason one") {
		t.Fatalf("exit %d: %s", code, text)
	}
}

func TestClientExchangesTheUsersKeyWhenThereIsNoToken(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 200, api.MoveView{Record: store.Record{ID: "m1", Outcome: store.Outcome{Status: store.StatusRunning}}})
	})
	var gotKey, gotIAM string
	h.exchange = func(key, iam string) (string, error) { gotKey, gotIAM = key, iam; return "exchanged-token", nil }
	h.env["V2V_TOKEN"] = ""
	h.env["V2V_IAM_URL"] = "https://private.iam"
	if code, out := h.runRaw("move", "status", "m1"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if gotKey != secretKey || gotIAM != "https://private.iam" || f.auth[0] != "Bearer exchanged-token" {
		t.Fatalf("key %q iam %q auth %q", gotKey, gotIAM, f.auth)
	}
}

func TestClientWithNoLoginSaysHowToLogIn(t *testing.T) {
	h := newHarness(t)
	h.remote(func(http.ResponseWriter, *http.Request) {})
	h.env["V2V_TOKEN"] = ""
	h.env["IC_API_KEY"] = ""
	code, out := h.runRaw("move", "status", "m1")
	if code != 1 || !strings.Contains(out, "V2V_TOKEN") || !strings.Contains(out, "IC_API_KEY") || strings.Contains(out, "VVR") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestClientExchangeFailureIsPlain(t *testing.T) {
	h := newHarness(t)
	h.remote(func(http.ResponseWriter, *http.Request) {})
	h.env["V2V_TOKEN"] = ""
	h.exchange = func(string, string) (string, error) { return "", errors.New("API key not found") }
	code, out := h.runRaw("move", "status", "m1")
	if code != 1 || !strings.Contains(out, "API key not found") || !strings.Contains(out, "cli-api-key-exchange-failed") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestClientRefusesCAFileAndFingerprintTogether(t *testing.T) {
	h := newHarness(t)
	h.remote(func(http.ResponseWriter, *http.Request) {})
	h.env["V2V_CA_FILE"] = "/ca.pem"
	h.env["V2V_TLS_FINGERPRINT"] = strings.Repeat("00", 32)
	code, out := h.runRaw("move", "status", "m1")
	if code != 1 || !strings.Contains(out, "V2V_CA_FILE") || !strings.Contains(out, "V2V_TLS_FINGERPRINT") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestAnUntrustedCertificateNamesTheV2vVariables(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`[]`)) }))
	t.Cleanup(srv.Close)
	h.env = map[string]string{"V2V_URL": srv.URL, "V2V_TOKEN": userToken}
	code, out := h.runRaw("move", "status", "m1")
	if code != 1 || !strings.Contains(out, "tls-certificate-untrusted") || !strings.Contains(out, "V2V_TLS_FINGERPRINT") || !strings.Contains(out, "V2V_CA_FILE") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestAnIAMThatNeverAnswersFailsTheExchangeAfterTheTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	start := time.Now()
	_, err := exchangeAPIKeyWithin("key", srv.URL, 200*time.Millisecond)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestStoppedWatchingNamesTheMove(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonAnswer(w, 202, store.Record{ID: "w1", Outcome: store.Outcome{Status: store.StatusRunning}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("event: log\ndata: \"copying\"\n\n"))
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done()
	})
	var out bytes.Buffer
	args := []string{"--data-dir", h.dir, "move", "start", "--cold", "--wait", remotePlanFile(t, h, plan.ModeCold)}
	code := Execute(ctx, args, &out, &out, h.deps())
	if code != 1 || !strings.Contains(out.String(), "stopped watching") || !strings.Contains(out.String(), "w1") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

func TestLocalCancelNeverSignalsV2vd(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c1", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}})
	// v2vd (pid 777) holds the lock of its own file and of the move's
	_ = os.WriteFile(filepath.Join(h.dir, "v2vd.pid"), []byte("777\n"), 0o600)
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "c1", "pid"), []byte("777\n"), 0o600)
	h.alive = true
	code, out := h.run("move", "cancel", "c1")
	if code != 0 || len(h.signals) != 0 {
		t.Fatalf("exit %d signals %v: %s", code, h.signals, out)
	}
	if !strings.Contains(out, "v2vd") || !strings.Contains(out, "5 s") {
		t.Errorf("the answer must say v2vd acts on the request within 5 s:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "moves", "c1", "cancel")); err != nil {
		t.Errorf("the cancel request was not written: %v", err)
	}
	if len(h.mover.tidied) != 0 {
		t.Error("the move was tidied in this process while v2vd runs it")
	}
}

func TestLocalCancelStillSignalsAnotherLocalProcess(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c2", Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "v2vd.pid"), []byte("777\n"), 0o600)
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "c2", "pid"), []byte("888\n"), 0o600)
	h.alive = true
	if code, out := h.run("move", "cancel", "c2"); code != 0 || len(h.signals) != 1 || h.signals[0] != 888 {
		t.Fatalf("exit %d signals %v: %s", code, h.signals, out)
	}
}

func TestLocalCancelSignalsWhenV2vdIsNotRunningEvenIfItsFileNamesThePid(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c3", Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "v2vd.pid"), []byte("777\n"), 0o600)
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "c3", "pid"), []byte("777\n"), 0o600)
	// the file is left over from a v2vd that is gone, and the pid now belongs to a local move
	h.held = func(path string) bool { return !strings.HasSuffix(path, "v2vd.pid") }
	if code, out := h.run("move", "cancel", "c3"); code != 0 || len(h.signals) != 1 || h.signals[0] != 777 {
		t.Fatalf("exit %d signals %v: %s", code, h.signals, out)
	}
}

func TestTokenNeverPrinted(t *testing.T) {
	h := newHarness(t)
	// a server that echoes the Authorization header into its error text, as a misconfigured proxy might
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 401, map[string]string{"error": "rejected " + r.Header.Get("Authorization"), "next": "token " + userToken})
	})
	pf := remotePlanFile(t, h, plan.ModeCold)
	runs := [][]string{
		{"plan", "--vm", "app01", "--subnet", "sn-1"},
		{"move", "start", "--cold", pf}, {"move", "start", "--cold", "--wait", pf},
		{"move", "status", "m1"}, {"move", "switchover", "m1"}, {"move", "cancel", "m1"}, {"move", "resume", "m1"}, {"move", "release", "m1"},
		{"--help"}, {"move", "start", "--help"},
	}
	for _, args := range runs {
		_, out := h.runRaw(args...)
		for _, secret := range []string{userToken} {
			if strings.Contains(out, secret) {
				t.Errorf("v2v %s printed the token:\n%s", strings.Join(args, " "), out)
			}
		}
	}
	// a token that comes from exchanging the user's own key is never printed either
	h.env["V2V_TOKEN"] = ""
	h.exchange = func(string, string) (string, error) { return "exchanged-s3cr3t", nil }
	for _, args := range runs[:8] {
		_, out := h.runRaw(args...)
		if strings.Contains(out, "exchanged-s3cr3t") {
			t.Errorf("v2v %s printed the exchanged token:\n%s", strings.Join(args, " "), out)
		}
	}
}

// A text that tells a person to run "v2v move <verb>" must name a verb the command line has: the API and the help
// table once named "v2v move list", which does not exist.
func TestEveryV2vMoveCommandTheTextsNameExists(t *testing.T) {
	root := (&session{}).rootCmd()
	move, _, err := root.Find([]string{"move"})
	if err != nil {
		t.Fatal(err)
	}
	verbs := map[string]bool{}
	for _, c := range move.Commands() {
		verbs[c.Name()] = true
	}
	re := regexp.MustCompile(`v2v move ([a-z]+)`)
	files := []string{"../help/table.go"}
	api, _ := filepath.Glob("../api/*.go")
	for _, f := range api {
		if !strings.HasSuffix(f, "_test.go") {
			files = append(files, f)
		}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if !verbs[m[1]] {
				t.Errorf("%s names \"v2v move %s\", which the command line does not have", f, m[1])
			}
		}
	}
	if len(verbs) < 6 {
		t.Fatalf("found only %d move commands", len(verbs))
	}
}

// The help of move start says that v2vd runs the move; the advice to keep a process alive is for --local only (#115).
func TestMoveStartHelpDescribesTheServerFirstAndLocalAfter(t *testing.T) {
	h := newHarness(t)
	code, out := h.run("move", "start", "--help")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	local := strings.Index(out, "\n\nWith --local")
	if local < 0 || !strings.Contains(out[:local], "v2vd keeps the move running") {
		t.Fatalf("the help does not say first that v2vd runs the move:\n%s", out)
	}
	for _, word := range []string{"systemd-run", "nohup", "this process runs until the move ends", "Press Ctrl-C"} {
		if i := strings.Index(out, word); i >= 0 && i < local {
			t.Errorf("%q is described before --local:\n%s", word, out)
		}
	}
}

func TestStatusShowsWhatAPassInFlightIsDoing(t *testing.T) {
	var b strings.Builder
	rec := store.Record{ID: "w1", Step: "6-repeat", Outcome: store.Outcome{Status: store.StatusRunning},
		Warm: &store.Warm{Passes: 1, Activity: "pass 2: checking the boot disk against the source (reads the whole disk)"}}
	printStatus(&b, statusView{Record: rec})
	if !strings.Contains(b.String(), "now: pass 2: checking the boot disk against the source") {
		t.Fatalf("status:\n%s", b.String())
	}
	b.Reset()
	rec.Warm.Activity = ""
	printStatus(&b, statusView{Record: rec})
	if strings.Contains(b.String(), "now:") {
		t.Fatalf("status shows an activity when there is none:\n%s", b.String())
	}
}

func TestRemotePlanSendsTheMappingAndNeedsNoSubnet(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Mapping != "lab" || req.Subnet != "" || req.VM != "app01" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: plan.Plan{Mapping: "lab"}})
	})
	if code, text := h.runRaw("plan", "--vm", "app01", "--mapping", "lab", "-o", filepath.Join(h.dir, "out.yaml")); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
}

func TestRemotePlanSendsDiskKeyReferences(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.DiskKeys) != 1 || req.DiskKeys[0].From != "env:V2V_DISK_KEY_ROOT" || req.DiskKeys[0].Device != "all" {
			t.Errorf("%v %+v", err, req.DiskKeys)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: plan.Plan{Mode: plan.ModeCold}})
	})
	if code, out := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1", "--disk-key", "all=env:V2V_DISK_KEY_ROOT"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestStatusTextShowsTheHookRuns(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	rec := store.Record{ID: "h1", Outcome: store.Outcome{Status: store.StatusSucceeded}, HookRuns: []store.HookRun{
		{Point: "beforeStop", Name: "quiesce.sh", Start: t0, End: t0.Add(4 * time.Second), ExitCode: 0},
		{Point: "afterAnswer", Name: "notify.sh", Start: t0.Add(time.Minute), End: t0.Add(time.Minute + 30*time.Second), ExitCode: 3},
		{Point: "afterFallBack", Name: "slow.sh", Start: t0.Add(2 * time.Minute), End: t0.Add(3 * time.Minute), ExitCode: -1, TimedOut: true},
	}}
	var b strings.Builder
	printStatus(&b, statusView{Record: rec})
	out := b.String()
	for _, want := range []string{
		"hooks:",
		"beforeStop  quiesce.sh  exit 0  2026-11-27T09:00:00Z to 2026-11-27T09:00:04Z",
		"afterAnswer  notify.sh  exit 3  2026-11-27T09:01:00Z to 2026-11-27T09:01:30Z",
		"afterFallBack  slow.sh  timed out  2026-11-27T09:02:00Z to 2026-11-27T09:03:00Z",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	b.Reset()
	printStatus(&b, statusView{Record: store.Record{ID: "h2"}})
	if strings.Contains(b.String(), "hooks:") {
		t.Errorf("a move with no hook runs shows no hooks section:\n%s", b.String())
	}
}

func TestRemoteKeepAsksForHoursAndShowsTheDeletionTime(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 200, store.Record{ID: "m1", Outcome: store.Outcome{Status: store.StatusFellBack},
			BareMetal: &store.BareMetalRecord{DeleteAt: time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)}})
	})
	code, out := h.runRaw("move", "keep", "m1", "--hours", "3")
	if code != 0 || f.called() != "POST /moves/m1/keep" || !strings.Contains(out, "2026-12-01T15:00:00Z") || !strings.Contains(out, "bills") {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), out)
	}
	if code, out := h.runRaw("move", "keep", "m1"); code == 0 || !strings.Contains(out, "hours") {
		t.Fatalf("keep without --hours: exit %d: %s", code, out)
	}
}

// A kept failed bare metal server shows when it is deleted, that it bills, and how to change that.
func TestStatusShowsTheKeptServersDeletionTimeAndThatItBills(t *testing.T) {
	var b strings.Builder
	rec := store.Record{ID: "m1", Outcome: store.Outcome{Status: store.StatusFellBack},
		BareMetal: &store.BareMetalRecord{FailedAt: time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC), DeleteAt: time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)}}
	printStatus(&b, statusView{Record: rec})
	for _, want := range []string{"kept stopped until 2026-12-01T15:00:00Z", "bills", "v2v move release m1", "v2v move keep m1 --hours"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "kept volumes") {
		t.Errorf("status talks of volumes:\n%s", b.String())
	}
}

func TestStatusOfABareMetalMoveShowsTargetServerProfileDrivesDriverAndCost(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rec := bmListRecord()
	rec.Plan.Target.BareMetal.Disks = []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0, DriveGB: 480}, {DiskKey: 2001, Drive: 1, DriveGB: 3200}}
	rec.Plan.Disks = []plan.Disk{{Key: 2000, Name: "disk0"}, {Key: 2001, Name: "disk1"}}
	rec.BareMetal.Ordered, rec.BareMetal.Deleted = t0, t0.Add(90*time.Minute)
	rec.BareMetal.HourlyUSD, rec.BareMetal.HourlyKnown = 2.5, true
	rec.BareMetal.DeleteAt = time.Time{}
	var b strings.Builder
	printStatus(&b, statusView{Record: rec, Now: t0.Add(10 * time.Hour)})
	for _, want := range []string{"target: bare metal server bm-1, profile mx3d-metal-16x128", "disk0 on drive 0", "disk1 on drive 1",
		"network card driver step: same-kernel, verified", "1.50 server-hours", "USD 3.75"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, b.String())
		}
	}
	var v strings.Builder
	printStatus(&v, statusView{Record: store.Record{ID: "v", Plan: plan.Plan{VM: plan.Source{Name: "x"}}}})
	if strings.Contains(v.String(), "target:") || strings.Contains(v.String(), "server-hours") {
		t.Errorf("a virtual server move shows bare metal lines:\n%s", v.String())
	}
}

func TestPlanCommandPlansABareMetalTargetWithItsChoices(t *testing.T) {
	h := newHarness(t)
	var got moves.ProposeRequest
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: plan.Plan{VM: plan.Source{Name: "app01"}}})
	})
	code, out := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1", "--target", "bare-metal", "--profile", "mx3d-metal-16x128",
		"--nic-driver", "newer-kernel", "--keep-failed-hours", "0", "--bm-drive", "2001=2", "-o", filepath.Join(h.dir, "plan.yaml"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got.TargetKind != plan.TargetBareMetal || got.Profile != "mx3d-metal-16x128" || got.NICDriver != "newer-kernel" ||
		got.KeepFailedHours == nil || *got.KeepFailedHours != 0 || len(got.BareMetalDrives) != 1 || got.BareMetalDrives[0] != (plan.BareMetalDisk{DiskKey: 2001, Drive: 2}) {
		t.Fatalf("request %+v", got)
	}
}

func TestPlanCommandPassesTheServerToReuseAndTheWipeConfirmation(t *testing.T) {
	h := newHarness(t)
	var got moves.ProposeRequest
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: plan.Plan{VM: plan.Source{Name: "app01"}}})
	})
	code, out := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1", "--target", "bare-metal", "--profile", "mx3d-metal-16x128",
		"--bm-reuse-server", "prod-db", "--bm-confirm-wipe", "-o", filepath.Join(h.dir, "plan.yaml"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got.ReuseServer != "prod-db" || !got.ConfirmWipe {
		t.Fatalf("request %+v", got)
	}
}

func TestStatusOfAMoveOnAReusedServerSaysItBillsWhetherOrNotTheMoveRuns(t *testing.T) {
	rec := bmListRecord()
	rec.BareMetal.Reused, rec.BareMetal.ServerID = true, "bm-existing"
	rec.BareMetal.Ordered, rec.BareMetal.Deleted, rec.BareMetal.DeleteAt = time.Time{}, time.Time{}, time.Time{}
	var b strings.Builder
	printStatus(&b, statusView{Record: rec, Now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)})
	for _, want := range []string{"target: reused bare metal server bm-existing", "the server already exists and bills whether or not this move runs", "no server-hours of its own", "0.00 server-hours"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "the server is deleted") {
		t.Errorf("status says the server is deleted:\n%s", b.String())
	}
}
