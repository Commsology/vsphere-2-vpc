package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// stepWBMRestart is a warm bare metal move's restart step, in the place of the warm move's 12-vsi.
const stepWBMRestart = "12-bm-restart"

// bmWarmSteps are a warm move's steps onto a bare metal server (spec 3.6): the server is ordered and run from RAM in
// the place of the worker, volumes and attach steps, the after-first-copy checks and the driver fetch follow the first
// copy, and the restart takes the place of the detach and the new virtual server. The passes, the catch-up and the
// switchover are the warm move's (D10, D32, D33). The steps fall back from the stop on, as a warm move's do: the source
// is powered on again if the tool stopped it, after the server is stopped and kept, when it could have run the guest
// (bmCouldRunGuest), or deleted.
var bmWarmSteps = &stepSet{finish: stepWFinish, confirm: stepWConfirm,
	fallback: map[string]bool{stepStop: true, stepFinalPass: true, stepWConvert: true, stepWBMRestart: true, stepWConfirm: true},
	order: []string{stepPlan, stepBMOrder, stepBMRAM, stepBMFirstCopy, stepBMCheck, stepRepeat, stepCatchUp, stepStop, stepFinalPass,
		stepWConvert, stepWBMRestart, stepWConfirm, stepWFinish}}

// bmCouldRunGuest is whether a bare metal move that failed in step could have run the guest on the server: from the
// restart on. Only such a server is kept for diagnosis (D132); one that failed earlier is deleted at once (D133).
func bmCouldRunGuest(step string) bool {
	return step == stepBMRestart || step == stepBMConfirm || step == stepWBMRestart || step == stepWConfirm
}

// warm is whether this run is a warm move, onto a virtual server or a bare metal one.
func (r *run) warm() bool { return r.sd == warmSteps || r.sd == bmWarmSteps }

// executeBMWarm runs a warm move onto a bare metal server: the server is ordered and run from RAM, the first copy is
// written onto its drives, the after-first-copy checks run and the driver packages are fetched, and then the warm
// move's passes, catch-up and switchover follow (warmFrom).
func (r *run) executeBMWarm(p plan.Plan) error {
	if err := r.runSteps(p, []stepDef{{stepPlan, r.stepBMPlanWarm}, {stepBMOrder, r.stepBMOrder}, {stepBMRAM, r.stepBMRAM},
		{stepBMFirstCopy, r.stepFirstCopy}, {stepBMCheck, r.stepBMCheckWarm}}); err != nil {
		return err
	}
	return r.warmFrom(p, stepRepeat)
}

// Step 1 of a warm bare metal move: the VM as a warm move reads it, then the bare metal move's checks.
func (r *run) stepBMPlanWarm(p plan.Plan) error {
	if p.Mode != plan.ModeWarm {
		return help.Errorf("move-needs-warm")
	}
	if err := r.bmEngineReady(); err != nil {
		return err
	}
	p, info, err := r.describeWarm(p)
	if err != nil {
		return err
	}
	return r.checkBMPlan(p, info)
}

// bmFinalSteps are a warm bare metal move's steps from the stop on: the final pass, the conversion onto the server's
// drives, the restart and the confirm.
func (r *run) bmFinalSteps() []stepDef {
	return []stepDef{{stepStop, r.stepStop}, {stepFinalPass, r.stepFinalPass}, {stepWConvert, r.stepBMConvert},
		{stepWBMRestart, r.stepBMRestart}, {stepWConfirm, r.stepBMConfirmWarm}}
}

// Step 13 of a warm bare metal move: the bare metal confirm; the time the server answered ends the measured stop.
func (r *run) stepBMConfirmWarm(p plan.Plan) error {
	if err := r.bmConfirm(p); err != nil {
		return err
	}
	r.stopAnswered()
	r.hookAfter(r.ctx, p, pointAfterAnswer, stepWConfirm, "hook-failed-after-answer")
	return nil
}

// bmPassFailed looks at a warm pass that failed with err on bare metal and reports whether the server had restarted.
// The server is then reinitialized and run from RAM again (bmRestarted), and the next pass, at once, reads every disk
// whole and is checked byte for byte again before any switchover (D123, D33). An error is the move's end: a second
// restart, or a reinitialize that failed.
func (r *run) bmPassFailed(p plan.Plan, err error) (bool, error) {
	if !r.bareMetal() || r.fatal(err) {
		return false, nil
	}
	restarted, rerr := r.bmRestarted(p, err)
	if !restarted || rerr != nil {
		return restarted, rerr
	}
	// the full copy is bound to run now: bmRestarted saved it in the record before the reinitialize started
	r.reinitOver()
	return true, nil
}

