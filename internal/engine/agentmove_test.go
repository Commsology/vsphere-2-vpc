package engine

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const agentHostKey = "10.118.0.10 ssh-ed25519 AAAAagenthost"

// agentWorld is a Classic world whose engine runs agent moves: a worker that receives the agent's copy, a fake clock, the
// push and uninstall that guestpush makes, the store of per-move files, and a stand-in for the stop of the source.
type agentWorld struct {
	*classicWorld
	aw    *fakeAgentWorker
	cut   *fakeCutover
	clock *fakeClock
	files *guestpush.Store

	amu           sync.Mutex
	pushes        []pushed
	uninstalls    []uninstalled
	pushErr       error
	uninstallErrs []error
}

func newAgentWorld(t *testing.T) *agentWorld {
	t.Helper()
	c := newClassicWorld(t)
	clk := newClock()
	aw := &fakeAgentWorker{fakeWorker: c.worker, clock: clk, startErr: map[guestlink.Op]error{}, failOp: map[guestlink.Op]string{}}
	a := &agentWorld{classicWorld: c, aw: aw, clock: clk, files: guestpush.NewStore(t.TempDir())}
	a.cut = &fakeCutover{c: c}
	d := &c.e.d
	d.Dial = func(string, worker.KeyPair) Worker { return aw }
	d.Now, d.After = clk.Now, clk.After
	d.GuestLinux = []byte("\x7fELF the guest agent")
	d.Reader = []byte("\x7fELF the receiver")
	d.AgentFiles = a.files
	d.AgentCutover = a.cut
	d.PushAgent = func(ctx context.Context, cfg guestpush.SSHConfig, file []byte) (guestpush.Result, error) {
		c.log("PushAgent")
		a.amu.Lock()
		defer a.amu.Unlock()
		a.pushes = append(a.pushes, pushed{cfg: cfg, password: string(cfg.Password), file: append([]byte(nil), file...)})
		clear(cfg.Password)
		if a.pushErr != nil {
			return guestpush.Result{}, a.pushErr
		}
		return guestpush.Result{Output: "installed", HostKey: agentHostKey}, nil
	}
	d.UninstallAgent = func(ctx context.Context, cfg guestpush.SSHConfig) (string, error) {
		c.log("UninstallAgent")
		a.amu.Lock()
		defer a.amu.Unlock()
		a.uninstalls = append(a.uninstalls, uninstalled{cfg: cfg, password: string(cfg.Password), power: string(c.api.state())})
		clear(cfg.Password)
		if len(a.uninstallErrs) > 0 {
			err := a.uninstallErrs[0]
			a.uninstallErrs = a.uninstallErrs[1:]
			if err != nil {
				return "", err
			}
		}
		return "removed service v2v-guest", nil
	}
	return a
}

func agentPlan() plan.Plan {
	p := clTestPlan()
	p.Mode = plan.ModeWarm
	p.SourceMode = plan.SourceModeAgent
	p.Agent = &plan.AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 10, WatchdogMinutes: 5}
	return p
}

func (a *agentWorld) run(t *testing.T, p plan.Plan) (store.Record, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return a.runCtx(ctx, p)
}

func (a *agentWorld) runCtx(ctx context.Context, p plan.Plan) (store.Record, error) {
	return a.e.MoveWarm(ctx, p, Options{ID: "c1", Log: func(s string) { a.logs = append(a.logs, s) }})
}

func (a *agentWorld) request(t *testing.T, name string) {
	t.Helper()
	if err := a.st.SetRequest("c1", name); err != nil {
		t.Error(err)
	}
}

// switchoverAfter asks for the switchover when the n-th streamed pass starts.
func (a *agentWorld) switchoverAfter(t *testing.T, n int) {
	a.aw.onCommand = func(cmd guestlink.Command, k int) {
		if cmd.Op == guestlink.OpPass && k == n {
			a.request(t, "switchover")
		}
	}
}

func (a *agentWorld) agentFileGone(t *testing.T) {
	t.Helper()
	if _, err := a.files.AgentFile("c1"); help.CodeOf(err) != "agent-file-unavailable" {
		t.Fatalf("the per-move file is still kept: %v", err)
	}
}

func opNames(ops []guestlink.Op) string {
	var s []string
	for _, o := range ops {
		s = append(s, string(o))
	}
	return strings.Join(s, " ")
}

var agentSteps14 = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-install-agent", "6-agent-first-copy", "7-agent-stream", "8-agent-catch-up",
	"9-final-pass-requested", "10-convert", "11-detach", "12-vsi", "13-confirm", "14-finish"}

