package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// The steps of a cold move onto a bare metal server (spec 3.6). Step names are stored in records, so these have their
// own names; the convert step keeps the cold move's name, 7-convert, and does the bare metal conversion here.
const (
	stepBMOrder    = "2-bm-order"
	stepBMRAM      = "3-bm-ram"
	stepBMSnapshot = "4-snapshot"
	stepBMCopy     = "5-copy"
	// stepBMStop, stepBMExport and stepBMFetch are the steps a Hyper-V or OpenShift move onto a bare metal server has in
	// the place of the snapshot and the copy, and an OVA move's fetch. Each has a number of its own in every set, so the
	// steps of a move do not repeat a number (#478).
	stepBMStop   = "4-stop-source"
	stepBMExport = "5-export"
	stepBMFetch  = "6-fetch"
	// stepBMFetchHyperV is a Hyper-V move's fetch: with no export step before it, it takes number 5, so the steps count on from the stop.
	stepBMFetchHyperV = "5-fetch"
	// stepBMFirstCopy and stepBMCheck are a warm move's first copy and check step. The warm move numbers the first copy 5
	// and its repeat passes 6, so on a bare metal server, which has a check between them, the first copy is 4 and the
	// check 5 (#482). A cold move's check is stepBMColdCheck, numbered after the fetch.
	stepBMFirstCopy = "4-first-copy"
	stepBMCheck     = "5-bm-check"
	stepBMColdCheck = "7-bm-check"
	stepBMConvertN  = "8-bm-convert"
	stepBMRestart   = "9-bm-restart"
	stepBMConfirm   = "10-bm-confirm"
	stepBMFinish    = "11-bm-finish"
)

// bmColdSteps are a cold bare metal move's steps. A failure at the restart or confirm step, the two where the guest can
// boot on the server, falls back (spec 3.9, D132): the server is stopped at once and kept for keepFailedHours
// (keepBMServer). The convert step never boots the guest, so a failure there, or earlier, or a cancel before that,
// deletes the server at once with everything else the move made (D133); the confirm step
// alone marks the server kept for good (stepBMConfirm).
var bmColdSteps = &stepSet{finish: stepBMFinish, confirm: stepBMConfirm, fallback: map[string]bool{stepBMRestart: true, stepBMConfirm: true}, order: []string{stepPlan, stepBMOrder, stepBMRAM,
	stepBMSnapshot, stepBMCopy, stepBMColdCheck, stepBMConvertN, stepBMRestart, stepBMConfirm, stepBMFinish}}

// bmOVASteps are an OVA move's steps onto a bare metal server: the cold bare metal move's, with the plan read from the OVA
// and the fetch in the place of the snapshot and the copy. An OVA has no source to put back, so a failure falls back at the
// same two steps and the server is kept or deleted by the same rules (section 3.9 of the bare metal spec).
var bmOVASteps = &stepSet{finish: stepBMFinish, confirm: stepBMConfirm, fallback: map[string]bool{stepBMRestart: true, stepBMConfirm: true}, order: []string{stepPlan, stepBMOrder, stepBMRAM,
	stepBMFetch, stepBMColdCheck, stepBMConvertN, stepBMRestart, stepBMConfirm, stepBMFinish}}

// bmHyperVSteps are a Hyper-V move's steps onto a bare metal server: the OVA move's, with the VM stopped after the server
// is ordered, run from RAM and its drives attached, and before the fetch. The server comes first because it bills from its
// order, so the VM, which runs until the stop, is off only for the copy (spec 17). A failure from the stop to the convert
// step falls back only once the tool has started to stop the VM (fallsBack), and the fall-back deletes the server and starts
// the VM again; a failure at the restart or confirm step keeps the server, stopped, and starts the VM again too (conclude).
var bmHyperVSteps = &stepSet{finish: stepBMFinish, confirm: stepBMConfirm,
	fallback: map[string]bool{stepBMStop: true, stepBMFetchHyperV: true, stepBMColdCheck: true, stepBMConvertN: true, stepBMRestart: true, stepBMConfirm: true},
	order:    []string{stepPlan, stepBMOrder, stepBMRAM, stepBMStop, stepBMFetchHyperV, stepBMColdCheck, stepBMConvertN, stepBMRestart, stepBMConfirm, stepBMFinish}}

// bmOCPVSteps are an OpenShift Virtualization move's steps onto a bare metal server: the Hyper-V move's, with the VM's export
// made after the stop and before the fetch. The server comes first for the same reason (spec 18): the VM runs until the stop.
// A failure from the stop to the convert step falls back only once the tool has started to stop the VM (fallsBack); the
// fall-back deletes the server, deletes the export and starts the VM again with the run state it had, and a failure at the
// restart or confirm step keeps the server, stopped, and does the same for the export and the VM (conclude).
var bmOCPVSteps = &stepSet{finish: stepBMFinish, confirm: stepBMConfirm,
	fallback: map[string]bool{stepBMStop: true, stepBMExport: true, stepBMFetch: true, stepBMColdCheck: true, stepBMConvertN: true, stepBMRestart: true, stepBMConfirm: true},
	order:    []string{stepPlan, stepBMOrder, stepBMRAM, stepBMStop, stepBMExport, stepBMFetch, stepBMColdCheck, stepBMConvertN, stepBMRestart, stepBMConfirm, stepBMFinish}}

// bmColdStepsOf is the cold bare metal step set of a plan: by the plan's source kind, because the failure code asks what
// the source needs put back.
func bmColdStepsOf(p plan.Plan) *stepSet {
	switch p.SourceKind() {
	case plan.SourceOVA:
		return bmOVASteps
	case plan.SourceHyperV:
		return bmHyperVSteps
	case plan.SourceOCPV:
		return bmOCPVSteps
	}
	return bmColdSteps
}

// BMConsole is a bare metal server's serial console session, held open from before the restart until the confirm step
// ends. *vpc.BareMetalConsoleSession is the real one.
type BMConsole interface {
	Output() string
	Close()
}

// bmWorker is a worker that reaches a bare metal server's drives and reads the copied disks for the bare metal checks.
// *worker.Session is one.
type bmWorker interface {
	RemoteDrives
	BareMetalChecker
	DriverFetcher
}

// bmRun is the state of a bare metal move: the server, the worker as one that reaches its drives, and the console.
type bmRun struct {
	id, ip  string
	srv     worker.BMServer
	w       bmWorker
	console BMConsole
	// earlier is the output of console sessions the controller ended and the confirm step replaced
	earlier string
	// endedNoted says the note about a console that ended and could not be opened again was made
	endedNoted bool
}

// endable is a console session that can say the controller ended it. The controller drops a session when the host
// power-cycles, so the confirm step opens another (#424).
type endable interface{ Ended() bool }

// bareMetalMove is whether a plan moves onto a bare metal server. Only the source kinds plan.BareMetalSource allows can
// (plan Check refuses the others with bm-source-not-vsphere in their own first step).
func bareMetalMove(p plan.Plan) bool {
	return p.Target.IsBareMetal() && plan.BareMetalSource(p.SourceKind())
}

