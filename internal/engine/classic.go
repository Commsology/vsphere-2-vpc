package engine

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/rescue"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A Classic move (spec docs/specs/2026-12-03-classic-sources.md, section 5.2) reads a server that is running or off. The
// target is made first and the source keeps running until the target exists. The tool then stops the server, starts
// Classic's rescue system on it, logs in once with the root password Classic holds, and swaps to the move's own key. The
// worker reads each disk read-only through the copy agent and writes its used blocks onto the target's volume, where the shared
// conversion finds it as it finds a copied disk. A Classic move is never resumed (D237). The root password is read from
// the API for the login only: it is never logged, recorded, sent to the worker or put on a command line.

// classicMetadataBytes is the size of the configuration disk Classic adds to a virtual server; it is not copied.
const classicMetadataBytes = 64 << 20

// classicSizeSlack is how much larger than the size Classic reports a virtual server's disk may be in the rescue system:
// the image adds a little (155,648 bytes on a boot disk of 25 GB, 16,384 on the configuration disk in the lab).
const classicSizeSlack = 16 << 20

// classicKind is the Classic service of the plan.
func classicKind(p plan.Plan) classic.Kind {
	if p.SourceKind() == plan.SourceClassicBM {
		return classic.BareMetal
	}
	return classic.VirtualServer
}

func (r *run) classicSource() (*ClassicSource, error) {
	c := r.e.d.Classic
	if c == nil || c.API == nil {
		return nil, help.Errorf("source-not-configured", "a Classic plan", "Classic", "CLASSIC_USERNAME and CLASSIC_API_KEY")
	}
	return c, nil
}

func (r *run) classicStop() *store.ClassicStop {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.ClassicStop == nil {
		return nil
	}
	st := *r.rec.ClassicStop
	return &st
}

func (r *run) setClassicStop(st store.ClassicStop) {
	r.mu.Lock()
	r.rec.ClassicStop = &st
	r.mu.Unlock()
	r.save()
}

func (r *run) classicStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanClassic}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepStopSource, r.stepStopClassic}, {stepClassicLogin, r.stepClassicLogin}, {stepFetch, r.stepFetchClassic},
		{stepConvert, r.stepConvert}, {stepDetach, r.stepDetach}, {stepVSI, r.stepVSI}, {stepConfirm, r.stepConfirmClassic},
	}
}

