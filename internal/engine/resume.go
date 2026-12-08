package engine

import (
	"context"
	"errors"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// resumable are the steps a stopped move can continue from. The copy and the convert step run on the worker by
// themselves, so a new control process picks them up by reading the worker's status. The confirm step only probes.
// Steps 8 and 9 detach and delete resources and cannot be repeated safely, and steps 1 to 5 hold no work to rejoin.
var resumable = map[string]bool{stepCopy: true, stepFetch: true, stepExport: true, stepStopSource: true, stepConvert: true, stepConfirm: true, stepFinish: true}

// needsWorker are the steps that talk to the worker.
var needsWorker = map[string]bool{stepCopy: true, stepFetch: true, stepExport: true, stepStopSource: true, stepConvert: true}

// Resume continues a move that was running when the control process stopped. It loads the record and the saved key,
// opens a new session on the worker, serves tickets again when the move is copying, and continues from Record.Step.
// It refuses a move that has finished, one whose key or token was not kept and one whose worker is gone, and it
// touches nothing when it refuses. A move with a cancel request is tidied at whatever step it stopped in, except a
// Veeam or cold move whose new server passed its confirm step, which is finished instead (D50).
func (e *Engine) Resume(ctx context.Context, id string, opts Options) (store.Record, error) {
	d := e.d
	rec, err := d.Store.LoadRecord(id)
	if err != nil {
		return store.Record{}, err
	}
	if rec.Outcome.Status != store.StatusRunning {
		return rec, help.Errorf("resume-move-finished", id, rec.Outcome.Status)
	}
	cancel, err := d.Store.Request(id, "cancel")
	if err != nil {
		return rec, err
	}
	// a Veeam move is ended by one rule whether or not a cancel is pending: see resumeVeeam
	if rec.Plan.SourceKind() == plan.SourceVeeam {
		return e.resumeVeeam(ctx, rec, opts, cancel)
	}
	if rec.Plan.IsAgent() {
		return e.resumeAgent(ctx, rec, opts, cancel)
	}
	if rec.Plan.IsClassic() {
		return e.resumeClassic(ctx, rec, opts, cancel)
	}
	if bareMetalMove(rec.Plan) && rec.Warm == nil {
		return e.resumeBareMetal(ctx, rec, opts, cancel)
	}
	if cancel && confirmPassed(rec) {
		// a move whose new server passed its confirm step has a working server, so a cancel does not remove it (D50)
		r := e.restore(ctx, rec, opts)
		r.logf("move %s has a cancel request, but its new server passed its confirm step; finishing the move", id)
		return e.conclude(ctx, r, rec.Plan, nil)
	}
	if cancel {
		r := e.restore(ctx, rec, opts)
		r.logf("move %s was cancelled while no control process ran it; tidying up", id)
		return e.conclude(ctx, r, rec.Plan, context.Canceled)
	}
	if rec.Warm != nil {
		return e.resumeWarm(ctx, rec, opts)
	}
	pem, err := d.Store.LoadKey(id)
	if err != nil || len(pem) == 0 {
		return rec, help.Errorf("resume-key-missing", id)
	}
	if !resumable[rec.Step] {
		return rec, help.Errorf("resume-step-not-resumable", id, rec.Step, id)
	}
	if rec.Step == stepCopy {
		if tok, err := d.Store.LoadToken(id); err != nil || tok == "" {
			return rec, help.Errorf("resume-key-missing", id)
		}
	}
	if needsWorker[rec.Step] {
		if w, ok := findEntry(rec.Ledger, d.NamePrefix+"-"+id+"-worker"); !ok || w.ID == "" || w.State != store.EntryCreated {
			return rec, help.Errorf("resume-worker-missing", id, rec.Step, id)
		}
	}
	kp, err := worker.ParseKeyPair(pem)
	if err != nil {
		return rec, err
	}
	r, err := e.rebuild(ctx, rec, opts, kp)
	if err != nil {
		return rec, err
	}
	r.logf("move %s resumed in step %s", id, rec.Step)
	p := rec.Plan
	steps := r.stepList()
	for i, s := range steps {
		if s.name == rec.Step {
			if s.name == stepCopy {
				steps[i].fn = r.resumeCopy
			}
			steps = steps[i:]
			break
		}
	}
	if rec.Step == stepFinish {
		steps = nil
	}
	return e.conclude(ctx, r, p, r.runSteps(p, steps))
}

func findEntry(l store.Ledger, name string) (store.Entry, bool) {
	for _, en := range l.Entries {
		if en.Type == "instance" && en.Name == name {
			return en, true
		}
	}
	return store.Entry{}, false
}

// restore makes the run of a stopped move from its record alone: the ledger, the plan's tags and the source's state.
// It calls nothing outside the control process.
func (e *Engine) restore(ctx context.Context, rec store.Record, opts Options) *run {
	p := rec.Plan
	r := newRun(e, ctx, opts, rec.ID)
	r.kind = p.SourceKind()
	switch p.SourceKind() {
	case plan.SourceVeeam:
		r.sd = restoreSteps
	case plan.SourceOVA:
		r.sd = ovaSteps
	case plan.SourceHyperV:
		r.sd = hypervSteps
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		r.sd = classicSteps
	case plan.SourceOCPV:
		r.sd = ocpvSteps
		r.ocpvExportLive = ocpvSteps.index(rec.Step) >= ocpvSteps.index(stepExport)
	}
	if p.IsAgent() {
		r.sd = agentSteps
	}
	if bareMetalMove(p) {
		r.sd = bmColdStepsOf(p)
		if p.SourceKind() == plan.SourceOCPV {
			r.ocpvExportLive = r.sd.index(rec.Step) >= r.sd.index(stepBMExport)
		}
	}
	r.rec = rec
	r.tags = p.Target.Tags
	r.led = newLedger(rec.Ledger, r.setLedger, e.d.Now)
	r.keyID, _ = r.ledgerID("ssh-key", r.base+"-key")
	r.convertStarted = rec.ConvertStarted
	// the keys are read, and their values hidden, before anything is logged or kept. A key that cannot be read stops only
	// a step that needs it: the conversion, which uploads the keys again.
	r.keyErr = r.loadKeys(p)
	r.resetRegistration = rec.ResetRegistration
	// the source needs Finish once step 5 was started, and it is harmless to ask before that
	r.snapshotTried = rec.Snapshot != nil || stepIndex(rec.Step) >= stepIndex(stepSnapshot)
	if r.bareMetal() {
		r.snapshotTried = rec.Snapshot != nil || bmColdSteps.index(rec.Step) >= bmColdSteps.index(stepBMSnapshot)
	}
	if r.noVCenter() {
		r.snapshotTried = false // a Veeam, an OVA or a Hyper-V move has no vCenter source to finish
	}
	r.prepared = source.Prepared{MoRef: p.VM.MoRef, MoveID: rec.ID, EnabledTracking: rec.EnabledTracking}
	if rec.Snapshot != nil {
		r.prepared.Snapshot = *rec.Snapshot
	}
	if w := rec.Warm; w != nil && !p.IsAgent() {
		r.sd = warmSteps
		if bareMetalMove(p) {
			r.sd = bmWarmSteps
		}
		r.ws = warmSettings(p)
		r.pollCancel = r.cancelRequested
		r.snapshotTried = r.sd.index(rec.Step) >= r.sd.index(r.sd.firstCopy())
		r.prepared.EnabledTracking = w.EnabledTracking
		switch {
		case w.InFlight != nil:
			r.prepared.Snapshot = *w.InFlight
		case w.LastSnapshot != nil:
			r.prepared.Snapshot = *w.LastSnapshot
		}
	}
	// the target volumes, by the names the move gave them; the ledger holds their ids
	dataCount := 0
	for _, dk := range bootFirst(p) {
		name := volName(r.base, dk, dataCount)
		if dk.Role != plan.RoleBoot {
			dataCount++
		}
		r.copyVols[dk.Name] = plan.CopyVolumeFor(dk.VolumeProfile, dk.CapacityGB)
		if id, ok := r.ledgerID("volume", name); ok && id != "" {
			r.vols[dk.Name] = vpc.Volume{ID: id, Name: name}
		}
	}
	return r
}

// stepIndex is the position of a step name in the cold move's order, or -1.
func stepIndex(name string) int { return coldSteps.index(name) }

// rebuild makes the run of a stopped move from its record and from what the worker and VPC report: the state the
// first control process held in memory.
func (e *Engine) rebuild(ctx context.Context, rec store.Record, opts Options, kp worker.KeyPair) (*run, error) {
	d := e.d
	p := rec.Plan
	r := e.restore(ctx, rec, opts)
	r.kp = kp
	for k, v := range rec.Attachments {
		r.atts[k] = v
	}
	var err error
	if !r.noVCenter() {
		if r.hosts, err = d.Source.HostAddresses(ctx); err != nil {
			return nil, err
		}
	}
	if w, ok := r.led.Find("instance", r.base+"-worker"); ok && w.ID != "" && w.State == store.EntryCreated {
		if r.worker, err = d.VPC.GetInstance(ctx, w.ID); err != nil {
			return nil, err
		}
		r.wk = d.Dial(r.worker.PrimaryIP, kp)
		// a process that stopped may have left the key folder on the worker; the conversion step uploads fresh keys
		r.clearWorkerKeys()
		if !r.bareMetal() {
			if err := r.matchTargets(p); err != nil {
				return nil, err
			}
		}
	}
	if r.bareMetal() {
		if err := r.rejoinServer(rec); err != nil {
			return nil, err
		}
		return r, nil
	}
	if id := rec.Outcome.TargetInstanceID; id != "" {
		if r.target, err = d.VPC.GetInstance(ctx, id); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// matchTargets finds which worker device holds each target volume, by the serial of its attachment.
func (r *run) matchTargets(p plan.Plan) error {
	var tvs []worker.TargetVolume
	for _, dk := range bootFirst(p) {
		att, ok := r.atts[dk.Name]
		if !ok {
			return errors.New("the record holds no attachment for disk " + dk.Name)
		}
		tvs = append(tvs, worker.TargetVolume{DiskName: dk.Name, AttachmentID: att, CapacityGB: dk.CapacityGB})
	}
	devs, err := r.wk.Devices(r.ctx)
	if err != nil {
		return err
	}
	r.targets, err = worker.MatchTargets(devs, tvs)
	return err
}