func TestAgentMoveRunsTheAgentStepsFromInstallToConfirm(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 3)
	// each pass moves 100 MB in 10 s (10 MB/s): 1 GiB is left after the third pass, which would take 107 s, over the 60 s
	// limit, so one catch-up pass runs; 300 MB is left after it, 30 s, so the source stops
	a.aw.dirty = []uint64{1 << 30, 1 << 30, 1 << 30, 300 * 1000 * 1000}
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, a.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(agentSteps14, " ") {
		t.Fatalf("steps %s", got)
	}
	if got, want := opNames(a.aw.ops()), "first-copy pass pass pass compare pass"; got != want {
		t.Fatalf("agent commands %q, want %q", got, want)
	}
	for _, order := range [][2]string{{"AttachVolume", "StartAgentReceiver"}, {"StartAgentReceiver", "AllowAgent"}, {"AllowAgent", "PushAgent"}, {"PushAgent", "WaitAgent"},
		{"WaitAgent", "AgentStart:first-copy"}, {"AgentStart:first-copy", "AgentStart:pass"}, {"AgentStart:compare", "CutoverStop"}, {"CutoverStop", "StopAgentReceiver"},
		{"StopAgentReceiver", "StartInPlace"}, {"StartInPlace", "CreateTarget"}} {
		mustBefore(t, a.world, order[0], order[1])
	}
	for _, call := range []string{"ClassicStartRescue", "ClassicEndRescue", "RescueLogin", "ClassicPowerOn", "Describe", "Prepare", "Snapshot", "UninstallAgent"} {
		if a.count(call) != 0 {
			t.Errorf("%s was called: %v", call, a.calls)
		}
	}
	if len(a.cut.stops) != 1 || a.cut.stops[0].Classic.ID != 1001 || a.cut.releases != 0 {
		t.Fatalf("stops %d releases %d", len(a.cut.stops), a.cut.releases)
	}
	if a.aw.stops != 1 {
		t.Fatalf("the receiver was stopped %d times", a.aw.stops)
	}
	w := rec.Warm
	if w == nil || w.Switchover != "completed" || w.Stop == nil || w.Stop.Answered.IsZero() || w.CatchUpPasses != 1 {
		t.Fatalf("warm %+v", w)
	}
	if rec.ClassicStop == nil || rec.ClassicStop.Method != "stopped" || rec.ClassicStop.RescueStarted {
		t.Fatalf("classic stop %+v", rec.ClassicStop)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	// the stopped server cannot be reached to remove the agent, and the new server was copied with it: the record says so
	found := false
	for _, n := range rec.Notes {
		found = found || strings.Contains(n, "stopped after the final pass")
	}
	if !found {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestAgentMoveSucceedsWhenClassicRefusesToPowerOffAServerTheAgentHalted(t *testing.T) {
	// the agent powered the guest off while Classic still reports the server running: Classic refuses the power off with HTTP 500 (#638)
	a := newAgentWorld(t)
	a.cut.halts = true
	a.api.refuseOffWhenOff = true
	a.switchoverAfter(t, 1)
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || a.count("ClassicPowerOff") != 1 {
		t.Fatalf("%v %+v %v", err, rec.Outcome, a.calls)
	}
}

func TestAgentMoveNotesWhatTheReceiverZeroedAfterEachDisk(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.cleared = []uint64{1 << 20, 0, 3 << 20}
	a.switchoverAfter(t, 1)
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	var cleared []string
	for _, n := range rec.Notes {
		if strings.Contains(n, "the volume was cleared after the data of disk") {
			cleared = append(cleared, n)
		}
	}
	if len(cleared) != 2 || !strings.Contains(cleared[0], "1048576 bytes") || !strings.Contains(cleared[1], "3145728 bytes") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestAgentMovePowersTheServerOffThroughClassicOnlyAfterTheStopIsConfirmed(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	// Classic kept reporting a server running after its guest powered itself off, so the call is always made (spec 7.1 step 5)
	mustBefore(t, a.world, "CutoverStop", "ClassicPowerOff")
	mustBefore(t, a.world, "ClassicPowerOff", "StopAgentReceiver")
	if a.count("ClassicPowerOff") != 1 {
		t.Fatalf("calls %v", a.calls)
	}
}

func TestAgentMoveFallsBackWhenClassicWillNotPowerTheConfirmedServerOffAndNothingIsThawed(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.api.errs["ClassicPowerOff"] = errors.New("classic refused")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "9-final-pass-requested" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	// the final pass was confirmed, so the frozen image is the one the target has: it is powered on, never thawed in place
	if a.cut.releases != 0 || a.api.state() != classic.PowerOn || a.count("ClassicPowerOn") != 1 {
		t.Fatalf("releases %d power %v calls %v", a.cut.releases, a.api.state(), a.calls)
	}
}

func TestAgentMoveThatFailsAfterAConfirmedStopStartsTheSourceAgainAndDoesNotThawIt(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.world.fail["StartInPlace"] = errors.New("virt-v2v failed")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	// the same image comes back: Classic powers the server on, and nothing is thawed or unfenced because the source was
	// powered off frozen
	mustBefore(t, a.world, "ClassicPowerOff", "ClassicPowerOn")
	if a.cut.releases != 0 || a.count("ClassicPowerOn") != 1 || a.api.state() != classic.PowerOn {
		t.Fatalf("releases %d power-ons %d power %v", a.cut.releases, a.count("ClassicPowerOn"), a.api.state())
	}
}

func TestAgentSourceThatCouldNotBeMadeReadyAbandonsTheSwitchoverAsAThawedOneDoes(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = help.Errorf("agent-switchover-not-ready", "hook /x: exit status 3")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpPass && n == 1 {
			a.request(t, "switchover")
		}
		if cmd.Op == guestlink.OpPass && n == 4 {
			a.request(t, "cancel")
		}
	}
	rec, err := a.runCtx(ctx, agentPlan())
	if help.CodeOf(err) != "move-cancelled" || rec.Warm.Switchover != "abandoned" || a.api.state() != classic.PowerOn || a.count("ClassicPowerOff") != 0 {
		t.Fatalf("err %v switchover %q power %v", err, rec.Warm.Switchover, a.api.state())
	}
}

func TestAgentReleaseAfterAFailedStopRunsWithAContextOfItsOwn(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = errors.New("the agent said nothing for the whole watchdog limit")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	// The stop's context ends at the watchdog limit plus a margin. A stop that ran out that context would leave the release
	// with a context that has already ended, and the source frozen: the release must have its own.
	if a.cut.releases != 1 || !a.cut.releaseDeadline.Before(a.cut.stopDeadline) {
		t.Fatalf("releases %d stop deadline %v release deadline %v", a.cut.releases, a.cut.stopDeadline, a.cut.releaseDeadline)
	}
}

func TestAgentMovePutsTheMoveFileOnTheServerWithThePasswordUsedOnce(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if len(a.pushes) != 1 {
		t.Fatalf("%d pushes", len(a.pushes))
	}
	p := a.pushes[0]
	if p.cfg.Addr != "10.118.0.10:22" || p.password != clTestPassword || p.cfg.Dial == nil || a.count("ClassicRootPassword") < 2 {
		t.Fatalf("push %+v password %q", p.cfg, p.password)
	}
	s, bin, err := guestlink.Extract(p.file)
	if err != nil || string(bin) != "\x7fELF the guest agent" {
		t.Fatalf("file: %v %q", err, bin)
	}
	if s.MoveID != "c1" || s.WorkerFingerprint != "WORKER-FINGERPRINT" || s.Streams != 2 || !strings.HasSuffix(s.WorkerAddr, ":9443") {
		t.Fatalf("settings %s %+v", s, s)
	}
	block, _ := pem.Decode([]byte(s.ClientCertPEM))
	if block == nil {
		t.Fatal("no client certificate in the file")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Fatal(err)
	}
	// the worker accepts the agent's certificate and no other
	if len(a.aw.allowed) != 1 || a.aw.allowed[0] != guestlink.Fingerprint(block.Bytes) {
		t.Fatalf("allowed %v", a.aw.allowed)
	}
	// the receiver writes each disk of the plan in plan order: the boot volume in full, the blank data volumes skipping zeros
	if len(a.aw.jobs) != 1 || a.aw.jobs[0].MoveID != "c1" || a.aw.jobs[0].Port != 9443 || len(a.aw.jobs[0].Disks) != 3 {
		t.Fatalf("receiver %+v", a.aw.jobs)
	}
	j := a.aw.jobs[0].Disks
	if j[0].SkipZeros || !j[1].SkipZeros || !j[2].SkipZeros || j[0].Device == "" || j[0].Device == j[1].Device {
		t.Fatalf("receiver disks %+v", j)
	}
	// the first copy is told the plan's disk sizes in plan order
	if first := a.aw.commands[0]; first.Op != guestlink.OpFirstCopy || len(first.Planned) != 3 || first.Planned[0] != uint64(30*gib) || first.Planned[2] != uint64(5*gib) {
		t.Fatalf("first copy %+v", first)
	}
	// no secret is in the record, the log, or an error
	b, _ := json.Marshal(rec)
	all := string(b) + strings.Join(a.logs, "\n") + strings.Join(a.calls, "\n")
	for _, secret := range []string{clTestPassword, s.ClientKeyPEM, "PRIVATE KEY"} {
		if strings.Contains(all, secret) {
			t.Fatalf("a secret reached the record, log or calls: %.20q", secret)
		}
	}
	if rec.Agent == nil || !rec.Agent.Installed || rec.Agent.HostKey != agentHostKey {
		t.Fatalf("record agent %+v", rec.Agent)
	}
}

func TestAgentMoveOffersTheMoveFileToTheCustomerWhileItRuns(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpFirstCopy {
			d, err := a.files.AgentFile("c1")
			if err != nil || d.Install != guestpush.CustomerInstallLinux || len(d.Data) == 0 {
				t.Errorf("no file for the customer during the move: %v", err)
			}
		}
		if cmd.Op == guestlink.OpPass {
			a.request(t, "switchover")
		}
	}
	if rec, err := a.run(t, agentPlan()); err != nil {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	a.agentFileGone(t)
}

func TestAgentProgressPerDiskIsKeptAsStateNotAsHistory(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 4)
	var seen []store.AgentDisk
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpPass {
			if n == 4 {
				a.request(t, "switchover")
			}
			if rec, err := a.st.LoadRecord("c1"); err == nil && rec.Warm != nil && n == 3 {
				seen = rec.Warm.Agent
			}
		}
	}
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if len(seen) != 3 && len(seen) != 1 {
		t.Fatalf("the record shows %d disks while passes run", len(seen))
	}
	if len(rec.Warm.Agent) == 0 || len(rec.Warm.Agent) > 3 {
		t.Fatalf("agent progress grew to %d entries", len(rec.Warm.Agent))
	}
	d := rec.Warm.Agent[0]
	if d.Name != "device-0" || d.Tracker != guestlink.TrackerTracking || d.LostEvents != 1 || d.Pass < 2 || d.Rate <= 0 || d.LastConfirmed.IsZero() || d.BytesCopied <= 0 {
		t.Fatalf("disk progress %+v", d)
	}
	if len(rec.Passes) < 3 || rec.Passes[0].Disk != "device-0" || rec.Passes[0].Pass != 1 || rec.Passes[0].Bytes != 30*gib {
		t.Fatalf("passes %+v", rec.Passes)
	}
}