// Step 1 of a Classic move: the server as Classic reports it now against the plan, the setting that lets the tool use the
// rescue system, the root password (read to prove it is there, and dropped at once), then the plan against spec section 9,
// the images, the names, the fixed address and the licence. Nothing on the server is changed.
func (r *run) stepPlanClassic(p plan.Plan) error {
	if err := r.checkClassicServer(p); err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

func (r *run) checkClassicServer(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if p.Classic == nil {
		return help.Errorf("plan-no-classic")
	}
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	byImage := p.Classic.ReadsByImage()
	if byImage && (c.Image == nil || c.Objects == nil) {
		return help.Errorf("classic-image-not-set-up")
	}
	if !byImage && !c.AllowRescue {
		return help.Errorf("classic-rescue-not-allowed")
	}
	if !byImage && len(r.e.d.Agent) == 0 {
		return help.Errorf("agent-not-embedded", "the engine was given none")
	}
	kind := classicKind(p)
	srv, err := c.API.Describe(r.ctx, kind, p.Classic.ID)
	if err != nil {
		return err
	}
	if srv.PowerState != classic.PowerOn && srv.PowerState != classic.PowerOff {
		return help.Errorf("classic-power-state", p.VM.Name, srv.PowerState)
	}
	if reason := classicDiffers(p, srv); reason != "" {
		return help.Errorf("plan-vm-changed", p.VM.Name, reason)
	}
	if byImage {
		// the root password serves the rescue login only, which this way never makes
		return nil
	}
	pw, err := c.API.RootPassword(r.ctx, kind, p.Classic.ID)
	clear(pw)
	return err
}

// classicDiffers says how the server is not the plan's, or returns "": its private address, and its disks in Classic's
// order without the configuration disk.
func classicDiffers(p plan.Plan, srv classic.Server) string {
	if p.Classic.PrivateIP != "" && srv.PrivateIP != p.Classic.PrivateIP {
		return "its private address is " + srv.PrivateIP + ", not " + p.Classic.PrivateIP
	}
	var disks []classic.Disk
	for _, dk := range srv.Disks {
		// an image holds no data of the swap disk, so a plan that reads by image leaves it out
		if !dk.Metadata && !(dk.Swap && p.Classic.ReadsByImage()) {
			disks = append(disks, dk)
		}
	}
	if classicKind(p) == classic.BareMetal && classicBMListPlausible(p.Disks, disks, srv.Drives) {
		return ""
	}
	if len(disks) != len(p.Disks) {
		return "it has disks that the plan does not list or the plan lists disks it no longer has"
	}
	for i, dk := range disks {
		if "device-"+dk.Device != p.Disks[i].Name || dk.SizeBytes != p.Disks[i].SizeBytes {
			return "its disk " + dk.Device + " is not the plan's"
		}
	}
	return ""
}

// classicBMListPlausible says whether a bare metal plan's disk list is a plausible reading of what Classic reports: as many
// disks as the layout the API gives (a RAID volume as one disk) or as the physical drives, each within 10% of the one in the
// same place, and the total no more than 2% above the drives' total. The plan cannot be proved against the rescue system
// before the server is stopped, so this refuses only a list the API data cannot explain; the rescue login checks the rest.
func classicBMListPlausible(plan []plan.Disk, layout, drives []classic.Disk) bool {
	var total, driveTotal int64
	for _, d := range plan {
		total += d.SizeBytes
	}
	for _, d := range drives {
		driveTotal += d.SizeBytes
	}
	if len(drives) == 0 {
		for _, d := range layout {
			driveTotal += d.SizeBytes
		}
	}
	if total > driveTotal+driveTotal/50 {
		return false
	}
	for _, want := range [][]classic.Disk{layout, drives} {
		if len(want) != len(plan) {
			continue
		}
		ok := true
		for i, d := range want {
			diff := plan[i].SizeBytes - d.SizeBytes
			if diff < 0 {
				diff = -diff
			}
			ok = ok && diff*10 <= d.SizeBytes
		}
		if ok {
			return true
		}
	}
	return false
}

// Step 5 of a Classic move: the beforeStop hook, then the server is stopped and started into its rescue system. A running
// virtual server is not stopped first: the rescue call stops the guest itself, and a virtual server that was powered off
// before the call did not start its rescue system in the lab (issue 568). A running bare metal server is turned off and
// waited for. A server that is off is not stopped. The stop is saved as pending before the first call, so a control process
// that dies in the calls still has it on record that the tool may have stopped the server, and the request for rescue is
// saved before it is made. The calls do not use the move's context: a cancel while the server stops would end them with no
// answer, though the server still stops; the cancel is seen at the next step, which falls back.
func (r *run) stepStopClassic(p plan.Plan) error {
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	kind, id := classicKind(p), p.Classic.ID
	srv, err := c.API.Describe(r.ctx, kind, id)
	if err != nil {
		return err
	}
	switch srv.PowerState {
	case classic.PowerOn, classic.PowerOff:
	default:
		return help.Errorf("classic-power-state", p.VM.Name, srv.PowerState)
	}
	if err := r.hookBefore(p, pointBeforeStop); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	wasOff := srv.PowerState == classic.PowerOff
	st := store.ClassicStop{Method: stopPending, Started: r.e.d.Now().UTC(), WasOff: wasOff}
	r.setClassicStop(st)
	wait := r.e.d.Timeouts.SourceStop
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*wait+time.Minute)
	defer cancel()
	if !wasOff && kind == classic.BareMetal {
		if err := r.stopClassicServer(ctx, c, kind, id, p.VM.Name, wait); err != nil {
			return err
		}
	}
	st.Method = stopStopped
	st.RescueStarted = true
	r.setClassicStop(st)
	if err := c.API.StartRescue(ctx, kind, id); err != nil {
		return err
	}
	if wasOff {
		r.note(help.New("note-classic-already-off", p.VM.Name))
	} else {
		r.note(help.New("note-classic-source-stopped", p.VM.Name, "stopped"))
	}
	r.logf("move %s: the Classic server %s was started into its rescue system", r.id, p.VM.Name)
	return nil
}

