package engine

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/warm"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// An agent move (spec docs/specs/2026-12-04-warm-agent.md, 7.1 and 8.4) is a warm move of a Classic server whose disks are
// read by an agent inside the guest: the worker runs a receiver that the agent dials, the agent copies the used blocks and
// then streams the blocks that changed, and the source is stopped by a final pass that the cutover (task #525) carries out.
// The catch-up rule, the abandon rule and the switchover requests are the warm move's; the pass source is the agent.

// The steps of an agent move. Steps 10 to 14 are the warm move's convert, detach, create, confirm and finish.
const (
	stepAgentInstall   = "5-install-agent"
	stepAgentFirstCopy = "6-agent-first-copy"
	stepAgentStream    = "7-agent-stream"
	stepAgentCatchUp   = "8-agent-catch-up"
	// stepAgentFinalPass is the step that asks the cutover for the final pass and the stop of the source.
	stepAgentFinalPass = "9-final-pass-requested"
)

// agentSteps fall back from the final pass on: from then the source may be frozen, fenced or off, and the fall-back puts
// it back (D31). A failure before it removes what the move made and leaves the source running.
var agentSteps = &stepSet{finish: stepWFinish, confirm: stepWConfirm,
	fallback: map[string]bool{stepAgentFinalPass: true, stepWConvert: true, stepWDetach: true, stepWVSI: true, stepWConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepAgentInstall, stepAgentFirstCopy, stepAgentStream, stepAgentCatchUp, stepAgentFinalPass,
		stepWConvert, stepWDetach, stepWVSI, stepWConfirm, stepWFinish}}

const (
	// agentPort is the port the worker's receiver listens on (spec 8.3).
	agentPort = 9443
	// agentStreams is the TLS streams the agent opens: 2 on a source with 4 vCPUs (D276).
	agentStreams = 2
	// agentCertValid is how long the agent's certificate lasts; v2vd deletes the key when the move ends.
	agentCertValid = 7 * 24 * time.Hour
	// agentPoll is the longest wait between looks at a running command.
	agentPoll = time.Second
)

// AgentReceiver is the receiver the worker runs for one move: it listens on Port for the agent's link, writes each frame onto
// the device of its disk, keeps a hash file for each and confirms a range once its device is flushed (spec 8.3). It accepts
// no agent until AllowAgent.
type AgentReceiver struct {
	MoveID string
	Port   int
	// Disks are the devices to write, in plan order: disk n of the agent's frames is Disks[n].
	Disks []AgentDisk
	// Rehash is for a worker that replaced a lost one: the volumes hold what the lost worker confirmed, its hash files are
	// gone, and the receiver reads each volume to its size and hashes every block before it admits the agent (spec 11).
	Rehash bool
}

// AgentDisk is one device of a receiver.
type AgentDisk struct {
	Device string
	// SkipZeros skips a range of zeros, for a blank data volume that already reads as zeros; the boot volume starts as a
	// stock image, so there every zero range is written (spec 8.3).
	SkipZeros bool
	// Size is the bytes of the device that hold the disk, which a rehash reads.
	Size uint64
}

// AgentStatus is what a command to the agent has reached: still running, or ended, with the agent's error text when it
// failed. Report is the latest report of the agent, partial while Running.
type AgentStatus = guestlink.Status

// AgentControl is the move's control path to its agent, through the worker's receiver: one command runs at a time.
// The cutover uses it to give the agent its commands for the final pass.
type AgentControl interface {
	AgentStart(ctx context.Context, cmd guestlink.Command) error
	AgentStatus(ctx context.Context) (AgentStatus, error)
}

// AgentWorker is a worker that receives the copy of an agent: the methods of Worker, a connection made from the worker (the
// control side's one login to the server goes through it), and the receiver. A worker that is not one fails the move with
// worker-no-agent-support. The root password never reaches it.
type AgentWorker interface {
	Worker
	AgentControl
	DialThrough(ctx context.Context, addr string) (net.Conn, error)
	// StartAgentReceiver starts the move's receiver and returns the SHA-256 fingerprint of the certificate it presents, which
	// the agent pins.
	StartAgentReceiver(ctx context.Context, job AgentReceiver) (fingerprint string, err error)
	// AllowAgent makes the receiver accept the agent whose certificate has this fingerprint, and no other.
	AllowAgent(ctx context.Context, fingerprint string) error
	// WaitAgent waits until the agent has dialled in.
	WaitAgent(ctx context.Context, wait time.Duration) error
	// StopAgentReceiver ends the receiver: what lies after each disk on its volume is zeroed, the devices are flushed and closed.
	// It returns the bytes zeroed after each disk, in plan order.
	StopAgentReceiver(ctx context.Context) (cleared []uint64, err error)
}

// AgentCutover stops the source of an agent move (task #525): the fence, the pre-cutover hook, the freeze of every
// filesystem, the final pass, the worker's confirmation and the power-off, all through link. The engine calls it from the
// step "9-final-pass-requested" and does nothing of that itself.
type AgentCutover interface {
	// Stop returns nil only when the agent reports that the worker confirmed the final pass; the agent powers the source off as
	// it does, and the engine then powers it off through Classic. It returns agent-switchover-abandoned (the watchdog thawed
	// and unfenced it) or agent-switchover-not-ready (it was never frozen) when the source runs again; the engine then abandons
	// the switchover and the passes carry on. Any other error falls back.
	Stop(ctx context.Context, link AgentControl, p plan.Plan) error
	// Release thaws and unfences the source. The engine calls it after a Stop that failed, so a source that is frozen or
	// fenced is not left so.
	Release(ctx context.Context, link AgentControl) error
}