func TestAgentPassesStreamEveryTenSecondsByDefault(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 4)
	p := agentPlan()
	p.Agent = nil
	if rec, err := a.run(t, p); err != nil {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	var at []time.Time
	for i, c := range a.aw.commands {
		if c.Op == guestlink.OpPass {
			at = append(at, a.aw.commandAt[i])
		}
	}
	if len(at) < 4 {
		t.Fatalf("%d passes", len(at))
	}
	for i := 1; i < 4; i++ {
		if gap := at[i].Sub(at[i-1]); gap < 10*time.Second || gap > 11*time.Second {
			t.Fatalf("pass %d started %v after the one before", i+1, gap)
		}
	}
	if a.clock.maxWait > 5*time.Second {
		t.Fatalf("requests must be looked at every 5 s at most; a wait was %v", a.clock.maxWait)
	}
}

func TestAgentSwitchoverAbandonsAfterTheCatchUpLimitAndTheSourceKeepsRunning(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.dirtyRest = 5 << 30 // never converges
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpPass && n == 1 {
			a.request(t, "switchover")
		}
		// the move carries on streaming after it abandoned the switchover; the engineer cancels
		if cmd.Op == guestlink.OpPass && n == 12 {
			a.request(t, "cancel")
		}
	}
	rec, err := a.runCtx(ctx, agentPlan())
	if help.CodeOf(err) != "move-cancelled" {
		t.Fatalf("err %v", err)
	}
	passes := 0
	for _, o := range a.aw.ops() {
		if o == guestlink.OpPass {
			passes++
		}
	}
	// one streamed pass, eight catch-up passes, then the timer carries on
	if passes < 10 || len(a.cut.stops) != 0 || rec.ClassicStop != nil || a.api.state() != classic.PowerOn {
		t.Fatalf("passes %d stops %d classic stop %+v power %v", passes, len(a.cut.stops), rec.ClassicStop, a.api.state())
	}
	if rec.Warm.Switchover != "abandoned" {
		t.Fatalf("switchover %q", rec.Warm.Switchover)
	}
	if !hasWarningText(rec, "did not converge") && !hasWarningText(rec, "not stopped") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	// the source was never stopped, so the agent comes off it
	if len(a.uninstalls) != 1 || a.uninstalls[0].power != "on" || a.uninstalls[0].cfg.HostKey != agentHostKey || a.uninstalls[0].password != clTestPassword {
		t.Fatalf("uninstalls %+v", a.uninstalls)
	}
	a.agentFileGone(t)
}

