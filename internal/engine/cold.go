package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const (
	readerPath = "/usr/local/bin/v2v-reader"
	// ticketPort is the worker's local port that the SSH forward serves tickets on.
	ticketPort = 17902
	// the vSphere power states Describe reports
	statePoweredOff = "poweredOff"
	stateSuspended  = "suspended"
)

func newRun(e *Engine, ctx context.Context, opts Options, id string) *run {
	return &run{e: e, ctx: ctx, opts: opts, id: id, base: e.d.NamePrefix + "-" + id, sd: coldSteps, kind: plan.SourceVSphere,
		vols: map[string]vpc.Volume{}, atts: map[string]string{}, copyVols: map[string]plan.CopyVolume{}}
}

// Move runs the plan. It always returns the record. The error is non-nil when the move did not finish: the
// record then says which step and why. A failure in steps 7 to 10 falls back, which keeps the target volumes
// and leaves the source as it was. Whatever the outcome, the source's snapshots are removed once step 5 has been
// tried, and every temporary resource is removed.
func (e *Engine) Move(ctx context.Context, p plan.Plan, opts Options) (store.Record, error) {
	id := opts.ID
	if id == "" {
		id = e.d.NewID()
	}
	r := newRun(e, ctx, opts, id)
	r.kind = p.SourceKind()
	switch p.SourceKind() {
	case plan.SourceVeeam:
		r.sd = restoreSteps
	case plan.SourceOVA:
		r.sd = ovaSteps
	case plan.SourceHyperV:
		r.sd = hypervSteps
	case plan.SourceOCPV:
		r.sd = ocpvSteps
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		r.sd = classicSteps
		if p.Classic != nil && p.Classic.ReadsByImage() {
			r.sd = classicImageSteps
		}
	}
	if bareMetalMove(p) {
		r.sd = bmColdStepsOf(p)
	}
	r.tags = p.Target.Tags
	r.rec = store.Record{ID: id, StartedBy: opts.StartedBy, Source: opts.Source, Started: e.d.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	// the keys are read, and their values hidden, before the first line is logged
	keyErr := r.loadKeys(p)
	r.logf("move %s of %s started", id, p.VM.Name)
	if keyErr != nil {
		return e.conclude(ctx, r, p, r.step(stepPlan, func() error { return keyErr }))
	}
	return e.conclude(ctx, r, p, r.execute(p))
}

// conclude ends a move whose steps 1 to 10 have run, or stopped with runErr: the fall-back, step 11 and the outcome.
func (e *Engine) conclude(ctx context.Context, r *run, p plan.Plan, runErr error) (store.Record, error) {
	id := r.id
	if runErr != nil && r.leaveRunning() {
		return r.leftRunning()
	}
	cancelled := runErr != nil && (errors.Is(runErr, context.Canceled) || ctx.Err() != nil)
	r.mu.Lock()
	failedStep := r.rec.Outcome.FailedStep
	r.mu.Unlock()
	// a warm move falls back on a cancel too once it has started to stop the source, so the source is not left off
	fellBack := runErr != nil && (!cancelled && r.fallsBack(failedStep) || cancelled && r.stopStarted())
	if fellBack {
		if r.bareMetal() {
			// the server is stopped, or deleted, before the source is powered on: two copies must never run at once. An OVA
			// has no source to power on, and powerOnSource does nothing for it. A Hyper-V VM the tool stopped is started again
			// whichever step failed, once the server is stopped or deleted.
			serverGone := r.keepBMServer(p, bmCouldRunGuest(failedStep))
			r.powerOnSource(p)
			serverGone()
		} else if r.ova() {
			// an OVA has no source to put back: the fall-back deletes what the move made, the new server and its volumes too
			r.reopenKept()
		} else if r.classic() && !r.agent() {
			// the disks are detached and the agent stopped while the server is still in rescue, and the new server is stopped
			// before the source boots again. A failure before the conversion keeps nothing: the volumes hold a partial copy.
			r.dropClassic()
			if failedStep != stepStopSource && failedStep != stepClassicLogin && failedStep != stepCapture && failedStep != stepExport && failedStep != stepFetch {
				r.keepVolumes()
				r.stopTarget(p)
			}
			r.powerOnSource(p)
		} else {
			r.keepVolumes()
			r.stopTarget(p)
			r.powerOnSource(p)
		}
		// the fall-back is done and the source runs again; a cancelled move falls back too, so the hook is not cancelled with it
		r.hookAfter(context.WithoutCancel(ctx), p, pointAfterFallBack, failedStep, "hook-failed-after-fallback")
	}
	// a Veeam move has no source to fall back to: a failure or a cancel removes what the move made, but a server
	// that failed its confirm step is stopped and kept, with its volumes, for diagnosis
	removedTarget := fellBack && r.ova() && !r.bareMetal()
	if r.veeam() && runErr != nil {
		if !cancelled && failedStep == stepConfirm {
			r.stopTarget(p)
		} else {
			r.reopenKept()
			removedTarget = true
		}
	} else if cancelled && !fellBack {
		// a cancelled cold move removes the new server and its volumes too: the tool never stopped its source, so there
		// is nothing to fall back to, and a server kept from a cancel would be left running (#127)
		r.reopenKept()
		removedTarget = true
	}
	finErr := r.finishStep()

	r.mu.Lock()
	r.rec.Ended = e.d.Now().UTC()
	o := &r.rec.Outcome
	if removedTarget && finErr == nil {
		o.TargetInstanceID, o.TargetIP = "", ""
	}
	switch {
	case fellBack:
		o.Status = store.StatusFellBack
		if cancelled {
			o.Error, o.ErrorCode = help.Text("move-cancelled"), "move-cancelled"
		}
	case cancelled:
		o.Status, o.Error, o.ErrorCode = store.StatusFailed, help.Text("move-cancelled"), "move-cancelled"
		if finErr != nil {
			// a tidy-up that failed left something behind, and "the move was cancelled" would hide it
			o.Error, o.ErrorCode = tidyFailure(finErr)
		}
	case runErr != nil || finErr != nil:
		o.Status = store.StatusFailed
	default:
		o.Status = store.StatusSucceeded
		if r.rec.Warm != nil {
			r.rec.Warm.Switchover = switchoverCompleted
		}
	}
	r.mu.Unlock()
	r.save()
	r.logf("move %s %s", id, r.rec.Outcome.Status)
	if runErr != nil {
		return r.rec, runErr
	}
	return r.rec, finErr
}

// tidyFailure is the outcome text and code of a tidy-up that failed.
func tidyFailure(err error) (text, code string) {
	if code = help.CodeOf(err); code == "" {
		code = stepFailedCode[stepFinish]
	}
	return err.Error(), code
}

// Tidy removes every resource the ledger of a move still lists. It is for a move that was running when the
// control side stopped, so nothing that move made is left behind. The source's snapshots are not touched here.
func (e *Engine) Tidy(ctx context.Context, id string) error {
	rec, err := e.d.Store.LoadRecord(id)
	if err != nil {
		return err
	}
	r := newRun(e, ctx, Options{}, id)
	r.rec = rec
	r.led = newLedger(rec.Ledger, r.setLedger, e.d.Now)
	r.logf("tidying up the resources move %s left behind", id)
	if rec.Plan.SourceKind() == plan.SourceOCPV {
		// the export holds the VM's volumes open, so it goes with the rest
		r.kind = plan.SourceOCPV
		r.sd = ocpvSteps
		r.ocpvExportLive = true
		r.dropOCPVExport()
	}
	return r.tidy(ctx)
}

// Release deletes what a move that did not finish kept for diagnosis: the target volumes, and a server the
// confirm step did not accept. It refuses a move that succeeded, because the ledger holds its new server and volumes
// as kept, and a move that is still running. The ledger decides what is deleted, by recorded id.
func (e *Engine) Release(ctx context.Context, id string) error {
	rec, err := e.d.Store.LoadRecord(id)
	if err != nil {
		return err
	}
	switch rec.Outcome.Status {
	case store.StatusSucceeded:
		return help.Errorf("release-move-succeeded", id)
	case store.StatusRunning:
		return help.Errorf("release-move-running", id)
	}
	// Only a move that fell back keeps resources for diagnosis. Kept resources under any other outcome are
	// refused, so release never deletes what another outcome left on purpose; with nothing kept it is a no-op.
	// a Veeam move has no source to fall back to, so a server it kept for diagnosis is released too, but only one that failed its confirm step: a move that failed later holds a working server
	if rec.Outcome.Status != store.StatusFellBack && !(rec.Plan.SourceKind() == plan.SourceVeeam && rec.Outcome.Status == store.StatusFailed && rec.Outcome.FailedStep == stepConfirm) {
		for _, en := range rec.Ledger.Entries {
			if en.State == store.EntryKept {
				return help.Errorf("release-move-not-fell-back", id, rec.Outcome.Status)
			}
		}
	}
	r := newRun(e, ctx, Options{}, id)
	r.rec = rec
	r.led = newLedger(rec.Ledger, r.setLedger, e.d.Now)
	for _, en := range rec.Ledger.Entries {
		if en.State == store.EntryKept {
			_ = r.led.Mark(en.Type, en.Name, store.EntryCreated, "released")
		}
	}
	r.logf("releasing the resources move %s kept", id)
	if err := r.tidy(ctx); err != nil {
		return err
	}
	if rec.BareMetal != nil && !rec.BareMetal.DeleteAt.IsZero() {
		// the kept bare metal server is gone: it no longer waits for its deletion time
		r.bmRecord(func(b *store.BareMetalRecord) {
			b.DeleteAt = time.Time{}
			if b.Deleted.IsZero() {
				b.Deleted = e.d.Now().UTC()
			}
		})
	}
	return nil
}

// ClosePublish records that the operator withdrew by hand a VBR publish whose answer was lost, so the tool holds no
// mount id for it, and finishes the tidy-up that the open entry stopped. It refuses a move that is running and one
// with no such entry, and it makes no call to VBR: the operator's word is the evidence (#118). by names who gave it,
// and the ledger entry and the log say so.
func (e *Engine) ClosePublish(ctx context.Context, id, by string) error {
	rec, err := e.d.Store.LoadRecord(id)
	if err != nil {
		return err
	}
	if rec.Outcome.Status == store.StatusRunning {
		return help.Errorf("release-move-running", id)
	}
	r := newRun(e, ctx, Options{}, id)
	r.rec = rec
	r.led = newLedger(rec.Ledger, r.setLedger, e.d.Now)
	closed := false
	for _, en := range r.led.Open() {
		if en.Type == "vbr-publish" && en.ID == "" {
			_ = r.led.Mark(en.Type, en.Name, store.EntryDeleted, "withdrawn by hand in VBR; confirmed by "+by)
			closed = true
		}
	}
	if !closed {
		return help.Errorf("release-move-no-publish", id)
	}
	r.logf("%s confirmed that the publish of move %s was withdrawn by hand in VBR", by, id)
	return r.tidy(ctx)
}

type stepDef struct {
	name string
	fn   func(plan.Plan) error
}

// stepList is the cold move's steps 1 to 10 in order. Step 11 runs on every exit and is not in the list.
func (r *run) stepList() []stepDef {
	if r.bareMetal() {
		return r.bmStepList()
	}
	if r.veeam() {
		return r.restoreStepList()
	}
	if r.ova() {
		return r.ovaStepList()
	}
	if r.hyperv() {
		return r.hypervStepList()
	}
	if r.classicImage() {
		return r.classicImageStepList()
	}
	if r.classic() {
		return r.classicStepList()
	}
	if r.ocpv() {
		return r.ocpvStepList()
	}
	return []stepDef{
		{stepPlan, r.stepPlan}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepSnapshot, r.stepSnapshot}, {stepCopy, r.stepCopy}, {stepConvert, r.stepConvert}, {stepDetach, r.stepDetach},
		{stepVSI, r.stepVSI}, {stepConfirm, r.stepConfirmHook},
	}
}