// stopClassicServer turns a bare metal server off and waits until Classic reports it off.
func (r *run) stopClassicServer(ctx context.Context, c *ClassicSource, kind classic.Kind, id int, name string, wait time.Duration) error {
	// Classic refuses a power off of a server that is already halted with HTTP 500, as it is after the agent has powered the
	// guest off, and may still report that server running (#638); the wait below then sees it go off
	if err := c.API.PowerOff(ctx, kind, id); err != nil && !strings.Contains(err.Error(), "already been halted") {
		return err
	}
	if !r.waitClassicOff(ctx, c, kind, id, wait) {
		return help.Errorf("classic-stop-timeout", name, wait)
	}
	return nil
}

func (r *run) waitClassicOff(ctx context.Context, c *ClassicSource, kind classic.Kind, id int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if srv, err := c.API.Describe(ctx, kind, id); err == nil && srv.PowerState == classic.PowerOff {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(r.e.d.Timeouts.Poll):
		}
	}
}

// A bare metal server's disk in the rescue system is within these fractions of the plan's size: the drive makers' decimal GB,
// the RAID controller's own metadata and a plan made when Classic's GB were read as 2^30 bytes all differ from the exact size
// (#511: 4,000,225,165,312 bytes for a plan of 4,000,000,000,000 and of 4,294,967,296,000).
const (
	classicBMMinPercent = 90
	classicBMMaxPercent = 102
)

// classicFits is true when a disk of the rescue system has the size of a plan disk: for a bare metal server between 0.9 and
// 1.02 times the plan's size; for a virtual server equal or up to classicSizeSlack larger, never smaller.
func classicFits(kind classic.Kind, have, want int64) bool {
	if kind == classic.BareMetal {
		return have >= want*classicBMMinPercent/100 && have <= want*classicBMMaxPercent/100
	}
	return have >= want && have-want <= classicSizeSlack
}

// classicDrives matches the disks of the rescue system to the plan's, by size, in name order: the first unused disk that fits
// the plan's size is the plan's disk (see classicFits). The configuration disk is not matched. A plan disk with no disk of its
// size, a disk of the rescue system that is neither matched nor the configuration disk, or a virtual server's disk that is
// larger than the volume made for it, refuses the move before anything is read.
func classicDrives(p plan.Plan, found []rescue.Disk) ([]worker.ClassicDrive, bool, error) {
	kind := classicKind(p)
	disks := append([]rescue.Disk(nil), found...)
	sort.SliceStable(disks, func(i, j int) bool { return disks[i].Path < disks[j].Path })
	used := make([]bool, len(disks))
	var drives []worker.ClassicDrive
	sizes := map[int64]int{}
	for _, dk := range p.Disks {
		sizes[dk.SizeBytes]++
	}
	same := false
	for _, n := range sizes {
		same = same || n > 1
	}
	for i, dk := range p.Disks {
		match := -1
		for j, d := range disks {
			if !used[j] && classicFits(kind, d.SizeBytes, dk.SizeBytes) {
				match = j
				break
			}
		}
		if match < 0 {
			return nil, false, help.Errorf("classic-rescue-disks-differ", fmt.Sprintf("the plan's disk %s (%d bytes) is not among them%s", dk.Name, dk.SizeBytes, classicListDisksHint(kind, disks)))
		}
		if volume := int64(dk.CapacityGB) * bytesPerGiB; disks[match].SizeBytes > volume {
			return nil, false, help.Errorf("classic-rescue-disks-differ", fmt.Sprintf("%s (%d bytes) is larger than the volume made for the plan's disk %s (%d GB, %d bytes)", disks[match].Path, disks[match].SizeBytes, dk.Name, dk.CapacityGB, volume))
		}
		used[match] = true
		drives = append(drives, worker.ClassicDrive{Index: i, Path: disks[match].Path})
	}
	for j, d := range disks {
		if !used[j] && !classicFits(kind, d.SizeBytes, classicMetadataBytes) {
			return nil, false, help.Errorf("classic-rescue-disks-differ", fmt.Sprintf("%s (%d bytes) is not a disk of the plan", d.Path, d.SizeBytes))
		}
	}
	return drives, same, nil
}