// AgentFileStore keeps the move's per-move agent file for the customer-run install while the move runs. *guestpush.Store is
// the real one.
type AgentFileStore interface {
	Put(moveID, goos string, data []byte) error
	Remove(moveID string) error
}

// agent is whether this run is an agent move.
func (r *run) agent() bool { return r.sd == agentSteps }

func (r *run) executeAgent(p plan.Plan) error {
	if err := r.runSteps(p, []stepDef{{stepPlan, r.stepPlanAgent}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes},
		{stepAttach, r.stepAttach}, {stepAgentInstall, r.stepAgentInstall}, {stepAgentFirstCopy, r.stepAgentFirstCopy}}); err != nil {
		return err
	}
	return r.agentFrom(p)
}

// agentFrom runs the stream, the catch-up and the final pass until the source is stopped, then steps 10 to 13. A switchover
// that is abandoned, or whose final pass was not confirmed in time, goes back to the stream.
func (r *run) agentFrom(p plan.Plan) error {
	for {
		if err := r.step(stepAgentStream, func() error { return r.agentStream(p) }); err != nil {
			return err
		}
		stop := false
		if err := r.step(stepAgentCatchUp, func() (err error) { stop, err = r.agentCatchUp(p); return err }); err != nil {
			return err
		}
		if !stop {
			continue
		}
		abandoned := false
		if err := r.step(stepAgentFinalPass, func() (err error) { abandoned, err = r.agentFinalPassRequested(p); return err }); err != nil {
			return err
		}
		if !abandoned {
			break
		}
	}
	return r.runSteps(p, r.checkedBefore([]stepDef{{stepWConvert, r.stepConvert}, {stepWDetach, r.stepDetach}, {stepWVSI, r.stepVSI}, {stepWConfirm, r.stepConfirmWarm}}))
}

// agentWorker is the worker as one that receives an agent's copy.
func (r *run) agentWorker() (AgentWorker, error) {
	aw, ok := r.wk.(AgentWorker)
	if !ok {
		return nil, help.Errorf("worker-no-agent-support")
	}
	return aw, nil
}

