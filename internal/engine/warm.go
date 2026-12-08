package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/warm"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// requestPoll is how often a waiting warm move looks for a switchover or cancel request.
const requestPoll = 5 * time.Second

const bytesPerGiB = int64(1) << 30

// stopPending is the stop method saved before Source.Stop is called. A move that ends or stops while it is set may
// have stopped the source, so the fallback powers it on (D31); PowerOn is harmless on a running VM.
const stopPending = "pending"

// stopMargin is how long Source.Stop may take beyond the plan's wait for the guest, for the power-off after it.
const stopMargin = 5 * time.Minute

// The values of store.Warm.Switchover.
const (
	switchoverRequested  = "requested"
	switchoverCatchingUp = "catching-up"
	switchoverAbandoned  = "abandoned"
	switchoverCompleted  = "completed"
)

// ErrTerminated is the cause the control process gives its context when it was asked to end (SIGTERM), not to cancel
// the move (SIGINT or a cancel request). A warm move that is copying then leaves its record running, as a crash would,
// so that move resume continues it.
var ErrTerminated = help.Errorf("process-terminated")

// warmSettings are the plan's warm settings with the defaults filled in.
func warmSettings(p plan.Plan) plan.WarmSettings {
	var s plan.WarmSettings
	if p.Warm != nil {
		s = *p.Warm
	}
	return s.WithDefaults()
}

// MoveWarm runs a warm move (spec 5.2 steps 1 to 11): the first copy of the running VM, a copy of its changes on a
// timer, and, once a switchover is requested and a copy has been checked against the source, catch-up passes, the
// stop, the final pass and the cold move's steps from the conversion on. It returns when the move ends, with the
// record. A failure from the stop on falls back: the target volumes are kept and the source is powered on again if
// the tool stopped it (D31). Before the stop the VM is never touched beyond its tracking setting and the move's
// snapshots. A vSphere VM planned onto a bare metal server moves onto its drives (executeBMWarm).
func (e *Engine) MoveWarm(ctx context.Context, p plan.Plan, opts Options) (store.Record, error) {
	id := opts.ID
	if id == "" {
		id = e.d.NewID()
	}
	r := newRun(e, ctx, opts, id)
	r.sd = warmSteps
	switch {
	case p.IsAgent():
		// the agent move has no vCenter: it is told apart before the vSphere warm move's first step reads one
		r.sd, r.kind = agentSteps, p.SourceKind()
	case bareMetalMove(p):
		r.sd = bmWarmSteps
	}
	r.ws = warmSettings(p)
	r.pollCancel = r.cancelRequested
	r.tags = p.Target.Tags
	r.rec = store.Record{ID: id, StartedBy: opts.StartedBy, Source: opts.Source, Started: e.d.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}, Warm: &store.Warm{}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	// the keys are read, and their values hidden, before the first line is logged
	keyErr := r.loadKeys(p)
	r.logf("warm move %s of %s started", id, p.VM.Name)
	if keyErr != nil {
		return e.conclude(ctx, r, p, r.step(stepPlan, func() error { return keyErr }))
	}
	if r.agent() {
		return e.conclude(ctx, r, p, r.executeAgent(p))
	}
	if r.bareMetal() {
		return e.conclude(ctx, r, p, r.executeBMWarm(p))
	}
	return e.conclude(ctx, r, p, r.executeWarm(p))
}

func (r *run) executeWarm(p plan.Plan) error {
	if err := r.runSteps(p, []stepDef{{stepPlan, r.stepPlanWarm}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes},
		{stepAttach, r.stepAttach}, {stepFirstCopy, r.stepFirstCopy}}); err != nil {
		return err
	}
	return r.warmFrom(p, stepRepeat)
}

// warmFrom runs the repeat and catch-up loop from step from (6 or 7), then steps 8 to 13.
func (r *run) warmFrom(p plan.Plan, from string) error {
	if err := r.warmLoop(p, from); err != nil {
		return err
	}
	return r.runSteps(p, r.warmFinalSteps())
}

// warmFinalSteps are steps 8 to 13. Each first looks at the context and for a cancel request, so a cancel after the
// stop falls back at once.
func (r *run) warmFinalSteps() []stepDef {
	steps := []stepDef{{stepStop, r.stepStop}, {stepFinalPass, r.stepFinalPass}, {stepWConvert, r.stepConvert},
		{stepWDetach, r.stepDetach}, {stepWVSI, r.stepVSI}, {stepWConfirm, r.stepConfirmWarm}}
	if r.bareMetal() {
		steps = r.bmFinalSteps()
	}
	return r.checkedBefore(steps)
}

// checkedBefore makes each step first look at the context and for a cancel request.
func (r *run) checkedBefore(steps []stepDef) []stepDef {
	for i := range steps {
		fn := steps[i].fn
		steps[i].fn = func(p plan.Plan) error {
			if err := r.ctx.Err(); err != nil {
				return err
			}
			if err := r.cancelRequested(); err != nil {
				return err
			}
			return fn(p)
		}
	}
	return steps
}

// warmLoop alternates step 6 and step 7 until a catch-up decides to stop the source. A catch-up that ends without
// stopping it (abandoned, Tools not running, a failed probe) goes back to step 6, and the timer carries on (D32).
func (r *run) warmLoop(p plan.Plan, from string) error {
	for {
		if from != stepCatchUp {
			if err := r.step(stepRepeat, func() error { return r.repeat() }); err != nil {
				return err
			}
		}
		from = ""
		stop := false
		if err := r.step(stepCatchUp, func() (err error) {
			if stop, err = r.catchUp(p); err != nil || !stop {
				return err
			}
			if r.bareMetal() {
				if stop, err = r.bmKernelUnchanged(p); err != nil || !stop {
					return err
				}
			}
			// the last catch-up has decided to stop the source; the hook runs before it is stopped, and its failure ends the move
			// with the source still running
			if err = r.hookBefore(p, pointBeforeStop); err != nil {
				stop = false
				r.abandonSwitchover()
			}
			return err
		}); err != nil {
			return err
		}
		if stop {
			return nil
		}
	}
}

// Step 1 of a warm move: as the cold move's, but the VM may be running. A suspended VM is refused.
func (r *run) stepPlanWarm(p plan.Plan) error {
	if p.SourceKind() == plan.SourceVeeam || p.SourceKind() == plan.SourceOVA {
		return help.Errorf("move-warm-needs-vsphere")
	}
	if p.Mode != plan.ModeWarm {
		return help.Errorf("move-needs-warm")
	}
	p, info, err := r.describeWarm(p)
	if err != nil {
		return err
	}
	return r.checkPlan(p, info)
}