// classicListDisksHint is added to the refusal of a bare metal server whose rescue disks are not the plan's: Classic lists the
// drives, and a hardware RAID volume hides them, so the disks the system shows may be fewer or other than the plan's.
func classicListDisksHint(kind classic.Kind, found []rescue.Disk) string {
	if kind != classic.BareMetal {
		return ""
	}
	var sizes []string
	for _, d := range found {
		sizes = append(sizes, fmt.Sprintf("%s %d bytes", d.Path, d.SizeBytes))
	}
	return "; the rescue system shows " + strings.Join(sizes, ", ") + ", and Classic's drive list may not be the disks the system sees (a hardware RAID volume): list the disks in the plan file with these sizes"
}

// Step 5, second part, of a Classic move: the one login to the rescue system, through the worker. The login checks that
// the system is Classic's in-memory rescue system, installs the move's key, puts the copy agent on the server, proves the
// key and closes password login. The root password is read now and handed to the login, which clears it. The disks it
// reports are matched to the plan, and each is attached read-only on the worker. A failure here, with the server stopped,
// falls back: the server is put back.
func (r *run) stepClassicLogin(p plan.Plan) (err error) {
	cw, ok := r.wk.(ClassicWorker)
	if !ok {
		return help.Errorf("worker-no-classic-support")
	}
	r.clw = cw
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			r.dropClassic()
		}
	}()
	pw, err := c.API.RootPassword(r.ctx, classicKind(p), p.Classic.ID)
	if err != nil {
		return err
	}
	// the text is hidden from every log and error the move keeps, whichever way the login echoes it
	r.hideSecrets(string(pw))
	d := r.e.d
	wait := d.Timeouts.Rescue
	if wait <= 0 {
		wait = 30 * time.Minute
	}
	marker := strings.ToLower(r.base)
	res, err := c.Login(r.ctx, rescue.Config{Addr: net.JoinHostPort(p.Classic.PrivateIP, "22"), Dial: cw.DialThrough, Password: pw,
		PrivateKey: r.kp.Private, Agent: d.Agent, Marker: marker, Wait: wait,
		Verify: func(ctx context.Context) error { return r.classicInRescue(ctx, c, p) }})
	if err != nil {
		return err
	}
	drives, same, err := classicDrives(p, res.Disks)
	if err != nil {
		return err
	}
	if same {
		r.note(help.New("note-classic-same-size-disks", classicSameSizes(p)))
	}
	if err := cw.ClassicPrepare(r.ctx, r.kp.Private, res.HostKey); err != nil {
		return err
	}
	r.clServer = worker.ClassicServer{IP: p.Classic.PrivateIP, Marker: marker}
	r.clAttachLive = true
	_, err = cw.ClassicAttach(r.ctx, r.clServer, drives)
	return err
}

// classicInRescue is the check made before each try of the login: the tool asked Classic for the rescue system and Classic
// answered true (recorded before the call), and Classic reports the server running, not off. The root password is not sent
// otherwise.
func (r *run) classicInRescue(ctx context.Context, c *ClassicSource, p plan.Plan) error {
	if st := r.classicStop(); st == nil || !st.RescueStarted || st.Method != stopStopped {
		return help.Errorf("classic-rescue-not-started")
	}
	srv, err := c.API.Describe(ctx, classicKind(p), p.Classic.ID)
	if err != nil {
		return err
	}
	if srv.PowerState != classic.PowerOn {
		return help.Errorf("classic-power-state", p.VM.Name, srv.PowerState)
	}
	return nil
}