// Step 1 of an agent move: the server as Classic reports it now against the plan, which must be running, the root password
// (read to prove it is there, and dropped at once), what the engine needs to run the move and stop the source, then the plan
// against spec section 9, the images, the names, the fixed address and the licence. Nothing is changed.
func (r *run) stepPlanAgent(p plan.Plan) error {
	d := r.e.d
	if p.Mode != plan.ModeWarm {
		return help.Errorf("move-needs-warm")
	}
	if p.Classic == nil {
		return help.Errorf("plan-no-classic")
	}
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	if len(d.GuestLinux) == 0 {
		return help.Errorf("guest-agent-not-embedded", "the engine was given none")
	}
	if len(d.Reader) == 0 {
		return help.Errorf("reader-not-embedded", "the engine was given none, and the worker's receiver is part of it")
	}
	if d.AgentCutover == nil {
		return help.Errorf("agent-stop-not-built")
	}
	if _, ok := d.VPC.(vpc.PortOpener); !ok {
		return help.Errorf("agent-port-rule-unsupported")
	}
	if p.Guest.IsWindows() || p.Guest.OSSystem == "windows-server" {
		return help.Errorf("plan-agent-windows-not-built")
	}
	kind := classicKind(p)
	srv, err := c.API.Describe(r.ctx, kind, p.Classic.ID)
	if err != nil {
		return err
	}
	if srv.PowerState != classic.PowerOn {
		return help.Errorf("classic-power-state", p.VM.Name, srv.PowerState)
	}
	if reason := classicDiffers(p, srv); reason != "" {
		return help.Errorf("plan-vm-changed", p.VM.Name, reason)
	}
	pw, err := c.API.RootPassword(r.ctx, kind, p.Classic.ID)
	clear(pw)
	if err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

// Step 5 of an agent move: the worker's receiver, the per-move file made with the worker's address and the certificate
// fingerprints of both sides, the file pushed over SSH with the password Classic records, and a wait for the agent to dial
// the receiver. A server that refuses the password is not given another try: the file stays in the store for the customer,
// and the step waits for the agent they install (spec 8.2). The password is read for this one login and dropped.
func (r *run) stepAgentInstall(p plan.Plan) error { return r.installAgent(p, false) }

// installAgent is step 5. With rehash set it is the same work for a worker that replaced a lost one: the receiver rebuilds its
// hash files from the volumes before it admits the agent, the new per-move file replaces the old one on the source, with the
// host key the first login recorded pinned, and the agent restarts with it.
func (r *run) installAgent(p plan.Plan, rehash bool) error {
	d := r.e.d
	aw, err := r.agentWorker()
	if err != nil {
		return err
	}
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	var disks []AgentDisk
	for _, dk := range p.Disks {
		disks = append(disks, AgentDisk{Device: r.targets[dk.Name].Name, SkipZeros: dk.Role != plan.RoleBoot, Size: uint64(dk.SizeBytes)})
	}
	// the worker of a Classic move has no reader on it (no vCenter), and the receiver is the same binary
	if err := aw.Upload(r.ctx, readerPath, bytes.NewReader(d.Reader), 0o755); err != nil {
		return err
	}
	r.agentReceiverLive = true
	fingerprint, err := aw.StartAgentReceiver(r.ctx, AgentReceiver{MoveID: r.id, Port: agentPort, Disks: disks, Rehash: rehash})
	if err != nil {
		return err
	}
	if err := r.openAgentPort(p); err != nil {
		return err
	}
	file, err := guestpush.Build(d.GuestLinux, guestpush.Params{MoveID: r.id, WorkerAddr: net.JoinHostPort(r.worker.PrimaryIP, strconv.Itoa(agentPort)),
		WorkerFingerprint: fingerprint, Streams: agentStreams, Now: d.Now(), Valid: agentCertValid})
	if err != nil {
		return err
	}
	if err := aw.AllowAgent(r.ctx, file.ClientFingerprint); err != nil {
		return err
	}
	if d.AgentFiles != nil {
		r.agentFileKept = true
		if err := d.AgentFiles.Put(r.id, "linux", file.Data); err != nil {
			return err
		}
	}
	pw, err := c.API.RootPassword(r.ctx, classicKind(p), p.Classic.ID)
	if err != nil {
		return err
	}
	r.hideSecrets(string(pw))
	push := guestpush.SSHConfig{Addr: net.JoinHostPort(p.Classic.PrivateIP, "22"), Dial: aw.DialThrough, Password: pw}
	if in := r.agentInstall(); rehash && in != nil {
		push.HostKey = in.HostKey
	}
	res, err := d.PushAgent(r.ctx, push, file.Data)
	switch {
	case err == nil:
		r.setAgentInstall(store.AgentInstall{Installed: true, HostKey: res.HostKey})
	case help.CodeOf(err) == "agent-login-refused":
		r.warn(help.FromError(err))
	default:
		return err
	}
	wait := d.Timeouts.Unreachable
	if err := aw.WaitAgent(r.ctx, wait); err != nil {
		r.logf("move %s: the agent did not connect: %v", r.id, err)
		return help.Errorf("agent-not-connected", wait, agentPort)
	}
	r.agentDialled = true
	return nil
}

// checkAgentSystem is the start of step 6. The agent is the first to see the system it runs on, so this is where the plan's
// agent checks that need the kernel, its settings or the mounted filesystems can run: once the agent has connected (step 5) and
// before the first copy reads a byte. A refusal ends the move here, before any byte is copied, and the usual tidy-up takes the agent off. A warning is
// kept and the move goes on. An agent that answers with no facts is an older one, and gets no check.
func (r *run) checkAgentSystem(p plan.Plan) error {
	rep, err := r.agentCommand(guestlink.Command{Op: guestlink.OpCheck})
	if err != nil {
		return err
	}
	if rep.System == nil {
		return nil
	}
	errs, warns := p.CheckAgentSystem(*rep.System)
	for _, w := range warns {
		r.warn(w)
	}
	if len(errs) > 0 {
		msgs := make(help.Refusals, len(errs))
		for i, e := range errs {
			msgs[i] = help.FromError(e)
		}
		return msgs
	}
	return nil
}

func (r *run) agentInstall() *store.AgentInstall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.Agent == nil {
		return nil
	}
	in := *r.rec.Agent
	return &in
}

func (r *run) setAgentInstall(in store.AgentInstall) {
	r.mu.Lock()
	r.rec.Agent = &in
	r.mu.Unlock()
	r.save()
}

// Step 6 of an agent move: the agent copies every disk, used blocks first. The step polls the agent and keeps its progress
// per disk, and records each disk as a pass.
func (r *run) stepAgentFirstCopy(p plan.Plan) error {
	if err := r.checkAgentSystem(p); err != nil {
		return err
	}
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	r.mu.Lock()
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	start := r.e.d.Now()
	rep, err := r.agentCommand(guestlink.Command{Op: guestlink.OpFirstCopy})
	if err != nil {
		return err
	}
	end := r.e.d.Now()
	r.mu.Lock()
	for _, dr := range rep.Disks {
		if dr.Disk < 0 || dr.Disk >= len(p.Disks) {
			continue
		}
		r.rec.Passes = append(r.rec.Passes, store.Pass{Pass: 1, Disk: p.Disks[dr.Disk].Name, Bytes: int64(dr.BytesCopied), Start: start.UTC(), End: end.UTC(), Rate: dr.Rate,
			ZeroRanges: int64(dr.ZeroRanges), ZeroBytes: int64(dr.ZeroBytes)})
	}
	r.mu.Unlock()
	r.setWarm(func(w *store.Warm) {
		w.Passes, w.PassSeq = 1, rep.Pass
		w.LastRate = passRate(rep, w.LastRate)
		w.NextPassAt = start.Add(r.agentInterval(p)).UTC()
	})
	return nil
}

// plannedSizes is the size in bytes of each disk of the plan, in plan order.
func plannedSizes(p plan.Plan) []uint64 {
	planned := make([]uint64, len(p.Disks))
	for i, dk := range p.Disks {
		planned[i] = uint64(dk.SizeBytes)
	}
	return planned
}

