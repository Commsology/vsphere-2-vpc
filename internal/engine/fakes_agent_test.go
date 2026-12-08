package engine

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// fakeAgentWorker is the fake worker that can also receive an agent's copy. A command runs for runningPolls polls and then
// ends with what script says.
type fakeAgentWorker struct {
	*fakeWorker
	clock *fakeClock

	amu          sync.Mutex
	jobs         []AgentReceiver
	allowed      []string
	commands     []guestlink.Command
	commandAt    []time.Time
	stops        int
	connectErr   error
	startErr     map[guestlink.Op]error
	statusErr    error
	runningPolls int
	polls        int
	pending      *agentOutcome
	passes       int
	// dirty is what the tracker holds after the n-th pass that is not the first copy, counting from 1; a pass past the
	// list leaves dirtyRest
	dirty     []uint64
	dirtyRest uint64
	tracker   string
	// took is how long each pass or compare takes; zero means 10 s
	took time.Duration
	// onCommand runs when a command starts, with its number among the commands of its kind
	onCommand func(cmd guestlink.Command, n int)
	// zeroRanges is how many zero ranges, and zeroBytes how many bytes, the first copy reports for each disk
	zeroRanges, zeroBytes uint64
	// unmarked is how many blocks the compare reports as differing without the tracker having marked them: the first disk is
	// then untrusted, in that report and every later one
	unmarked  uint64
	untrusted bool
	// failOp makes every command of that kind end with that error text
	failOp map[guestlink.Op]string
	// cleared is what a stop says it zeroed after each disk
	cleared []uint64
	// system is what a check command reports; nil reports nothing, as an older agent does
	system *guestlink.SystemFacts
	// checks are the check commands, kept apart from commands so that the sequence of copy commands reads as before
	checks []guestlink.Command
	// onReceiver runs when a receiver is started, with the job
	onReceiver func(job AgentReceiver)
}

type agentOutcome struct {
	report guestlink.Report
	err    string
}

func (f *fakeAgentWorker) DialThrough(ctx context.Context, addr string) (net.Conn, error) {
	return nil, errors.New("the fake does not dial")
}

func (f *fakeAgentWorker) StartAgentReceiver(ctx context.Context, job AgentReceiver) (string, error) {
	if err := f.w.log("StartAgentReceiver"); err != nil {
		return "", err
	}
	f.amu.Lock()
	f.jobs = append(f.jobs, job)
	hook := f.onReceiver
	f.amu.Unlock()
	if hook != nil {
		hook(job)
	}
	return "WORKER-FINGERPRINT", nil
}

func (f *fakeAgentWorker) AllowAgent(ctx context.Context, fingerprint string) error {
	f.amu.Lock()
	f.allowed = append(f.allowed, fingerprint)
	f.amu.Unlock()
	return f.w.log("AllowAgent")
}

func (f *fakeAgentWorker) WaitAgent(ctx context.Context, wait time.Duration) error {
	if err := f.w.log("WaitAgent"); err != nil {
		return err
	}
	return f.connectErr
}

func (f *fakeAgentWorker) StopAgentReceiver(ctx context.Context) ([]uint64, error) {
	f.amu.Lock()
	f.stops++
	cleared := f.cleared
	f.amu.Unlock()
	return cleared, f.w.log("StopAgentReceiver")
}

func (f *fakeAgentWorker) AgentStart(ctx context.Context, cmd guestlink.Command) error {
	if err := f.w.log("AgentStart:" + string(cmd.Op)); err != nil {
		return err
	}
	f.amu.Lock()
	if err := f.startErr[cmd.Op]; err != nil {
		f.amu.Unlock()
		return err
	}
	if cmd.Op == guestlink.OpCheck {
		f.checks = append(f.checks, cmd)
		f.polls = 0
		f.pending = &agentOutcome{report: guestlink.Report{System: f.system}}
		f.amu.Unlock()
		return nil
	}
	f.commands = append(f.commands, cmd)
	f.commandAt = append(f.commandAt, f.clock.Now())
	n := 0
	for _, c := range f.commands {
		if c.Op == cmd.Op {
			n++
		}
	}
	hook := f.onCommand
	f.polls = 0
	f.pending = f.outcome(cmd)
	f.amu.Unlock()
	if hook != nil {
		hook(cmd, n)
	}
	return nil
}