// describeWarm reads the VM of a warm move, which may be running, and refuses one that is suspended or whose snapshots
// block tracking. The plan it gives back, and the record's, say whether VMware Tools runs now.
func (r *run) describeWarm(p plan.Plan) (plan.Plan, source.VMInfo, error) {
	info, err := r.e.d.Source.Describe(r.ctx, p.VM.MoRef)
	if err != nil {
		return p, info, err
	}
	if info.PowerState == stateSuspended {
		return p, info, help.Errorf("vm-suspended", p.VM.MoRef)
	}
	if !info.ChangeTracking && info.SnapshotCount > 0 {
		return p, info, help.Errorf("snapshot-blocks-tracking", p.VM.MoRef, info.SnapshotCount)
	}
	// the plan says whether Tools ran when it was made; the check uses whether it runs now
	p.Guest.ToolsRunning = info.ToolsRunning
	r.mu.Lock()
	r.rec.Plan.Guest.ToolsRunning = info.ToolsRunning
	r.mu.Unlock()
	r.save()
	return p, info, nil
}

// Step 5: switch tracking on if the VM has no snapshots, take the first snapshot, copy from it as the cold move does
// (the zero-fill rule unchanged), then remove it. The record keeps its disks and change IDs for the next pass.
func (r *run) stepFirstCopy(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	d := r.e.d
	r.prepared = source.Prepared{MoRef: p.VM.MoRef, MoveID: r.id}
	r.snapshotTried = true
	start := d.Now()
	prep, err := d.Source.PrepareWarm(r.ctx, p.VM.MoRef, r.id)
	if err != nil {
		return err
	}
	r.prepared = prep
	snap := prep.Snapshot
	r.setWarm(func(w *store.Warm) {
		w.PassSeq++
		w.EnabledTracking, w.InFlight, w.InFlightPass = prep.EnabledTracking, &snap, fmt.Sprintf("%s-%d", r.id, w.PassSeq)
		w.InFlightStart = start.UTC()
	})
	copy := func() error { return r.stepCopy(p) }
	if r.bareMetal() {
		// a server that restarted is reinitialized and the first copy runs again, under a new pass id (D123)
		copy = func() error { return r.copyUntilNoRestart(p, func() error { return r.stepCopy(p) }) }
	}
	if err := copy(); err != nil {
		r.stopBMReaders(p)
		return err
	}
	return r.endFirstCopy(start)
}

// resumeFirstCopy is step 5 for a move whose first-copy readers are already running.
func (r *run) resumeFirstCopy(p plan.Plan) error {
	resume := r.resumeCopy
	if r.bareMetal() {
		resume = r.resumeBMFirstCopy
	}
	if err := resume(p); err != nil {
		r.stopBMReaders(p)
		return err
	}
	return r.endFirstCopy(r.stepStart())
}

func (r *run) stepStart() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.rec.Steps); n > 0 {
		return r.rec.Steps[n-1].Start
	}
	return r.e.d.Now()
}

func (r *run) endFirstCopy(start time.Time) error {
	snap := r.prepared.Snapshot
	r.mu.Lock()
	var bytes int64
	for _, ps := range r.rec.Passes {
		bytes += ps.Bytes
	}
	r.mu.Unlock()
	r.removeSnapshot(snap)
	took := r.e.d.Now().Sub(start)
	r.setWarm(func(w *store.Warm) {
		w.LastSnapshot, w.InFlight = &snap, nil
		w.Passes++
		if took > 0 && bytes > 0 {
			w.LastRate = float64(bytes) / took.Seconds()
		}
		w.NextPassAt = start.Add(r.interval()).UTC()
	})
	return nil
}

func (r *run) interval() time.Duration { return time.Duration(r.ws.IntervalMinutes) * time.Minute }

// Step 6: wait for the timer or a request, and copy the changes on each timer. It ends when a switchover is requested
// and a copy has been checked against the source; until a check has passed, a switchover request makes the passes
// run at once. A cancel request ends the move.
func (r *run) repeat() error {
	if err := r.rejoin(); err != nil {
		return err
	}
	for {
		switchover, err := r.waitForPass()
		if err != nil {
			return err
		}
		if switchover && r.warmState().Checked {
			return nil
		}
		if err := r.repeatPass(switchover); err != nil {
			return err
		}
	}
}

// waitForPass waits until the next pass is due or a switchover is under way, looking for requests every 5 seconds.
// It reports whether a switchover is under way.
func (r *run) waitForPass() (bool, error) {
	d := r.e.d
	for {
		if err := r.ctx.Err(); err != nil {
			return false, err
		}
		if err := r.cancelRequested(); err != nil {
			return false, err
		}
		if err := r.takeSwitchoverRequest(); err != nil {
			return false, err
		}
		w := r.warmState()
		if w.Switchover == switchoverRequested || w.Switchover == switchoverCatchingUp {
			return true, nil
		}
		now := d.Now()
		if !now.Before(w.NextPassAt) {
			return false, nil
		}
		wait := w.NextPassAt.Sub(now)
		if wait > requestPoll {
			wait = requestPoll
		}
		select {
		case <-r.ctx.Done():
			return false, r.ctx.Err()
		case <-d.After(wait):
		}
	}
}

// cancelRequested is a cancelled error when the move has a cancel request.
func (r *run) cancelRequested() error {
	ok, err := r.e.d.Store.Request(r.id, "cancel")
	if err != nil {
		return err
	}
	if ok {
		r.logf("move %s has a cancel request", r.id)
		return help.Wrap("move-cancelled", context.Canceled)
	}
	return nil
}

// takeSwitchoverRequest records a switchover request and then removes its file, so that a request made after the
// switchover is abandoned starts it again.
func (r *run) takeSwitchoverRequest() error {
	d := r.e.d
	ok, err := d.Store.Request(r.id, "switchover")
	if err != nil || !ok {
		return err
	}
	r.setWarm(func(w *store.Warm) { w.Switchover, w.CatchUpPasses = switchoverRequested, 0 })
	r.logf("move %s: switchover requested", r.id)
	return d.Store.ClearRequest(r.id, "switchover")
}