// bareMetal is whether this run moves onto a bare metal server, cold or warm.
func (r *run) bareMetal() bool {
	return r.sd == bmColdSteps || r.sd == bmOVASteps || r.sd == bmHyperVSteps || r.sd == bmOCPVSteps || r.sd == bmWarmSteps
}

func (r *run) bmStepList() []stepDef {
	if r.ocpv() {
		return []stepDef{
			{stepPlan, r.stepBMPlanOCPV}, {stepBMOrder, r.stepBMOrder}, {stepBMRAM, r.stepBMRAM}, {stepBMStop, r.stepStopOCPV},
			{stepBMExport, r.stepExportOCPV}, {stepBMFetch, r.stepBMFetch}, {stepBMColdCheck, r.stepBMCheck}, {stepBMConvertN, r.stepBMConvert},
			{stepBMRestart, r.stepBMRestart}, {stepBMConfirm, r.stepBMConfirm},
		}
	}
	if r.hyperv() {
		return []stepDef{
			{stepPlan, r.stepBMPlanHyperV}, {stepBMOrder, r.stepBMOrder}, {stepBMRAM, r.stepBMRAM}, {stepBMStop, r.stepStopSource},
			{stepBMFetchHyperV, r.stepBMFetch}, {stepBMColdCheck, r.stepBMCheck}, {stepBMConvertN, r.stepBMConvert}, {stepBMRestart, r.stepBMRestart},
			{stepBMConfirm, r.stepBMConfirm},
		}
	}
	if r.ova() {
		return []stepDef{
			{stepPlan, r.stepBMPlanOVA}, {stepBMOrder, r.stepBMOrder}, {stepBMRAM, r.stepBMRAM}, {stepBMFetch, r.stepBMFetch},
			{stepBMColdCheck, r.stepBMCheck}, {stepBMConvertN, r.stepBMConvert}, {stepBMRestart, r.stepBMRestart}, {stepBMConfirm, r.stepBMConfirm},
		}
	}
	return []stepDef{
		{stepPlan, r.stepBMPlan}, {stepBMOrder, r.stepBMOrder}, {stepBMRAM, r.stepBMRAM}, {stepBMSnapshot, r.stepSnapshot},
		{stepBMCopy, r.stepBMCopy}, {stepBMColdCheck, r.stepBMCheck}, {stepBMConvertN, r.stepBMConvert}, {stepBMRestart, r.stepBMRestart},
		{stepBMConfirm, r.stepBMConfirm},
	}
}