// A disk the tracker cannot vouch for is read whole by every pass, the final one too, and more passes never make that read
// shorter. A switchover whose last pass took longer than the final pass limit is abandoned at once, not after the
// catch-up passes: on a disk of 52 GB each of them took 3.5 minutes (#642).
func TestAgentSwitchoverIsAbandonedAtOnceWhenThePassesReadTheWholeDiskAndThatTakesTooLong(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.tracker = guestlink.TrackerUntrusted
	a.aw.took = 3 * time.Minute
	a.aw.dirtyRest = 0
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hook := a.aw.onCommand
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		hook(cmd, n)
		if cmd.Op == guestlink.OpPass && n == 4 {
			a.request(t, "cancel")
		}
	}
	rec, err := a.runCtx(ctx, agentPlan())
	if help.CodeOf(err) != "move-cancelled" {
		t.Fatalf("err %v", err)
	}
	if len(a.cut.stops) != 0 || rec.ClassicStop != nil || a.api.state() != classic.PowerOn {
		t.Fatalf("the server was stopped: stops %d classic stop %+v power %v", len(a.cut.stops), rec.ClassicStop, a.api.state())
	}
	if rec.Warm.Switchover != "abandoned" || rec.Warm.CatchUpPasses != 0 {
		t.Fatalf("switchover %q after %d catch-up passes", rec.Warm.Switchover, rec.Warm.CatchUpPasses)
	}
	if !hasWarningText(rec, "180 seconds") || !hasWarningText(rec, "60 second") {
		t.Fatalf("the warning does not give the time of the read and the limit: %v", rec.Warnings)
	}
}

// When the whole-disk read fits inside the limit the source is stopped even though the last pass sent little.
func TestAgentSourceIsStoppedWhenTheWholeDiskReadFitsTheLimit(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.tracker = guestlink.TrackerUntrusted
	a.aw.took = 40 * time.Second
	a.aw.dirtyRest = 5 << 30
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if len(a.cut.stops) != 1 || rec.Warm.CatchUpPasses != 0 {
		t.Fatalf("stops %d, catch-up passes %d", len(a.cut.stops), rec.Warm.CatchUpPasses)
	}
}

// The status line of a move shows the last pass: what it sent and how fast. The first copy covers every disk whole, so its
// records said "last pass 53248.1 MiB" after every pass (#643).
func TestAgentPassesAreRecordedWithWhatEachSentAndTheLastPassReplacesTheOneBefore(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 4)
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	// the records of the pass the status line shows, the last finished one, name what it sent and how long it took
	var bytes int64
	var took time.Duration
	for _, p := range rec.Passes {
		if p.Pass == rec.Warm.Passes {
			bytes += p.Bytes
			took = p.End.Sub(p.Start)
		}
	}
	if bytes != 100*1000*1000 || took != 10*time.Second {
		t.Fatalf("the last pass (%d) shows %d bytes in %v; records %+v", rec.Warm.Passes, bytes, took, rec.Passes)
	}
	first, later := 0, 0
	for _, p := range rec.Passes {
		if p.Pass == 1 {
			first++
		} else {
			later++
		}
	}
	if first != 3 || later != 1 {
		t.Fatalf("%d first copy records and %d of later passes: the record must not grow with every pass; %+v", first, later, rec.Passes)
	}
}

func hasWarningText(rec store.Record, part string) bool {
	for _, w := range rec.Warnings {
		if strings.Contains(w, part) {
			return true
		}
	}
	return false
}