// repeatPass is one pass of step 6. A pass that fails without ending the move is skipped with a warning: the VM keeps
// running and the next pass is at the next timer. The changes it missed are read by the next pass, because the last
// snapshot only moves on when a pass finishes. A skipped pass that a switchover was waiting for ends the switchover.
func (r *run) repeatPass(forSwitchover bool) error {
	start := r.e.d.Now()
	r.checkErr = nil
	err := r.onePass(start, !r.warmState().Checked)
	if err != nil {
		if restarted, rerr := r.bmPassFailed(r.curPlan(), err); restarted {
			return rerr
		}
	}
	if err == nil {
		// a check that did not run cannot let the switchover go on, so it ends, and the passes go back to the timer
		// instead of following each other at once
		if forSwitchover && r.checkErr != nil {
			r.endSwitchover(r.checkErr)
		}
		return nil
	}
	if r.fatal(err) {
		return err
	}
	next := start.Add(r.interval()).UTC()
	r.warn(help.New("warm-pass-skipped", start.UTC().Format(time.RFC3339), err, next.Format(time.RFC3339)))
	r.setWarm(func(w *store.Warm) { w.NextPassAt = next })
	if forSwitchover {
		r.endSwitchover(err)
	}
	return nil
}

// onePass takes a snapshot, reads what changed in it and removes it. check runs the byte-for-byte check after the copy.
func (r *run) onePass(start time.Time, check bool) error {
	snap, err := r.nextSnapshot()
	if err != nil {
		return err
	}
	reads, err := r.passReads(snap)
	if err != nil {
		r.removeSnapshot(snap)
		return err
	}
	return r.copyPass(snap, reads, start, check)
}

// fatal is whether a pass's error ends the move: a cancel, disks that were added or removed, a boot disk that grew
// past what its volume profile allows, a disk that grew past its bare metal drive, or a bare metal server that
// restarted a second time.
func (r *run) fatal(err error) bool {
	code := help.CodeOf(err)
	return r.ctx.Err() != nil || errors.Is(err, context.Canceled) || code == "vm-disks-changed" || code == "boot-disk-grew-over-250" ||
		code == "bm-disk-grew-past-drive" || code == "bm-server-restarted-again"
}

// Step 7: probe what changed since the last pass and let warm.Decide choose: another pass with the VM running, the
// stop, or giving up the switchover without stopping the VM (D32). It reports whether to stop the source.
func (r *run) catchUp(p plan.Plan) (bool, error) {
	if err := r.rejoin(); err != nil {
		return false, err
	}
	r.setWarm(func(w *store.Warm) { w.Switchover = switchoverCatchingUp })
	// a second request made after this switchover began asks for nothing new
	r.clearSwitchoverRequest()
	made := r.warmState().CatchUpPasses
	for {
		if err := r.ctx.Err(); err != nil {
			return false, err
		}
		if err := r.cancelRequested(); err != nil {
			return false, err
		}
		start := r.e.d.Now()
		probe, err := r.nextSnapshot()
		if err != nil {
			return false, r.endSwitchoverOr(err)
		}
		reads, err := r.passReads(probe)
		if err != nil {
			r.removeSnapshot(probe)
			return false, r.endSwitchoverOr(err)
		}
		changed := readBytes(reads)
		w := r.warmState()
		last := lastPass(w.LastRate)
		switch warm.Decide(made, changed, last, r.ws) {
		case warm.MakePass:
			if err := r.copyPass(probe, reads, start, false); err != nil {
				if restarted, rerr := r.bmPassFailed(p, err); restarted {
					// the switchover stays under way: step 6 makes the full copy of the reinitialized server and checks
					// it at once, and the catch-up starts again
					return false, rerr
				}
				return false, r.endSwitchoverOr(err)
			}
			made++
			r.setWarm(func(w *store.Warm) { w.CatchUpPasses = made })
		case warm.Abandon:
			r.removeSnapshot(probe)
			took, _ := warm.Predict(changed, last)
			r.warn(help.New("catch-up-not-converging", sizeText(changed), took.Round(time.Second), sizeText(int64(w.LastRate))+"/s", r.ws.IntervalMinutes))
			r.abandonSwitchover()
			r.logf("move %s: switchover abandoned after %d catch-up passes", r.id, made)
			return false, nil
		default:
			r.removeSnapshot(probe)
			if p.Guest.IsWindows() {
				running, err := r.e.d.Source.ToolsRunning(r.ctx, p.VM.MoRef)
				if err != nil {
					r.logf("move %s: could not read whether VMware Tools runs: %v", r.id, err)
				}
				if err != nil || !running {
					r.warn(help.New("switchover-tools-stopped", p.VM.Name))
					r.abandonSwitchover()
					return false, nil
				}
			}
			return true, nil
		}
	}
}

// endSwitchoverOr ends the switchover without stopping the VM, unless err ends the move.
func (r *run) endSwitchoverOr(err error) error {
	if r.fatal(err) {
		return err
	}
	r.endSwitchover(err)
	return nil
}

func (r *run) endSwitchover(err error) {
	r.warn(help.New("switchover-ended", err))
	r.abandonSwitchover()
}

// abandonSwitchover ends the switchover without stopping the VM. A switchover request made while it ran is dropped, so
// the abandoned switchover does not start again at once: a new request after this one starts it again.
func (r *run) abandonSwitchover() {
	r.setWarm(func(w *store.Warm) { w.Switchover = switchoverAbandoned })
	r.clearSwitchoverRequest()
}

func (r *run) clearSwitchoverRequest() {
	if err := r.e.d.Store.ClearRequest(r.id, "switchover"); err != nil {
		r.logf("move %s: could not remove the switchover request: %v", r.id, err)
	}
}

// lastPass is the speed of the last pass over all disks as warm.Decide takes it, or nil when none is known.
func lastPass(rate float64) *warm.Pass {
	if rate <= 0 {
		return nil
	}
	return &warm.Pass{Bytes: int64(math.Round(rate * 1000)), Took: 1000 * time.Second}
}

