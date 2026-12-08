package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// fakeHooks stands in for the hooks folder: it logs each run into the world's call log as "Hook:<point>", keeps what
// the hook was given, and fails a point on request.
type fakeHooks struct {
	w *world

	mu       sync.Mutex
	inputs   []hook.Input
	names    []string
	timeouts []time.Duration
	exit     map[string]int  // point -> exit code of a failing run
	timedOut map[string]bool // point -> the run hit its limit
	lines    map[string][]string
}

func newFakeHooks(w *world) *fakeHooks {
	return &fakeHooks{w: w, exit: map[string]int{}, timedOut: map[string]bool{}, lines: map[string][]string{}}
}

func (f *fakeHooks) Run(ctx context.Context, name string, in hook.Input, timeout time.Duration, logLine func(string)) (hook.Result, error) {
	_ = f.w.log("Hook:" + in.Point)
	f.mu.Lock()
	f.inputs = append(f.inputs, in)
	f.names = append(f.names, name)
	f.timeouts = append(f.timeouts, timeout)
	code, bad := f.exit[in.Point]
	timed := f.timedOut[in.Point]
	lines := f.lines[in.Point]
	f.mu.Unlock()
	for _, l := range lines {
		logLine(l)
	}
	now := time.Now()
	switch {
	case timed:
		return hook.Result{Start: now, End: now, ExitCode: -1, TimedOut: true}, errors.New("the hook did not finish within its limit")
	case bad:
		return hook.Result{Start: now, End: now, ExitCode: code}, errExit(code)
	}
	return hook.Result{Start: now, End: now}, nil
}

type errExit int

func (e errExit) Error() string { return "the hook exited with code " + string(rune('0'+int(e))) }

func (f *fakeHooks) ran(point string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, in := range f.inputs {
		if in.Point == point {
			n++
		}
	}
	return n
}

func (f *fakeHooks) input(t *testing.T, point string) hook.Input {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, in := range f.inputs {
		if in.Point == point {
			return in
		}
	}
	t.Fatalf("hook %s did not run", point)
	return hook.Input{}
}

func allHooks() *plan.Hooks {
	return &plan.Hooks{
		BeforeFirstCopy: &plan.HookRef{Name: "drain", Timeout: "3m"},
		BeforeStop:      &plan.HookRef{Name: "stop-app"},
		AfterAnswer:     &plan.HookRef{Name: "smoke"},
		AfterFallBack:   &plan.HookRef{Name: "page"},
	}
}

func coldHooks() *plan.Hooks {
	h := allHooks()
	h.BeforeStop = nil
	return h
}

func hookRunsOf(rec store.Record) []string {
	var out []string
	for _, h := range rec.HookRuns {
		out = append(out, h.Point+":"+h.Name)
	}
	return out
}

func TestColdMoveRunsItsHooksAtTheRightPlaces(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := testPlan()
	p.VM.NICs = []plan.NIC{{Key: 4000, Label: "n", MAC: "00:50:56:aa:bb:cc", IPs: []string{"fe80::1", "10.0.0.25"}, Carried: true}}
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "c1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	mustBefore(t, w, "Hook:beforeFirstCopy", "Prepare")
	mustBefore(t, w, "Hook:beforeFirstCopy", "StartReader")
	mustBefore(t, w, "SerialConsole", "Hook:afterAnswer")
	mustBefore(t, w, "Hook:afterAnswer", "Finish")
	if fh.ran("beforeStop") != 0 || fh.ran("afterFallBack") != 0 {
		t.Errorf("a hook ran that has no place in a successful cold move: %v", w.calls)
	}
	if got := strings.Join(hookRunsOf(rec), ","); got != "beforeFirstCopy:drain,afterAnswer:smoke" {
		t.Fatalf("hook runs = %s", got)
	}
	for _, h := range rec.HookRuns {
		if h.Start.IsZero() || h.End.IsZero() || h.ExitCode != 0 || h.TimedOut {
			t.Errorf("run %+v", h)
		}
	}
	if fh.timeouts[0] != 3*time.Minute || fh.timeouts[1] != hook.DefaultTimeout {
		t.Errorf("time limits %v", fh.timeouts)
	}
	in := fh.input(t, "afterAnswer")
	tg := w.vpc.target()
	if in.MoveID != "c1" || in.VM != "app01" || in.ServerName != "app01-moved" || in.OldAddress != "10.0.0.25" ||
		in.NewAddress != tg.ip || in.NewAddress == "" || in.Step != stepConfirm || in.Point != "afterAnswer" || in.Mode != "cold" || in.Warm {
		t.Fatalf("input %+v (target %s)", in, tg.ip)
	}
	first := fh.input(t, "beforeFirstCopy")
	if first.Step != stepSnapshot || first.Point != "beforeFirstCopy" {
		t.Errorf("input %+v", first)
	}
}