func (r *run) agentInterval(p plan.Plan) time.Duration {
	return time.Duration(p.AgentSettings().StreamIntervalSeconds) * time.Second
}

// passRate is the bytes per second of the pass the report is of, or keep when that pass moved nothing.
func passRate(rep guestlink.Report, keep float64) float64 {
	if rep.Bytes > 0 && rep.Took > 0 {
		return float64(rep.Bytes) / rep.Took.Seconds()
	}
	return keep
}

// agentCommand runs one command on the agent and waits until it ends, keeping the agent's report as the move's progress at
// every look. A cancel request ends the wait. A worker that stays silent for Timeouts.Unreachable fails the command.
func (r *run) agentCommand(cmd guestlink.Command) (guestlink.Report, error) {
	for {
		rep, err := r.agentCommandOnce(cmd)
		if help.CodeOf(err) != "worker-silent" {
			return rep, err
		}
		if rerr := r.replaceAgentWorker(err); rerr != nil {
			return rep, rerr
		}
		// What the lost worker had confirmed is on the volumes and nothing else knows it, and the agent restarted with the
		// new file, so the command is not run again as it was: a compare finds what differs and sends that (spec 11).
		cmd = guestlink.Command{Op: guestlink.OpCompare}
	}
}

// agentMaxReplacements is how many lost workers one move replaces before it gives up.
const agentMaxReplacements = 2

// replaceAgentWorker takes over from a worker that stayed silent, when VPC says that worker is gone or no longer running
// (spec 11). A worker that VPC still reports running is not replaced: it may only be slow, and the volumes cannot be attached
// to a second server while it holds them. The target volumes are kept and attached to the new worker, its receiver rebuilds
// the hash files by reading them, and the agent is installed again with the new worker's address and certificates. It returns
// cause when the worker is not replaced.
func (r *run) replaceAgentWorker(cause error) error {
	d := r.e.d
	if r.agentReplaced >= agentMaxReplacements || r.worker.ID == "" {
		return cause
	}
	inst, err := d.VPC.GetInstance(r.ctx, r.worker.ID)
	if err == nil && (inst.Status == "running" || inst.Status == "starting" || inst.Status == "pending" || inst.Status == "restarting") {
		return cause
	}
	r.agentReplaced++
	r.warn(help.New("agent-worker-replaced", r.worker.Name, r.agentReplaced, agentMaxReplacements, cause))
	r.logf("move %s: the worker is gone, replacing it (%d of %d): %v", r.id, r.agentReplaced, agentMaxReplacements, cause)
	r.agentReceiverLive = false
	r.agentDialled = false
	if err == nil { // stopped or failed: it still holds the volumes
		if err := d.VPC.DeleteInstance(r.ctx, r.worker.ID); err != nil {
			return err
		}
		if err := d.VPC.WaitInstanceGone(r.ctx, r.worker.ID, d.Timeouts.Instance); err != nil {
			return err
		}
	}
	_ = r.led.Mark("instance", r.base+"-worker", store.EntryDeleted, "lost; replaced")
	for _, v := range r.vols {
		if err := d.VPC.WaitVolumeFree(r.ctx, v.ID, d.Timeouts.Volume); err != nil {
			return err
		}
	}
	p := r.curPlan()
	volumeShare, err := r.workerVolumeShare(p)
	if err != nil {
		return err
	}
	if err := r.makeWorker(r.ctx, p, volumeShare); err != nil {
		return err
	}
	if err := r.stepAttach(p); err != nil {
		return err
	}
	return r.installAgent(p, true)
}

// agentCommandOnce runs the command on the worker the run has now.
func (r *run) agentCommandOnce(cmd guestlink.Command) (guestlink.Report, error) {
	d := r.e.d
	aw, err := r.agentWorker()
	if err != nil {
		return guestlink.Report{}, err
	}
	// Every command names the plan's disks: an agent that restarted holds no state, and finds its disks by their sizes.
	cmd.Planned = plannedSizes(r.curPlan())
	if err := aw.AgentStart(r.ctx, cmd); err != nil {
		return guestlink.Report{}, help.Errorf("agent-command-failed", string(cmd.Op), err)
	}
	deadline := d.Now().Add(d.Timeouts.Copy)
	var silentSince time.Time
	for {
		st, err := aw.AgentStatus(r.ctx)
		if err != nil {
			if silentSince.IsZero() {
				silentSince = d.Now()
			}
			if d.Now().Sub(silentSince) > d.Timeouts.Unreachable {
				return guestlink.Report{}, help.Errorf("worker-silent", err)
			}
		} else {
			silentSince = time.Time{}
			r.recordAgent(st.Report)
			if !st.Running {
				if st.Error != "" {
					return st.Report, help.Errorf("agent-command-failed", string(cmd.Op), st.Error)
				}
				return st.Report, nil
			}
		}
		if d.Now().After(deadline) {
			return guestlink.Report{}, help.Errorf("copy-timeout", d.Timeouts.Copy)
		}
		if err := r.cancelRequested(); err != nil {
			return guestlink.Report{}, err
		}
		select {
		case <-r.ctx.Done():
			return guestlink.Report{}, r.ctx.Err()
		case <-d.After(min(agentPoll, d.Timeouts.Poll)):
		}
	}
}