// Step 8: stop the source: a clean shutdown through VMware Tools, or a power-off if it does not stop in time. The stop
// is saved as pending before the call and with its method after it. The call does not use the move's context: a
// cancel while the guest shuts down would otherwise end it with no method, though the guest still stops. A cancel is
// seen at the next step, which falls back.
func (r *run) stepStop(p plan.Plan) error {
	started := r.e.d.Now().UTC()
	r.setWarm(func(w *store.Warm) { w.Stop = &store.Stop{Started: started, Method: stopPending} })
	wait := time.Duration(r.ws.StopWaitMinutes) * time.Minute
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), wait+stopMargin)
	defer cancel()
	method, err := r.e.d.Source.Stop(ctx, p.VM.MoRef, wait)
	if method == "" {
		// a stop that failed, or said nothing, may still have stopped the guest: the stop stays pending and the
		// fallback powers it on
		if err == nil {
			err = help.Errorf("stop-no-method", p.VM.Name)
		}
		return err
	}
	r.setWarm(func(w *store.Warm) {
		st := *w.Stop
		st.Method = string(method)
		w.Stop = &st
	})
	r.logf("move %s: the source was stopped (%s)", r.id, method)
	return err
}

// Step 9: the final pass, from a snapshot of the stopped source. Its readers have a deadline taken from the plan, so a
// stalled reader cannot keep the VM off: when it passes the step fails and the move falls back.
func (r *run) stepFinalPass(p plan.Plan) error {
	r.passLimit = finalPassLimit(r.ws)
	defer func() { r.passLimit = 0 }()
	start := r.e.d.Now()
	snap, err := r.nextSnapshot()
	if err != nil {
		return err
	}
	reads, err := r.passReads(snap)
	if err != nil {
		r.removeSnapshot(snap)
		return err
	}
	return r.copyPass(snap, reads, start, false)
}

// minFinalPassLimit is the shortest deadline the final pass gets.
const minFinalPassLimit = 20 * time.Minute

// finalPassLimit is how long the final pass's readers may take: four times the plan's expected final pass, and at least
// 20 minutes.
func finalPassLimit(ws plan.WarmSettings) time.Duration {
	return max(4*time.Duration(ws.FinalPassMinutes)*time.Minute, minFinalPassLimit)
}

// Step 13: the cold move's confirm; the time the new server answered ends the measured stop.
func (r *run) stepConfirmWarm(p plan.Plan) error {
	if err := r.stepConfirm(p); err != nil {
		return err
	}
	r.stopAnswered()
	r.hookAfter(r.ctx, p, pointAfterAnswer, stepWConfirm, "hook-failed-after-answer")
	return nil
}

// stopAnswered records that the new server answered now, which ends the measured stop.
func (r *run) stopAnswered() {
	answered := r.e.d.Now().UTC()
	r.setWarm(func(w *store.Warm) {
		if w.Stop != nil {
			st := *w.Stop
			st.Answered = answered
			w.Stop = &st
		}
	})
}

// nextSnapshot reads the ESXi host addresses again, since a vMotion may have moved the VM, takes the next snapshot and
// checks that the VM still has the plan's disks.
func (r *run) nextSnapshot() (vsphere.MoveSnapshot, error) {
	d := r.e.d
	hosts, err := d.Source.HostAddresses(r.ctx)
	if err != nil {
		return vsphere.MoveSnapshot{}, err
	}
	r.hosts = hosts
	snap, err := d.Source.Snapshot(r.ctx, r.prepared)
	if err != nil {
		return vsphere.MoveSnapshot{}, err
	}
	if err := r.checkDisks(snap); err != nil {
		r.removeSnapshot(snap)
		return vsphere.MoveSnapshot{}, err
	}
	return snap, nil
}

// checkDisks ends the move when a disk was added or removed, or shrank (D34).
func (r *run) checkDisks(snap vsphere.MoveSnapshot) error {
	p := r.curPlan()
	prev := r.warmState().LastSnapshot
	changed := func(why string) error { return help.Errorf("vm-disks-changed", p.VM.MoRef, why) }
	if len(snap.Disks) != len(p.Disks) {
		return changed(fmt.Sprintf("it has %d disks and the plan has %d", len(snap.Disks), len(p.Disks)))
	}
	for _, dk := range p.Disks {
		sd, ok := snap.Disk(dk.Key)
		if !ok {
			return changed(fmt.Sprintf("disk %s (key %d) is gone", dk.Name, dk.Key))
		}
		if sd.CapacityBytes < prevCapacity(dk, prev) {
			return changed(fmt.Sprintf("disk %s shrank to %d bytes", dk.Name, sd.CapacityBytes))
		}
	}
	return nil
}

// prevCapacity is a disk's size at the last pass, or the plan's size when no pass holds it.
func prevCapacity(dk plan.Disk, prev *vsphere.MoveSnapshot) int64 {
	if prev != nil {
		if pd, ok := prev.Disk(dk.Key); ok {
			return pd.CapacityBytes
		}
	}
	return dk.SizeBytes
}

// diskRead is what one pass reads of one disk.
type diskRead struct {
	disk plan.Disk
	ch   vsphere.Changes
	size int64
}

func readBytes(reads []diskRead) int64 {
	var n int64
	for _, rd := range reads {
		if rd.ch.Whole {
			n += rd.size
			continue
		}
		for _, a := range rd.ch.Areas {
			n += a.Length
		}
	}
	return n
}

// passReads works out what a pass reads of each disk: the areas that changed since the last pass, or the whole disk
// when it grew (its volume is expanded first), when a check found a difference, or when vSphere cannot say.
func (r *run) passReads(snap vsphere.MoveSnapshot) ([]diskRead, error) {
	w := r.warmState()
	var out []diskRead
	for _, dk := range bootFirst(r.curPlan()) {
		sd, _ := snap.Disk(dk.Key)
		whole := vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: sd.CapacityBytes}}, Whole: true}
		var ch vsphere.Changes
		switch {
		case sd.CapacityBytes > prevCapacity(dk, w.LastSnapshot):
			if err := r.growDisk(dk, sd.CapacityBytes); err != nil {
				return nil, err
			}
			ch = whole
			r.note(help.New("note-disk-read-whole", dk.Name, fmt.Sprintf("it grew to %d bytes", sd.CapacityBytes)))
		case w.FullCopyNext:
			ch = whole
		default:
			var err error
			if ch, err = r.e.d.Source.Changes(r.ctx, snap, w.LastSnapshot, dk.Key); err != nil {
				return nil, err
			}
			if ch.Whole {
				r.note(help.New("note-disk-read-whole", dk.Name, ch.Cause))
			}
		}
		out = append(out, diskRead{disk: dk, ch: ch, size: sd.CapacityBytes})
	}
	return out, nil
}