// bmServerName is the server's name: the move's prefix and the plan's target name, so that the tidy-up can find a
// server whose order answered too late to record its id (spec 3.10, D135). VPC names are at most 63 characters. A move
// that reuses a server uses that server's own name, which the plan check put in the plan (spec 16.2).
func (r *run) bmServerName(p plan.Plan) string {
	if p.Target.ReusesServer() {
		return p.Target.ReusedServer()
	}
	n := r.base + "-" + p.Target.Name
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// bmLogin is the user the move's key logs in to the server as: root on IBM's Ubuntu image, vpcuser on the others
// (finding S-354).
func bmLogin(p plan.Plan) string {
	if os, ok := guestos.FromImage(p.Target.StockImage); ok && os.System == "ubuntu" {
		return "root"
	}
	return "vpcuser"
}

// bmKexec is whether the server starts the tool's environment by kexec rather than moving its stock system to RAM:
// every image but Ubuntu's, whose kernel freed the drive after the pivot (S-354, D141).
func bmKexec(p plan.Plan) bool { return bmLogin(p) != "root" }

func bmDisks(p plan.Plan) []plan.BareMetalDisk {
	if p.Target.BareMetal == nil {
		return nil
	}
	return p.Target.BareMetal.Disks
}

// bmRecord changes the move record's bare metal part under the run's lock, and saves the record.
func (r *run) bmRecord(change func(*store.BareMetalRecord)) {
	r.mu.Lock()
	if r.rec.BareMetal == nil {
		r.rec.BareMetal = &store.BareMetalRecord{}
	}
	change(r.rec.BareMetal)
	r.mu.Unlock()
	r.save()
}

// Step 1: the VM is off and is still the plan's; the plan passes its static checks; the worker image, the security
// groups and the server's name are checked; and the image the server is ordered with is found by name, so the order and
// a reinitialize use its id. The cloud checks of spec 3.4 ran when the plan was proposed or started (moves.Deps).
func (r *run) stepBMPlan(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if err := r.bmEngineReady(); err != nil {
		return err
	}
	info, err := r.describeStopped(p)
	if err != nil {
		return err
	}
	return r.checkBMPlan(p, info)
}

// bmEngineReady refuses a bare metal move on an engine that cannot make one.
func (r *run) bmEngineReady() error {
	d := r.e.d
	if d.BareMetal == nil {
		return help.Errorf("bm-not-available")
	}
	if len(d.Agent) == 0 {
		return help.Errorf("agent-not-embedded", "the engine was given none")
	}
	return nil
}

// checkBMPlan is step 1's checks of a bare metal move once the VM has been read, cold or warm.
func (r *run) checkBMPlan(p plan.Plan, info source.VMInfo) error {
	if err := r.checkVM(p, info); err != nil {
		return err
	}
	return r.checkBMTarget(p)
}

// stepBMPlanOVA is step 1 of an OVA move onto a bare metal server: the plan is cold and names an OVA with disk file names the
// worker accepts, the OVA's address is still one the control side may fetch from, and the bare metal checks of
// checkBMTarget pass. No vCenter call is made: there is no VM.
func (r *run) stepBMPlanOVA(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if p.OVA == nil {
		return help.Errorf("plan-no-ova")
	}
	for _, dk := range p.Disks {
		if !worker.CheckOVAFileName(dk.Name) {
			return help.Errorf("ova-disk-name-unsafe", dk.Name)
		}
	}
	if err := r.bmEngineReady(); err != nil {
		return err
	}
	if _, err := r.e.d.ResolveOVA(r.ctx, p.OVA.URL); err != nil {
		return err
	}
	return r.checkBMTarget(p)
}

// stepBMPlanHyperV is step 1 of a Hyper-V move onto a bare metal server: the VM as the host reports it now against the plan
// (checkHyperVVM), then the bare metal checks of checkBMTarget. The VM is not stopped here.
func (r *run) stepBMPlanHyperV(p plan.Plan) error {
	if err := r.bmEngineReady(); err != nil {
		return err
	}
	if err := r.checkHyperVVM(p); err != nil {
		return err
	}
	return r.checkBMTarget(p)
}

// stepBMPlanOCPV is step 1 of an OpenShift Virtualization move onto a bare metal server: the VM as the cluster reports it now
// against the plan (checkOCPVVM), then the bare metal checks of checkBMTarget. The VM is not stopped here.
func (r *run) stepBMPlanOCPV(p plan.Plan) error {
	if err := r.bmEngineReady(); err != nil {
		return err
	}
	if err := r.checkOCPVVM(p); err != nil {
		return err
	}
	return r.checkBMTarget(p)
}

// checkBMTarget is the part of step 1's checks of a bare metal move that does not read the source: the plan, the worker
// image, the security groups, the server's name and the image the server is ordered with.
func (r *run) checkBMTarget(p plan.Plan) error {
	d := r.e.d
	if err := r.checkPlanStatic(p); err != nil {
		return err
	}
	if err := r.checkImage("worker", p.Worker.Image); err != nil {
		return err
	}
	if err := r.checkSecurityGroups(p); err != nil {
		return err
	}
	if !p.Target.ReusesServer() {
		// a reused server keeps its own name, so the move's name makes no clash
		name := r.bmServerName(p)
		_, taken, err := d.BareMetal.FindBareMetal(r.ctx, name)
		if err != nil {
			return help.Errorf("name-check-failed", name, err)
		}
		if taken {
			return help.Errorf("target-name-in-use", name)
		}
	}
	images, err := d.BareMetal.BareMetalImages(r.ctx)
	if err != nil {
		return help.Errorf("bm-cloud-check-failed", "list the images VPC allows on a bare metal server", err)
	}
	for _, im := range images {
		if im.Name == p.Target.StockImage {
			price := vpc.Price{}
			switch os, ok := guestos.FromImage(im.Name); {
			case p.Target.ReusesServer():
				// the licence line of the server's own image is not known, so only its profile's price is
				price = d.BareMetal.BareMetalProfilePrice(r.ctx, p.Target.Profile)
			case ok:
				price = vpc.BareMetalHourly(r.ctx, d.BareMetal, p.Target.Profile, os.System)
			}
			r.bmRecord(func(b *store.BareMetalRecord) {
				b.ImageID, b.ImageName, b.Profile, b.Licence = im.ID, im.Name, p.Target.Profile, p.Guest.LicenceMode()
				b.Reused = p.Target.ReusesServer()
				b.HourlyKnown = price.Known
				b.HourlyUSD = 0
				if price.Known {
					b.HourlyUSD = price.USDPerHour
				}
			})
			return nil
		}
	}
	return help.Errorf("bm-image-not-allowed", p.Target.StockImage, "it is not an available image that VPC allows on a bare metal server in region "+p.Target.Region)
}

// Step 2: the reserved address, the move's RSA key (every image takes one), then the order. The order comes before
// the worker, so a profile without capacity costs nothing else (D120); once VPC has taken the order, the worker is made
// while the server starts.
func (r *run) stepBMOrder(p plan.Plan) error {
	d := r.e.d
	if r.bmReused() {
		return r.stepBMReuse(p)
	}
	if err := r.reserveTargetIP(p); err != nil {
		return err
	}
	if err := r.makeKey(p, d.NewRSAKey); err != nil {
		return err
	}
	name := r.bmServerName(p)
	r.mu.Lock()
	imageID := r.rec.BareMetal.ImageID
	r.mu.Unlock()
	var srv vpc.BareMetalServer
	if _, err := r.led.Create(r.ctx, store.LedgerBareMetalServer, name, "the bare metal server the guest moves onto; it bills from its order until it is deleted", func() (string, error) {
		return r.create(d.Timeouts.ServerCreate, func(ctx context.Context) (string, error) {
			s, err := d.BareMetal.CreateBareMetal(ctx, vpc.BareMetalSpec{Name: name, Profile: p.Target.Profile, Image: imageID, KeyID: r.keyID,
				Placement: r.targetPlacement(p), Tags: r.tags})
			srv = s
			return s.ID, err
		})
	}); err != nil {
		return err
	}
	r.bm.id, r.bm.ip = srv.ID, srv.PrimaryIP
	r.bmRecord(func(b *store.BareMetalRecord) { b.ServerID, b.Ordered = srv.ID, d.Now().UTC() })
	if srv.TagError != "" {
		r.note(help.New("note-bm-tag-refused", name, srv.TagError))
	}
	return r.waitServerAndMakeWorker(p, srv.ID)
}

// waitServerAndMakeWorker makes the worker while the server, ordered or reinitialized, starts, and records when it ran.
func (r *run) waitServerAndMakeWorker(p plan.Plan, id string) error {
	d := r.e.d
	volumeShare, err := r.workerVolumeShare(p)
	if err != nil {
		return err
	}
	return parallel(r.ctx, func(ctx context.Context) error {
		running, err := d.BareMetal.WaitBareMetalRunning(ctx, id, d.Timeouts.BareMetal)
		if err != nil {
			return err
		}
		if running.PrimaryIP != "" {
			r.bm.ip = running.PrimaryIP
		}
		r.bmRecord(func(b *store.BareMetalRecord) {
			if b.Running.IsZero() {
				b.Running = d.Now().UTC()
			}
		})
		return nil
	}, func(ctx context.Context) error {
		return r.makeWorker(ctx, p, volumeShare)
	})
}

// Step 3: run the server from RAM and attach its drives to the worker (spec 3.5).
func (r *run) stepBMRAM(p plan.Plan) error {
	bw, ok := r.wk.(bmWorker)
	if !ok {
		return help.Errorf("worker-no-bm-support")
	}
	r.bm.w = bw
	err := r.runFromRAM(p)
	if !errors.Is(err, worker.ErrEnvNotUp) || r.ctx.Err() != nil {
		return err
	}
	// The kexec was taken but the environment did not answer: the server is in an unknown state. A reinitialize writes
	// the stock image again and the start runs once more; a second failure fails the step (D146).
	r.note(help.New("note-bm-env-retried", r.bmServerName(p)))
	return r.reinitialize(p)
}

// runFromRAM starts a newly ordered or reinitialized server from RAM, which zeroes the ends of each drive the plan uses,
// and attaches the drives to the worker as the move's target devices. It runs once per start of the server.
func (r *run) runFromRAM(p plan.Plan) error {
	srv := worker.BMServer{IP: r.bm.ip, Login: bmLogin(p), Kexec: bmKexec(p)}
	st, err := r.bm.w.StartServer(r.ctx, srv, r.kp.Private, r.e.d.Agent, bmDisks(p))
	if err != nil {
		return err
	}
	srv.Login, srv.Drives = worker.BMRunLogin, st.Drives
	r.bm.srv = srv
	r.bmRecord(func(b *store.BareMetalRecord) {
		if b.Reinit == reinitDone {
			b.Reinit = reinitInRAM
		}
		b.Drives = nil
		for _, dr := range st.Drives {
			b.Drives = append(b.Drives, store.BareMetalDrive{Path: dr.Path, SizeBytes: dr.SizeBytes})
		}
	})
	if st.ReleaseRetried {
		r.bmRecord(func(b *store.BareMetalRecord) { b.RAMRetried = true })
		r.note(help.New("note-bm-ram-retried", r.bmServerName(p)))
	}
	targets, err := r.bm.w.AttachDrives(r.ctx, srv, bootFirst(p), bmDisks(p))
	if err != nil {
		return err
	}
	r.targets = targets
	r.bmRecord(func(b *store.BareMetalRecord) {
		if b.Reinit != "" {
			b.Reinit = reinitAttached
		}
	})
	return nil
}

// Step 6 of an OVA, Hyper-V or OpenShift Virtualization move onto a bare metal server: the worker downloads the OVA, reads the
// VM's disks from the host's share, or downloads them from the VM's export, and writes each disk onto its drive, every byte of
// it (a drive holds the stock image's data), while the server discards the range past each disk. A fetch that fails because
// the server restarted is run again once the server has been reinitialized (copyUntilNoRestart); the VM stays stopped
// meanwhile, and an export that the first try deleted is made again.
func (r *run) stepBMFetch(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	fetch := func() error { return r.fetchOVA(p) }
	switch {
	case r.hyperv():
		fetch = func() error { return r.fetchHyperV(p) }
	case r.ocpv():
		fetch = func() error { return r.fetchOCPV(p) }
	}
	return r.copyUntilNoRestart(p, fetch)
}

// Step 5: copy every disk onto its drive, gaps zeroed up to the source disk's size (zeroSkipped), then compare the boot
// disk with the source; the data disks are not compared. A copy that fails
// because the server stopped answering means it restarted: it is reinitialized, run from RAM again and copied in full,
// once (spec 3.5, D123). The source runs on throughout.
func (r *run) stepBMCopy(p plan.Plan) error {
	return r.copyUntilNoRestart(p, func() error { return r.copyOntoServer(p) })
}

// copyUntilNoRestart runs copy, and runs it again once the server has been reinitialized when it failed because the
// server restarted (bmRestarted).
func (r *run) copyUntilNoRestart(p plan.Plan, copy func() error) error {
	for {
		err := r.discardWhile(p, copy)
		if err == nil {
			r.reinitOver()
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
}

// discardWhile runs copy and, at the same time, has the server discard the range of each drive past its source disk
// (#418). The copy writes only inside the source size, and the last MiB was zeroed when the drives were prepared, so
// the two never touch the same bytes. A discard that fails is a warning, not a failure: what it clears is the stock
// image's old data, no guest data. It is joined before discardWhile returns, so none runs on after the step.
func (r *run) discardWhile(p plan.Plan, copy func() error) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := r.bm.w.DiscardPast(r.ctx, r.bm.srv, p.Disks, bmDisks(p)); err != nil && r.ctx.Err() == nil {
			r.warn(help.New("bm-discard-failed", r.bmServerName(p), err))
		}
	}()
	err := copy()
	<-done
	return err
}

// bmRestarted looks at a copy that failed with err and reports whether the server restarted: it stopped answering
// SSH. The first restart of a move is noted, and the server is reinitialized and run from RAM again, so the caller
// copies every disk again (spec 3.5, D123); a second one is bm-server-restarted-again. A cancelled move did not
// restart.
func (r *run) bmRestarted(p plan.Plan, err error) (bool, error) {
	if r.ctx.Err() != nil || !r.serverStoppedAnswering() {
		return false, nil
	}
	name := r.bmServerName(p)
	r.mu.Lock()
	again := r.rec.BareMetal != nil && r.rec.BareMetal.RestartedDuringCopy
	r.mu.Unlock()
	if again {
		return true, help.Errorf("bm-server-restarted-again", name, err)
	}
	r.warn(help.New(r.restartedCode(), name))
	// everything the copy that follows depends on is saved before the reinitialize starts, so a v2vd that stops at any
	// moment of it resumes into the same copy (rejoinServer)
	r.mu.Lock()
	step := r.rec.Step
	r.mu.Unlock()
	if r.warm() {
		r.setWarm(func(w *store.Warm) {
			if isFirstCopy(step) {
				w.PassSeq++
				w.InFlightPass = fmt.Sprintf("%s-%d", r.id, w.PassSeq)
			} else {
				w.FullCopyNext, w.Checked, w.NextPassAt = true, false, r.e.d.Now().UTC()
			}
		})
	}
	r.dropInFlightPasses()
	r.bmRecord(func(b *store.BareMetalRecord) { b.RestartedDuringCopy, b.Reinit = true, reinitStarted })
	return true, r.reinitialize(p)
}

// restartedCode is the warning for a server that restarted during the copy. Its last words say what the source did,
// which depends on the source kind (#476): an OpenShift or Hyper-V VM was stopped by the tool, a cold vSphere VM was
// off, an OVA has no VM, and a warm vSphere VM keeps running.
func (r *run) restartedCode() string {
	switch {
	case r.hyperv() || r.ocpv():
		return "bm-server-restarted-source-stopped"
	case r.ova():
		return "bm-server-restarted-no-source"
	case r.warm():
		return "bm-server-restarted"
	}
	return "bm-server-restarted-source-off"
}

// serverStoppedAnswering looks at the server after a copy failed. A server that is restarting can fail the drive's
// connection before it stops answering SSH, so a check that finds the drives or the agent down, or could not run, is
// repeated each poll for Timeouts.Unreachable; the server has stopped answering when any look finds no SSH answer. A
// check that finds everything reachable, or only the drives down while SSH answers for the whole time, does not (#413).
func (r *run) serverStoppedAnswering() bool {
	d := r.e.d
	deadline := time.Now().Add(d.Timeouts.Unreachable)
	for {
		err := r.bm.w.CheckDrives(r.ctx, r.bm.srv)
		if err == nil {
			return false
		}
		if errors.Is(err, worker.ErrServerUnreachable) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-r.ctx.Done():
			return false
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// The stages of a reinitialize after a server restart, saved in BareMetalRecord.Reinit as each is reached, so a v2vd
// that stops during one resumes from it (rejoinServer). Once the drives are attached again the copy that follows still
// has to run; the stage is cleared when it has run, or when a later pass is bound to run it (Warm.FullCopyNext).
const (
	reinitStarted  = "started"
	reinitDone     = "reinitialized"
	reinitInRAM    = "in-ram"
	reinitAttached = "attached"
)

// reinitOver clears the reinitialize stage once the copy after it no longer depends on it.
func (r *run) reinitOver() {
	r.mu.Lock()
	pending := r.rec.BareMetal != nil && r.rec.BareMetal.Reinit != ""
	r.mu.Unlock()
	if pending {
		r.bmRecord(func(b *store.BareMetalRecord) { b.Reinit = "" })
	}
}

// dropInFlightPasses forgets the disks the copy in flight had finished: the reinitialize wrote the stock image over
// them, so a resume must copy them again.
func (r *run) dropInFlightPasses() {
	r.mu.Lock()
	var kept []store.Pass
	if w := r.rec.Warm; w != nil {
		for _, ps := range r.rec.Passes {
			if ps.Pass != w.Passes+1 {
				kept = append(kept, ps)
			}
		}
	}
	r.rec.Passes = kept
	r.mu.Unlock()
	r.save()
}

func (r *run) copyOntoServer(p plan.Plan) error {
	if err := r.stepCopy(p); err != nil {
		return err
	}
	return r.compareBootOnServer(p)
}

// reinitialize writes the server's image again after it restarted, which takes its drives back to the image, and runs
// it from RAM again. The worker's connections to the old drives went with the server's agent, so they are removed
// first; the copy stopped at its first failed disk, and the other disks' readers, which still hold their devices
// open while qemu-nbd waits to reconnect, are ended before that, or the removal would find the devices busy.
func (r *run) reinitialize(p plan.Plan) error {
	d := r.e.d
	// No drive is attached yet when the environment did not come up (D146), so there are no readers to end.
	if len(r.targets) > 0 {
		if err := r.bm.w.StopReaders(r.ctx, r.bmDevs(p)); err != nil {
			return err
		}
	}
	if err := r.bm.w.DetachDrives(r.ctx); err != nil {
		return err
	}
	if err := d.BareMetal.StopBareMetal(r.ctx, r.bm.id, d.Timeouts.BareMetal); err != nil {
		return err
	}
	r.mu.Lock()
	imageID := r.rec.BareMetal.ImageID
	r.mu.Unlock()
	if err := d.BareMetal.ReinitializeBareMetal(r.ctx, r.bm.id, imageID, r.keyID); err != nil {
		return err
	}
	r.bmRecord(func(b *store.BareMetalRecord) { b.Reinit = reinitDone })
	return r.startAgain(p)
}

// startAgain waits, within the bare metal limit, for a reinitialized server to run its image again, and runs it from
// RAM and attaches its drives.
func (r *run) startAgain(p plan.Plan) error {
	d := r.e.d
	if _, err := d.BareMetal.WaitBareMetalRunning(r.ctx, r.bm.id, d.Timeouts.BareMetal); err != nil {
		return err
	}
	return r.runFromRAM(p)
}

// compareBootOnServer reads the boot disk whole from the move's snapshot and compares it with the server's boot drive, writing
// nothing (D33). A cold move has no later pass to put a difference right, so a difference fails the move. It runs
// before the first MiB is written: until then the worker's held-back copy of it is what is compared.
func (r *run) compareBootOnServer(p plan.Plan) error {
	d := r.e.d
	boot := bootFirst(p)[0]
	token, err := d.Store.LoadToken(r.id)
	if err != nil {
		return err
	}
	stop, err := r.wk.Forward(r.ctx, ticketPort, worker.TicketHandler(d.Source.Tickets(p.VM.MoRef), token))
	if err != nil {
		return err
	}
	defer stop()
	df, err := d.Source.DiskFile(r.ctx, r.prepared, boot.Key)
	if err != nil {
		return err
	}
	dev := r.targets[boot.Name].Name
	j := &copyJob{disk: boot, dev: dev, start: d.Now(), job: reader.Job{
		Path: df.Path, Size: df.Size, Whole: true, Compare: true,
		Device: "/dev/" + dev, TicketURL: fmt.Sprintf("http://127.0.0.1:%d/ticket", ticketPort), Token: token,
		StatusFile: worker.ReaderStatusPath(dev), ESXiHosts: r.hosts,
	}}
	if err := r.wk.StartReader(r.ctx, j.job); err != nil {
		return err
	}
	var st reader.Status
	if err := r.waitReadersThen([]*copyJob{j}, func(_ *copyJob, s reader.Status) { st = s }); err != nil {
		return err
	}
	if st.Differ > 0 {
		return help.Errorf("bm-copy-differs", boot.Name, st.Differ, st.FirstDiffer)
	}
	r.note(help.New("note-bm-copy-matched", boot.Name))
	return nil
}

// bmDevs are the move's target devices on the worker, boot disk first.
func (r *run) bmDevs(p plan.Plan) []string {
	ordered := bootFirst(p)
	devs := make([]string, len(ordered))
	for i, dk := range ordered {
		devs[i] = r.targets[dk.Name].Name
	}
	return devs
}

// Step 7: the after-first-copy checks, read only, and the network card driver packages fetched into the worker's cache
// when the guest's kernel needs them (spec 3.6 step 5, D125). Nothing is written to the server.
func (r *run) stepBMCheck(p plan.Plan) error {
	devs := r.bmDevs(p)
	root, err := r.wk.ChooseRoot(r.ctx, devs)
	if err != nil {
		return err
	}
	return r.checkAndFetch(p, devs, root)
}

// checkAndFetch runs the after-first-copy checks and the driver fetch on the copied disks devs, and records the
// guest's default kernel and the driver step.
func (r *run) checkAndFetch(p plan.Plan, devs []string, root string) error {
	d := r.e.d
	// No profile is known yet to need the vmd driver for a secondary drive (spec section 10), so it is not asked for.
	facts, err := checkBareMetalGuest(r.ctx, r.bm.w, p, devs, root, false, d.PackageMirrors)
	if err != nil {
		return err
	}
	drv, err := fetchBareMetalDriver(r.ctx, r.bm.w, p, devs, root, facts, d.PackageMirrors)
	if err != nil {
		return err
	}
	r.mu.Lock()
	recordDriver(&r.rec, drv)
	if r.rec.BareMetal == nil {
		r.rec.BareMetal = &store.BareMetalRecord{}
	}
	r.rec.BareMetal.Kernel = facts.Kernel
	r.mu.Unlock()
	r.save()
	return nil
}

// Step 8: the first write to the server since the copy is the held-back first MiB, with the backup partition table
// moved to the end of the drive (WriteHead); then the conversion, the guest fixes and the driver install, as the cold
// move converts (spec 3.6 step 6).
func (r *run) stepBMConvert(p plan.Plan) error {
	return r.untilServerLost(p, func() error {
		if err := r.bm.w.WriteHead(r.ctx, r.bm.srv); err != nil {
			return err
		}
		return r.stepConvert(p)
	})
}

// untilServerLost runs step, which reads and writes the server's drives through the worker, and ends it when the
// server stops answering SSH for Timeouts.Unreachable. The worker's block device for a drive has no request timeout,
// so a read of a drive whose server is gone does not return and the step would run until someone cancelled the move
// (#422). The step's calls get a context that the check ends; the step then fails with bm-server-lost-converting.
func (r *run) untilServerLost(p plan.Plan, step func() error) error {
	d := r.e.d
	parent := r.ctx
	ctx, cancel := context.WithCancel(parent)
	lost := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		var silentSince time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d.Timeouts.Poll):
			}
			if !errors.Is(r.bm.w.CheckDrives(ctx, r.bm.srv), worker.ErrServerUnreachable) {
				silentSince = time.Time{}
				continue
			}
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) > d.Timeouts.Unreachable {
				close(lost)
				cancel()
				return
			}
		}
	}()
	r.ctx = ctx
	err := step()
	r.ctx = parent
	cancel()
	<-watched
	select {
	case <-lost:
		return help.Errorf("bm-server-lost-converting", r.bmServerName(p), err)
	default:
	}
	// The loss can break a read and fail the step before the check's time is up: the step's own error then comes
	// first, so the server is looked at once more (#422).
	if err != nil && errors.Is(r.bm.w.CheckDrives(parent, r.bm.srv), worker.ErrServerUnreachable) {
		return help.Errorf("bm-server-lost-converting", r.bmServerName(p), err)
	}
	return err
}