// stepConfirmHook is the confirm step of a cold or Veeam move followed by the afterAnswer hook. The hook's failure is a
// warning: the new server answers and may hold writes already, so the move still succeeds.
func (r *run) stepConfirmHook(p plan.Plan) error {
	if err := r.stepConfirm(p); err != nil {
		return err
	}
	r.hookAfter(r.ctx, p, pointAfterAnswer, stepConfirm, "hook-failed-after-answer")
	return nil
}

func (r *run) execute(p plan.Plan) error {
	return r.runSteps(p, r.stepList())
}

func (r *run) runSteps(p plan.Plan, steps []stepDef) error {
	for _, s := range steps {
		s := s
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			return err
		}
	}
	return nil
}

// Step 1: read the VM, refuse one that is on or whose snapshots block tracking, compare it with the plan, and
// check the plan against spec section 9, the images, the names, the fixed address and the licence.
func (r *run) stepPlan(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	info, err := r.describeStopped(p)
	if err != nil {
		return err
	}
	return r.checkPlan(p, info)
}

// describeStopped reads the VM and refuses one that is on, or whose snapshots block tracking.
func (r *run) describeStopped(p plan.Plan) (source.VMInfo, error) {
	info, err := r.e.d.Source.Describe(r.ctx, p.VM.MoRef)
	if err != nil {
		return info, err
	}
	switch info.PowerState {
	case statePoweredOff:
	case stateSuspended:
		return info, help.Errorf("vm-suspended", p.VM.MoRef)
	default:
		return info, help.Errorf("vm-powered-on", p.VM.MoRef)
	}
	if !info.ChangeTracking && info.SnapshotCount > 0 {
		return info, help.Errorf("snapshot-blocks-tracking", p.VM.MoRef, info.SnapshotCount)
	}
	return info, nil
}