// growDisk expands the volume of a disk that grew to its new size rounded up to GB, waits until VPC and the worker
// both see the new size, and keeps the new size in the record's plan (D34). A volume already big enough is left. A
// boot disk that grew past 250 GB on a profile other than sdp ends the move: VPC would not boot from that volume.
func (r *run) growDisk(dk plan.Disk, bytes int64) error {
	if r.bareMetal() {
		return r.bmDiskGrew(dk, bytes)
	}
	d := r.e.d
	gb := int((bytes + bytesPerGiB - 1) / bytesPerGiB)
	if dk.Role == plan.RoleBoot && !plan.BootVolumeFits(dk.VolumeProfile, gb) {
		return help.Errorf("boot-disk-grew-over-250", dk.Name, gb, dk.VolumeProfile)
	}
	expand := gb > dk.CapacityGB
	if expand {
		v := r.vols[dk.Name]
		if err := d.VPC.ExpandVolume(r.ctx, v.ID, gb); err != nil {
			return err
		}
		if err := r.waitCapacity(v.ID, gb); err != nil {
			return err
		}
		r.logf("move %s: volume %s expanded to %d GB because disk %s grew", r.id, v.Name, gb, dk.Name)
	}
	r.mu.Lock()
	disks := append([]plan.Disk(nil), r.rec.Plan.Disks...)
	for i := range disks {
		if disks[i].Key == dk.Key {
			disks[i].SizeBytes = bytes
			if expand {
				disks[i].CapacityGB = gb
			}
		}
	}
	r.rec.Plan.Disks = disks
	r.mu.Unlock()
	r.save()
	if !expand {
		return nil
	}
	return r.waitTargets()
}