// bmAfterConversion is what follows virt-v2v-in-place on bare metal: the disk's system is compared with the plan's
// guest (the server's image is the guest's own only for a licence-ibm RHEL or SLES guest, D121); the physical-server
// fixes install the driver packages fetched in step 6; and the kernel GRUB will boot is checked for the driver. The
// network is defined by interface name by the fixes themselves (D129), so the MAC rewrite of a virtual server is not run.
func (r *run) bmAfterConversion(p plan.Plan, devs []string) error {
	g, err := r.wk.InspectGuest(r.ctx, devs)
	if err != nil {
		return err
	}
	disk := guestos.FromInspector(g.Distro, g.Product, g.Major)
	want := guestos.OS{System: p.Guest.OSSystem, Version: p.Guest.OSVersion}
	if !guestos.Same(disk, want) {
		return help.Errorf("bm-guest-os-disk-mismatch", disk, want)
	}
	r.mu.Lock()
	drv := driverFromRecord(r.rec)
	r.mu.Unlock()
	msgs, err := r.wk.FixGuest(r.ctx, devs[0], worker.GuestFix{ResetRegistration: r.resetRegistration, Root: g.Root, BareMetal: true, Driver: drv})
	r.report(msgs)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return verifyBareMetalDriver(r.ctx, r.bm.w, &r.rec, devs, g.Root)
}