func classicSameSizes(p plan.Plan) string {
	var out []string
	count := map[int64]int{}
	for _, dk := range p.Disks {
		count[dk.SizeBytes]++
	}
	for _, dk := range p.Disks {
		if count[dk.SizeBytes] > 1 {
			out = append(out, dk.Name)
		}
	}
	return strings.Join(out, ", ")
}

// classicPairs is what the worker is asked to write: each plan disk's read-only source, boot disk first, onto the device of
// its own target volume.
func (r *run) classicFetch(p plan.Plan) (worker.ClassicFetch, []plan.Disk) {
	ordered := bootFirst(p)
	index := map[string]int{}
	for i, dk := range p.Disks {
		index[dk.Name] = i
	}
	var f worker.ClassicFetch
	for _, dk := range ordered {
		f.Pairs = append(f.Pairs, worker.ClassicPair{Source: "csrc" + strconv.Itoa(index[dk.Name]), Target: r.targets[dk.Name].Name, Boot: dk.Role == plan.RoleBoot})
	}
	return f, ordered
}

// Step 6 of a Classic move: the worker writes each disk's used blocks onto its target volume. The fetch runs on the worker by
// itself and this step reads its status. The disks, the agent and the fetch are removed from the worker when the step ends,
// whatever the result. The beforeFirstCopy hook runs first.
func (r *run) stepFetchClassic(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	cw, ok := r.wk.(ClassicWorker)
	if !ok {
		return help.Errorf("worker-no-classic-support")
	}
	r.clw = cw
	fetch, ordered := r.classicFetch(p)
	r.mu.Lock()
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	defer r.dropClassic()
	start := r.e.d.Now()
	if err := cw.StartClassicFetch(r.ctx, fetch); err != nil {
		return err
	}
	status := func(ctx context.Context) (worker.OVAStatus, error) {
		st, err := cw.ClassicStatus(ctx)
		return st.OVAStatus, err
	}
	failure := func(st worker.OVAStatus) error {
		r.logClassicReports(st, fetch, ordered)
		return worker.ClassicStatus{OVAStatus: st}.Err()
	}
	return r.waitFetch(status, failure, "classic", ordered, start)
}

// logClassicReports puts one line in the move log for each disk the fetch listed: for each partition the filesystem and how
// many of its used bytes were listed, or why it is read whole; how many bytes the copy will write; and, when the copy
// finished, how many it wrote and how long it took. The worker and its own log are deleted with the move, so this is the
// only record of why a disk was or was not copied by its used blocks. It runs when the fetch ends, whatever the result.
func (r *run) logClassicReports(st worker.OVAStatus, fetch worker.ClassicFetch, ordered []plan.Disk) {
	for _, rep := range st.Reports {
		name := rep.Source
		for i, pair := range fetch.Pairs {
			if pair.Source == rep.Source && i < len(ordered) {
				name = ordered[i].Name
			}
		}
		r.logf("%s", rep.Line(name))
	}
}

// dropClassic stops the fetch, detaches the disks from the worker and stops the agent on the server. It does not stop
// when the move is cancelled, and it does nothing once it has run. A failure is a warning, and the finish step tries again.
func (r *run) dropClassic() {
	if !r.clAttachLive || r.clw == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	stopErr := r.clw.StopClassicFetch(ctx)
	detachErr := r.clw.ClassicDetach(ctx, r.clServer)
	for _, err := range []error{stopErr, detachErr} {
		if err != nil {
			r.warn(help.New("note-classic-fetch-not-removed", err))
			return
		}
	}
	r.clAttachLive = false
}

