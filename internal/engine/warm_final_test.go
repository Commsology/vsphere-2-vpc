package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// ---- final review: SIGTERM leaves a warm move to be resumed ----

func TestTermWithoutCancelRequestLeavesMoveResumable(t *testing.T) {
	t.Run("during a repeat pass", func(t *testing.T) {
		ww := newWarmWorld(t)
		ww.e.d.NewKey = worker.NewKeyPair
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		ww.wk.onStart = func(j reader.Job) {
			if snapOf(j) == "s1" && !j.Compare {
				cancel(ErrTerminated)
			}
		}
		rec, err := ww.runCtx(ctx, warmPlan(), Options{})
		if help.CodeOf(err) != "move-left-running" {
			t.Fatalf("err %v outcome %+v\ncalls %v", err, rec.Outcome, ww.calls)
		}
		saved, lerr := ww.st.LoadRecord(warmID)
		if lerr != nil {
			t.Fatal(lerr)
		}
		for _, r := range []store.Record{rec, saved} {
			if o := r.Outcome; o.Status != store.StatusRunning || o.FailedStep != "" || o.ErrorCode != "" || o.Error != "" {
				t.Fatalf("the move must stay running with no failure recorded: %+v", o)
			}
		}
		if saved.Step != "6-repeat" || saved.Warm.InFlight == nil || saved.Warm.InFlight.Name != "s1" {
			t.Fatalf("the record must keep the pass in flight: step %s warm %+v", saved.Step, saved.Warm)
		}
		if last := saved.Steps[len(saved.Steps)-1]; !last.End.IsZero() || last.Err != "" {
			t.Fatalf("the step must stay open, as after a crash: %+v", last)
		}
		vmUntouched(t, ww)
		if ww.index("Finish") >= 0 || ww.index("RemoveSnapshot:s1") >= 0 || ww.index("DeleteInstance:worker") >= 0 || ww.count("DeleteVolume") != 0 {
			t.Fatalf("nothing may be tidied: %v", ww.calls)
		}
		if pem, err := ww.st.LoadKey(warmID); err != nil || len(pem) == 0 {
			t.Fatalf("the worker key must be kept for the resume: %v", err)
		}
		ww.wk.onStart = nil
		ww.src.onSnapshot = func(k int) {
			if k == 2 {
				ww.request(t, "switchover")
			}
		}
		rec, err = ww.e.Resume(withDeadline(t), warmID, Options{})
		mustOK(t, ww, rec, err)
		if n := len(ww.wk.reads("s1")); n != 2 {
			t.Errorf("the pass in flight must be rejoined, not started again: %d jobs from s1", n)
		}
	})
	t.Run("with a cancel request", func(t *testing.T) {
		ww := newWarmWorld(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		ww.wk.onStart = func(j reader.Job) {
			if snapOf(j) == "s1" && !j.Compare {
				ww.request(t, "cancel")
				cancel(ErrTerminated)
			}
		}
		rec, err := ww.runCtx(ctx, warmPlan(), Options{})
		mustCancelled(t, ww, rec, err)
		vmUntouched(t, ww)
		if left := ww.vpc.leftovers(); len(left) != 0 {
			t.Fatalf("left behind: %v", left)
		}
	})
	t.Run("after the stop", func(t *testing.T) {
		ww := newWarmWorld(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		ww.src.onStop = func() { cancel(ErrTerminated) }
		ww.src.onSnapshot = func(k int) {
			if k == 1 {
				ww.request(t, "switchover")
			}
		}
		rec, err := ww.runCtx(ctx, warmPlan(), Options{})
		if err == nil || rec.Outcome.Status != store.StatusFellBack {
			t.Fatalf("err %v outcome %+v", err, rec.Outcome)
		}
		if ww.powerOns() != 1 {
			t.Errorf("the tool stopped the VM, so it must power it on before the process ends: %v", ww.calls)
		}
	})
}

// ---- final review: a cancel with no process falls back from the record ----

func TestCancelRequestWithNoProcessAfterTheStopPowersOn(t *testing.T) {
	ww := newWarmWorld(t)
	crashWarmAt(t, ww, "Read:s3")
	if rec, _ := ww.st.LoadRecord(warmID); rec.Step != "9-final-pass" {
		t.Fatalf("the move must have stopped in the final pass: %s", rec.Step)
	}
	ww.request(t, "cancel")
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 || ww.index("Finish") < 0 {
		t.Errorf("the VM must be powered on and the move's snapshots removed: %v", ww.calls)
	}
	volumesKeptAndNothingElseLeft(t, ww.world)
}

// ---- final review: a reader that died or stalls ----

func TestDeadReaderSkipsItsPassAndDoesNotBlockTheNext(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.Timeouts.Unreachable = 100 * time.Millisecond
	ww.wk.frozenSnap = "s1"
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 2:
			ww.request(t, "switchover")
		case 6:
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if !hasWarning(rec, templateStart("warm-pass-skipped")) || !hasWarning(rec, startOf(t, "reader-dead-ignored")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	if len(ww.wk.reads("s2")) != 2 {
		t.Errorf("the pass after the dead reader must run: %v", ww.calls)
	}
}

func TestFinalPassFallsBackWhenAReaderDies(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.Timeouts.Unreachable = 100 * time.Millisecond
	ww.e.d.Timeouts.Copy = time.Hour
	ww.wk.frozenSnap = "s3"
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if help.CodeOf(err) != "reader-dead" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "9-final-pass" {
		t.Fatalf("err %v outcome %+v\ncalls %v", err, rec.Outcome, ww.calls)
	}
	if ww.powerOns() != 1 {
		t.Error("the VM must be powered on again")
	}
}

func TestFinalPassHasADeadline(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.Timeouts.Copy = time.Hour
	ww.wk.slowSnap, ww.wk.slowStep = "s3", time.Minute
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if help.CodeOf(err) != "final-pass-timeout" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "9-final-pass" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 {
		t.Error("the VM must be powered on again")
	}
	if !strings.Contains(rec.Outcome.Error, "20m0s") {
		t.Errorf("the deadline is four times the plan's final pass, at least 20 minutes: %s", rec.Outcome.Error)
	}
}

// ---- final review: a check that cannot run ends the switchover ----

func TestSwitchoverEndsWhenTheCheckCannotRun(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		ww.failNext(fmt.Sprintf("Compare:s%d", k), errors.New("the worker refused the reader"))
		switch k {
		case 1:
			ww.request(t, "switchover")
		case 4:
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	if !hasWarning(rec, templateStart("switchover-ended")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	s2, _ := ww.src.snap("s2")
	s3, ok := ww.src.snap("s3")
	if !ok || s3.at.Sub(s2.at) < time.Hour {
		t.Errorf("after the switchover ended the passes run on the timer, not back to back: %v", ww.calls)
	}
}

// ---- final review: a switchover request made during catch-up does not restart it ----

func TestSwitchoverRequestDuringCatchUpIsDropped(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.rate = float64(50 * mib)
	p := warmPlan()
	p.Warm = &plan.WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 2, StopWaitMinutes: 10}
	ww.src.changes = func(k int, key int32) *vsphere.Changes {
		if k >= 2 && k <= 4 && key == 2000 {
			return &vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: 20 * gib}}}
		}
		return nil
	}
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1, 3:
			ww.request(t, "switchover")
		case 6:
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.run(t, p, Options{})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	s1, _ := ww.src.snap("s1")
	s5, ok := ww.src.snap("s5")
	if !ok || s5.at.Sub(s1.at) < time.Hour {
		t.Errorf("a request made during the catch-up must not restart the switchover after it was abandoned: %v", ww.calls)
	}
}

// ---- final review: a boot disk that grows past what its profile allows ----

func TestBootDiskGrownPast250OnAProfileOtherThanSDPStopsTheMove(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.src.setLive(func(d []vsphere.SnapshotDisk) []vsphere.SnapshotDisk { d[0].CapacityBytes = 251 * gib; return d })
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if help.CodeOf(err) != "boot-disk-grew-over-250" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	vmUntouched(t, ww)
	if ww.count("ExpandVolume") != 0 {
		t.Errorf("the boot volume must not be expanded past 250 GB: %v", ww.calls)
	}
	if left := ww.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// ---- final review: step 1 reads whether Tools runs now ----

func TestWarmPlanCheckUsesTheLiveToolsStatus(t *testing.T) {
	ww := newWarmWorld(t)
	p := windowsPlan()
	p.Mode = plan.ModeWarm
	p.Guest.ToolsRunning = true
	ww.source.info.ToolsRunning = false
	rec, err := ww.run(t, p, Options{})
	if help.CodeOf(err) != "plan-warm-windows-needs-tools" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.count("CreateWorker") != 0 {
		t.Fatal("nothing may be made")
	}
}

// ---- final review: a resume at the confirm that cannot rebuild falls back ----

func TestResumeAtConfirmThatCannotRebuildFallsBack(t *testing.T) {
	for name, breakIt := range map[string]func(ww *warmWorld){
		"key missing":            func(ww *warmWorld) { _ = ww.st.DeleteKey(warmID) },
		"host addresses refused": func(ww *warmWorld) { ww.failNext("HostAddresses", errors.New("vCenter refused the call")) },
	} {
		t.Run(name, func(t *testing.T) {
			ww := newWarmWorld(t)
			crashWarmAt(t, ww, "Probe:10.0.0.77:22")
			breakIt(ww)
			rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
			if err == nil || rec.Outcome.Status != store.StatusFellBack {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			if ww.powerOns() != 1 || ww.index("StopInstance:target") < 0 {
				t.Errorf("the source must be powered on and the new server stopped: %v", ww.calls)
			}
		})
	}
}

// ---- final review: a passed check is a note ----

func TestPassedCheckIsANote(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	found := false
	for _, n := range rec.Notes {
		if strings.HasPrefix(n, startOf(t, "note-cbt-check-passed")) {
			found = true
		}
	}
	if !found {
		t.Errorf("notes %v", rec.Notes)
	}
}

// startOf is templateStart for a code that must be in the table.
func startOf(t *testing.T, code string) string {
	t.Helper()
	if _, ok := help.Lookup(code); !ok {
		t.Fatalf("the table has no code %s", code)
	}
	return templateStart(code)
}

// ---- final review: a reader start the worker refuses (an earlier reader would not die) skips the pass ----

func TestRefusedReaderStartSkipsThePass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.failNext("Read:s1", errors.New("an earlier v2v-reader still has /dev/vdb open after 30 s"))
		case 2:
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if !hasWarning(rec, templateStart("warm-pass-skipped")) || ww.index("RemoveSnapshot:s1") < 0 {
		t.Errorf("the pass must be skipped and its snapshot removed: warnings %v", rec.Warnings)
	}
	if len(ww.wk.reads("s2")) != 2 {
		t.Errorf("the next pass must run: %v", ww.calls)
	}
}

// The move log says a pass is left for resume when the control process is asked to end, not that the step failed (#114).
func TestTermDuringARepeatPassIsLoggedAsLeftForResumeNotAsAFailure(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			cancel(ErrTerminated)
		}
	}
	var log []string
	_, err := ww.runCtx(ctx, warmPlan(), Options{Log: func(l string) { log = append(log, l) }})
	if help.CodeOf(err) != "move-left-running" {
		t.Fatalf("err %v", err)
	}
	all := strings.Join(log, "\n")
	if strings.Contains(all, "failed") || strings.Contains(all, "context canceled") {
		t.Fatalf("the log reports a failure:\n%s", all)
	}
	if !strings.Contains(all, "step 6-repeat left for resume") {
		t.Fatalf("the log does not say the pass is left for resume:\n%s", all)
	}
}