// Step 8: detach the drives from the worker (which flushes them), stop the copy agent, open the serial console and
// restart the server into the guest (spec 3.6 step 7).
func (r *run) stepBMRestart(p plan.Plan) error {
	// The stock image's RAM environment answers SSH at the planned address until the restart takes effect, so the
	// confirm step tells the guest from it by host key. With no key to compare, stop before anything is changed.
	key, err := r.e.d.HostKey(r.ctx, net.JoinHostPort(r.bm.ip, "22"))
	if err != nil {
		return help.Errorf("bm-ram-host-key-unreadable", r.bm.ip, err)
	}
	r.bmRecord(func(b *store.BareMetalRecord) { b.RAMHostKey = key })
	if err := r.bm.w.DetachDrives(r.ctx); err != nil {
		return err
	}
	if err := r.bm.w.StopAgent(r.ctx, r.bm.srv); err != nil {
		return err
	}
	r.openBMConsole(p)
	return r.e.d.BareMetal.RestartBareMetal(r.ctx, r.bm.id)
}

// openBMConsole opens the server's serial console before the restart, so the confirm step has the boot from its start.
// A console that cannot be opened is a note: the confirm step's verdict is SSH at the planned address.
func (r *run) openBMConsole(p plan.Plan) {
	c, err := r.newBMConsole()
	if err != nil {
		r.note(help.New("note-bm-console-not-opened", r.bmServerName(p), err))
		return
	}
	r.bm.console = c
}

