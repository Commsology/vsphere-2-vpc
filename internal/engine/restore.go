// Copied from veeam-vpc-restore@14e0e58 internal/engine/engine.go (stepPresent, checkBootLayout, stepCopy as stepCopyConvert, saveIOLog, stepRelease, checkLinuxLicence); changed: they run on this repo's run, ledger and step names; the present step comes before the volumes; step 1 skips the vCenter calls; the I/O samples go to the move's folder as a log; the licence check uses this repo's licence rules; a Veeam move is never resumed, and a failure or cancel removes the target volumes too.

package engine

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// publishReason is the reason a move gives VBR when it presents a restore point, so an operator can find a presentation
// the tool lost track of.
func publishReason(id string) string { return "v2v move " + id }

// vbrSettingNames are the settings v2vd needs to run a Veeam move.
const vbrSettingNames = "VBR_URL, VBR_USERNAME and VBR_PASSWORD"

// restoreStepList is a Veeam move's steps 1 to 10. Step 11 runs on every exit and is not in the list.
func (r *run) restoreStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanVeeam}, {stepWorker, r.stepWorker}, {stepPresent, r.stepPresent}, {stepRVolumes, r.stepVolumes},
		{stepRAttach, r.stepAttach}, {stepCopyConvert, r.stepCopyConvert}, {stepRDetach, r.stepDetachRestore}, {stepRelease, r.stepRelease},
		{stepVSI, r.stepVSI}, {stepConfirm, r.stepConfirmHook},
	}
}

// Step 1 of a Veeam move: the plan against spec section 9, the images, the names, the fixed address, the Windows key and
// the licence, then the restore point's disks in VBR against the plan's. No vCenter call is made: there is no VM.
func (r *run) stepPlanVeeam(p plan.Plan) error {
	d := r.e.d
	if d.Backup == nil {
		return help.Errorf("source-not-configured", "a Veeam plan", "VBR", vbrSettingNames)
	}
	if err := r.checkPlanBody(p); err != nil {
		return err
	}
	disks, err := d.Backup.RestorePointDisks(r.ctx, p.Backup.RestorePoint.ID)
	if err != nil {
		return err
	}
	for _, dk := range p.Disks {
		found := false
		for _, vd := range disks {
			if vd.Name == dk.Name {
				found = true
				if vd.Capacity != dk.SizeBytes {
					return help.Errorf("vbr-disk-size-changed", dk.Name, vd.Capacity, dk.SizeBytes)
				}
			}
		}
		if !found {
			return help.Errorf("vbr-disk-missing", dk.Name)
		}
	}
	return nil
}

func firstIPv4(ips []string) string {
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil && ip.To4() != nil && !ip.IsLoopback() {
			return s
		}
	}
	return ""
}