// stepConfirmClassic is the confirm step, and then the power off of the source (the owner's decision of 5 December 2026), so
// two copies never run. A server that is already off is left alone and noted. Rescue is not ended first: it runs from memory, so
// the power off discards it. A failure to power off,
// or no Classic account in this control process, is a warning and never fails a move that has passed its confirm step.
func (r *run) stepConfirmClassic(p plan.Plan) error {
	if err := r.stepConfirmHook(p); err != nil {
		return err
	}
	c := r.e.d.Classic
	if p.Classic == nil || c == nil || c.API == nil {
		r.warn(help.New("classic-source-power-off-failed", p.VM.Name, "no Classic account is set in this control process"))
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	// Classic refuses to halt a halted server (HTTP 500), so a server that is off is not asked to power off. When the power state
	// cannot be read, the power off is asked for as before.
	if srv, err := c.API.Describe(ctx, classicKind(p), p.Classic.ID); err == nil && srv.PowerState == classic.PowerOff {
		r.note(help.New("note-classic-source-already-off-after-move", p.VM.Name))
		return nil
	}
	if err := c.API.PowerOff(ctx, classicKind(p), p.Classic.ID); err != nil {
		r.warn(help.New("classic-source-power-off-failed", p.VM.Name, err))
		return nil
	}
	r.note(help.New("note-classic-source-powered-off", p.VM.Name))
	return nil
}

// putClassicBack is the fall-back's last part: rescue is ended if the tool asked for it, which boots the server's own
// system, and a server that was off is turned off again. If rescue cannot be ended, a server the tool stopped is powered on.
// A server the tool never began to stop is not touched. A failure is a warning.
func (r *run) putClassicBack(p plan.Plan) {
	st := r.classicStop()
	c := r.e.d.Classic
	if st == nil || p.Classic == nil {
		return
	}
	if c == nil || c.API == nil {
		r.warn(help.New("fallback-power-on-failed", p.VM.Name, "no Classic account is set in this control process"))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	kind, id := classicKind(p), p.Classic.ID
	how := "it boots its own system again"
	ended := false
	if st.RescueStarted {
		if err := c.API.EndRescue(ctx, kind, id); err != nil {
			r.logf("move %s: rescue of the Classic server %s was not ended: %v", r.id, p.VM.Name, err)
		} else {
			ended = true
		}
	}
	switch {
	case st.WasOff && ended:
		if err := c.API.PowerOff(ctx, kind, id); err != nil {
			r.warn(help.New("fallback-power-on-failed", p.VM.Name, "it was off before the move and could not be turned off again: "+err.Error()))
			return
		}
		how = "turned off again, as it was"
	case st.WasOff:
		how = "left as it was"
	case !ended:
		if err := c.API.PowerOn(ctx, kind, id); err != nil {
			r.warn(help.New("fallback-power-on-failed", p.VM.Name, err))
			return
		}
		how = "powered on"
	}
	r.note(help.New("note-classic-source-put-back", p.VM.Name, how))
}

// resumeClassic ends a Classic move whose control process stopped (D237). A move whose new server passed its confirm step is
// finished. Any other is ended as classic-move-interrupted: the new server is stopped, the server is put back as the
// fall-back puts it, and what the move made is removed.
func (e *Engine) resumeClassic(ctx context.Context, rec store.Record, opts Options, cancel bool) (store.Record, error) {
	r := e.restore(ctx, rec, opts)
	if confirmPassed(rec) {
		r.logf("move %s had passed its confirm step when the control side stopped; finishing the move", rec.ID)
		return e.conclude(ctx, r, rec.Plan, nil)
	}
	if cancel {
		r.logf("move %s was cancelled while no control process ran it; tidying up", rec.ID)
		return e.conclude(ctx, r, rec.Plan, context.Canceled)
	}
	r.logf("move %s was reading a Classic server when the control side stopped; a Classic move is not resumed, so it is tidied up", rec.ID)
	return e.conclude(ctx, r, rec.Plan, r.step(rec.Step, func() error { return help.Errorf("classic-move-interrupted", rec.ID) }))
}