// newBMConsole opens a serial console session on the server.
func (r *run) newBMConsole() (BMConsole, error) {
	d := r.e.d
	open := d.BareMetalConsole
	if open == nil {
		open = func(ctx context.Context, id string) (BMConsole, error) {
			s, err := d.BareMetal.BareMetalConsole(ctx, id, false)
			if err != nil {
				return nil, err
			}
			return s, nil
		}
	}
	return open(r.ctx, r.bm.id)
}

// reopenBMConsole replaces a console session the controller ended with a new one, keeping what the old one printed. A
// session that cannot be opened again is a note, made once, and the old one is kept for its output.
func (r *run) reopenBMConsole(p plan.Plan) {
	e, ok := r.bm.console.(endable)
	if !ok || !e.Ended() {
		return
	}
	c, err := r.newBMConsole()
	if err != nil {
		if !r.bm.endedNoted {
			r.bm.endedNoted = true
			r.note(help.New("note-bm-console-ended", r.bmServerName(p), err))
		}
		return
	}
	r.bm.earlier += r.bm.console.Output()
	r.bm.console.Close()
	r.bm.console = c
}

// closeBMConsole ends the console session, which frees the console for another; it does nothing when none is open.
func (r *run) closeBMConsole() {
	if r.bm.console != nil {
		r.bm.console.Close()
		r.bm.console = nil
	}
}

// Step 9: the guest must answer SSH at the server's address (D130). The serial console is only a record: whether it
// showed the login prompt and the ionic load is kept, and its output is saved for every bare metal move, filtered. On
// success the server and its reserved address are kept and the move is done; on failure the server is deleted with the
// rest (bmColdSteps).
func (r *run) stepBMConfirm(p plan.Plan) error {
	if err := r.bmConfirm(p); err != nil {
		return err
	}
	r.hookAfter(r.ctx, p, pointAfterAnswer, stepBMConfirm, "hook-failed-after-answer")
	return nil
}