// recordAgent keeps what the agent reports of each disk as the move's progress. Each report replaces the last.
func (r *run) recordAgent(rep guestlink.Report) {
	if len(rep.Disks) == 0 {
		return
	}
	p := r.curPlan()
	var disks []store.AgentDisk
	for _, dr := range rep.Disks {
		if dr.Disk < 0 || dr.Disk >= len(p.Disks) {
			continue
		}
		name := p.Disks[dr.Disk].Name
		disks = append(disks, store.AgentDisk{Name: name, BytesCopied: int64(dr.BytesCopied), BytesDirty: int64(dr.BytesDirty), Rate: dr.Rate,
			Pass: dr.Pass, Tracker: dr.Tracker, LostEvents: int64(dr.LostEvents), LastConfirmed: dr.LastConfirmed,
			ZeroRanges: int64(dr.ZeroRanges), ZeroBytes: int64(dr.ZeroBytes), Unmarked: int64(dr.Unmarked), FirstUnmarked: dr.FirstUnmarked})
		// a tracker that missed a write is said once for the disk; every later report of it is untrusted too (D254)
		if dr.Tracker == guestlink.TrackerUntrusted && !r.agentUntrusted[name] {
			if r.agentUntrusted == nil {
				r.agentUntrusted = map[string]bool{}
			}
			r.agentUntrusted[name] = true
			r.warn(help.New("agent-tracker-untrusted", name, dr.Unmarked, dr.FirstUnmarked))
		}
	}
	r.setWarm(func(w *store.Warm) { w.Agent = disks })
}

// agentPass runs one pass and keeps its speed and number. The next streamed pass is due the plan's interval after this one
// started.
func (r *run) agentPass(p plan.Plan) (guestlink.Report, error) {
	start := r.e.d.Now()
	rep, err := r.agentCommand(guestlink.Command{Op: guestlink.OpPass})
	if err != nil {
		return rep, err
	}
	r.recordAgentPass(p, r.warmState().Passes+1, start, rep)
	r.setWarm(func(w *store.Warm) {
		w.Passes++
		w.PassSeq = rep.Pass
		w.LastRate = passRate(rep, w.LastRate)
		w.LastTook = rep.Took
		w.NextPassAt = start.Add(r.agentInterval(p)).UTC()
	})
	return rep, nil
}

// recordAgentPass keeps what each disk sent in pass number pass as the records the status line reads (#643). Only the last
// pass is kept beside the first copy, so the record does not grow with a pass every ten seconds. The first copy covered every
// disk whole, so without these records the status showed the size of all disks as the last pass.
func (r *run) recordAgentPass(p plan.Plan, pass int, start time.Time, rep guestlink.Report) {
	end := r.e.d.Now()
	if rep.Took > 0 {
		end = start.Add(rep.Took)
	}
	r.mu.Lock()
	kept := r.rec.Passes[:0:0]
	for _, old := range r.rec.Passes {
		if old.Pass <= 1 {
			kept = append(kept, old)
		}
	}
	for _, dr := range rep.Disks {
		if dr.Disk < 0 || dr.Disk >= len(p.Disks) {
			continue
		}
		rec := store.Pass{Pass: pass, Disk: p.Disks[dr.Disk].Name, Bytes: int64(dr.Sent), Start: start.UTC(), End: end.UTC()}
		if rep.Took > 0 {
			rec.Rate = float64(dr.Sent) / rep.Took.Seconds()
		}
		kept = append(kept, rec)
	}
	r.rec.Passes = kept
	r.mu.Unlock()
	r.save()
}

// Step 7 of an agent move: a pass every interval, until a switchover is requested and the tracker has been checked once
// against the disks (D33): that check is one compare. A pass that fails without ending the move is skipped with a warning;
// the server keeps running, and the writes the pass missed are taken by the next. A cancel request ends the move.
func (r *run) agentStream(p plan.Plan) error {
	for {
		switchover, err := r.waitForPass()
		if err != nil {
			return err
		}
		if switchover {
			if r.warmState().Checked {
				return nil
			}
			rep, err := r.agentCommand(guestlink.Command{Op: guestlink.OpCompare})
			if err != nil {
				if r.agentFatal(err) {
					return err
				}
				r.endSwitchover(err)
				continue
			}
			r.setWarm(func(w *store.Warm) { w.Checked, w.LastTook = true, rep.Took })
			return nil
		}
		start := r.e.d.Now()
		if _, err := r.agentPass(p); err != nil {
			if r.agentFatal(err) {
				return err
			}
			next := start.Add(r.agentInterval(p)).UTC()
			r.warn(help.New("agent-pass-skipped", start.UTC().Format(time.RFC3339), err, next.Format(time.RFC3339)))
			r.setWarm(func(w *store.Warm) { w.NextPassAt = next })
		}
	}
}

// dirtyBytes is what the agent last reported marked on all disks: what the next pass will send.
func dirtyBytes(disks []store.AgentDisk) int64 {
	var n int64
	for _, dk := range disks {
		n += dk.BytesDirty
	}
	return n
}