func TestColdBeforeFirstCopyFailureEndsTheMoveBeforeAnythingIsRead(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	fh.exit["beforeFirstCopy"] = 3
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "hook-failed" {
		t.Fatalf("want a failed move with hook-failed, got %v %+v", err, rec.Outcome)
	}
	for _, part := range []string{"beforeFirstCopy", "drain", "exit code 3"} {
		if !strings.Contains(rec.Outcome.Error, part) {
			t.Errorf("error %q lacks %q", rec.Outcome.Error, part)
		}
	}
	if w.count("StartReader") != 0 || w.count("Prepare") != 0 || w.count("CreateTarget") != 0 {
		t.Errorf("work started after the hook failed: %v", w.calls)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind: %v", lo)
	}
	if fh.ran("afterFallBack") != 0 {
		t.Error("a move that failed before the copy has nothing to fall back from")
	}
	if len(rec.HookRuns) != 1 || rec.HookRuns[0].ExitCode != 3 || rec.HookRuns[0].End.IsZero() {
		t.Errorf("runs %+v", rec.HookRuns)
	}
}

func TestAHookThatTimesOutFailsTheMoveAndSaysSo(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	fh.timedOut["beforeFirstCopy"] = true
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.ErrorCode != "hook-failed" || !strings.Contains(rec.Outcome.Error, "timed out") {
		t.Fatalf("got %v %+v", err, rec.Outcome)
	}
	if len(rec.HookRuns) != 1 || !rec.HookRuns[0].TimedOut {
		t.Errorf("runs %+v", rec.HookRuns)
	}
}

func TestAnUnsafeOrMissingHookFailsTheMove(t *testing.T) {
	w, e := newWorld(t)
	e.d.Hooks = DirHooks{Dir: t.TempDir() + "/none"}
	p := testPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.ErrorCode != "hook-failed" || w.count("StartReader") != 0 {
		t.Fatalf("got %v %+v", err, rec.Outcome)
	}
	if len(rec.HookRuns) != 1 || rec.HookRuns[0].End.IsZero() || rec.HookRuns[0].ExitCode != -1 {
		t.Errorf("runs %+v", rec.HookRuns)
	}
}

func TestAPlanWithHooksAndNoRunnerFailsTheMove(t *testing.T) {
	_, e := newWorld(t)
	p := testPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.ErrorCode != "hook-failed" {
		t.Fatalf("got %v %+v", err, rec.Outcome)
	}
}

func TestColdAfterAnswerFailureIsAWarningAndTheMoveSucceeds(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	fh.exit["afterAnswer"] = 2
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if !hasWarning(rec, templateStart("hook-failed-after-answer")) || !hasWarning(rec, "smoke") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	if rec.Outcome.TargetInstanceID == "" {
		t.Error("the new server was removed")
	}
}