// bmConfirm is the confirm step without its hook: SSH at the server's address, the console recorded and saved, and on
// success the server and its address kept as the move's result.
func (r *run) bmConfirm(p plan.Plan) error {
	d := r.e.d
	addr := net.JoinHostPort(r.bm.ip, "22")
	deadline := time.Now().Add(d.Timeouts.Boot)
	r.mu.Lock()
	ramKey := ""
	if r.rec.BareMetal != nil {
		ramKey = r.rec.BareMetal.RAMHostKey
	}
	r.mu.Unlock()
	var probeErr error
	for {
		if r.bm.console != nil {
			r.reopenBMConsole(p)
		}
		if probeErr = d.Probe(r.ctx, addr); probeErr == nil {
			// An answer is not enough: the stock image answers too, until the server has restarted into the guest.
			if key, kerr := d.HostKey(r.ctx, addr); kerr != nil {
				probeErr = kerr
			} else if ramKey == "" || key == ramKey {
				probeErr = help.Errorf("bm-still-stock-image")
			}
		}
		if probeErr == nil {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-r.ctx.Done():
			r.finishBMConsole(p, false)
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
	if probeErr != nil {
		saved := r.finishBMConsole(p, false)
		return help.Errorf("target-not-answering", addr, probeErr, saved)
	}
	r.finishBMConsole(p, true)
	_ = r.led.Mark(store.LedgerBareMetalServer, r.bmServerName(p), store.EntryKept, "the moved server stays")
	r.keepTargetIP(p)
	r.mu.Lock()
	r.rec.Outcome.TargetInstanceID, r.rec.Outcome.TargetIP = r.bm.id, r.bm.ip
	r.mu.Unlock()
	r.save()
	return nil
}

// finishBMConsole ends the confirm step's console session: it records whether the login prompt and the ionic load were
// seen, saves the output with the secret filter applied, closes the session and says what happened to the output, for
// the failure message. When the server answered, it first waits up to the console time limit for a prompt that prints
// just after SSH starts, and notes a server that answered but showed none. It does nothing when no console is open.
func (r *run) finishBMConsole(p plan.Plan, answered bool) string {
	c := r.bm.console
	if c == nil {
		return "its serial console was not open"
	}
	d := r.e.d
	out := r.bm.earlier + c.Output()
	if answered && !loginPrompt(out) {
		limit := time.Now().Add(d.Timeouts.Console)
		for time.Now().Before(limit) && !loginPrompt(out) {
			select {
			case <-r.ctx.Done():
				limit = time.Now()
			case <-time.After(d.Timeouts.Poll):
			}
			out = r.bm.earlier + c.Output()
		}
		if !loginPrompt(out) {
			r.note(help.New("note-bm-console-no-prompt", r.bmServerName(p)))
		}
	}
	r.bmRecord(func(b *store.BareMetalRecord) {
		b.PromptSeen, b.DriverLoadSeen = loginPrompt(out), strings.Contains(strings.ToLower(out), "ionic")
	})
	saved := r.saveConsole(out, nil)
	if r.consoleSaved {
		r.bmRecord(func(b *store.BareMetalRecord) { b.ConsolePath = store.ConsoleFile })
	}
	r.closeBMConsole()
	return saved
}

// loginPrompt says that console output shows a login prompt.
func loginPrompt(out string) bool { return strings.Contains(strings.ToLower(out), "login:") }

// resumeBareMetal ends a cold bare metal move from its record, when the control side stopped while it ran or when it
// is cancelled with no process running it. A cold bare metal move is not continued; a warm one is resumed as any warm
// move is (resumeWarm, rejoinServer), because it may have copied for days (D40). A move whose server passed its confirm step is finished, the server kept, even
// with a cancel pending (D50). Any other move has everything it made removed, the server first (D133), and ends
// cancelled or, without a cancel, failed as bm-move-interrupted.
func (e *Engine) resumeBareMetal(ctx context.Context, rec store.Record, opts Options, cancel bool) (store.Record, error) {
	r := e.restore(ctx, rec, opts)
	switch {
	case confirmPassed(rec):
		r.logf("move %s had passed its confirm step when the control side stopped; finishing it", rec.ID)
		return e.conclude(ctx, r, rec.Plan, nil)
	case cancel:
		r.logf("move %s was cancelled while no control process ran it; tidying up", rec.ID)
		return e.conclude(ctx, r, rec.Plan, context.Canceled)
	}
	r.logf("move %s was moving onto a bare metal server when the control side stopped; tidying up", rec.ID)
	err := help.Errorf("bm-move-interrupted", rec.ID)
	r.mu.Lock()
	o := &r.rec.Outcome
	o.FailedStep, o.Error, o.ErrorCode = rec.Step, err.Error(), "bm-move-interrupted"
	r.mu.Unlock()
	return e.conclude(ctx, r, rec.Plan, err)
}

// deleteBareMetal is the tidy-up of a bare metal server: stopped and deleted by its recorded id, or found by its name
// when the order's answer was lost, which only a name with the move's prefix allows (#187). It has its own limit, long
// enough for the stop and the delete's 20 minutes of retries (spec 3.9), so the tidy-up's shorter one does not end it
// while the server still bills.
func (r *run) deleteBareMetal(ctx context.Context, e store.Entry) error {
	id, err := r.requestBareMetalDelete(ctx, e)
	if err != nil || id == "" {
		return err
	}
	return r.awaitBareMetalGone(ctx, id)
}

// requestBareMetalDelete stops the server and has VPC delete it, and returns its id once VPC has accepted the delete,
// which is when the server can no longer run. It returns "" when there is no server to wait for. The wait for the
// server to be gone is awaitBareMetalGone, so a caller that must act as soon as the server cannot run does not wait
// for it (#456).
func (r *run) requestBareMetalDelete(ctx context.Context, e store.Entry) (string, error) {
	d := r.e.d
	if r.bmReused() {
		return "", errors.New("bare metal server " + e.Name + " was reused, and the tool never deletes a server it did not order")
	}
	if d.BareMetal == nil {
		return "", help.Errorf("bm-not-available")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.Timeouts.BareMetal)
	defer cancel()
	id := e.ID
	if id == "" && r.helperName(e.Name) {
		var err error
		if id, _, err = d.BareMetal.FindBareMetal(ctx, e.Name); err != nil {
			return "", err
		}
	}
	if id == "" {
		return "", nil
	}
	if err := d.BareMetal.DeleteBareMetal(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// awaitBareMetalGone waits until the server no longer exists and records the time.
func (r *run) awaitBareMetalGone(ctx context.Context, id string) error {
	d := r.e.d
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.Timeouts.BareMetal)
	defer cancel()
	if err := d.BareMetal.WaitBareMetalGone(ctx, id, d.Timeouts.BareMetal); err != nil {
		return err
	}
	r.bmRecord(func(b *store.BareMetalRecord) {
		if b.Deleted.IsZero() {
			b.Deleted = d.Now().UTC()
		}
	})
	return nil
}

// keepBMServer is the server's part of a bare metal move's fall-back, which runs before the source is powered on. A
// server that could have run the guest (keep, D132) is hard stopped at once, so it can never run beside the restarted
// source, and kept stopped: its ledger entry and its reserved address stay kept, and the record gets the time the tool
// deletes it, keepFailedHours ahead. A server that never ran the guest (a warm move that fell back before its restart
// step), one that is not to be kept (keepFailedHours of 0), and one that cannot be stopped, is deleted at once instead.
// The bill runs while the server is kept.
//
// A server that is deleted is stopped (VPC takes minutes) and its delete accepted before keepBMServer returns, so the
// source can be powered on; the wait for the server to be gone is the function it returns, which the caller runs after
// it powered the source on (#456).
func (r *run) keepBMServer(p plan.Plan, keep bool) (finish func()) {
	d := r.e.d
	name := r.bmServerName(p)
	finish = func() {}
	en, ok := r.led.Find(store.LedgerBareMetalServer, name)
	if !ok || en.ID == "" || d.BareMetal == nil {
		return // no server was ordered, or its answer was lost: the tidy-up finds it by name
	}
	if r.bmReused() {
		// a reused server is stopped and left after a failure before or after the restart: the keep timer is for a server
		// the tool ordered and may delete
		_ = r.leaveReusedServer(en)
		return
	}
	hours := 0
	if keep {
		hours = p.Target.BareMetal.KeepFailed()
	}
	if hours > 0 {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), d.Timeouts.BareMetal)
		err := d.BareMetal.StopBareMetal(ctx, en.ID, d.Timeouts.BareMetal)
		cancel()
		if err != nil {
			r.warn(help.New("bm-stop-failed", name, err))
			hours = 0
		}
	}
	if hours == 0 {
		id, err := r.requestBareMetalDelete(r.ctx, en)
		if err != nil {
			return
		}
		return func() {
			if id == "" || r.awaitBareMetalGone(r.ctx, id) == nil {
				_ = r.led.Mark(store.LedgerBareMetalServer, name, store.EntryDeleted, "failed and not kept")
			}
		}
	}
	now := d.Now().UTC()
	until := now.Add(time.Duration(hours) * time.Hour)
	_ = r.led.Mark(store.LedgerBareMetalServer, name, store.EntryKept, "stopped and kept for diagnosis until "+until.Format(time.RFC3339))
	_ = r.led.Mark("reserved-ip", r.ipName(), store.EntryKept, "bound to the kept server; deleted with it")
	r.bmRecord(func(b *store.BareMetalRecord) { b.FailedAt, b.DeleteAt = now, until })
	r.note(help.New("note-bm-server-kept", name, until.Format(time.RFC3339)))
	return finish
}

// KeptDue says whether a record holds a failed bare metal server whose deletion time has come. A move that is still
// running, one that succeeded, and one whose confirm step passed are never due: that server is the move's result.
func KeptDue(rec store.Record, now time.Time) bool {
	b := rec.BareMetal
	return b != nil && !b.Reused && !b.DeleteAt.IsZero() && !now.Before(b.DeleteAt) &&
		rec.Outcome.Status == store.StatusFellBack && !confirmPassed(rec)
}

// KeepFailed sets a kept failed server's deletion time to hours from now, up to 24 hours from the failure. It refuses
// a move with no kept server, and a number of hours that is not at least 1 or that passes the 24 hour limit.
func (e *Engine) KeepFailed(ctx context.Context, id string, hours int) (store.Record, error) {
	rec, err := e.d.Store.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if b := rec.BareMetal; b == nil || b.DeleteAt.IsZero() || rec.Outcome.Status != store.StatusFellBack {
		return rec, help.Errorf("bm-keep-not-kept", id)
	}
	b := rec.BareMetal
	now := e.d.Now().UTC()
	limit := b.FailedAt.Add(plan.MaxKeepFailedHours * time.Hour)
	most := int(limit.Sub(now) / time.Hour)
	if hours < 1 || hours > most {
		return rec, help.Errorf("bm-keep-limit", id, strconv.Itoa(max(most, 0)))
	}
	r := newRun(e, ctx, Options{}, id)
	r.rec = rec
	r.led = newLedger(rec.Ledger, r.setLedger, e.d.Now)
	r.bmRecord(func(b *store.BareMetalRecord) { b.DeleteAt = now.Add(time.Duration(hours) * time.Hour) })
	r.logf("move %s: the failed server is kept until %s", id, r.rec.BareMetal.DeleteAt.Format(time.RFC3339))
	return r.rec, nil
}

// bmReused says whether this move reinitializes a server that already existed: the plan names it, or the record says it
// did. A reused server is never deleted by the tool (spec 16).
func (r *run) bmReused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Plan.Target.ReusesServer() || r.rec.BareMetal != nil && r.rec.BareMetal.Reused
}