// Step 8 of an agent move: the warm move's catch-up rule with the agent's final pass limit (60 s by default): another pass
// with the server running, the stop, or giving up the switchover without stopping the server (D32). The bytes a next pass
// would send are what the agent reported marked after the last pass. It reports whether to stop the source.
func (r *run) agentCatchUp(p plan.Plan) (bool, error) {
	r.setWarm(func(w *store.Warm) { w.Switchover = switchoverCatchingUp })
	r.clearSwitchoverRequest()
	limit := time.Duration(p.AgentSettings().FinalPassSeconds) * time.Second
	made := r.warmState().CatchUpPasses
	for {
		if err := r.ctx.Err(); err != nil {
			return false, err
		}
		if err := r.cancelRequested(); err != nil {
			return false, err
		}
		w := r.warmState()
		changed := dirtyBytes(w.Agent)
		last := lastPass(w.LastRate)
		decision := warm.DecideWithin(made, changed, last, limit, r.ws.MaxCatchUpPasses)
		// A disk that every pass reads whole (the tracker is not trusted, or there is none) takes the same time to read
		// however little changed, so the bytes changed say nothing about the final pass and more passes do not shorten it.
		if disks := wholeDiskReads(w.Agent); len(disks) > 0 {
			decision = warm.StopAndFinalPass
			if w.LastTook > limit {
				decision = warm.Abandon
				r.warn(help.New("agent-catch-up-reads-whole-disk", strings.Join(disks, ", "), int(w.LastTook.Seconds()), int(limit.Seconds())))
				r.abandonSwitchover()
				r.logf("move %s: switchover abandoned, the last pass read whole disks in %s", r.id, w.LastTook.Round(time.Second))
				return false, nil
			}
		}
		switch decision {
		case warm.MakePass:
			if _, err := r.agentPass(p); err != nil {
				return false, r.endSwitchoverOr(err)
			}
			made++
			r.setWarm(func(w *store.Warm) { w.CatchUpPasses = made })
		case warm.Abandon:
			took, _ := warm.Predict(changed, last)
			r.warn(help.New("agent-catch-up-not-converging", sizeText(changed), took.Round(time.Second), sizeText(int64(w.LastRate))+"/s", int(limit.Seconds())))
			r.abandonSwitchover()
			r.logf("move %s: switchover abandoned after %d catch-up passes", r.id, made)
			return false, nil
		default:
			// the last catch-up has decided to stop the source; the hook runs before it is stopped, and its failure ends the move
			// with the source still running
			if err := r.hookBefore(p, pointBeforeStop); err != nil {
				r.abandonSwitchover()
				return false, err
			}
			return true, nil
		}
	}
}

// wholeDiskReads names the disks that every pass reads whole: the tracker cannot vouch for them (D254), or the system has none.
func wholeDiskReads(disks []store.AgentDisk) []string {
	var names []string
	for _, d := range disks {
		if d.Tracker == guestlink.TrackerUntrusted || d.Tracker == guestlink.TrackerCompare {
			names = append(names, d.Name)
		}
	}
	return names
}

// Step 9 of an agent move: "final pass requested". The engine records that it is about to stop the source, so a
// fall-back from here puts the server back, and asks the cutover to do it. A Stop that returns agent-switchover-abandoned
// left the source running, so the stop is forgotten and the switchover is abandoned; any other error is the step's, and
// falls back. The receiver is stopped once the source is off, so the conversion has the volumes to itself. The call does not
// use the move's context: a cancel during the stop would otherwise end it with the source frozen. A cancel is seen at the
// next step, which falls back.
func (r *run) agentFinalPassRequested(p plan.Plan) (abandoned bool, err error) {
	d := r.e.d
	aw, err := r.agentWorker()
	if err != nil {
		return false, err
	}
	started := d.Now().UTC()
	r.setClassicStop(store.ClassicStop{Method: stopPending, Started: started})
	r.setWarm(func(w *store.Warm) { w.Stop = &store.Stop{Started: started, Method: stopPending} })
	limit := time.Duration(p.AgentSettings().WatchdogMinutes)*time.Minute + stopMargin
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), limit)
	defer cancel()
	if err := d.AgentCutover.Stop(ctx, aw, p); err != nil {
		// the release has a context of its own: a stop that used up its own would leave the source frozen
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(r.ctx), d.Timeouts.Tidy)
		defer rcancel()
		if rerr := d.AgentCutover.Release(rctx, aw); rerr != nil {
			if help.CodeOf(err) == "agent-final-pass-silent" {
				// the stop waited out the watchdog, so the agent has thawed the server by itself (#658)
				r.warn(help.New("agent-release-unconfirmed", p.VM.Name, rerr, minutesText(time.Duration(p.AgentSettings().WatchdogMinutes)*time.Minute)))
			} else {
				r.warn(help.New("agent-release-failed", p.VM.Name, rerr))
			}
		}
		if !isAbandon(err) {
			return false, err
		}
		r.mu.Lock()
		r.rec.ClassicStop = nil
		r.mu.Unlock()
		r.setWarm(func(w *store.Warm) { w.Stop = nil })
		r.warn(help.FromError(err))
		r.abandonSwitchover()
		return true, nil
	}
	// The agent powered the source off as it confirmed, but Classic kept reporting a server running after its guest powered
	// itself off, so the tool always powers it off through the API (spec 7.1 step 5). A failure falls back: the confirmed
	// source is never thawed, and Classic powers it on again.
	c, err := r.classicSource()
	if err != nil {
		return false, err
	}
	wait := d.Timeouts.SourceStop
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	pctx, pcancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*wait+time.Minute)
	defer pcancel()
	if err := r.stopClassicServer(pctx, c, classicKind(p), p.Classic.ID, p.VM.Name, wait); err != nil {
		return false, err
	}
	r.setClassicStop(store.ClassicStop{Method: stopStopped, Started: started})
	r.setWarm(func(w *store.Warm) {
		st := *w.Stop
		st.Method = "agent"
		w.Stop = &st
	})
	r.agentSourceOff = true
	r.logf("move %s: the final pass was confirmed and the source was stopped", r.id)
	r.agentReceiverLive = false
	cleared, err := aw.StopAgentReceiver(pctx)
	if err != nil {
		return false, err
	}
	for i, n := range cleared {
		if i < len(p.Disks) && n > 0 {
			r.note(help.New("note-fetch-tail-cleared", p.Disks[i].Name, n))
		}
	}
	// nothing dials the receiver now, so the port is shut before the conversion rather than at the end
	if err := r.closeAgentPort(pctx); err != nil {
		r.logf("move %s: the receiver's port rule was not removed yet, the tidy-up tries again: %v", r.id, err)
	}
	return false, nil
}