func (r *run) waitCapacity(id string, gb int) error {
	d := r.e.d
	deadline := time.Now().Add(d.Timeouts.Volume)
	for {
		st, err := d.VPC.GetVolume(r.ctx, id)
		if err == nil && st.CapacityGB >= gb {
			return nil
		}
		if time.Now().After(deadline) {
			return help.Errorf("volume-not-expanded", id, gb, d.Timeouts.Volume)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// waitTargets waits until the worker sees every target volume at the size the record's plan gives it.
func (r *run) waitTargets() error {
	d := r.e.d
	deadline := time.Now().Add(d.Timeouts.Attach)
	for {
		err := r.matchTargets(r.curPlan())
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return help.Errorf("worker-disks-not-matched", err)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// copyPass runs one reader per disk on the areas of reads, all at once, through one ticket forward. With check, the
// boot disk is then read whole from the same snapshot and compared with its volume (D33); a difference makes the next
// pass read every disk whole. The snapshot is removed whatever happens, and the pass is recorded only when every
// reader finished.
func (r *run) copyPass(snap vsphere.MoveSnapshot, reads []diskRead, start time.Time, check bool) error {
	d := r.e.d
	p := r.curPlan()
	if err := r.readersIdle(reads); err != nil {
		r.removeSnapshot(snap)
		return err
	}
	wasFull := r.warmState().FullCopyNext
	// the pass's id goes to its readers and comes back in their statuses, so no earlier pass's status counts for it
	var passID string
	r.setWarm(func(w *store.Warm) {
		w.PassSeq++
		passID = fmt.Sprintf("%s-%d", r.id, w.PassSeq)
		w.InFlight, w.InFlightPass, w.InFlightStart = &snap, passID, start.UTC()
		w.Activity = fmt.Sprintf("pass %d: copying", w.Passes+1)
	})
	token, stop, err := r.serveTickets(p)
	if err != nil {
		r.dropPass(snap)
		return err
	}
	defer stop()
	var jobs []*copyJob
	for _, rd := range reads {
		df, err := d.Source.DiskFileAt(r.ctx, p.VM.MoRef, snap, rd.disk.Key)
		if err != nil {
			r.dropPass(snap)
			return err
		}
		dev := r.targets[rd.disk.Name].Name
		jobs = append(jobs, &copyJob{disk: rd.disk, dev: dev, job: reader.Job{
			Path: df.Path, Size: df.Size, Areas: rd.ch.Areas, Whole: rd.ch.Whole,
			Device: "/dev/" + dev, TicketURL: fmt.Sprintf("http://127.0.0.1:%d/ticket", ticketPort), Token: token,
			StatusFile: worker.ReaderStatusPath(dev), ESXiHosts: r.hosts, PassID: passID,
		}})
	}
	var bytes int64
	err = r.startReaders(jobs)
	if err == nil {
		err = r.waitReadersThen(jobs, func(j *copyJob, st reader.Status) { r.addPass(j, st); bytes += st.BytesRead })
	}
	if err != nil {
		if help.CodeOf(err) == "reader-dead" {
			// a reader taken as dead might still write late, so the next pass is checked against the source again
			r.setWarm(func(w *store.Warm) { w.Checked = false })
		}
		r.drainAfter(err, jobs)
		r.dropPass(snap)
		return err
	}
	// the pass's speed, for warm.Decide, is the copy's alone: the check below reads the whole boot disk
	took := d.Now().Sub(start)
	// the rate is set before the check, so status shows this pass's size beside this pass's rate while the check runs
	if took > 0 && bytes > 0 {
		r.setWarm(func(w *store.Warm) { w.LastRate = float64(bytes) / took.Seconds() })
	}
	checked, differ := false, false
	if check {
		r.setWarm(func(w *store.Warm) {
			w.Activity = fmt.Sprintf("pass %d: checking the boot disk against the source (reads the whole disk)", w.Passes+1)
		})
		differ, err = r.compareBoot(p, snap, token, passID+"-check")
		if err != nil {
			if r.fatal(err) {
				r.dropPass(snap)
				return err
			}
			r.warn(help.New("cbt-check-not-run", bootFirst(p)[0].Name, err))
			r.checkErr = err
		}
		checked = err == nil
	}
	r.removeSnapshot(snap)
	r.setWarm(func(w *store.Warm) {
		w.LastSnapshot, w.InFlight, w.Activity = &snap, nil, ""
		w.Passes++
		w.NextPassAt = start.Add(r.interval()).UTC()
		if wasFull {
			w.FullCopyNext = false
		}
		if checked {
			w.Checked = !differ
			w.FullCopyNext = w.FullCopyNext || differ
		}
	})
	return nil
}

// readersIdle refuses a pass while a reader from an earlier pass still runs on one of its volumes, so two readers never
// write the same volume. A reader rewrites its status every few seconds; one whose status time stands still for the
// unreachable timeout has died, and is taken as ended with a warning, so a dead reader never blocks the passes after it.
// A status with no time says nothing either way and counts as running.
func (r *run) readersIdle(reads []diskRead) error {
	d := r.e.d
	for _, rd := range reads {
		dev := r.targets[rd.disk.Name].Name
		beats := heartbeats{}
		for {
			st, err := r.wk.ReaderStatus(r.ctx, dev)
			if err != nil {
				return help.Errorf("reader-unreachable", rd.disk.Name, err)
			}
			if st.Done || st.Err != "" {
				break
			}
			if st.Updated.IsZero() {
				return help.Errorf("reader-still-running", rd.disk.Name)
			}
			moved, dead := beats.look(dev, st, d.Timeouts.Unreachable)
			if moved {
				return help.Errorf("reader-still-running", rd.disk.Name)
			}
			if dead {
				r.warn(help.New("reader-dead-ignored", rd.disk.Name, d.Timeouts.Unreachable))
				r.setWarm(func(w *store.Warm) { w.Checked = false })
				break
			}
			if r.pollCancel != nil {
				if err := r.pollCancel(); err != nil {
					return err
				}
			}
			select {
			case <-r.ctx.Done():
				return r.ctx.Err()
			case <-time.After(d.Timeouts.Poll):
			}
		}
	}
	return nil
}

// heartbeats remembers, by device, the last status time a reader wrote and when the control side first saw it. The
// control side's own clock measures how long the time stood still, so a worker clock that runs ahead or behind does not
// matter.
type heartbeats map[string]heartbeat

type heartbeat struct{ updated, seen time.Time }

// look reports whether the status time moved since the last look, and whether it has stood still for longer than limit.
func (h heartbeats) look(dev string, st reader.Status, limit time.Duration) (moved, dead bool) {
	now := time.Now()
	b, ok := h[dev]
	switch {
	case !ok:
		h[dev] = heartbeat{st.Updated, now}
		return false, false
	case !b.updated.Equal(st.Updated):
		h[dev] = heartbeat{st.Updated, now}
		return true, false
	}
	return false, now.Sub(b.seen) > limit
}

// drainAfter waits for the readers of a pass that failed with err, unless err ends the move, says the worker went
// silent or says a reader died, when there is nothing to wait for.
func (r *run) drainAfter(err error, jobs []*copyJob) {
	if code := help.CodeOf(err); r.fatal(err) || code == "reader-unreachable" || code == "reader-dead" {
		return
	}
	r.drainReaders(jobs)
}

// drainReaders waits, at most the unreachable timeout, until every reader of a pass that failed has ended, so the
// pass's snapshot is not removed under a reader that still reads it. A cancel request ends the wait.
func (r *run) drainReaders(jobs []*copyJob) {
	d := r.e.d
	deadline := d.Now().Add(d.Timeouts.Unreachable)
	pending := jobs
	for len(pending) > 0 && d.Now().Before(deadline) {
		cancel, err := d.Store.Request(r.id, "cancel")
		if err != nil {
			r.logf("move %s: could not read the cancel request while waiting for readers: %v", r.id, err)
		}
		if cancel {
			return
		}
		var still []*copyJob
		for _, j := range pending {
			if st, err := r.wk.ReaderStatus(r.ctx, j.dev); err != nil || !st.Done && st.Err == "" {
				still = append(still, j)
			}
		}
		if pending = still; len(pending) == 0 {
			return
		}
		select {
		case <-r.ctx.Done():
			return
		case <-d.After(d.Timeouts.Poll):
		}
	}
	for _, j := range pending {
		r.logf("move %s: the reader for disk %s had not ended when its pass was dropped", r.id, j.disk.Name)
	}
}

func (r *run) startReaders(jobs []*copyJob) error {
	for _, j := range jobs {
		j.start = r.e.d.Now()
		if err := r.wk.StartReader(r.ctx, j.job); err != nil {
			return err
		}
	}
	return nil
}

// leaveRunning is whether a move that stopped with an error leaves its record running instead of ending: the control
// process was asked to end (ErrTerminated) and there is no cancel request. A warm move leaves it when it is copying
// with the VM running (steps 5 to 7), which move resume continues; from the stop on it falls back as before, so the VM
// is powered on before the process ends. A Veeam move leaves it in any step, as a hard kill would, so that stopping
// the process does not wait for the whole tidy-up: the next start ends it as veeam-move-interrupted (D50). A cancel
// request that cannot be read leaves the move running too: nothing is removed that resume or cancel could still need.
func (r *run) leaveRunning() bool {
	if r.ctx.Err() == nil || !errors.Is(context.Cause(r.ctx), ErrTerminated) {
		return false
	}
	switch {
	case r.veeam():
	case r.warm():
		r.mu.Lock()
		step := r.rec.Step
		r.mu.Unlock()
		if !warmCopying(step) {
			return false
		}
	default:
		return false
	}
	cancel, err := r.e.d.Store.Request(r.id, "cancel")
	return err != nil || !cancel
}

// leftRunning saves the record as a crash would leave it: the move running, its step open and no failure recorded, so
// that a later failure is judged by the step it happens in. Nothing is removed and the source is not touched. A Veeam
// move first withdraws VBR's presentation of the restore point, within a limit, because VBR keeps presenting it until
// someone withdraws it; everything else it made is removed by the next start.
func (r *run) leftRunning() (store.Record, error) {
	if r.veeam() {
		r.withdrawPublish()
	}
	r.mu.Lock()
	o := &r.rec.Outcome
	o.FailedStep, o.Error, o.ErrorCode = "", "", ""
	if n := len(r.rec.Steps); n > 0 {
		r.rec.Steps[n-1].End, r.rec.Steps[n-1].Err = time.Time{}, ""
	}
	r.mu.Unlock()
	r.save()
	if r.veeam() {
		r.logf("move %s: the control process was asked to end, so the move is left running; the next start of v2vd, or v2v move resume %s, removes what it made and ends it as veeam-move-interrupted", r.id, r.id)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.rec, help.Errorf("veeam-move-left-for-restart", r.id, r.id)
	}
	r.logf("move %s: the control process was asked to end, so the move is left running; v2v move resume %s continues it", r.id, r.id)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec, help.Errorf("move-left-running", r.id, r.id, r.id)
}

// withdrawPublish asks VBR to stop presenting the restore point of a Veeam move that is being left for the next start.
// It waits at most Timeouts.Withdraw. A publish whose mount id is unknown, or that VBR did not withdraw in time, stays
// open in the ledger for the next start's tidy-up.
func (r *run) withdrawPublish() {
	d := r.e.d
	if d.Backup == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), d.Timeouts.Withdraw)
	defer cancel()
	for _, e := range r.led.Open() {
		if e.Type != "vbr-publish" || e.ID == "" {
			continue
		}
		if err := d.Backup.Unpublish(ctx, e.ID); err != nil {
			r.logf("the stop could not withdraw VBR's presentation of the restore point (%v); the next start tries again", err)
			continue
		}
		_ = r.led.Mark(e.Type, e.Name, store.EntryDeleted, "withdrawn at stop")
	}
}

// dropPass ends a pass that did not finish: its snapshot is removed and the last snapshot stays where it was. A move
// that is left running keeps both, so its resume rejoins the pass's readers.
func (r *run) dropPass(snap vsphere.MoveSnapshot) {
	if r.leaveRunning() {
		return
	}
	r.removeSnapshot(snap)
	r.setWarm(func(w *store.Warm) { w.InFlight, w.Activity = nil, "" })
}

// compareBoot reads the boot disk whole from snap and compares it with its volume, writing nothing. It reports whether
// any byte differs, with a warning naming the disk, the bytes and the first offset.
func (r *run) compareBoot(p plan.Plan, snap vsphere.MoveSnapshot, token, passID string) (bool, error) {
	boot := bootFirst(p)[0]
	df, err := r.e.d.Source.DiskFileAt(r.ctx, p.VM.MoRef, snap, boot.Key)
	if err != nil {
		return false, err
	}
	dev := r.targets[boot.Name].Name
	j := &copyJob{disk: boot, dev: dev, job: reader.Job{
		Path: df.Path, Size: df.Size, Whole: true, Compare: true, PassID: passID,
		Device: "/dev/" + dev, TicketURL: fmt.Sprintf("http://127.0.0.1:%d/ticket", ticketPort), Token: token,
		StatusFile: worker.ReaderStatusPath(dev), ESXiHosts: r.hosts,
	}}
	if err := r.startReaders([]*copyJob{j}); err != nil {
		return false, err
	}
	var st reader.Status
	if err := r.waitReadersThen([]*copyJob{j}, func(_ *copyJob, s reader.Status) { st = s }); err != nil {
		return false, err
	}
	if st.Differ > 0 {
		r.warn(help.New("cbt-check-differs", boot.Name, st.Differ, st.FirstDiffer))
		return true, nil
	}
	r.logf("move %s: the boot disk matched the source byte for byte", r.id)
	r.note(help.New("note-cbt-check-passed", boot.Name, snap.Name))
	return false, nil
}

// serveTickets serves NFC tickets to the worker's readers under the move's token, which the first copy saved.
func (r *run) serveTickets(p plan.Plan) (string, func(), error) {
	d := r.e.d
	token, err := d.Store.LoadToken(r.id)
	if err != nil || token == "" {
		token = d.NewToken()
		if err := d.Store.SaveToken(r.id, token); err != nil {
			return "", nil, err
		}
	}
	stop, err := r.wk.Forward(r.ctx, ticketPort, worker.TicketHandler(d.Source.Tickets(p.VM.MoRef), token))
	if err != nil {
		return "", nil, err
	}
	return token, stop, nil
}

// removeSnapshot removes one of the move's snapshots. A failure is a warning: the finish step removes every snapshot
// the move took. It does not use the move's context, so a cancelled move still removes it.
func (r *run) removeSnapshot(snap vsphere.MoveSnapshot) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := r.e.d.Source.RemoveSnapshot(ctx, snap); err != nil {
		r.warn(help.New("snapshot-not-removed", snap.Name, err))
	}
}

// rejoin finishes a pass that was running when the control process stopped: it serves tickets again and reads the
// readers' status files, and starts no reader. A pass that cannot be finished is dropped with a warning.
func (r *run) rejoin() error {
	w := r.warmState()
	if w.InFlight == nil {
		return nil
	}
	snap := *w.InFlight
	p := r.curPlan()
	// the pass's own start, not the step's: one repeat step holds every pass of the move
	start := w.InFlightStart
	if start.IsZero() {
		start = r.stepStart()
	}
	// the activity the earlier process saved describes work that process was doing; this one waits for the readers
	r.setWarm(func(w *store.Warm) {
		w.Activity = fmt.Sprintf("pass %d: copying (continued after a restart)", w.Passes+1)
	})
	var jobs []*copyJob
	for _, dk := range bootFirst(p) {
		jobs = append(jobs, &copyJob{disk: dk, dev: r.targets[dk.Name].Name, start: start, job: reader.Job{PassID: w.InFlightPass}})
	}
	err := func() error {
		if w.InFlightPass == "" {
			return help.Errorf("pass-id-missing")
		}
		token, err := r.e.d.Store.LoadToken(r.id)
		if err != nil || token == "" {
			return help.Errorf("resume-key-missing", r.id)
		}
		stop, err := r.wk.Forward(r.ctx, ticketPort, worker.TicketHandler(r.e.d.Source.Tickets(p.VM.MoRef), token))
		if err != nil {
			return err
		}
		defer stop()
		// every status is checked against the pass's id, so an earlier pass's status never finishes this pass
		return r.waitReaders(jobs)
	}()
	if err != nil {
		if r.fatal(err) {
			return err
		}
		r.warn(help.New("warm-pass-skipped", start.UTC().Format(time.RFC3339), err, w.NextPassAt.UTC().Format(time.RFC3339)))
		r.drainAfter(err, jobs)
		r.dropPass(snap)
		return nil
	}
	r.removeSnapshot(snap)
	r.setWarm(func(w *store.Warm) {
		w.LastSnapshot, w.InFlight, w.Activity = &snap, nil, ""
		w.Passes++
		w.FullCopyNext = false
	})
	return nil
}

// warmCopying is whether a warm move in step copies with the source running: steps 5 to 7, and the after-first-copy
// checks of a bare metal move. A move left in one of them is continued by a resume.
func warmCopying(step string) bool {
	return isFirstCopy(step) || step == stepBMCheck || step == stepRepeat || step == stepCatchUp
}

// stopStarted is whether a warm move has started to stop the source.
func (r *run) stopStarted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Warm != nil && r.rec.Warm.Stop != nil || r.rec.HyperVStop != nil || r.rec.OCPVStop != nil || r.rec.ClassicStop != nil
}

// powerOnSource is the warm fallback's last part: the source is powered on again only if the tool stopped it, by a
// shutdown or a power-off (D31). A VM that was already off stays off. A failure is a warning.
func (r *run) powerOnSource(p plan.Plan) {
	if r.hyperv() {
		r.startHyperVSource(p)
		return
	}
	if r.ocpv() {
		r.startOCPVSource(p)
		return
	}
	if r.classicImage() {
		r.putClassicBackImage(p)
		return
	}
	if r.classic() {
		r.putClassicBack(p)
		// the server runs again, so the agent on it can be reached and taken off
		r.agentSourceOff = false
		return
	}
	r.mu.Lock()
	method := ""
	if r.rec.Warm != nil && r.rec.Warm.Stop != nil {
		method = r.rec.Warm.Stop.Method
	}
	r.mu.Unlock()
	if method != string(vsphere.StoppedByShutdown) && method != string(vsphere.StoppedByPowerOff) && method != stopPending {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := r.e.d.Source.PowerOn(ctx, p.VM.MoRef); err != nil {
		r.warn(help.New("fallback-power-on-failed", p.VM.Name, err))
		return
	}
	r.note(help.New("note-fallback-source-powered-on", p.VM.Name, method))
}

func (r *run) warmState() store.Warm {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.Warm == nil {
		return store.Warm{}
	}
	return *r.rec.Warm
}

// setWarm changes the warm state and saves the record.
func (r *run) setWarm(f func(*store.Warm)) {
	r.mu.Lock()
	if r.rec.Warm == nil {
		r.rec.Warm = &store.Warm{}
	}
	f(r.rec.Warm)
	r.mu.Unlock()
	r.save()
}

// curPlan is the record's plan, which holds a disk's new size once its volume was expanded.
func (r *run) curPlan() plan.Plan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Plan
}

// sizeText writes a number of bytes for a person: 1.5 GiB.
func sizeText(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// warmResumable are the steps a warm move continues from; warmFallsBack are those it falls back from, because the
// source may be off and the work in flight cannot be repeated safely.
var (
	warmResumable = map[string]bool{stepFirstCopy: true, stepBMFirstCopy: true, stepBMCheck: true, stepRepeat: true, stepCatchUp: true, stepWConfirm: true, stepWFinish: true}
	warmFallsBack = map[string]bool{stepStop: true, stepFinalPass: true, stepWConvert: true, stepWDetach: true, stepWVSI: true, stepWBMRestart: true}
)

// resumeWarm continues a warm move. From step 8 to 12 it falls back at once from the record alone, so a worker or key
// that is gone cannot leave the source off. From steps 5 to 7 it rejoins any readers that are running, and from 13 it
// confirms again.
func (e *Engine) resumeWarm(ctx context.Context, rec store.Record, opts Options) (store.Record, error) {
	d := e.d
	id, step := rec.ID, rec.Step
	if warmFallsBack[step] {
		r := e.restore(ctx, rec, opts)
		r.logf("move %s stopped in step %s; falling back", id, step)
		err := r.step(step, func() error { return help.Errorf("resume-falls-back", id, step) })
		return e.conclude(ctx, r, rec.Plan, err)
	}
	if !warmResumable[step] || isFirstCopy(step) && (rec.Warm.InFlight == nil || rec.Warm.InFlightPass == "") {
		return rec, help.Errorf("resume-step-not-resumable", id, step, id)
	}
	pem, err := d.Store.LoadKey(id)
	if err != nil || len(pem) == 0 {
		if step == stepWConfirm {
			return e.confirmFallsBack(ctx, rec, opts, help.Errorf("resume-key-missing", id))
		}
		return rec, help.Errorf("resume-key-missing", id)
	}
	if warmCopying(step) {
		if w, ok := findEntry(rec.Ledger, d.NamePrefix+"-"+id+"-worker"); !ok || w.ID == "" || w.State != store.EntryCreated {
			return rec, help.Errorf("resume-worker-missing", id, step, id)
		}
		if rec.Warm.InFlight != nil {
			if tok, err := d.Store.LoadToken(id); err != nil || tok == "" {
				return rec, help.Errorf("resume-key-missing", id)
			}
		}
	}
	kp, err := worker.ParseKeyPair(pem)
	if err == nil {
		var r *run
		if r, err = e.rebuild(ctx, rec, opts, kp); err == nil {
			return e.continueWarm(ctx, r, rec)
		}
	}
	if step == stepWConfirm {
		return e.confirmFallsBack(ctx, rec, opts, err)
	}
	return rec, err
}

// confirmFallsBack ends a move that stopped in step 13 and cannot continue it, because the key is gone or the run cannot
// be rebuilt: it falls back from the record alone, so the source is not left off.
func (e *Engine) confirmFallsBack(ctx context.Context, rec store.Record, opts Options, cause error) (store.Record, error) {
	r := e.restore(ctx, rec, opts)
	r.logf("move %s cannot continue step %s (%v); falling back", rec.ID, rec.Step, cause)
	err := r.step(rec.Step, func() error { return help.Errorf("resume-confirm-falls-back", rec.ID, cause) })
	return e.conclude(ctx, r, rec.Plan, err)
}

// continueWarm runs a rebuilt warm move on from the step its record names.
func (e *Engine) continueWarm(ctx context.Context, r *run, rec store.Record) (store.Record, error) {
	id, step := rec.ID, rec.Step
	var err error
	r.logf("warm move %s resumed in step %s", id, step)
	p := rec.Plan
	switch step {
	case stepFirstCopy, stepBMFirstCopy:
		if err = r.step(step, func() error { return r.resumeFirstCopy(p) }); err == nil {
			err = r.warmFrom(p, stepRepeat)
		}
	case stepBMCheck:
		if err = r.step(stepBMCheck, func() error { return r.stepBMCheckWarm(p) }); err == nil {
			err = r.warmFrom(p, stepRepeat)
		}
	case stepRepeat, stepCatchUp:
		err = r.warmFrom(p, step)
	case stepWConfirm:
		confirm := r.stepConfirmWarm
		if r.bareMetal() {
			confirm = r.stepBMConfirmWarm
		}
		err = r.runSteps(p, []stepDef{{stepWConfirm, confirm}})
	}
	return e.conclude(ctx, r, p, err)
}