// checkPlan is the part of step 1 that a cold and a warm move share: the VM against the plan, and the plan against
// spec section 9, the images, the names, the fixed address and the licence.
func (r *run) checkPlan(p plan.Plan, info source.VMInfo) error {
	if err := r.checkVM(p, info); err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

// checkVM compares the VM's disks with the plan's and brings the plan's network cards up to date in the record.
func (r *run) checkVM(p plan.Plan, info source.VMInfo) error {
	if err := matchDisks(p, info); err != nil {
		return err
	}
	r.mu.Lock()
	nics, notes := RefreshNICs(r.rec.Plan.VM.NICs, info.PlanNICs(), p.Target.IP)
	r.rec.Plan.VM.NICs = nics
	r.mu.Unlock()
	for _, n := range notes {
		r.note(n)
	}
	r.save()
	return nil
}

// RefreshNICs is the plan's network cards brought up to date with the cards vCenter reports now. Each planned card
// takes its MAC address, label and addresses from the live card with the same key and keeps the plan's choice of
// which card the new server replaces: a cold move's VM is off, Tools reports no addresses, and choosing again would
// discard an engineer's edit. A plan with no cards, or whose carried card is gone, gets the live cards with one
// chosen by plan.MarkCarried. A live card the plan does not list is added, not carried.
func RefreshNICs(planned, live []plan.NIC, ip string) ([]plan.NIC, []help.Message) {
	if len(live) == 0 {
		return planned, nil
	}
	if len(planned) == 0 {
		return plan.MarkCarried(live, ip), nil
	}
	byKey := make(map[int32]plan.NIC, len(live))
	for _, n := range live {
		byKey[n.Key] = n
	}
	var out []plan.NIC
	changed, planKey := false, map[int32]bool{}
	var gone string
	for _, p := range planned {
		planKey[p.Key] = true
		l, ok := byKey[p.Key]
		if !ok {
			changed = true
			if p.Carried {
				gone = p.Label
			}
			continue
		}
		if !strings.EqualFold(l.MAC, p.MAC) {
			changed = true
		}
		l.MAC = strings.ToLower(l.MAC)
		l.Carried = p.Carried
		out = append(out, l)
	}
	for _, n := range live {
		if !planKey[n.Key] {
			changed = true
			n.MAC = strings.ToLower(n.MAC)
			n.Carried = false
			out = append(out, n)
		}
	}
	hasCarried := false
	for _, n := range out {
		hasCarried = hasCarried || n.Carried
	}
	var notes []help.Message
	if !hasCarried {
		out = plan.MarkCarried(out, ip)
		for _, n := range out {
			if n.Carried && gone != "" {
				notes = append(notes, help.New("note-carried-nic-gone", gone, describeNIC(n)))
			}
		}
	}
	if changed {
		var parts []string
		for _, n := range out {
			parts = append(parts, describeNIC(n))
		}
		notes = append([]help.Message{help.New("note-nics-changed", strings.Join(parts, ", "))}, notes...)
	}
	return out, notes
}

func describeNIC(n plan.NIC) string {
	return fmt.Sprintf("%s (%s)", n.Label, n.MAC)
}

// checkPlanBody is checkPlan without the VM: the plan against spec section 9, the images, the names, the fixed
// address and the licence. A Veeam move's step 1 runs it too, because it has no vCenter VM to match.
func (r *run) checkPlanBody(p plan.Plan) error {
	if err := r.checkPlanStatic(p); err != nil {
		return err
	}
	if err := r.checkImages(p); err != nil {
		return err
	}
	if err := r.checkSecurityGroups(p); err != nil {
		return err
	}
	if err := r.checkBootMinimum(p); err != nil {
		return err
	}
	if err := r.checkNamesFree(p); err != nil {
		return err
	}
	if p.Guest.IsWindows() {
		if err := r.checkWindowsKey(p.Target.SSHKey); err != nil {
			return err
		}
	}
	return r.checkLicence(p)
}

// checkPlanStatic is the plan against spec section 9 and the fixed address against its subnet.
func (r *run) checkPlanStatic(p plan.Plan) error {
	var err error
	var subnet vpc.SubnetAddresses
	if p.Target.IP != "" {
		if subnet, err = r.e.d.VPC.SubnetAddresses(r.ctx, p.Target.VPC, p.Target.Subnet); err != nil {
			return help.Errorf("fixed-ip-check-failed", p.Target.IP, p.Target.Subnet, err)
		}
	}
	if errs := p.Check(subnet.CIDR); len(errs) > 0 {
		code := ""
		for _, e := range errs {
			if code = help.CodeOf(e); code != "" {
				break
			}
		}
		refused := fmt.Errorf("the plan was refused: %w", errors.Join(errs...))
		if code == "" {
			return refused
		}
		return help.Wrap(code, refused)
	}
	if p.Target.ReusesServer() {
		subnet = subnet.Without(p.Target.IP)
	}
	if p.Target.IP != "" {
		if err := vpc.CheckFixedIP(p.Target.IP, subnet); err != nil {
			return fmt.Errorf("the plan was refused: %w", err)
		}
	}
	return nil
}

// matchDisks refuses a VM whose disks are no longer the plan's: the plan was made from an earlier look.
func matchDisks(p plan.Plan, info source.VMInfo) error {
	if len(info.Disks) != len(p.Disks) {
		return help.Errorf("plan-vm-changed", p.VM.MoRef, fmt.Sprintf("it has %d disks and the plan has %d", len(info.Disks), len(p.Disks)))
	}
	for _, d := range p.Disks {
		found := false
		for _, vd := range info.Disks {
			if vd.Key != d.Key {
				continue
			}
			found = true
			if vd.CapacityBytes != d.SizeBytes {
				return help.Errorf("plan-vm-changed", p.VM.MoRef, fmt.Sprintf("disk %s is %d bytes and the plan says %d", d.Name, vd.CapacityBytes, d.SizeBytes))
			}
		}
		if !found {
			return help.Errorf("plan-vm-changed", p.VM.MoRef, fmt.Sprintf("disk %s (key %d) is gone", d.Name, d.Key))
		}
	}
	return nil
}

// Step 5: enable tracking if it is off (only when the VM has no snapshots) and take the move's snapshot. From
// here on the source needs Finish, whatever happens, so the prepared state is kept even when Prepare fails: it
// may have taken the snapshot before the failure.
func (r *run) stepSnapshot(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	r.prepared = source.Prepared{MoRef: p.VM.MoRef, MoveID: r.id}
	r.snapshotTried = true
	prep, err := r.e.d.Source.Prepare(r.ctx, p.VM.MoRef, r.id)
	if err != nil {
		return err
	}
	r.prepared = prep
	r.mu.Lock()
	snap := prep.Snapshot
	r.rec.Snapshot, r.rec.EnabledTracking = &snap, prep.EnabledTracking
	r.mu.Unlock()
	r.save()
	return nil
}

type copyJob struct {
	disk  plan.Disk
	dev   string
	job   reader.Job
	start time.Time
}

// zeroSkipped is whether the first copy of a disk writes zeros to the areas the source does not use. A new volume reads
// as zeros, so on a virtual server only the boot volume, made from the stock image, needs them, and only on VMFS, where
// "not in use" is exact (spec 7, D15). A bare metal server's drives hold the stock image's old data, so every disk's
// gaps are zeroed there: from the drive's start to the source disk's size, the drive then equals the source disk byte
// for byte (#364). A disk read whole has no gap. The drive beyond the source disk's size is not written and keeps the
// stock image's data, except its last MiB, which the run from RAM zeroes; no partition of the guest reaches there.
// Zeroing it through the worker would write it over the network: about 34 minutes for a 447 GiB boot drive and about
// 9.5 hours for a 7,680 GB data drive at the 224 MB/s of finding S-354 (estimates), all of it added to a cold move's
// downtime, since the agent has no write-zeroes command.
func zeroSkipped(bareMetal bool, dk plan.Disk, whole bool) bool {
	if whole {
		return false
	}
	return bareMetal || dk.Role == plan.RoleBoot && strings.EqualFold(dk.DatastoreType, plan.DatastoreVMFS)
}

// Step 6: one reader per disk, all at once, through one ticket forward. The boot disk's skipped areas are written
// as zeros only on VMFS, where "not in use" is exact (spec 7, D15); a data disk's never are. On bare metal every
// disk's are (zeroSkipped).
func (r *run) stepCopy(p plan.Plan) error {
	d := r.e.d
	token := d.NewToken()
	// the readers keep this token, so a resumed move must serve tickets under the same one
	if err := d.Store.SaveToken(r.id, token); err != nil {
		return err
	}
	stop, err := r.wk.Forward(r.ctx, ticketPort, worker.TicketHandler(d.Source.Tickets(p.VM.MoRef), token))
	if err != nil {
		return err
	}
	defer stop()
	// a warm move's first copy carries its pass id; a cold move has none (r.warmState is empty)
	passID := r.warmState().InFlightPass
	var jobs []*copyJob
	for _, dk := range bootFirst(p) {
		ch, err := d.Source.InUse(r.ctx, r.prepared, dk.Key)
		if err != nil {
			return err
		}
		df, err := d.Source.DiskFile(r.ctx, r.prepared, dk.Key)
		if err != nil {
			return err
		}
		if ch.Whole {
			r.note(help.New("note-disk-read-whole", dk.Name, ch.Cause))
		}
		dev := r.targets[dk.Name].Name
		jobs = append(jobs, &copyJob{disk: dk, dev: dev, job: reader.Job{
			Path: df.Path, Size: df.Size, Areas: ch.Areas, Whole: ch.Whole,
			ZeroSkipped: zeroSkipped(r.bareMetal(), dk, ch.Whole),
			Device:      "/dev/" + dev, TicketURL: fmt.Sprintf("http://127.0.0.1:%d/ticket", ticketPort), Token: token,
			StatusFile: worker.ReaderStatusPath(dev), ESXiHosts: r.hosts, PassID: passID,
			// the disk is written to its end here and by no later pass, so what lies after it on a larger volume is cleared now (#581)
			ClearTail: true,
		}})
	}
	for _, j := range jobs {
		j.start = d.Now()
		if err := r.wk.StartReader(r.ctx, j.job); err != nil {
			return err
		}
	}
	return r.waitReaders(jobs)
}

// resumeCopy is step 6 for a move whose readers are already running on the worker: it serves tickets again under
// the saved token and reads each reader's status file. It starts no reader. A disk that already has a pass is done.
func (r *run) resumeCopy(p plan.Plan) error {
	d := r.e.d
	token, err := d.Store.LoadToken(r.id)
	if err != nil {
		return help.Errorf("resume-key-missing", r.id)
	}
	stop, err := r.wk.Forward(r.ctx, ticketPort, worker.TicketHandler(d.Source.Tickets(p.VM.MoRef), token))
	if err != nil {
		return err
	}
	defer stop()
	r.mu.Lock()
	var started time.Time
	if n := len(r.rec.Steps); n > 0 {
		started = r.rec.Steps[n-1].Start
	}
	passed := map[string]bool{}
	for _, ps := range r.rec.Passes {
		passed[ps.Disk] = true
	}
	r.mu.Unlock()
	passID := r.warmState().InFlightPass
	var jobs []*copyJob
	for _, dk := range bootFirst(p) {
		if !passed[dk.Name] {
			jobs = append(jobs, &copyJob{disk: dk, dev: r.targets[dk.Name].Name, start: started, job: reader.Job{PassID: passID}})
		}
	}
	return r.waitReaders(jobs)
}

// waitReaders polls the readers' status until every one is done, one fails, or the worker stays silent too long.
func (r *run) waitReaders(jobs []*copyJob) error {
	return r.waitReadersThen(jobs, r.addPass)
}

// waitReadersThen is waitReaders with what is done with each reader that finishes. A reader whose status time stands
// still for the unreachable timeout has died, and fails the wait. A pass with a limit (the warm final pass) fails once
// the limit has passed.
func (r *run) waitReadersThen(jobs []*copyJob, done func(*copyJob, reader.Status)) error {
	d := r.e.d
	deadline := time.Now().Add(d.Timeouts.Copy)
	var limitAt time.Time
	if r.passLimit > 0 {
		limitAt = d.Now().Add(r.passLimit)
	}
	beats := heartbeats{}
	var silentSince time.Time
	pending := jobs
	for len(pending) > 0 {
		var still []*copyJob
		var pollErr error
		for _, j := range pending {
			st, err := r.wk.ReaderStatus(r.ctx, j.dev)
			switch {
			case err != nil:
				pollErr = help.Errorf("reader-unreachable", j.disk.Name, err)
				still = append(still, j)
			case r.warm() && (st.PassID == "" || st.PassID != j.job.PassID):
				// a warm move accepts only a status that names this pass: one from an earlier pass, or one that names
				// none, means this pass's reader has not written one yet or never started. The cold move runs one copy
				// per worker and its jobs carry no pass id, so it does not check.
				pollErr = help.Errorf("reader-status-stale", j.disk.Name)
				still = append(still, j)
			case st.Err != "":
				return help.Errorf("reader-failed", j.disk.Name, st.Err)
			case st.Done:
				done(j, st)
			default:
				if !st.Updated.IsZero() {
					if _, dead := beats.look(j.dev, st, d.Timeouts.Unreachable); dead {
						return help.Errorf("reader-dead", j.disk.Name, d.Timeouts.Unreachable)
					}
				}
				still = append(still, j)
			}
		}
		pending = still
		if r.pollCancel != nil {
			if err := r.pollCancel(); err != nil {
				return err
			}
		}
		if pollErr != nil {
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) > d.Timeouts.Unreachable {
				return pollErr
			}
		} else {
			silentSince = time.Time{}
		}
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return help.Errorf("copy-timeout", d.Timeouts.Copy)
		}
		if !limitAt.IsZero() && d.Now().After(limitAt) {
			return help.Errorf("final-pass-timeout", r.passLimit)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
	return nil
}

func (r *run) addPass(j *copyJob, st reader.Status) {
	end := r.e.d.Now().UTC()
	pass := store.Pass{Disk: j.disk.Name, Bytes: st.BytesRead, Start: j.start.UTC(), End: end}
	if secs := end.Sub(j.start).Seconds(); secs > 0 {
		pass.Rate = float64(st.BytesRead) / secs
	}
	r.mu.Lock()
	if r.rec.Warm != nil {
		pass.Pass = r.rec.Warm.Passes + 1
	}
	r.rec.Passes = append(r.rec.Passes, pass)
	r.mu.Unlock()
	r.save()
	if st.Cleared > 0 {
		r.note(help.New("note-fetch-tail-cleared", j.disk.Name, st.Cleared))
	}
}

// domainName is the libvirt domain the worker converts under: the worker accepts only lower-case letters,
// digits and hyphens, and at most 63 characters.
func domainName(id string) string {
	var b strings.Builder
	for _, c := range strings.ToLower("v2v-" + id) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	s := b.String()
	if len(s) > 63 {
		s = s[:63]
	}
	return s
}

// Step 7: virt-v2v-in-place on the written volumes, then the guest fixes. A dirty NTFS volume is the help code
// ntfs-dirty: the move falls back and the tool never clears the flag (D16).
func (r *run) stepConvert(p plan.Plan) error {
	ordered := bootFirst(p)
	devs := make([]string, len(ordered))
	for i, dk := range ordered {
		devs[i] = r.targets[dk.Name].Name
	}
	// an encrypted boot disk with no key fails here, before the conversion is marked as started
	if err := r.checkEncrypted(r.wk, p, devs); err != nil {
		return err
	}
	// a resumed move finds the conversion running and does not start it again
	r.mu.Lock()
	started := r.rec.ConvertStarted
	r.rec.ConvertStarted = true
	r.mu.Unlock()
	r.convertStarted = true
	// the keys are on the worker for the length of the conversion and the checks and fixes that follow; a resumed move
	// puts them there again
	return r.withKeys(r.wk, func() error { return r.convertOnWorker(p, devs, started) })
}

func (r *run) convertOnWorker(p plan.Plan, devs []string, started bool) error {
	d := r.e.d
	if !started {
		// a guest with btrfs snapshots has more than one root, and virt-v2v-in-place stops to ask which to convert; the
		// root is chosen before it starts. Windows has one root.
		root := ""
		if !p.Guest.IsWindows() {
			var err error
			if root, err = r.wk.ChooseRoot(r.ctx, devs); err != nil {
				return err
			}
		}
		r.save()
		if err := r.wk.StartInPlace(r.ctx, domainName(r.id), devs, p.Guest.IsWindows(), root); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(d.Timeouts.Convert)
	var silentSince time.Time
	for {
		st, err := r.wk.InPlaceStatus(r.ctx)
		switch {
		case err != nil:
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) > d.Timeouts.Unreachable {
				return help.Errorf("worker-silent", err)
			}
		case st.Done:
			if err := st.Err(); err != nil {
				return err
			}
			if r.bareMetal() {
				return r.bmAfterConversion(p, devs)
			}
			root, err := r.checkGuestOS(p, devs)
			if err != nil {
				return err
			}
			return r.fixGuest(p, devs, root)
		default:
			silentSince = time.Time{}
		}
		if time.Now().After(deadline) {
			return help.Errorf("copy-timeout", d.Timeouts.Convert)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// checkGuestOS compares the operating system on the disks with the one the plan's stock image names, because the
// stock image sets the licence VPC bills (spec D92). It runs after the conversion, before the guest fixes and the new
// server, so a mismatch, or a disk that cannot be read, fails the step and the move falls back. A Veeam move
// compares at its own inspection (checkSourceGuestOS).
// It returns the guest's chosen root (empty for a guest with one root), which the guest fixes need.
func (r *run) checkGuestOS(p plan.Plan, devs []string) (string, error) {
	g, err := r.wk.InspectGuest(r.ctx, devs)
	if err != nil {
		return "", err
	}
	return g.Root, r.compareGuestOS(p, g)
}

func (r *run) compareGuestOS(p plan.Plan, g worker.GuestOS) error {
	disk := guestos.FromInspector(g.Distro, g.Product, g.Major)
	image, known := guestos.FromImage(p.Target.StockImage)
	if !known {
		return help.Errorf("guest-os-disk-mismatch", disk, p.Target.StockImage, "not an IBM stock image whose operating system the tool can read from its name")
	}
	if !guestos.Same(disk, image) {
		return help.Errorf("guest-os-disk-mismatch", disk, p.Target.StockImage, image)
	}
	m := help.New("note-guest-os-matches", disk, p.Target.StockImage)
	r.note(m)
	r.logf("%s", m.Message)
	return nil
}

func (r *run) fixGuest(p plan.Plan, devs []string, root string) error {
	if !p.Guest.IsWindows() {
		res, err := r.netFix(devs[0], root)
		if err != nil {
			return err
		}
		msgs, err := r.wk.FixGuest(r.ctx, devs[0], worker.GuestFix{ResetRegistration: r.resetRegistration, Root: root, Net: res})
		r.report(msgs)
		return err
	}
	notes, err := r.wk.FixWindowsGuest(r.ctx, devs, p.Guest.LicenceMode(), p.Guest.BitLockerAfterMoveMode())
	for _, n := range notes {
		r.note(n)
	}
	return err
}

// netFix reads the converted guest's network files and decides what to rewrite (spec 14.5). It uses the cards in the
// move record, which step 1 refreshed, not the plan the step was started with. A Veeam move has no MAC addresses:
// VBR does not report them. A read that fails for any reason, the size limit included, skips the rewrite with a warning;
// the guest fixes still run, and a guest left without a network fails the confirm step, which falls back there.
func (r *run) netFix(bootDev, root string) (guestnet.Result, error) {
	r.mu.Lock()
	nics := append([]plan.NIC(nil), r.rec.Plan.VM.NICs...)
	// a backup, an OVA and a Hyper-V VM carry no MAC addresses: the guest's network files are read and rewritten without them
	classicPlan := r.rec.Plan
	veeam := r.rec.Plan.Kind == plan.SourceVeeam || r.rec.Plan.Kind == plan.SourceOVA || r.rec.Plan.Kind == plan.SourceHyperV
	r.mu.Unlock()
	var in guestnet.Input
	if !veeam {
		if len(nics) == 0 {
			return guestnet.Result{}, nil
		}
		for _, n := range nics {
			in.OldMACs = append(in.OldMACs, n.MAC)
			if n.Carried {
				in.Carried = n.MAC
			}
		}
	}
	g, err := r.wk.ReadGuestNet(r.ctx, bootDev, root)
	if err != nil {
		if r.ctx.Err() != nil {
			return guestnet.Result{}, r.ctx.Err()
		}
		r.warn(help.New("note-guest-net-unread", err))
		return guestnet.Result{}, nil
	}
	r.note(guestnet.CloudInitState(g))
	var res guestnet.Result
	if classicPlan.IsClassic() {
		// a Classic guest's cards are told apart by MAC address, private from public (spec 5.3, D234)
		priv, pub := classicPlan.ClassicCardMACs()
		res = guestnet.RewriteClassic(g, guestnet.ClassicInput{Private: priv, Public: pub})
	} else {
		res = guestnet.Rewrite(g, in)
	}
	for _, m := range res.Notes {
		if e, ok := help.Lookup(m.Code); ok && e.Kind == help.Warning {
			r.warn(m)
		} else {
			r.note(m)
		}
	}
	return res, nil
}

// keepVolumes is the fall-back: the target volumes stay, in the ledger state kept, for diagnosis until
// `move release` deletes them. The tidy-up that follows removes only the worker and the key.
func (r *run) keepVolumes() {
	for _, v := range r.vols {
		_ = r.led.Mark("volume", v.Name, store.EntryKept, "kept for diagnosis; move release deletes it")
	}
}

// stopTarget stops the new server after a fall-back, so it does not answer on the source's address. The server is
// kept, not deleted: it is part of what move release removes. A failed stop is a warning, not a failure.
func (r *run) stopTarget(p plan.Plan) {
	r.mu.Lock()
	id := r.rec.Outcome.TargetInstanceID
	r.mu.Unlock()
	if id == "" {
		return
	}
	// a cancelled move falls back too, so the stop must not use the cancelled context
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := r.e.d.VPC.StopInstance(ctx, id, r.e.d.Timeouts.Instance); err != nil {
		r.warn(help.New("fallback-stop-failed", p.Target.Name, err))
		return
	}
	r.note(help.New("note-fallback-server-stopped", p.Target.Name))
}

// keepConversionLog copies the worker's conversion log into the move's folder as convert.log, through the secret
// filter, before the tidy-up deletes the worker. It does nothing when no conversion started. A failed copy is a
// warning, never a failure. Step 9 calls it before it deletes the worker; the finish step calls it for a move that
// ended earlier.
func (r *run) keepConversionLog(ctx context.Context) {
	if !r.convertStarted || r.wk == nil {
		return
	}
	r.convertStarted = false // once only: step 9 keeps it before it deletes the worker, the tidy-up keeps it otherwise
	read := r.wk.ConversionLog
	if r.rw != nil {
		read = r.rw.RestoreConversionLog // a Veeam move's conversion is virt-v2v on the presented backup, with its own log
	}
	text, err := read(ctx)
	if err == nil {
		text = r.redact(text)
		err = r.e.d.Store.SaveLog(r.id, "convert.log", []byte(text))
	}
	if err != nil {
		r.warn(help.New("convert-log-not-kept", err))
	}
}

// finishStep is step 11: put the source back (remove the move's snapshots, switch tracking off if the tool
// switched it on), then remove everything the ledger still holds. It runs on every exit, cancelled or not.
func (r *run) finishStep() error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	return r.step(r.sd.finish, func() error {
		var errs []error
		if r.snapshotTried && !r.veeam() {
			if r.e.d.Source == nil {
				r.noteSnapshotLeft("the cancel could not use vCenter (not configured, incomplete or not answering; the move log says which)")
			} else if err := r.e.d.Source.Finish(ctx, r.prepared); err != nil {
				errs = append(errs, err)
				r.noteSnapshotLeft("vCenter did not confirm the removal")
			}
		}
		r.keepConversionLog(ctx)
		// the fetch's files go with the worker, but a worker that is still there is cleaned first
		r.dropOVAScratch()
		r.dropClassic()
		r.dropClassicImageFetch()
		r.dropClassicImage()
		r.dropAgent()
		r.dropHyperVFetch()
		r.dropOCPVFetch()
		r.dropOCPVExport()
		// a key that the conversion step could not remove is removed here, while the worker still exists
		r.removeKeys()
		r.closeBMConsole()
		if err := r.tidy(ctx); err != nil {
			errs = append(errs, err)
		}
		if len(errs) == 1 {
			return errs[0]
		}
		return errors.Join(errs...)
	})
}

// noteSnapshotLeft tells the operator which snapshot of the tool's may be on which source VM, and whether the tool
// switched change tracking on, when the finish step could not put the source back. Only the tool's own snapshot is
// named: its name begins "vvm-move" and carries the move's id. When the record holds no snapshot, the move stopped
// somewhere in step 5 and the snapshot may not exist, which the note says.
func (r *run) noteSnapshotLeft(why string) {
	snap := fmt.Sprintf("%q", r.prepared.Snapshot.Name)
	if r.prepared.Snapshot.Name == "" {
		snap = fmt.Sprintf("whose name begins %q (it may not exist, if the move stopped before taking it)", "vvm-move "+r.id)
	}
	tracking := ""
	if r.prepared.EnabledTracking {
		tracking = "; the tool also switched change tracking on for this VM, so switch it off after removing the snapshot"
	}
	r.note(help.New("note-snapshot-left-on-source", snap, r.rec.Plan.VM.Name, r.prepared.MoRef, why, tracking))
}