// dropAgent is part of the finish step, and runs on every exit. It stops the worker's receiver, takes the agent off the source
// when the source can be reached, and removes the per-move file. A source that the final pass stopped cannot be reached, so
// the agent stays on it, and on the new server copied from the same disks; the record says so. A source that runs again,
// after a fall-back, may still be booting, so the uninstall is tried again until the server answers or stays silent for
// Timeouts.Unreachable. An agent the tool could not remove is a warning naming the customer's own command.
func (r *run) dropAgent() {
	if !r.agent() {
		return
	}
	d := r.e.d
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), d.Timeouts.Tidy)
	defer cancel()
	aw, _ := r.wk.(AgentWorker)
	if r.agentReceiverLive && aw != nil {
		if _, err := aw.StopAgentReceiver(ctx); err != nil {
			r.logf("move %s: the worker's receiver was not stopped: %v", r.id, err)
		} else {
			r.agentReceiverLive = false
		}
	}
	if err := r.closeAgentPort(ctx); err != nil {
		r.logf("move %s: the receiver's port rule was not removed yet, the tidy-up tries again: %v", r.id, err)
	}
	if r.agentFileKept && d.AgentFiles != nil {
		if err := d.AgentFiles.Remove(r.id); err != nil {
			r.warn(help.New("agent-file-not-removed", err))
		} else {
			r.agentFileKept = false
		}
	}
	p := r.curPlan()
	if p.Classic == nil {
		return
	}
	addr := net.JoinHostPort(p.Classic.PrivateIP, "22")
	in := r.agentInstall()
	switch {
	case r.agentSourceOff:
		r.note(help.New("note-agent-left-on-stopped-source", p.VM.Name, guestpush.CustomerUninstallLinux))
	case in == nil || !in.Installed:
		if r.agentDialled {
			r.warn(help.New("agent-uninstall-failed", addr, "the customer installed it, so the tool holds no pinned login to remove it", guestpush.CustomerUninstallLinux))
		}
	case aw == nil:
		r.warn(help.New("agent-uninstall-failed", addr, "the move has no worker to reach the server through", guestpush.CustomerUninstallLinux))
	default:
		r.uninstallAgent(ctx, aw, p, addr, in.HostKey)
	}
}

// uninstallAgent logs in with the password Classic records, read again for this login, and runs the agent's uninstall.
func (r *run) uninstallAgent(ctx context.Context, aw AgentWorker, p plan.Plan, addr, hostKey string) {
	d := r.e.d
	c := d.Classic
	if c == nil || c.API == nil {
		r.warn(help.New("agent-uninstall-failed", addr, "no Classic account is set in this control process to read the password", guestpush.CustomerUninstallLinux))
		return
	}
	pw, err := c.API.RootPassword(ctx, classicKind(p), p.Classic.ID)
	if err != nil {
		r.warn(help.New("agent-uninstall-failed", addr, "the password could not be read: "+err.Error(), guestpush.CustomerUninstallLinux))
		return
	}
	defer clear(pw)
	r.hideSecrets(string(pw))
	began := d.Now()
	for {
		out, err := d.UninstallAgent(ctx, guestpush.SSHConfig{Addr: addr, Dial: aw.DialThrough, Password: append([]byte(nil), pw...), HostKey: hostKey})
		if err == nil {
			r.note(help.New("note-agent-removed", addr, out))
			return
		}
		if d.Now().Sub(began) > d.Timeouts.Unreachable || ctx.Err() != nil {
			r.warn(help.New("agent-uninstall-failed", addr, err.Error(), guestpush.CustomerUninstallLinux))
			return
		}
		select {
		case <-ctx.Done():
		case <-d.After(d.Timeouts.Poll):
		}
	}
}

