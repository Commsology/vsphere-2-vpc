package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// stopDuringPass2 runs a warm move and ends the control process during the copy of pass 2 (snapshot s1), as a SIGTERM
// does, and returns the pass's start time and the record that was left.
func stopDuringPass2(t *testing.T, ww *warmWorld) (passStart time.Time, saved store.Record) {
	t.Helper()
	ww.e.d.NewKey = worker.NewKeyPair
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			passStart = ww.clock.Now()
			cancel(ErrTerminated)
		}
	}
	_, err := ww.runCtx(ctx, warmPlan(), Options{})
	if help.CodeOf(err) != "move-left-running" {
		t.Fatalf("err %v", err)
	}
	saved, err = ww.st.LoadRecord(warmID)
	if err != nil {
		t.Fatal(err)
	}
	ww.wk.onStart = nil
	return passStart, saved
}

// A pass resumed after a restart shows what it is doing now, not the text the earlier process saved (#124).
func TestAResumedPassResetsItsActivityText(t *testing.T) {
	ww := newWarmWorld(t)
	_, saved := stopDuringPass2(t, ww)
	if !strings.Contains(saved.Warm.Activity, "pass 2") {
		t.Fatalf("setup: the record should name the pass in flight: %q", saved.Warm.Activity)
	}
	var during string
	ww.wk.onStatus = func() {
		if rec, err := ww.st.LoadRecord(warmID); err == nil && rec.Warm != nil && during == "" {
			during = rec.Warm.Activity
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	if during == saved.Warm.Activity || !strings.Contains(during, "pass 2") || !strings.Contains(during, "restart") {
		t.Fatalf("activity while the resumed pass runs: %q (before the restart: %q)", during, saved.Warm.Activity)
	}
}

// The warning for a pass that did not run after a restart names the pass's start, not the start of the repeat step,
// which is hours earlier (#85).
func TestSkippedResumedPassWarningShowsThePassTimeNotTheStepTime(t *testing.T) {
	ww := newWarmWorld(t)
	passStart, saved := stopDuringPass2(t, ww)
	var stepStart time.Time
	for _, s := range saved.Steps {
		if s.Name == stepRepeat {
			stepStart = s.Start
		}
	}
	if !stepStart.Before(passStart.Add(-time.Minute)) {
		t.Fatalf("setup: the pass (%v) must start well after its step (%v)", passStart, stepStart)
	}
	boot, data := ww.devices()
	ww.wk.setReaderErr(boot, "the read failed")
	ww.wk.setReaderErr(data, "the read failed")
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.wk.setReaderErr(boot, "")
			ww.wk.setReaderErr(data, "")
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	var skipped string
	for _, w := range rec.Warnings {
		if strings.Contains(w, "did not run") {
			skipped = w
		}
	}
	if !strings.Contains(skipped, passStart.UTC().Format(time.RFC3339)) || strings.Contains(skipped, stepStart.UTC().Format(time.RFC3339)) {
		t.Fatalf("warning %q, want the pass's start %s, not the step's %s", skipped, passStart.UTC().Format(time.RFC3339), stepStart.UTC().Format(time.RFC3339))
	}
}

// After a successful warm move the record carries the catch-up count (a number, also when no catch-up pass was made)
// and the switchover is no longer catching up (#85).
func TestSucceededWarmMoveRecordsTheCatchUpCountAndEndsTheSwitchover(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if rec.Warm.Switchover == "catching-up" || rec.Warm.Switchover == "" {
		t.Fatalf("switchover after success: %q", rec.Warm.Switchover)
	}
	b, err := json.Marshal(rec.Warm)
	if err != nil || !strings.Contains(string(b), `"catchUpPasses":`) {
		t.Fatalf("the record has no catch-up count: %s %v", b, err)
	}
}

// Each pass record says which pass it belongs to, so status can tell the pass in flight from the last finished one (#85).
func TestPassRecordsNameTheirPass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	seen := map[int]bool{}
	for _, p := range rec.Passes {
		if p.Pass < 1 {
			t.Fatalf("a pass record names no pass: %+v", p)
		}
		seen[p.Pass] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("passes seen %v", seen)
	}
}