// confirmedBM says whether the move's server passed its confirm step, from the record the run holds.
func (r *run) confirmedBM() bool {
	r.mu.Lock()
	rec := r.rec
	r.mu.Unlock()
	return confirmPassed(rec)
}

// reusableServer reads the server the plan names and refuses it unless it is what the plan check found: stopped or
// running and at the plan's address. The plan may be old, so the engine looks again before it changes anything.
func (r *run) reusableServer(p plan.Plan) (vpc.BareMetalServer, error) {
	ref := p.Target.ReusedServer()
	srv, found, err := vpc.ResolveBareMetal(r.ctx, r.e.d.BareMetal, ref)
	switch {
	case err != nil:
		return srv, help.Errorf("bm-cloud-check-failed", "read bare metal server "+ref, err)
	case !found:
		return srv, help.Errorf("bm-reuse-not-found", ref, p.Target.Region)
	case srv.Status != "stopped" && srv.Status != "running":
		return srv, help.Errorf("bm-reuse-busy", srv.Name, srv.Status)
	case srv.PrimaryIP != p.Target.IP:
		return srv, help.Errorf("bm-reuse-ip-mismatch", p.Target.IP, srv.Name, srv.PrimaryIP, srv.PrimaryIP)
	}
	// the plan holds the id it was checked for, and a server the tool did not make is wiped only when the plan confirms it
	// and v2vd's administrator allows it: the plan alone is not trusted
	if id := p.Target.BareMetal.ReuseServerID; id != "" && id != srv.ID {
		return srv, help.Errorf("bm-reuse-not-ours", srv.Name, "is not the server the plan was made for: the plan holds server id "+id+" and the name now names "+srv.ID, "propose the plan again")
	}
	if why := vpc.NotOurs(srv, p.Target.ResourceGroup); why != "" && !(p.Target.BareMetal.ConfirmWipe && r.e.d.AllowUnownedReuse) {
		return srv, help.Errorf("bm-reuse-not-ours", srv.Name, why, "a plan cannot wipe a server this tool did not make unless v2vd's administrator sets V2V_REUSE_ALLOW_UNOWNED to true and the plan has target.bareMetal.confirmWipe")
	}
	return srv, nil
}

// Step 2 of a move that reuses a server: the move's RSA key, then the existing server is stopped and reinitialized with
// the plan's image and that key, instead of an order, and the worker is made while it starts. The server's address is the
// plan's, held by the server already, so no address is reserved (spec 16.3). The ledger holds the server so the tidy-up
// sees it, and the tidy-up never deletes it.
func (r *run) stepBMReuse(p plan.Plan) error {
	d := r.e.d
	if err := r.makeKey(p, d.NewRSAKey); err != nil {
		return err
	}
	srv, err := r.reusableServer(p)
	if err != nil {
		return err
	}
	r.bmRecord(func(b *store.BareMetalRecord) { b.ServerID, b.Reused = srv.ID, true })
	if _, err := r.led.Create(r.ctx, store.LedgerBareMetalServer, r.bmServerName(p), "an existing bare metal server the move reinitialized; the tool never deletes it", func() (string, error) {
		return srv.ID, nil
	}); err != nil {
		return err
	}
	r.bm.id, r.bm.ip = srv.ID, srv.PrimaryIP
	if err := d.BareMetal.StopBareMetal(r.ctx, srv.ID, d.Timeouts.BareMetal); err != nil {
		return err
	}
	r.mu.Lock()
	imageID := r.rec.BareMetal.ImageID
	r.mu.Unlock()
	if err := d.BareMetal.ReinitializeBareMetal(r.ctx, srv.ID, imageID, r.keyID); err != nil {
		return err
	}
	return r.waitServerAndMakeWorker(p, srv.ID)
}

// leaveReusedServer is what a move does with a server it reused when it ends without success: the server is stopped, hard,
// because it holds a wiped or partial image and, with the source powered on again, two copies of one VM must never run;
// it is marked kept in the ledger and never deleted. A stopped server still bills, which the notes say.
func (r *run) leaveReusedServer(e store.Entry) error {
	d := r.e.d
	if d.BareMetal == nil {
		return help.Errorf("bm-not-available")
	}
	id := e.ID
	if id == "" {
		r.mu.Lock()
		if r.rec.BareMetal != nil {
			id = r.rec.BareMetal.ServerID
		}
		r.mu.Unlock()
	}
	if id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), d.Timeouts.BareMetal)
	defer cancel()
	if err := d.BareMetal.StopBareMetal(ctx, id, d.Timeouts.BareMetal); err != nil {
		r.warn(help.New("bm-reuse-stop-failed", e.Name, err))
		return err
	}
	_ = r.led.Mark(store.LedgerBareMetalServer, e.Name, store.EntryKept, "a reused server: stopped and left in place, never deleted")
	r.mu.Lock()
	cost := "price unknown"
	if b := r.rec.BareMetal; b != nil && b.HourlyKnown {
		cost = fmt.Sprintf("about USD %.2f an hour", b.HourlyUSD)
	}
	r.mu.Unlock()
	r.note(help.New("note-bm-reuse-stopped", e.Name, cost))
	return nil
}