// outcome is what the command reports. The caller holds amu.
func (f *fakeAgentWorker) outcome(cmd guestlink.Command) *agentOutcome {
	if text := f.failOp[cmd.Op]; text != "" {
		return &agentOutcome{err: text}
	}
	tracker := f.tracker
	if tracker == "" {
		tracker = guestlink.TrackerTracking
	}
	switch cmd.Op {
	case guestlink.OpFirstCopy:
		rep := guestlink.Report{Pass: 1, Took: 100 * time.Second}
		for i, size := range cmd.Planned {
			rep.Bytes += size
			rep.Disks = append(rep.Disks, guestlink.DiskReport{Disk: i, BytesCopied: size, Rate: float64(size) / 100, Pass: 1, Tracker: tracker,
				LastConfirmed: f.clock.Now(), ZeroRanges: f.zeroRanges, ZeroBytes: f.zeroBytes})
		}
		f.passes = 1
		return &agentOutcome{report: rep}
	}
	rep := guestlink.Report{Bytes: 100 * 1000 * 1000, Took: 10 * time.Second}
	if f.took > 0 {
		rep.Took = f.took
	}
	if cmd.Op == guestlink.OpPass {
		f.passes++
	}
	rep.Pass = f.passes
	dirty := f.dirtyRest
	if n := f.passes - 1; n >= 1 && n <= len(f.dirty) {
		dirty = f.dirty[n-1]
	}
	d := guestlink.DiskReport{Disk: 0, BytesCopied: rep.Bytes, Sent: rep.Bytes, BytesDirty: dirty, Rate: 10 * 1000 * 1000, Pass: f.passes, Tracker: tracker, LostEvents: 1,
		LastConfirmed: f.clock.Now()}
	if cmd.Op == guestlink.OpCompare && f.unmarked > 0 {
		f.untrusted = true
		d.Unmarked, d.FirstUnmarked = f.unmarked, 7
	}
	if f.untrusted {
		d.Tracker = guestlink.TrackerUntrusted
	}
	rep.Disks = []guestlink.DiskReport{d}
	return &agentOutcome{report: rep}
}

func (f *fakeAgentWorker) AgentStatus(ctx context.Context) (AgentStatus, error) {
	if err := f.w.log("AgentStatus"); err != nil {
		return AgentStatus{}, err
	}
	f.amu.Lock()
	defer f.amu.Unlock()
	if f.statusErr != nil {
		return AgentStatus{}, f.statusErr
	}
	if f.pending == nil {
		return AgentStatus{}, errors.New("no command was started")
	}
	f.polls++
	if f.polls <= f.runningPolls {
		return AgentStatus{Running: true, Report: f.pending.report}, nil
	}
	return AgentStatus{Error: f.pending.err, Report: f.pending.report}, nil
}

func (f *fakeAgentWorker) ops() []guestlink.Op {
	f.amu.Lock()
	defer f.amu.Unlock()
	var out []guestlink.Op
	for _, c := range f.commands {
		out = append(out, c.Op)
	}
	return out
}

// fakeCutover stands in for the stop of the source: Stop returns nil as the real one does once the agent has reported the
// final pass confirmed, and the engine then powers the server off through Classic. It fails or abandons as told.
type fakeCutover struct {
	c        *classicWorld
	cmu      sync.Mutex
	stops    []plan.Plan
	releases int
	stopErr  error
	// releaseErr is what Release returns
	releaseErr error
	// halts makes the guest's own power off show in Classic's state, as it does once the agent has powered the server off
	halts bool
	// stopDeadline and releaseDeadline are the deadlines of the contexts the calls were given
	stopDeadline, releaseDeadline time.Time
}

func (f *fakeCutover) Stop(ctx context.Context, link AgentControl, p plan.Plan) error {
	f.cmu.Lock()
	f.stops = append(f.stops, p)
	f.stopDeadline, _ = ctx.Deadline()
	err := f.stopErr
	f.cmu.Unlock()
	if lerr := f.c.log("CutoverStop"); lerr != nil {
		return lerr
	}
	if f.halts && err == nil {
		f.c.api.mu.Lock()
		f.c.api.halted = true
		f.c.api.mu.Unlock()
	}
	return err
}

func (f *fakeCutover) Release(ctx context.Context, link AgentControl) error {
	f.cmu.Lock()
	f.releases++
	f.releaseDeadline, _ = ctx.Deadline()
	f.cmu.Unlock()
	if err := f.c.log("CutoverRelease"); err != nil {
		return err
	}
	return f.releaseErr
}

// pushed is one call of the push the engine made to a server.
type pushed struct {
	cfg      guestpush.SSHConfig
	password string
	file     []byte
}

// uninstalled is one call of the uninstall, with the power state Classic reported at that moment.
type uninstalled struct {
	cfg      guestpush.SSHConfig
	password string
	power    string
}