// bmKernelUnchanged reads the guest's default boot kernel again from the latest copy on the server's drives, read
// only, once the catch-up has decided to stop the source. The driver packages were fetched for the kernel the
// after-first-copy check read; a guest that installed a newer kernel since would fail only after the stop. So a kernel
// that changed has the checks and the fetch run again for it. A refusal ends the move with the source running; a read
// or a fetch that failed ends the switchover, and the passes carry on, so the engineer can start it again. It reports
// whether the stop may go on.
func (r *run) bmKernelUnchanged(p plan.Plan) (bool, error) {
	devs := r.bmDevs(p)
	again := func(err error) (bool, error) {
		code := help.CodeOf(err)
		if r.fatal(err) || code != "" && code != "bm-driver-fetch-failed" {
			return false, err
		}
		r.endSwitchover(err)
		return false, nil
	}
	root, err := r.wk.ChooseRoot(r.ctx, devs)
	if err != nil {
		return again(err)
	}
	facts, err := r.bm.w.BareMetalCheck(r.ctx, devs, root, nil, worker.PackageSources{})
	if err != nil {
		return again(err)
	}
	r.mu.Lock()
	was := ""
	if r.rec.BareMetal != nil {
		was = r.rec.BareMetal.Kernel
	}
	r.mu.Unlock()
	if facts.Kernel == was {
		return true, nil
	}
	r.note(help.New("note-bm-kernel-changed", kernelText(was), kernelText(facts.Kernel)))
	r.logf("move %s: the guest's default kernel changed from %s to %s; checking and fetching again", r.id, kernelText(was), kernelText(facts.Kernel))
	if err := r.checkAndFetch(p, devs, root); err != nil {
		return again(err)
	}
	return true, nil
}

// bmDiskGrew is growDisk on bare metal: a disk that grew and still fits its drive is recorded at its new size and read
// whole by the next pass, with nothing to expand; one that no longer fits ends the move with the VM running.
func (r *run) bmDiskGrew(dk plan.Disk, bytes int64) error {
	drive := r.targets[dk.Name].SizeBytes
	if bytes > drive {
		return help.Errorf("bm-disk-grew-past-drive", dk.Name, bytes, drive)
	}
	r.mu.Lock()
	disks := append([]plan.Disk(nil), r.rec.Plan.Disks...)
	for i := range disks {
		if disks[i].Key == dk.Key {
			disks[i].SizeBytes = bytes
		}
	}
	r.rec.Plan.Disks = disks
	r.mu.Unlock()
	r.save()
	return nil
}

// Step 6 of a warm bare metal move: the after-first-copy checks and the driver fetch. A server restart found here, by a
// check that cannot read the drives or by a resume, is dealt with as in the passes (bmRestarted): the server is
// reinitialized, and a full copy is made before the checks run on it.
func (r *run) stepBMCheckWarm(p plan.Plan) error {
	if r.warmState().FullCopyNext {
		if err := r.bmFullCopy(p); err != nil {
			return err
		}
	}
	err := r.stepBMCheck(p)
	if err == nil {
		return nil
	}
	restarted, rerr := r.bmRestarted(p, err)
	if !restarted {
		return err
	}
	if rerr != nil {
		return rerr
	}
	if err := r.bmFullCopy(p); err != nil {
		return err
	}
	return r.stepBMCheck(p)
}

// bmFullCopy makes the full copy a reinitialized server needs, at once, as a pass of its own.
func (r *run) bmFullCopy(p plan.Plan) error {
	if err := r.onePass(r.e.d.Now(), false); err != nil {
		return err
	}
	r.reinitOver()
	return nil
}

// bmFirstCopyAgain copies every disk again for the first copy, after the server was reinitialized: readers still
// running from before are ended first, so no two write a drive at once, and the new readers carry the pass id that
// bmRestarted saved.
func (r *run) bmFirstCopyAgain(p plan.Plan) error {
	if err := r.bm.w.StopReaders(r.ctx, r.bmDevs(p)); err != nil {
		return err
	}
	return r.copyUntilNoRestart(p, func() error { return r.stepCopy(p) })
}

// resumeBMFirstCopy is step 5 of a resumed warm bare metal move. A copy whose server was reinitialized, or that finds
// on its rejoin that the server restarted, is made again in full; otherwise its readers are rejoined.
func (r *run) resumeBMFirstCopy(p plan.Plan) error {
	r.mu.Lock()
	again := r.rec.BareMetal != nil && r.rec.BareMetal.Reinit != ""
	r.mu.Unlock()
	if !again {
		err := r.resumeCopy(p)
		if err == nil {
			return nil
		}
		restarted, rerr := r.bmRestarted(p, err)
		if !restarted {
			return err
		}
		if rerr != nil {
			return rerr
		}
	}
	return r.bmFirstCopyAgain(p)
}