// Step 3: ask VBR to present the restore point's disks to the worker only, log the worker in, and read the boot layout.
func (r *run) stepPresent(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	d := r.e.d
	rw, ok := r.wk.(RestoreWorker)
	if !ok {
		return help.Errorf("worker-no-windows-support")
	}
	r.rw = rw
	names := make([]string, len(p.Disks))
	for i, dk := range p.Disks {
		names[i] = dk.Name
	}
	name := r.base + "-publish"
	id, err := r.led.Create(r.ctx, "vbr-publish", name, "restore point presented to the worker", func() (string, error) {
		return d.Backup.Publish(r.ctx, p.Backup.RestorePoint.ID, r.worker.PrimaryIP, names, publishReason(r.id))
	})
	if err != nil {
		switch {
		case vbr.Answered(err):
			// VBR replied with a refusal, so no mount was made and there is nothing to withdraw
			_ = r.led.Mark("vbr-publish", name, store.EntryDeleted, "VBR refused the request; nothing was presented")
		case vbr.NotSent(err):
			// the login failed before VBR was sent the request, so VBR cannot have made a mount
			_ = r.led.Mark("vbr-publish", name, store.EntryDeleted, "the request was never sent; nothing was presented")
		}
		return err
	}
	r.mountID = id
	mount, err := d.Backup.WaitMounted(r.ctx, id, d.Timeouts.Publish)
	if err != nil {
		return err
	}
	// VBR names a disk of a mount "<backup object>\<disk name>"; the part after the backslash is the plan's disk name
	var listed []string
	for _, md := range mount.Disks {
		listed = append(listed, md.Name[strings.LastIndex(md.Name, `\`)+1:])
	}
	r.mountOrder = listed
	r.note(help.New("note-vbr-disk-order", strings.Join(listed, ", ")))
	portal := firstIPv4(mount.ServerIPs)
	if portal == "" {
		return help.Errorf("vbr-no-iscsi-address", mount.ServerIPs)
	}
	if err := r.rw.LoginISCSI(r.ctx, portal, mount.Port, id); err != nil {
		return err
	}
	return r.checkBootLayout(p)
}

// checkBootLayout waits for the presented disks, reads the boot disk's layout from the one presented to the worker and
// refuses a source the target profile cannot boot. No target volume exists yet.
func (r *run) checkBootLayout(p plan.Plan) error {
	d := r.e.d
	deadline := d.Now().Add(d.Timeouts.Attach)
	for {
		devs, err := r.rw.Devices(r.ctx)
		if err == nil {
			var pres map[string]worker.Device
			if pres, err = worker.MatchPresented(devs, p.Disks, r.mountOrder); err == nil {
				r.presented = pres
				for _, dk := range p.Disks {
					pd := pres[dk.Name]
					r.note(help.New("note-presented-disk", dk.Name, pd.Name, pd.Serial, pd.PTUUID, pd.SizeBytes))
				}
				break
			}
		}
		if d.Now().After(deadline) {
			return help.Errorf("worker-disks-not-matched", err)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
	boot := bootFirst(p)[0]
	layout, err := r.rw.BootLayout(r.ctx, r.presented[boot.Name].Name)
	if err != nil {
		return err
	}
	if err := plan.CheckBootLayout(layout, p.Target.Profile); err != nil {
		return err
	}
	if p.Guest.BootLayout != "" && p.Guest.BootLayout != layout {
		r.note(help.New("note-boot-layout-differs", p.Guest.BootLayout, layout))
	}
	r.note(help.New("note-boot-layout-family", layout, p.Target.Profile))
	return nil
}

// checkLinuxLicence is the Linux part of spec 5.7 for a backup. Before virt-v2v writes anything the worker reads the
// guest's distribution from the presented disks. A Red Hat or SUSE guest is then checked against the stock image and
// the plan's licence choice, and the move stops if they do not fit.
func (r *run) checkLinuxLicence(p plan.Plan, g worker.GuestOS) error {
	family := g.LicenceFamily()
	if family == plan.GuestOther {
		return nil
	}
	osName, err := r.e.d.VPC.ImageOS(r.ctx, p.Target.StockImage)
	if err != nil {
		return err
	}
	warn, err := plan.CheckLicenceImage(p.Guest.LicenceMode(), p.Guest.AcceptDoubleCharge, family, osName)
	if warn != nil {
		r.warn(*warn)
	}
	if err != nil {
		return fmt.Errorf("the restore was stopped before anything was written to the new volumes: the guest is %s. %w", g.Product, err)
	}
	// IBM's first-boot script for a RHEL stock image removes any old registration and registers anew (B-76), so
	// only a SLES guest has its registration removed offline.
	if p.Guest.LicenceMode() == plan.LicenceIBM && family == plan.GuestSLES {
		r.resetRegistration = plan.GuestSLES
		r.mu.Lock()
		r.rec.ResetRegistration = plan.GuestSLES
		r.mu.Unlock()
	}
	return nil
}

// checkSourceGuestOS reads the guest's operating system from the presented disks, read-only, before anything is
// written, and stops the move when it is not the system of the plan's stock image (spec D92). It returns what it read.
// A disk the inspector cannot read is a warning and no check, as it always was for the licence rule.
func (r *run) checkSourceGuestOS(p plan.Plan, sourceDevs []string) (worker.GuestOS, bool, error) {
	g, err := r.rw.InspectGuest(r.ctx, sourceDevs)
	if help.CodeOf(err) == "guest-multi-boot" {
		return worker.GuestOS{}, false, err
	}
	if err != nil {
		r.warn(help.New("guest-distribution-unreadable", err))
		return worker.GuestOS{}, false, nil
	}
	return g, true, r.compareGuestOS(p, g)
}

// Step 6: virt-v2v from the presented disks onto the attached volumes, then the guest fixes. A Windows guest is
// converted from overlays with the NTFS flag cleared, and its fixes are the Windows ones, which put the disk identity back.
func (r *run) stepCopyConvert(p plan.Plan) error {
	var spec worker.ConvertSpec
	spec.Name = worker.DomainName(r.id)
	for _, dk := range bootFirst(p) {
		spec.SourceDevs = append(spec.SourceDevs, r.presented[dk.Name].Name)
		spec.TargetDevs = append(spec.TargetDevs, r.targets[dk.Name].Name)
	}
	fix := func(root string) error {
		res, err := r.netFix(spec.TargetDevs[0], root)
		if err != nil {
			return err
		}
		msgs, err := r.rw.FixGuest(r.ctx, spec.TargetDevs[0], worker.GuestFix{ResetRegistration: r.resetRegistration, Root: root, Net: res})
		r.report(msgs)
		return err
	}
	// an encrypted boot disk with no key fails before anything is converted; the keys are on the worker from the
	// inspection to the end of the guest fixes
	if err := r.checkEncrypted(r.rw, p, spec.SourceDevs); err != nil {
		return err
	}
	return r.withKeys(r.rw, func() error { return r.copyConvert(p, spec, fix) })
}

// clearRestoredTails zeroes what lies after each converted disk on its volume, which can be larger than the disk and can hold what
// an earlier user of its storage left, such as a backup GPT header in its last sector. It runs once virt-v2v has finished and
// before the guest is fixed, so the fixes and the later steps read the disk and not that (#581).
func (r *run) clearRestoredTails(p plan.Plan, spec worker.ConvertSpec) error {
	ordered := bootFirst(p)
	written := make([]int64, len(ordered))
	for i, dk := range ordered {
		written[i] = dk.SizeBytes
	}
	cleared, err := r.rw.ClearTails(r.ctx, spec.TargetDevs, written)
	if err != nil {
		return err
	}
	for i, n := range cleared {
		if i < len(ordered) && n > 0 {
			r.note(help.New("note-fetch-tail-cleared", ordered[i].Name, n))
		}
	}
	return nil
}

// copyConvert is the body of step 6, run with the disk keys on the worker.
func (r *run) copyConvert(p plan.Plan, spec worker.ConvertSpec, fix func(root string) error) error {
	d := r.e.d
	g, inspected, err := r.checkSourceGuestOS(p, spec.SourceDevs)
	if err != nil {
		return err
	}
	if p.Guest.IsWindows() {
		overlays, err := r.rw.PrepareWindowsSources(r.ctx, spec.SourceDevs)
		if err != nil {
			return err
		}
		spec.Windows, spec.Overlays = true, overlays
		fix = func(string) error {
			notes, err := r.rw.FixRestoredWindowsGuest(r.ctx, spec.TargetDevs, p.Guest.LicenceMode())
			for _, n := range notes {
				r.note(n)
			}
			return err
		}
	} else if inspected {
		// a guest with btrfs snapshots has more than one root; virt-v2v stops to ask which, so the real one is named
		spec.Root = g.Root
		if err := r.checkLinuxLicence(p, g); err != nil {
			return err
		}
	}
	if err := r.rw.StartConvert(r.ctx, spec); err != nil {
		return err
	}
	r.convertStarted = true
	deadline := d.Now().Add(d.Timeouts.Convert)
	var silentSince time.Time
	for {
		st, err := r.rw.ConvertStatus(r.ctx)
		switch {
		case err != nil:
			if silentSince.IsZero() {
				silentSince = d.Now()
			}
			if d.Now().Sub(silentSince) > d.Timeouts.Unreachable {
				return help.Errorf("worker-silent", err)
			}
		case st.Done:
			r.saveIOLog()
			if err := st.Err(); err != nil {
				return err
			}
			if err := r.clearRestoredTails(p, spec); err != nil {
				return err
			}
			return fix(spec.Root)
		default:
			silentSince = time.Time{}
		}
		if d.Now().After(deadline) {
			return help.Errorf("copy-timeout", d.Timeouts.Convert)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// saveIOLog keeps the worker's samples of the copy in the move's folder as io.log. Missing samples are a warning: they
// are evidence for a timing run, not part of the move.
func (r *run) saveIOLog() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	text, err := r.rw.IOLog(ctx)
	if err == nil {
		text = r.redact(text)
		err = r.e.d.Store.SaveLog(r.id, "io.log", []byte(text))
	}
	if err != nil {
		r.warn(help.New("io-samples-not-kept", err))
	}
}

// Step 7: flush the written volumes, lower them, leave iSCSI and detach the volumes. A Veeam move has no fall-back
// steps, so nothing here keeps the volumes. The volumes are not read back: the evidence that a move worked is
// step 10, the new server answering.
func (r *run) stepDetachRestore(p plan.Plan) error {
	d := r.e.d
	ordered := bootFirst(p)
	devs := make([]string, len(ordered))
	for i, dk := range ordered {
		devs[i] = r.targets[dk.Name].Name
	}
	if err := r.rw.Flush(r.ctx, devs); err != nil {
		return err
	}
	r.lowerVolumes(ordered)
	if err := r.rw.Logout(r.ctx); err != nil {
		return err
	}
	for _, dk := range ordered {
		if err := d.VPC.DetachVolume(r.ctx, r.worker.ID, r.atts[dk.Name]); err != nil {
			return err
		}
	}
	for _, dk := range ordered {
		if err := d.VPC.WaitVolumeFree(r.ctx, r.vols[dk.Name].ID, d.Timeouts.Volume); err != nil {
			return err
		}
	}
	return nil
}

// Step 8: tell VBR to stop presenting the restore point.
func (r *run) stepRelease(plan.Plan) error {
	if err := r.e.d.Backup.Unpublish(r.ctx, r.mountID); err != nil {
		return err
	}
	return r.led.Mark("vbr-publish", r.base+"-publish", store.EntryDeleted, "released")
}

// reopenKept puts every entry the ledger holds as kept back among the open ones, so the tidy-up removes it. A Veeam
// move that fails or is cancelled keeps nothing: there is no source to fall back to.
func (r *run) reopenKept() {
	r.mu.Lock()
	entries := append([]store.Entry(nil), r.rec.Ledger.Entries...)
	r.mu.Unlock()
	for _, en := range entries {
		if en.State == store.EntryKept {
			_ = r.led.Mark(en.Type, en.Name, store.EntryCreated, "the move did not finish; removed")
		}
	}
}

// confirmPassed says whether a move's new server passed its confirm step, read from the step record rather than from
// the step name, and from the step set the move was made under (stepSetOf), so every kind of move is covered: the
// record is saved with the confirm step ended and no error before the finish step starts, and a finish step that failed
// leaves FailedStep at the finish step. Steps run in order and a failure stops them, so a passed confirm means nothing
// before it failed.
func confirmPassed(rec store.Record) bool {
	sd := stepSetOf(rec)
	if f := rec.Outcome.FailedStep; f != "" && f != sd.finish {
		return false
	}
	for _, s := range rec.Steps {
		if s.Name == sd.confirm && !s.End.IsZero() && s.Err == "" {
			return true
		}
	}
	return false
}

// resumeVeeam ends a Veeam move from its record, when the control side stopped while it ran or when it is cancelled
// with no process running it. A restore is never resumed: VBR keeps presenting the restore point and the worker keeps
// running until someone notices, so the tidy-up removes everything the move made, the publish first, and the record
// ends failed, cancelled when a cancel is pending. A move whose new server passed its confirm step has finished
// restoring: what it kept stays and the move ends as it would have ended, even with a cancel pending (D50). A move in
// its finish step after its confirm step failed keeps the stopped server for move release (D47), unless a cancel is
// pending, which removes it too. It returns no error unless the tidy-up fails.
func (e *Engine) resumeVeeam(ctx context.Context, rec store.Record, opts Options, cancel bool) (store.Record, error) {
	r := e.restore(ctx, rec, opts)
	passed := confirmPassed(rec)
	keepForRelease := !cancel && rec.Step == stepFinish && rec.Outcome.FailedStep == stepConfirm
	removed := !passed && !keepForRelease
	switch {
	case passed && cancel:
		r.logf("move %s has a cancel request, but its new server passed its confirm step; finishing the move", rec.ID)
	case passed:
		r.logf("move %s had passed its confirm step when the control side stopped; finishing it", rec.ID)
	case keepForRelease:
		r.logf("move %s was in its finish step when the control side stopped; finishing it", rec.ID)
	case cancel:
		r.logf("move %s was cancelled while no control process ran it; tidying up", rec.ID)
	default:
		r.logf("move %s was restoring a Veeam backup when the control side stopped; tidying up", rec.ID)
	}
	if removed {
		r.reopenKept()
	}
	tidyErr := r.finishStep()
	r.mu.Lock()
	r.rec.Ended = e.d.Now().UTC()
	o := &r.rec.Outcome
	switch {
	case passed && rec.Outcome.FailedStep == "" && tidyErr == nil:
		o.Status = store.StatusSucceeded
	case removed && cancel:
		o.Status, o.Error, o.ErrorCode = store.StatusFailed, help.Text("move-cancelled"), "move-cancelled"
		if o.FailedStep == "" {
			o.FailedStep = rec.Step
		}
		if tidyErr != nil {
			// a tidy-up that failed left something behind, and "the move was cancelled" would hide it
			o.Error, o.ErrorCode = tidyFailure(tidyErr)
		}
	case removed && (rec.Outcome.FailedStep == "" || rec.Step != stepFinish):
		// a failure saved before the finish step started describes a server that is now removed, so it is replaced
		o.Status = store.StatusFailed
		switch {
		case tidyErr == nil:
			o.FailedStep, o.Error, o.ErrorCode = rec.Step, help.Text("veeam-move-interrupted", rec.ID), "veeam-move-interrupted"
		case rec.Outcome.FailedStep == stepConfirm:
			// the saved failure says the server is stopped and kept, but this move is removing it and could not finish
			o.Error, o.ErrorCode = tidyFailure(tidyErr)
		}
	default:
		o.Status = store.StatusFailed
	}
	if removed && tidyErr == nil {
		o.TargetInstanceID, o.TargetIP = "", ""
	}
	r.mu.Unlock()
	r.save()
	r.logf("move %s %s", rec.ID, r.rec.Outcome.Status)
	return r.rec, tidyErr
}