// resumeAgent ends an agent move whose control process stopped. The move is not resumed: a worker lost while the process ran is
// replaced by replaceAgentWorker, but one lost with the process would need the same replacement to start from the record alone,
// which is not built.
// A move whose new server passed its confirm step is finished. Any other is ended as agent-move-interrupted: the source is put
// back as the fall-back puts it, the agent is taken off it when the worker and its key can still be reached, and what the move
// made is removed.
func (e *Engine) resumeAgent(ctx context.Context, rec store.Record, opts Options, cancel bool) (store.Record, error) {
	r := e.restore(ctx, rec, opts)
	r.agentFileKept = e.d.AgentFiles != nil
	r.agentSourceOff = rec.ClassicStop != nil && rec.ClassicStop.Method == stopStopped
	r.rejoinAgentWorker(rec)
	switch {
	case confirmPassed(rec):
		r.logf("move %s had passed its confirm step when the control side stopped; finishing the move", rec.ID)
		return e.conclude(ctx, r, rec.Plan, nil)
	case cancel:
		r.logf("move %s was cancelled while no control process ran it; tidying up", rec.ID)
		return e.conclude(ctx, r, rec.Plan, context.Canceled)
	}
	r.logf("move %s was copying through an agent when the control side stopped; it is not resumed, so it is tidied up", rec.ID)
	return e.conclude(ctx, r, rec.Plan, r.step(rec.Step, func() error { return help.Errorf("agent-move-interrupted", rec.ID) }))
}

// rejoinAgentWorker gives the run a session on the move's worker, when the worker, its key and the record allow it, so that
// the receiver can be stopped and the agent taken off. Without one the finish step says it could not.
func (r *run) rejoinAgentWorker(rec store.Record) {
	d := r.e.d
	pem, err := d.Store.LoadKey(rec.ID)
	if err != nil || len(pem) == 0 {
		return
	}
	kp, err := worker.ParseKeyPair(pem)
	if err != nil {
		return
	}
	w, ok := r.led.Find("instance", r.base+"-worker")
	if !ok || w.ID == "" || w.State != store.EntryCreated {
		return
	}
	inst, err := d.VPC.GetInstance(r.ctx, w.ID)
	if err != nil {
		return
	}
	r.kp, r.worker = kp, inst
	r.wk = d.Dial(inst.PrimaryIP, kp)
	r.agentReceiverLive = rec.Agent != nil
}

// agentPortRuleType is the ledger type of the rule that admits the agent to the worker's receiver.
const agentPortRuleType = "security-group-rule"

func (r *run) agentPortRuleName() string { return r.base + "-agent-port" }

// agentPortGroups are the security groups the worker is in: the plan's worker groups, else the target's. With none named
// the worker is in the VPC's default group, which the VPC client reads when it is given no name.
func agentPortGroups(p plan.Plan) []string {
	if len(p.Worker.SecurityGroups) > 0 {
		return p.Worker.SecurityGroups
	}
	return p.Target.SecurityGroups
}

// openAgentPort lets the source's address, and no other, reach the receiver's port (spec 8.3). The rule goes into the first
// security group of the worker and is recorded in the ledger before it is made, so a move that stops leaves a row for the
// tidy-up. A rule that was there before is left alone and never removed.
func (r *run) openAgentPort(p plan.Plan) error {
	po, ok := r.e.d.VPC.(vpc.PortOpener)
	if !ok {
		return help.Errorf("agent-port-rule-unsupported")
	}
	if e, ok := r.led.Find(agentPortRuleType, r.agentPortRuleName()); ok && e.State == store.EntryCreated {
		return nil
	}
	if err := r.led.Plan(agentPortRuleType, r.agentPortRuleName(), "admits the agent's source address to the receiver's port on the worker, removed when the source is stopped or the move ends"); err != nil {
		return err
	}
	o, err := po.OpenPort(r.ctx, p.Target.VPC, agentPortGroups(p), agentPort, p.Classic.PrivateIP)
	if err != nil {
		return help.Errorf("agent-port-rule-failed", p.Classic.PrivateIP, agentPort, err)
	}
	if !o.Created {
		return r.led.Mark(agentPortRuleType, r.agentPortRuleName(), store.EntryKept, "the rule was there before the move: left in place, never removed")
	}
	return r.led.Created(agentPortRuleType, r.agentPortRuleName(), o.GroupID+"/"+o.RuleID)
}

// closeAgentPort removes the rule that openAgentPort made. A failure leaves the ledger entry open, and the tidy-up tries again.
func (r *run) closeAgentPort(ctx context.Context) error {
	e, ok := r.led.Find(agentPortRuleType, r.agentPortRuleName())
	if !ok || e.State != store.EntryCreated {
		return nil
	}
	if err := r.deleteAgentPort(ctx, e); err != nil {
		return err
	}
	return r.led.Mark(agentPortRuleType, r.agentPortRuleName(), store.EntryDeleted, "removed")
}

// deleteAgentPort deletes the rule an entry names, "<group id>/<rule id>". An entry with no id never got a rule.
func (r *run) deleteAgentPort(ctx context.Context, e store.Entry) error {
	group, rule, found := strings.Cut(e.ID, "/")
	if !found {
		return nil
	}
	po, ok := r.e.d.VPC.(vpc.PortOpener)
	if !ok {
		return help.Errorf("agent-port-rule-unsupported")
	}
	return po.ClosePort(ctx, vpc.OpenedPort{GroupID: group, RuleID: rule})
}

// agentFatal is fatal for an agent move: also a worker that stayed silent and was not replaced, because a pass cannot be
// skipped when there is nothing to send it to.
func (r *run) agentFatal(err error) bool {
	return r.fatal(err) || help.CodeOf(err) == "worker-silent"
}