func TestHookOutputGoesToTheMoveLog(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	fh.lines["beforeFirstCopy"] = []string{"draining node 1", "done"}
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	var mu sync.Mutex
	var log []string
	_, err := e.Move(context.Background(), p, Options{Log: func(l string) { mu.Lock(); log = append(log, l); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(log, "\n")
	if !strings.Contains(text, "draining node 1") || !strings.Contains(text, "beforeFirstCopy") {
		t.Fatalf("log: %s", text)
	}
}

func TestHookOutputIsFilteredByTheEnginesRedactor(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	fh.lines["beforeFirstCopy"] = []string{"token is s3cret"}
	e.d.Hooks = fh
	e.d.Redact = func(s string) string { return strings.ReplaceAll(s, "s3cret", "[hidden]") }
	p := testPlan()
	p.Hooks = coldHooks()
	var log []string
	var mu sync.Mutex
	if _, err := e.Move(context.Background(), p, Options{Log: func(l string) { mu.Lock(); log = append(log, l); mu.Unlock() }}); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(log, "\n")
	if strings.Contains(text, "s3cret") || !strings.Contains(text, "[hidden]") {
		t.Fatalf("log: %s", text)
	}
}

func TestNoHooksInThePlanRunsNone(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil || len(rec.HookRuns) != 0 || len(fh.inputs) != 0 {
		t.Fatalf("got %v, runs %v, inputs %v", err, rec.HookRuns, fh.inputs)
	}
}

// ---- warm ----

// switchoverAfterFirstRepeat asks for the switchover when the second snapshot is taken, so the move reaches its stop.
func switchoverAfterFirstRepeat(t *testing.T, ww *warmWorld) {
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
}

func TestWarmMoveRunsItsHooksAtTheRightPlaces(t *testing.T) {
	ww := newWarmWorld(t)
	fh := newFakeHooks(ww.world)
	ww.e.d.Hooks = fh
	switchoverAfterFirstRepeat(t, ww)
	p := warmPlan()
	p.Hooks = allHooks()
	rec, err := ww.run(t, p, Options{})
	mustOK(t, ww, rec, err)
	mustBefore(t, ww.world, "Hook:beforeFirstCopy", "PrepareWarm")
	mustBefore(t, ww.world, "Hook:beforeFirstCopy", "StartReader")
	mustBefore(t, ww.world, "Hook:beforeStop", "Stop")
	mustBefore(t, ww.world, "Hook:beforeStop", "StartInPlace")
	mustBefore(t, ww.world, "SerialConsole", "Hook:afterAnswer")
	if fh.ran("afterFallBack") != 0 {
		t.Error("the fall-back hook ran on a move that did not fall back")
	}
	if n := ww.exactly("Hook:beforeStop"); n != 1 {
		t.Fatalf("beforeStop ran %d times", n)
	}
	// it runs after the last catch-up pass has decided to stop: no pass of the readers follows it but the final one
	last := -1
	for i, c := range ww.calls {
		if c == "Hook:beforeStop" {
			last = i
		}
	}
	for _, c := range ww.calls[:last] {
		if c == "Stop" {
			t.Fatalf("the source was stopped before the hook: %v", ww.calls)
		}
	}
	in := fh.input(t, "beforeStop")
	if in.Mode != "warm" || !in.Warm || in.Step != stepCatchUp || in.MoveID != warmID {
		t.Fatalf("input %+v", in)
	}
	if got := strings.Join(hookRunsOf(rec), ","); got != "beforeFirstCopy:drain,beforeStop:stop-app,afterAnswer:smoke" {
		t.Fatalf("runs %s", got)
	}
}

func TestWarmBeforeStopFailureLeavesTheSourceRunningAndTidiesUp(t *testing.T) {
	ww := newWarmWorld(t)
	fh := newFakeHooks(ww.world)
	fh.exit["beforeStop"] = 1
	ww.e.d.Hooks = fh
	switchoverAfterFirstRepeat(t, ww)
	p := warmPlan()
	p.Hooks = allHooks()
	rec, err := ww.run(t, p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "hook-failed" {
		t.Fatalf("want failed with hook-failed, got %v %+v", err, rec.Outcome)
	}
	if !strings.Contains(rec.Outcome.Error, "beforeStop") || !strings.Contains(rec.Outcome.Error, "stop-app") {
		t.Errorf("error %q", rec.Outcome.Error)
	}
	vmUntouched(t, ww)
	if ww.exactly("CreateTarget") != 0 || rec.Outcome.TargetInstanceID != "" {
		t.Errorf("a server was made: %v", ww.calls)
	}
	if lo := ww.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind: %v", lo)
	}
	if ww.exactly("Finish") != 1 {
		t.Errorf("the source was not finished: %v", ww.calls)
	}
	if fh.ran("afterFallBack") != 0 {
		t.Error("the source was never stopped, so there is no fall-back")
	}
}

func TestWarmFallBackRunsTheFallBackHookAfterTheSourceIsBackOn(t *testing.T) {
	ww := newWarmWorld(t)
	fh := newFakeHooks(ww.world)
	ww.e.d.Hooks = fh
	switchoverAfterFirstRepeat(t, ww)
	p := warmPlan()
	p.Hooks = allHooks()
	ww.failNext("StartInPlace", help.Errorf("step-convert-failed", "boom"))
	rec, err := ww.run(t, p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("want a fall-back, got %v %+v", err, rec.Outcome)
	}
	mustBefore(t, ww.world, "PowerOn", "Hook:afterFallBack")
	mustBefore(t, ww.world, "Hook:afterFallBack", "Finish")
	if fh.ran("afterAnswer") != 0 {
		t.Error("afterAnswer ran on a move that fell back")
	}
	in := fh.input(t, "afterFallBack")
	if in.Step != stepWConvert || !in.Warm {
		t.Errorf("input %+v", in)
	}
}

func TestAfterFallBackFailureIsAWarning(t *testing.T) {
	ww := newWarmWorld(t)
	fh := newFakeHooks(ww.world)
	fh.exit["afterFallBack"] = 4
	ww.e.d.Hooks = fh
	switchoverAfterFirstRepeat(t, ww)
	p := warmPlan()
	p.Hooks = allHooks()
	ww.failNext("StartInPlace", help.Errorf("step-convert-failed", "boom"))
	rec, _ := ww.run(t, p, Options{})
	if rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if !hasWarning(rec, templateStart("hook-failed-after-fallback")) || !hasWarning(rec, "page") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

// ---- Veeam ----

func TestVeeamMoveRunsItsHooksAtTheRightPlaces(t *testing.T) {
	p := veeamPlan()
	p.Hooks = coldHooks()
	w, e := newVeeamWorld(t, p)
	fh := newFakeHooks(w.world)
	e.d.Hooks = fh
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls %v", err, rec.Outcome, w.calls)
	}
	mustBefore(t, w.world, "Hook:beforeFirstCopy", "Publish")
	mustBefore(t, w.world, "CreateTarget", "Hook:afterAnswer")
	in := fh.input(t, "beforeFirstCopy")
	if in.Step != stepPresent || in.Mode != "cold" || in.NewAddress != "10.0.0.77" {
		t.Errorf("input %+v", in)
	}
}

func TestVeeamBeforeFirstCopyFailureStartsNoRestore(t *testing.T) {
	p := veeamPlan()
	p.Hooks = coldHooks()
	w, e := newVeeamWorld(t, p)
	fh := newFakeHooks(w.world)
	fh.exit["beforeFirstCopy"] = 9
	e.d.Hooks = fh
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.ErrorCode != "hook-failed" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("got %v %+v", err, rec.Outcome)
	}
	if w.count("Publish") != 0 || w.count("StartConvert") != 0 {
		t.Errorf("the restore started: %v", w.calls)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind: %v", lo)
	}
}

// ---- resume ----

func TestResumeDoesNotRunAFinishedPointAgainButRunsTheNextOne(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	id := crashedAtWith(t, w, e, p, stepConfirm)
	if fh.ran("beforeFirstCopy") != 1 {
		t.Fatalf("setup: %v", w.calls)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v", err, rec.Outcome)
	}
	if fh.ran("beforeFirstCopy") != 1 {
		t.Errorf("a finished point ran again: %v", w.calls)
	}
	if fh.ran("afterAnswer") != 1 {
		t.Errorf("afterAnswer ran %d times", fh.ran("afterAnswer"))
	}
	if got := strings.Join(hookRunsOf(rec), ","); got != "beforeFirstCopy:drain,afterAnswer:smoke" {
		t.Errorf("runs %s", got)
	}
}

func TestResumeSkipsAFinishedAfterAnswer(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	id := crashedAtWith(t, w, e, p, stepConfirm)
	rec, _ := w.st.LoadRecord(id)
	now := time.Now().UTC()
	rec.HookRuns = append(rec.HookRuns, store.HookRun{Point: "afterAnswer", Name: "smoke", Start: now, End: now})
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatal(err)
	}
	if fh.ran("afterAnswer") != 0 {
		t.Errorf("a finished hook ran again: %v", w.calls)
	}
}

func TestResumeRunsAHookThatWasStartedButNeverEndedAndSaysSo(t *testing.T) {
	w, e := newWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := testPlan()
	p.Hooks = coldHooks()
	id := crashedAtWith(t, w, e, p, stepConfirm)
	rec, _ := w.st.LoadRecord(id)
	rec.HookRuns = append(rec.HookRuns, store.HookRun{Point: "afterAnswer", Name: "smoke", Start: time.Now().UTC()})
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	var log []string
	var mu sync.Mutex
	rec, err := e.Resume(context.Background(), id, Options{Log: func(l string) { mu.Lock(); log = append(log, l); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	if fh.ran("afterAnswer") != 1 {
		t.Fatalf("afterAnswer ran %d times", fh.ran("afterAnswer"))
	}
	if !strings.Contains(strings.Join(log, "\n"), "runs again") {
		t.Errorf("the log does not say the hook runs again: %v", log)
	}
	n := 0
	for _, h := range rec.HookRuns {
		if h.Point == "afterAnswer" {
			n++
			if h.End.IsZero() {
				t.Error("the rerun has no end")
			}
		}
	}
	if n != 1 {
		t.Errorf("want one afterAnswer entry, got %d: %+v", n, rec.HookRuns)
	}
}

func TestHookOldAddressFallsBackToThePlansTargetAddress(t *testing.T) {
	p := testPlan()
	p.Target.IP = "10.0.0.77"
	p.VM.NICs = []plan.NIC{{Key: 4000, Label: "n", MAC: "00:50:56:aa:bb:cc", Carried: true}}
	if got := oldAddress(p); got != "10.0.0.77" {
		t.Errorf("no address reported: oldAddress = %q, want the plan's target address", got)
	}
	// a card address VMware Tools did report wins over the plan's
	p.VM.NICs[0].IPs = []string{"fe80::1", "10.0.0.25"}
	if got := oldAddress(p); got != "10.0.0.25" {
		t.Errorf("oldAddress = %q, want the reported address", got)
	}
	p.Target.IP = ""
	p.VM.NICs[0].IPs = nil
	if got := oldAddress(p); got != "" {
		t.Errorf("no address anywhere: oldAddress = %q", got)
	}
}