func TestAgentSelfCheckRunsOnceBeforeTheFirstSwitchover(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.dirtyRest = 1000
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	n := 0
	for _, o := range a.aw.ops() {
		if o == guestlink.OpCompare {
			n++
		}
	}
	if n != 1 || !rec.Warm.Checked {
		t.Fatalf("%d compares, checked %v", n, rec.Warm.Checked)
	}
}

func TestAgentStopRefusedBeforeAnythingIsMadeWhenNothingCanStopTheSource(t *testing.T) {
	a := newAgentWorld(t)
	a.e.d.AgentCutover = nil
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-stop-not-built" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("CreateWorker") != 0 || a.count("ClassicPower") != 0 || a.count("StartAgentReceiver") != 0 {
		t.Fatalf("calls %v", a.calls)
	}
}

func TestAgentMoveWithoutTheGuestAgentIsRefusedAtStepOne(t *testing.T) {
	a := newAgentWorld(t)
	a.e.d.GuestLinux = nil
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "guest-agent-not-embedded" || rec.Outcome.FailedStep != "1-plan-check" || a.count("CreateWorker") != 0 {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestAgentPlanThatIsNotWarmOrNotLinuxIsRefusedAtStepOne(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*plan.Plan)
		code string
	}{
		"cold": {func(p *plan.Plan) { p.Mode = plan.ModeCold }, "move-needs-warm"},
		"windows": {func(p *plan.Plan) {
			p.Guest = plan.Guest{Family: "windows", OSSystem: "windows-server", Firmware: "bios"}
		}, "plan-agent-windows-not-built"},
		"no classic": {func(p *plan.Plan) { p.Classic = nil }, "plan-no-classic"},
	} {
		a := newAgentWorld(t)
		p := agentPlan()
		tc.edit(&p)
		rec, err := a.run(t, p)
		if help.CodeOf(err) != tc.code || rec.Outcome.FailedStep != "1-plan-check" || a.count("CreateWorker") != 0 {
			t.Errorf("%s: %v %+v", name, err, rec.Outcome)
		}
	}
}

