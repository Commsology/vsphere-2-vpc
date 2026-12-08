package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitStatus(t *testing.T, st *store.FileStore, id, want string) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if rec, err := st.LoadRecord(id); err == nil && rec.Outcome.Status == want {
			return
		}
	}
	t.Fatalf("move %s never reached %s", id, want)
}

func TestStartFromPlanIDAndFromInlinePlan(t *testing.T) {
	e := newEnv(t, 0)
	saved := e.proposed(t, proposeBody)
	rec := post(e.h, "/moves", mustJSON(t, map[string]any{"mode": "cold", "planId": saved.ID}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := decode[store.Record](t, rec)
	if got.ID != "m1" || got.StartedBy != "neil@example.com (IBMid-1)" || got.Outcome.Status != store.StatusRunning {
		t.Fatalf("%+v", got)
	}
	if rec.Header().Get("Location") != Prefix+"/moves/m1" {
		t.Fatalf("Location %q", rec.Header().Get("Location"))
	}
	rec = post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "other-server", "vm-10"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("inline: status %d: %s", rec.Code, rec.Body)
	}
	if got := decode[store.Record](t, rec); got.ID != "m2" || got.Plan.Target.Name != "other-server" {
		t.Fatalf("%+v", got)
	}
}

func TestStartNeedsAPlanOrItsId(t *testing.T) {
	e := newEnv(t, 0)
	saved := e.proposed(t, proposeBody)
	rec := post(e.h, "/moves", `{"mode":"cold"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("neither: status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-start-needs-one-plan")
	if recs, _ := e.st.ListRecords(); len(recs) != 0 {
		t.Fatalf("%d moves started", len(recs))
	}
	// both is an edited plan with the id of the plan it came from, and starts with the plan as sent
	both := mustJSON(t, map[string]any{"mode": "cold", "planId": saved.ID, "plan": saved.Plan})
	if rec := post(e.h, "/moves", both); rec.Code != http.StatusAccepted {
		t.Fatalf("both: status %d: %s", rec.Code, rec.Body)
	}
}

func TestStartModeRefusals(t *testing.T) {
	e := newEnv(t, 0)
	saved := e.proposed(t, proposeBody)
	for body, code := range map[string]string{
		mustJSON(t, map[string]any{"planId": saved.ID}):                 "move-needs-cold-or-warm",
		mustJSON(t, map[string]any{"mode": "warm", "planId": saved.ID}): "move-mode-mismatch",
	} {
		rec := post(e.h, "/moves", body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d: %s", code, rec.Code, rec.Body)
		}
		wantErrorCode(t, decodeError(t, rec), code)
	}
}

func TestStartRefusedPlanAnswers422WithEveryReason(t *testing.T) {
	e := newEnv(t, 0)
	p := e.proposed(t, proposeBody).Plan
	p.Target.IP, p.Disks[1].DatastoreType = "192.168.9.9", plan.DatastoreVSAN
	rec := post(e.h, "/moves", mustJSON(t, map[string]any{"mode": "cold", "plan": p}))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := decodeError(t, rec)
	codes := map[string]bool{}
	for _, r := range body.Refusals {
		codes[r.Code] = true
		if r.Help != help.Link(r.Code) || !strings.Contains(body.Error, r.Message) {
			t.Errorf("refusal %+v not in the text %q", r, body.Error)
		}
	}
	if !codes["plan-datastore-vsan"] || !codes["ip-outside-subnet"] {
		t.Fatalf("codes %v, want both plan-datastore-vsan and ip-outside-subnet", codes)
	}
	if recs, _ := e.st.ListRecords(); len(recs) != 0 {
		t.Fatalf("a refused start left %d records", len(recs))
	}
}

func TestStartConflictsAndLimit(t *testing.T) {
	e := newEnv(t, 0)
	if rec := post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "same-name", "vm-10")); rec.Code != http.StatusAccepted {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	rec := post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "same-name", "vm-11"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("target: %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-target-in-use")
	rec = post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "another-name", "vm-10"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("vm: %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-vm-in-use")

	one := newEnv(t, 1)
	post(one.h, "/moves", one.planJSON(t, plan.ModeCold, "a", "vm-10"))
	rec = post(one.h, "/moves", one.planJSON(t, plan.ModeCold, "b", "vm-11"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("limit: %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-limit-reached")
}

func TestMoveViewShowsEveryPassAndThePredictedStop(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.runningRecord(t, "w1", true)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	rec.Passes = []store.Pass{
		{Disk: "d1", Bytes: 30 << 30, Start: t0, End: t0.Add(time.Hour), Rate: 8e6},
		{Disk: "d2", Bytes: 5 << 30, Start: t0, End: t0.Add(20 * time.Minute), Rate: 4e6},
		{Disk: "d1", Bytes: 1 << 30, Start: t0.Add(2 * time.Hour), End: t0.Add(2*time.Hour + 5*time.Minute), Rate: 3e6},
		{Disk: "d2", Bytes: 1 << 20, Start: t0.Add(2 * time.Hour), End: t0.Add(2*time.Hour + time.Minute), Rate: 1e4},
	}
	rec.Warm.Passes = 2
	rec.Warm.Stop = &store.Stop{Method: "guest", Started: t0.Add(3 * time.Hour), Answered: t0.Add(3*time.Hour + 4*time.Minute)}
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	loaded, _ := e.st.LoadRecord("w1")
	raw := get(e.h, "/moves/w1").Body.String()
	for _, name := range []string{`"total"`, `"finalPass"`, `"known"`} {
		if !strings.Contains(raw, name) {
			t.Errorf("the predicted stop has no %s field: %s", name, raw)
		}
	}
	view := decode[MoveView](t, get(e.h, "/moves/w1"))
	if len(view.Record.Passes) != 4 {
		t.Fatalf("passes %+v", view.Record.Passes)
	}
	for i, p := range view.Record.Passes {
		if p.Disk != loaded.Passes[i].Disk || p.Bytes != loaded.Passes[i].Bytes || !p.Start.Equal(loaded.Passes[i].Start) || !p.End.Equal(loaded.Passes[i].End) || p.Rate != loaded.Passes[i].Rate {
			t.Errorf("pass %d: %+v, want %+v", i, p, loaded.Passes[i])
		}
	}
	if want := moves.PredictStop(loaded); view.Predicted != want || !want.Known {
		t.Fatalf("predicted %+v, want %+v", view.Predicted, want)
	}
	if want, ok := moves.MeasuredStop(loaded); !ok || view.Measured == nil || *view.Measured != want {
		t.Fatalf("measured %v, want %v", view.Measured, want)
	}
	if view.RunHere || view.Attention != nil {
		t.Fatalf("a move no job runs: %+v", view)
	}
	cold := e.runningRecord(t, "c1", false)
	if v := decode[MoveView](t, get(e.h, "/moves/"+cold.ID)); v.Measured != nil || v.Predicted.Known {
		t.Fatalf("a cold move has no stop: %+v", v)
	}
}

func bareMetalRecord(t *testing.T, e *env, id string, bm store.BareMetalRecord) {
	t.Helper()
	rec := e.runningRecord(t, id, false)
	rec.BareMetal = &bm
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
}

func TestMoveViewOfABareMetalMoveGivesTheServerHoursAndTheEstimatedCost(t *testing.T) {
	e := newEnv(t, 0)
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	// A deleted server bills from its order until its delete, so its hours do not depend on the clock.
	bareMetalRecord(t, e, "bm1", store.BareMetalRecord{Ordered: t0, Deleted: t0.Add(3*time.Hour + 30*time.Minute), HourlyUSD: 2, HourlyKnown: true})
	view := decode[MoveView](t, get(e.h, "/moves/bm1"))
	if view.BareMetalBill == nil || view.BareMetalBill.ServerHours != 3.5 || view.BareMetalBill.EstimatedUSD != 7 || view.BareMetalBill.HourlyUSD != 2 || !view.BareMetalBill.HourlyKnown {
		t.Fatalf("bill %+v", view.BareMetalBill)
	}
	raw := get(e.h, "/moves/bm1").Body.String()
	for _, name := range []string{`"bareMetalBill"`, `"serverHours"`, `"estimatedUsd"`, `"hourlyUsd"`, `"hourlyKnown"`} {
		if !strings.Contains(raw, name) {
			t.Errorf("the answer has no %s: %s", name, raw)
		}
	}
}

func TestMoveViewOfABareMetalMoveWithNoPriceSaysSoAndStillGivesTheHours(t *testing.T) {
	e := newEnv(t, 0)
	bareMetalRecord(t, e, "bm2", store.BareMetalRecord{Ordered: time.Now().Add(-2 * time.Hour)})
	view := decode[MoveView](t, get(e.h, "/moves/bm2"))
	b := view.BareMetalBill
	if b == nil || b.HourlyKnown || b.EstimatedUSD != 0 || b.ServerHours < 2 || b.ServerHours > 2.1 {
		t.Fatalf("bill %+v", b)
	}
}

func TestMoveViewOfAServerNotOrderedYetHasNoHours(t *testing.T) {
	e := newEnv(t, 0)
	bareMetalRecord(t, e, "bm3", store.BareMetalRecord{HourlyUSD: 2.5, HourlyKnown: true})
	b := decode[MoveView](t, get(e.h, "/moves/bm3")).BareMetalBill
	if b == nil || b.ServerHours != 0 || b.EstimatedUSD != 0 || b.HourlyUSD != 2.5 {
		t.Fatalf("bill %+v", b)
	}
}

func TestMoveViewOfAnyOtherMoveHasNoBill(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.runningRecord(t, "v1", false)
	if raw := get(e.h, "/moves/"+rec.ID).Body.String(); strings.Contains(raw, "bareMetalBill") {
		t.Fatalf("a virtual server move has a bill: %s", raw)
	}
}

func TestMoveViewShowsAJobRunHereAndAList(t *testing.T) {
	e := newEnv(t, 0)
	post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "a", "vm-10"))
	if v := decode[MoveView](t, get(e.h, "/moves/m1")); !v.RunHere {
		t.Fatalf("%+v", v)
	}
	post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "b", "vm-11"))
	list := decode[[]store.Record](t, get(e.h, "/moves"))
	if len(list) != 2 {
		t.Fatalf("%d records", len(list))
	}
}

func TestSwitchoverWritesTheSameRequestFileAsTheCLI(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "w1", true)
	rec := post(e.h, "/moves/w1/switchover", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	other := store.NewFileStore(t.TempDir())
	cli := store.Record{ID: "w1", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}}
	if err := other.SaveRecord(cli); err != nil {
		t.Fatal(err)
	}
	if _, err := moves.Switchover(other, "w1"); err != nil {
		t.Fatal(err)
	}
	read := func(dir string) ([]byte, os.FileMode) {
		p := filepath.Join(dir, "moves", "w1", "switchover")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(p)
		return b, fi.Mode()
	}
	gotB, gotM := read(e.dir)
	wantB, wantM := read(other.Dir())
	if !bytes.Equal(gotB, wantB) || gotM != wantM {
		t.Fatalf("API wrote %q %v, the CLI path writes %q %v", gotB, gotM, wantB, wantM)
	}
}

func TestSwitchoverRefusals(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "c1", false)
	rec := post(e.h, "/moves/c1/switchover", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d", rec.Code)
	}
	wantErrorCode(t, decodeError(t, rec), "switchover-not-warm")
	done := e.runningRecord(t, "w1", true)
	done.Outcome.Status = store.StatusSucceeded
	_ = e.st.SaveRecord(done)
	rec = post(e.h, "/moves/w1/switchover", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d", rec.Code)
	}
	wantErrorCode(t, decodeError(t, rec), "move-not-running")
}

func TestCancelOfARunningJobEndsIt(t *testing.T) {
	e := newEnv(t, 0)
	post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "a", "vm-10"))
	rec := post(e.h, "/moves/m1/cancel", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	waitStatus(t, e.st, "m1", store.StatusFailed)
	rec = post(e.h, "/moves/m1/cancel", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-not-running")
}

func TestCancelOfMoveHeldElsewhereUsesTheCLIPath(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "local", false)
	release, err := moves.LockPid(moves.PidPath(e.dir, "local"), 31337)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	rec := post(e.h, "/moves/local/cancel", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.signals) != 1 || e.signals[0] != 31337 {
		t.Fatalf("signals %v, want [31337]", e.signals)
	}
	if ok, _ := e.st.Request("local", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
}

func TestResume(t *testing.T) {
	e := newEnv(t, 0)
	done := e.runningRecord(t, "d1", false)
	done.Outcome.Status = store.StatusSucceeded
	_ = e.st.SaveRecord(done)
	rec := post(e.h, "/moves/d1/resume", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "resume-move-finished")
	e.runningRecord(t, "held", false)
	release, err := moves.LockPid(moves.PidPath(e.dir, "held"), 31337)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	rec = post(e.h, "/moves/held/resume", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-already-running")
	if rec := post(e.h, "/moves/nope/resume", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

func TestReleaseAnswers409ForARefusal(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "d1", false)
	rec := post(e.h, "/moves/d1/release", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "release-move-succeeded")
	if rec := post(e.h, "/moves/nope/release", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

func TestLogAsText(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "m9", false)
	_ = e.st.AppendLog("m9", "one")
	_ = e.st.AppendLog("m9", "two")
	rec := get(e.h, "/moves/m9/log")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") || rec.Body.String() != "one\ntwo\n" {
		t.Fatalf("%d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec := get(e.h, "/moves/nope/log"); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

func TestEventsOfAFinishedMoveSendRecordAndEnd(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.runningRecord(t, "m9", false)
	rec.Outcome.Status = store.StatusSucceeded
	_ = e.st.SaveRecord(rec)
	got := get(e.h, "/moves/m9/events")
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %q", got.Code, got.Header().Get("Content-Type"))
	}
	body := got.Body.String()
	if !strings.HasPrefix(body, "event: record\n") || !strings.Contains(body, "event: end\n") {
		t.Fatalf("%s", body)
	}
}

func TestEventsFollowARunningMoveToItsEnd(t *testing.T) {
	e := newEnv(t, 0)
	post(e.h, "/moves", e.planJSON(t, plan.ModeCold, "a", "vm-10"))
	done := make(chan string)
	go func() { done <- get(e.h, "/moves/m1/events").Body.String() }()
	time.Sleep(50 * time.Millisecond)
	close(e.fm.gate("m1"))
	select {
	case body := <-done:
		if !strings.Contains(body, "event: end\n") {
			t.Fatalf("%s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream did not end with the move")
	}
}

// failingRunner stands in for a runner whose Start fails with an error that has no code.
type failingRunner struct{ Runner }

func (failingRunner) Start(string, plan.Plan, string) (store.Record, error) {
	return store.Record{}, errors.New("disk full")
}

func (failingRunner) StartWith(string, plan.Plan, string, runner.StartOptions) (store.Record, error) {
	return store.Record{}, errors.New("disk full")
}

func (failingRunner) Cancel(context.Context, string) (store.Record, error) {
	return store.Record{}, errors.New("disk full")
}

// The caller who closes a lost publish by hand is named to the engine, so the move's record says who confirmed it.
func TestPublishWithdrawnNamesTheCaller(t *testing.T) {
	e := newEnv(t, 0)
	e.runningRecord(t, "c1", false)
	post(e.h, "/moves/c1/publish-withdrawn", "")
	if want := "neil@example.com (IBMid-1)"; e.fm.closedBy != want {
		t.Fatalf("the engine was told %q, want %q", e.fm.closedBy, want)
	}
}

func TestAReusedServerAnotherMoveUsesIsAConflict(t *testing.T) {
	if got := statusOf("bm-reuse-in-use"); got != http.StatusConflict {
		t.Fatalf("status %d, want %d", got, http.StatusConflict)
	}
}