// While a pass copies and while its boot disk is checked against the source, the record says what the move is doing,
// and says nothing once the pass has ended, so status never shows a stale pass count and rate alone (#115).
func TestRecordNamesTheActivityOfAPassInFlight(t *testing.T) {
	ww := newWarmWorld(t)
	var copying, checking string
	ww.wk.onStart = func(j reader.Job) {
		rec, err := ww.st.LoadRecord(warmID)
		if err != nil || rec.Warm == nil || snapOf(j) != "s1" {
			return
		}
		if j.Compare {
			checking = rec.Warm.Activity
		} else {
			copying = rec.Warm.Activity
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if !strings.Contains(copying, "pass 2") || !strings.Contains(copying, "copying") {
		t.Errorf("activity while copying: %q", copying)
	}
	if !strings.Contains(checking, "pass 2") || !strings.Contains(checking, "checking the boot disk against the source") {
		t.Errorf("activity during the check: %q", checking)
	}
	if rec.Warm.Activity != "" {
		t.Errorf("activity after the move: %q", rec.Warm.Activity)
	}
}

// While a pass's boot disk is checked, the record's rate is the rate of the pass whose bytes the status shows (#115).
func TestRateBelongsToThePassBeingCheckedNotThePreviousOne(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.rate = float64(100 * mib)
	var during float64
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) != "s1" {
			return
		}
		if !j.Compare {
			ww.wk.rate = float64(10 * mib) // pass 2 copies ten times slower than pass 1
			return
		}
		if rec, err := ww.st.LoadRecord(warmID); err == nil && rec.Warm != nil {
			during = rec.Warm.LastRate
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if during == 0 || during > float64(20*mib) {
		t.Fatalf("rate shown during the check is %.1f MiB/s, want pass 2's rate near 10", during/float64(mib))
	}
}