func TestAgentMoveNeedsARunningServerThatMatchesThePlan(t *testing.T) {
	a := newAgentWorld(t)
	a.api.server.PowerState = classic.PowerOff
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "classic-power-state" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	b := newAgentWorld(t)
	b.api.server.PrivateIP = "10.118.0.99"
	if rec, err := b.run(t, agentPlan()); help.CodeOf(err) != "plan-vm-changed" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestAnAgentPlanIsNotMovedByTheColdMove(t *testing.T) {
	a := newAgentWorld(t)
	rec, err := a.e.Move(context.Background(), agentPlan(), Options{ID: "c1"})
	if help.CodeOf(err) != "move-needs-cold" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestAgentMoveNeedsAWorkerThatCanReceive(t *testing.T) {
	a := newAgentWorld(t)
	a.e.d.Dial = func(string, worker.KeyPair) Worker { return a.worker }
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "worker-no-agent-support" || rec.Outcome.FailedStep != "5-install-agent" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("ClassicPower") != 0 || len(a.uninstalls) != 0 || a.count("PushAgent") != 0 {
		t.Fatalf("calls %v", a.calls)
	}
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	a.agentFileGone(t)
}

func TestAgentThatDoesNotConnectFailsTheInstallAndComesOffTheServer(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.connectErr = errors.New("nobody dialled")
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-not-connected" || rec.Outcome.FailedStep != "5-install-agent" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if !strings.Contains(err.Error(), "9443") {
		t.Fatalf("the failure does not name the port: %v", err)
	}
	if len(a.uninstalls) != 1 || a.uninstalls[0].power != "on" || a.api.state() != classic.PowerOn || a.aw.stops != 1 {
		t.Fatalf("uninstalls %+v stops %d", a.uninstalls, a.aw.stops)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentLoginRefusedWaitsForTheCustomerToInstallTheFile(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.pushErr = help.Errorf("agent-login-refused", "10.118.0.10:22", "root", guestpush.CustomerInstallLinux)
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if !hasWarningText(rec, guestpush.CustomerInstallLinux) {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	mustBefore(t, a.world, "PushAgent", "WaitAgent")
	if rec.Agent != nil && rec.Agent.Installed {
		t.Fatalf("the tool did not install it: %+v", rec.Agent)
	}
}

func TestAgentPushFailingForAnotherReasonEndsTheMove(t *testing.T) {
	a := newAgentWorld(t)
	a.pushErr = help.Errorf("agent-push-failed", "10.118.0.10:22", "disk full")
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-push-failed" || rec.Outcome.FailedStep != "5-install-agent" || a.count("WaitAgent") != 0 {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	a.agentFileGone(t)
}

func TestAgentFirstCopyFailureLeavesTheSourceRunningAndTakesTheAgentOff(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.failOp[guestlink.OpFirstCopy] = "disk xvda is unreadable"
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-command-failed" || rec.Outcome.FailedStep != "6-agent-first-copy" || !strings.Contains(err.Error(), "disk xvda is unreadable") {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFailed || a.count("ClassicPower") != 0 || a.api.state() != classic.PowerOn {
		t.Fatalf("status %v calls %v", rec.Outcome.Status, a.calls)
	}
	if len(a.uninstalls) != 1 || a.aw.stops != 1 {
		t.Fatalf("uninstalls %+v stops %d", a.uninstalls, a.aw.stops)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentWorkerSilentForTooLongEndsTheCopy(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.statusErr = errors.New("connection reset")
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "worker-silent" || rec.Outcome.FailedStep != "6-agent-first-copy" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestAgentStreamedPassThatFailsIsSkippedWithAWarning(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 3)
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op != guestlink.OpPass {
			return
		}
		a.aw.amu.Lock()
		defer a.aw.amu.Unlock()
		if n == 2 {
			a.aw.failOp[guestlink.OpPass] = "link dropped"
		} else {
			delete(a.aw.failOp, guestlink.OpPass)
		}
		if n == 3 {
			a.request(t, "switchover")
		}
	}
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if !hasWarningText(rec, "link dropped") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestAgentCancelWhileStreamingTakesTheAgentOffAndRemovesWhatItMade(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpPass && n == 2 {
			a.request(t, "cancel")
		}
	}
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "move-cancelled" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if len(a.uninstalls) != 1 || a.uninstalls[0].power != "on" || len(a.cut.stops) != 0 || a.api.state() != classic.PowerOn {
		t.Fatalf("uninstalls %+v", a.uninstalls)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentFinalPassNotConfirmedAbandonsTheSwitchoverAndCarriesOn(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = help.Errorf("agent-switchover-abandoned")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.aw.onCommand = func(cmd guestlink.Command, n int) {
		if cmd.Op == guestlink.OpPass && n == 1 {
			a.request(t, "switchover")
		}
		if cmd.Op == guestlink.OpPass && n == 4 {
			a.request(t, "cancel")
		}
	}
	rec, err := a.runCtx(ctx, agentPlan())
	if help.CodeOf(err) != "move-cancelled" {
		t.Fatalf("err %v", err)
	}
	if len(a.cut.stops) != 1 || a.cut.releases != 1 || rec.ClassicStop != nil || rec.Warm.Switchover != "abandoned" || a.api.state() != classic.PowerOn {
		t.Fatalf("stops %d releases %d classic stop %+v switchover %q", len(a.cut.stops), a.cut.releases, rec.ClassicStop, rec.Warm.Switchover)
	}
	if rec.Outcome.FailedStep == "9-final-pass-requested" {
		t.Fatalf("an abandoned switchover is not a failed step: %+v", rec.Outcome)
	}
	if len(a.uninstalls) != 1 {
		t.Fatalf("uninstalls %+v", a.uninstalls)
	}
}

func TestAgentStopThatFailsFallsBackPutsTheServerBackAndTakesTheAgentOff(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = errors.New("the final pass failed")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "9-final-pass-requested" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	// the thaw and unfence first, then the server is powered on, then the agent comes off the running server
	mustBefore(t, a.world, "CutoverRelease", "ClassicPowerOn")
	mustBefore(t, a.world, "ClassicPowerOn", "UninstallAgent")
	if a.api.state() != classic.PowerOn || len(a.uninstalls) != 1 || a.uninstalls[0].power != "on" {
		t.Fatalf("power %v uninstalls %+v", a.api.state(), a.uninstalls)
	}
	a.agentFileGone(t)
	if a.cut.releases != 1 {
		t.Fatalf("releases %d", a.cut.releases)
	}
}

func TestAgentFailureAfterTheStopFallsBackAndTheAgentComesOffTheServerThatStartsAgain(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.world.fail["StartInPlace"] = errors.New("virt-v2v failed")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "10-convert" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.api.state() != classic.PowerOn || len(a.uninstalls) != 1 || a.uninstalls[0].power != "on" {
		t.Fatalf("power %v uninstalls %+v", a.api.state(), a.uninstalls)
	}
	for _, n := range rec.Notes {
		if strings.Contains(n, "stopped after the final pass") {
			t.Fatalf("the source came back, so nothing is left on it: %v", rec.Notes)
		}
	}
	a.agentFileGone(t)
}

func TestAgentUninstallWaitsForTheServerToBootAgain(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.world.fail["StartInPlace"] = errors.New("virt-v2v failed")
	a.uninstallErrs = []error{errors.New("no answer"), errors.New("no answer"), nil}
	rec, err := a.run(t, agentPlan())
	if err == nil {
		t.Fatal("the conversion was told to fail")
	}
	if len(a.uninstalls) != 3 || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%d uninstalls, status %v", len(a.uninstalls), rec.Outcome.Status)
	}
	if hasWarningText(rec, "could not be removed") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestAgentThatCannotBeRemovedIsAWarningNamingTheCustomersCommand(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.failOp[guestlink.OpFirstCopy] = "boom"
	for i := 0; i < 1000; i++ {
		a.uninstallErrs = append(a.uninstallErrs, help.Errorf("agent-uninstall-failed", "10.118.0.10:22", "no answer", guestpush.CustomerUninstallLinux))
	}
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-command-failed" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if !hasWarningText(rec, guestpush.CustomerUninstallLinux) || len(a.uninstalls) < 2 {
		t.Fatalf("warnings %v after %d tries", rec.Warnings, len(a.uninstalls))
	}
	a.agentFileGone(t)
}

func TestAgentMoveInterruptedIsEndedNotResumedAndTheAgentComesOff(t *testing.T) {
	a := newAgentWorld(t)
	a.world.block["AgentStart:pass"] = make(chan struct{})
	done := make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	go func() {
		defer close(done)
		a.runCtx(ctx, agentPlan())
	}()
	deadline := time.Now().Add(5 * time.Second)
	for a.count("AgentStart:pass") == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// the process dies with the worker and the server as they are: only the record is left
	rec, err := a.st.LoadRecord("c1")
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	if err := a.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	out, err := a.e.Resume(context.Background(), "c1", Options{})
	stop()
	close(a.world.block["AgentStart:pass"])
	<-done
	if help.CodeOf(err) != "agent-move-interrupted" || out.Outcome.Status == store.StatusRunning {
		t.Fatalf("err %v outcome %+v", err, out.Outcome)
	}
	if len(a.uninstalls) < 1 || a.uninstalls[0].power != "on" || a.api.state() != classic.PowerOn || a.uninstalls[0].cfg.HostKey != agentHostKey {
		t.Fatalf("uninstalls %+v power %v", a.uninstalls, a.api.state())
	}
	a.agentFileGone(t)
}

func TestAnAgentRecordUsesTheAgentStepSet(t *testing.T) {
	rec := store.Record{Plan: agentPlan(), Warm: &store.Warm{}}
	if stepSetOf(rec) != agentSteps {
		t.Fatal("an agent record has the agent's steps")
	}
	rec.Plan = clTestPlan()
	rec.Warm = nil
	if stepSetOf(rec) != classicSteps {
		t.Fatal("a cold Classic record keeps the Classic steps")
	}
	rec.Plan = testPlan()
	rec.Warm = &store.Warm{}
	if stepSetOf(rec) != warmSteps {
		t.Fatal("a vSphere warm record keeps the warm steps")
	}
}

// A step's number is its place in the status, so no two steps of one move share one (#478, #482).
func TestTheAgentStepSetNeverRepeatsAStepNumberAndHasNoGap(t *testing.T) {
	for i, step := range agentSteps.order {
		number, _, _ := strings.Cut(step, "-")
		if want := strconv.Itoa(i + 1); number != want {
			t.Errorf("agent step %d is %s", i+1, step)
		}
	}
	if strings.Join(agentSteps.order, " ") != strings.Join(agentSteps14, " ") {
		t.Errorf("agent steps %v", agentSteps.order)
	}
	for step := range agentSteps.fallback {
		if agentSteps.index(step) < 0 {
			t.Errorf("%s falls back but is not a step of the set", step)
		}
	}
	if agentSteps.index(agentSteps.finish) < 0 || agentSteps.index(agentSteps.confirm) < 0 {
		t.Error("the finish and confirm steps are in the set")
	}
}

func TestAgentMovePutsTheReceiverOnTheWorkerBeforeItStartsIt(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.dirty = []uint64{0, 0}
	if _, err := a.run(t, agentPlan()); err != nil {
		t.Fatal(err)
	}
	if a.count("Upload") != 1 || a.index("Upload") > a.index("StartAgentReceiver") {
		t.Fatalf("calls %v", a.calls)
	}
	if a.aw.uploadPath != readerPath || string(a.aw.uploaded) != "\x7fELF the receiver" {
		t.Fatalf("uploaded %q to %q", a.aw.uploaded, a.aw.uploadPath)
	}
}

func TestAgentMoveWithoutTheReceiverBinaryIsRefusedAtStepOne(t *testing.T) {
	a := newAgentWorld(t)
	a.e.d.Reader = nil
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "reader-not-embedded" || rec.Outcome.FailedStep != "1-plan-check" || a.count("CreateWorker") != 0 {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestEveryAgentCommandOfAMoveNamesThePlansDisks(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 2)
	a.aw.dirty = []uint64{0, 0}
	if _, err := a.run(t, agentPlan()); err != nil {
		t.Fatal(err)
	}
	if len(a.aw.commands) < 3 {
		t.Fatalf("commands %+v", a.aw.commands)
	}
	for _, c := range a.aw.commands {
		if c.Op == guestlink.OpRelease {
			continue
		}
		if len(c.Planned) != len(agentPlan().Disks) {
			t.Errorf("the %s command names %d disks", c.Op, len(c.Planned))
		}
	}
}

func TestAgentMoveOpensTheReceiverPortFromTheSourceOnlyBeforeTheAgentIsPushedAndClosesItWhenTheSourceIsStopped(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	p := agentPlan()
	p.Worker.SecurityGroups = []string{"sg-worker", "sg-other"}
	rec, err := a.run(t, p)
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if len(a.vpc.ports) != 1 {
		t.Fatalf("rules %+v", a.vpc.ports)
	}
	r := a.vpc.ports[0]
	if r.group != "sg-worker" || r.port != 9443 || r.from != p.Classic.PrivateIP || r.open {
		t.Fatalf("rule %+v", r)
	}
	for _, order := range [][2]string{{"StartAgentReceiver", "OpenPort"}, {"OpenPort", "PushAgent"}, {"CutoverStop", "StopAgentReceiver"}, {"StopAgentReceiver", "ClosePort"}, {"ClosePort", "StartInPlace"}} {
		mustBefore(t, a.world, order[0], order[1])
	}
	if a.count("ClosePort") != 1 {
		t.Fatalf("the rule was closed %d times: %v", a.count("ClosePort"), a.calls)
	}
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentMoveFallsBackToTheTargetsGroupsForThePortRuleAndThenTheDefaultGroup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target []string
		want   string
	}{{"target groups", []string{"sg-target"}, "sg-target"}, {"default group", nil, "sg-default"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAgentWorld(t)
			a.switchoverAfter(t, 1)
			p := agentPlan()
			p.Target.SecurityGroups, p.Worker.SecurityGroups = tc.target, nil
			if _, err := a.run(t, p); err != nil {
				t.Fatal(err)
			}
			if len(a.vpc.ports) != 1 || a.vpc.ports[0].group != tc.want {
				t.Fatalf("rules %+v", a.vpc.ports)
			}
		})
	}
}

func TestAgentThatDoesNotConnectStillHasThePortRuleClosed(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.connectErr = errors.New("nobody dialled")
	if _, err := a.run(t, agentPlan()); help.CodeOf(err) != "agent-not-connected" {
		t.Fatalf("%v", err)
	}
	if a.vpc.openPorts() != 0 || len(a.vpc.ports) != 1 || a.count("ClosePort") != 1 {
		t.Fatalf("rules %+v calls %v", a.vpc.ports, a.calls)
	}
}

func TestAgentFallBackClosesThePortRule(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = errors.New("the final pass failed")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.vpc.openPorts() != 0 || len(a.vpc.ports) != 1 {
		t.Fatalf("rules %+v", a.vpc.ports)
	}
	for _, left := range a.vpc.leftovers() {
		if strings.HasPrefix(left, "port-rule") {
			t.Fatalf("left behind: %v", left)
		}
	}
}

func TestAgentPortRuleThatWasThereBeforeTheMoveIsNeverRemoved(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.vpc.portBefore = true
	if _, err := a.run(t, agentPlan()); err != nil {
		t.Fatal(err)
	}
	if a.count("ClosePort") != 0 || a.vpc.openPorts() != 1 {
		t.Fatalf("a customer's rule was touched: %+v %v", a.vpc.ports, a.calls)
	}
}

func TestAgentPortRuleThatCannotBeAddedFailsTheInstallAndLeavesNothingBehind(t *testing.T) {
	a := newAgentWorld(t)
	a.world.fail["OpenPort"] = errors.New("the VPC refused the rule")
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-port-rule-failed" || rec.Outcome.FailedStep != "5-install-agent" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("PushAgent") != 0 {
		t.Fatal("the agent was pushed to a worker that cannot be reached")
	}
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentPortRuleThatCannotBeRemovedIsKeptInTheLedgerAndTriedAgainAtTidyUp(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.connectErr = errors.New("nobody dialled")
	a.world.fail["ClosePort"] = errors.New("VPC would not answer")
	if _, err := a.run(t, agentPlan()); help.CodeOf(err) != "agent-not-connected" {
		t.Fatalf("%v", err)
	}
	if a.count("ClosePort") != 2 || a.vpc.openPorts() != 0 {
		t.Fatalf("closes %d, open %d", a.count("ClosePort"), a.vpc.openPorts())
	}
}

func TestAgentMoveNeedsAVPCClientThatCanOpenAPort(t *testing.T) {
	a := newAgentWorld(t)
	a.e.d.VPC = struct{ vpc.Client }{a.vpc}
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-port-rule-unsupported" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestAgentFirstCopyZeroRangesAreKeptWithTheFirstPassAndApartFromTheBytes(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.zeroRanges, a.aw.zeroBytes = 3, uint64(5*gib)
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatal(err)
	}
	first := rec.Passes[0]
	if first.Pass != 1 || first.Bytes != 30*gib || first.ZeroRanges != 3 || first.ZeroBytes != 5*gib {
		t.Fatalf("first pass %+v", first)
	}
}

func TestAgentCompareThatFindsAnUnmarkedWriteWarnsOnceAndKeepsTheCountPerDisk(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 2)
	a.aw.unmarked = 3
	rec, err := a.run(t, agentPlan())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, w := range rec.Warnings {
		if strings.Contains(w, "not trusted for this disk") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d warnings about an unmarked write: %v", n, rec.Warnings)
	}
	if !hasWarningText(rec, "device-0") || !hasWarningText(rec, "3 blocks") {
		t.Fatalf("the warning does not name the disk and the count: %v", rec.Warnings)
	}
	d := rec.Warm.Agent[0]
	if d.Tracker != guestlink.TrackerUntrusted {
		t.Fatalf("disk %+v", d)
	}
}

func TestAgentTrackerThatStaysTrustedIsNotWarnedAbout(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 2)
	rec, err := a.run(t, agentPlan())
	if err != nil || hasWarningText(rec, "not trusted for this disk") {
		t.Fatalf("%v %v", err, rec.Warnings)
	}
}

// After a stop that heard nothing for the whole watchdog limit, a release that cannot be made is not a reason to send the
// engineer to a frozen server: the agent's watchdog has thawed it by now (#658).
func TestAgentReleaseThatFailsAfterASilentStopDoesNotTellTheEngineerToThawByHand(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = help.Errorf("agent-final-pass-silent", "5 minutes", "link busy")
	a.cut.releaseErr = help.Errorf("agent-command-failed", "thaw and unfence the server", "the agent's last command is still running")
	rec, err := a.run(t, agentPlan())
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	var got string
	for _, w := range rec.Warnings {
		if strings.Contains(w, "thaw") {
			got = w
		}
	}
	if got == "" || strings.Contains(got, "thaw it by hand if it does not answer") || !strings.Contains(got, "5 minutes") || !strings.Contains(got, "should already be thawed") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestAgentReleaseThatFailsAfterAStopThatFailedEarlyStillTellsTheEngineerToCheck(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.cut.stopErr = errors.New("the final pass failed")
	a.cut.releaseErr = errors.New("the agent did not answer")
	rec, _ := a.run(t, agentPlan())
	var got string
	for _, w := range rec.Warnings {
		if strings.Contains(w, "thaw") {
			got = w
		}
	}
	if !strings.Contains(got, "thaw it by hand if it does not answer") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}