// rejoinServer is the bare metal part of rebuilding a stopped warm move: the server by the id the record holds, and,
// while the move copies, the worker's devices for its drives, attached again from the drives the record holds. The
// attach keeps what is still attached and starts what dropped; the server is not run from RAM again.
func (r *run) rejoinServer(rec store.Record) error {
	d := r.e.d
	p := rec.Plan
	if d.BareMetal == nil {
		return help.Errorf("bm-not-available")
	}
	if rec.BareMetal == nil || rec.BareMetal.ServerID == "" {
		return help.Errorf("resume-step-not-resumable", rec.ID, rec.Step, rec.ID)
	}
	srv, err := d.BareMetal.GetBareMetal(r.ctx, rec.BareMetal.ServerID)
	if err != nil {
		return err
	}
	r.bm.id, r.bm.ip = srv.ID, srv.PrimaryIP
	if !warmCopying(rec.Step) {
		return nil
	}
	bw, ok := r.wk.(bmWorker)
	if !ok {
		return help.Errorf("worker-no-bm-support")
	}
	r.bm.w = bw
	// the drives were attached, so the server ran from RAM or in its environment, and both accept root
	r.bm.srv = worker.BMServer{IP: r.bm.ip, Login: worker.BMRunLogin, Kexec: bmKexec(p)}
	for _, dr := range rec.BareMetal.Drives {
		r.bm.srv.Drives = append(r.bm.srv.Drives, worker.BMDrive{Path: dr.Path, SizeBytes: dr.SizeBytes})
	}
	r.targets = bmDriveDevices(p, r.bm.srv.Drives)
	if rec.BareMetal.Reinit == "" || rec.BareMetal.Reinit == reinitAttached {
		return r.reattach(p)
	}
	if err := r.resumeReinitialize(p, rec.BareMetal.Reinit); err != nil {
		return err
	}
	if r.warmState().FullCopyNext {
		r.reinitOver()
	}
	return nil
}

// resumeReinitialize goes on with a reinitialize that a stopped process left at stage. It is the same restart, so it
// is never counted as a second one.
func (r *run) resumeReinitialize(p plan.Plan, stage string) error {
	switch stage {
	case reinitStarted:
		// stopped before the reinitialize was asked for, or while it was: it is asked for again
		return r.reinitialize(p)
	case reinitDone:
		// the server is reinstalling its image or runs it: it is waited for and run from RAM; a run from RAM that the
		// stopped process had started may refuse to start again, and then the reinitialize is made again
		if err := r.startAgain(p); err != nil {
			r.logf("move %s: the reinitialized server could not be run from RAM again (%v); reinitializing it again", r.id, err)
			return r.reinitialize(p)
		}
		return nil
	case reinitInRAM:
		if err := r.runAttach(p); err != nil {
			r.logf("move %s: the reinitialized server's drives could not be attached (%v); reinitializing it again", r.id, err)
			return r.reinitialize(p)
		}
		return nil
	}
	return r.reinitialize(p)
}

// reattach attaches the drives of a server that was not being reinitialized, keeping what is still attached. A server
// that does not answer restarted while no process ran the move: the devices keep their names, so the move goes on,
// and its next pass, or the step's own read, finds the restart and reinitializes the server (bmRestarted).
func (r *run) reattach(p plan.Plan) error {
	err := r.runAttach(p)
	if err != nil && errors.Is(r.bm.w.CheckDrives(r.ctx, r.bm.srv), worker.ErrServerUnreachable) {
		r.logf("move %s: the server does not answer, so its drives were not attached again (%v)", r.id, err)
		r.targets, err = bmDriveDevices(p, r.bm.srv.Drives), nil
	}
	return err
}

// runAttach attaches the server's drives to the worker as the move's target devices, keeping what is still attached.
func (r *run) runAttach(p plan.Plan) error {
	targets, err := r.bm.w.AttachDrives(r.ctx, r.bm.srv, bootFirst(p), bmDisks(p))
	if err != nil {
		return err
	}
	r.targets = targets
	if r.warmState().FullCopyNext {
		r.reinitOver()
	}
	return nil
}

// bmDriveDevices are the worker's devices for the server's drives, by plan disk name, as AttachDrives names them:
// bmd<drive>.
func bmDriveDevices(p plan.Plan, drives []worker.BMDrive) map[string]worker.Device {
	out := map[string]worker.Device{}
	for _, dk := range p.Disks {
		for _, m := range bmDisks(p) {
			if m.Maps(dk) && m.Drive >= 0 && m.Drive < len(drives) {
				out[dk.Name] = worker.Device{Name: fmt.Sprintf("bmd%d", m.Drive), SizeBytes: drives[m.Drive].SizeBytes}
			}
		}
	}
	return out
}

// stopBMReaders ends the readers of a bare metal first copy that failed, so none writes on after the move removes the
// snapshot it reads. A move left running for a resume keeps them: the resume rejoins them.
func (r *run) stopBMReaders(p plan.Plan) {
	if !r.bareMetal() || r.bm.w == nil || r.leaveRunning() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := r.bm.w.StopReaders(ctx, r.bmDevs(p)); err != nil {
		r.logf("move %s: could not end the first copy's readers: %v", r.id, err)
	}
}
