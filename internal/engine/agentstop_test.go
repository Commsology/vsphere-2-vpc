package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// scriptedControl is an agent whose answers to a command are a list: each look at the status gets the next one, and the last
// repeats.
type scriptedControl struct {
	mu       sync.Mutex
	started  []guestlink.Command
	startErr error
	script   []statusStep
	looks    int
}

type statusStep struct {
	st  AgentStatus
	err error
}

func (c *scriptedControl) AgentStart(ctx context.Context, cmd guestlink.Command) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = append(c.started, cmd)
	c.looks = 0
	return c.startErr
}

func (c *scriptedControl) AgentStatus(ctx context.Context) (AgentStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := min(c.looks, len(c.script)-1)
	c.looks++
	return c.script[i].st, c.script[i].err
}

func running() statusStep { return statusStep{st: AgentStatus{Running: true}} }

func confirmed() statusStep {
	return statusStep{st: AgentStatus{Running: true, Report: guestlink.Report{Final: true, Pass: 4, Bytes: 10}}}
}

func stopper() (AgentStopper, *fakeClock) {
	clk := newClock()
	return AgentStopper{Now: clk.Now, After: clk.After, Poll: time.Second}, clk
}

func TestAgentStopperSendsTheStopCommandWithThePlansDefaultSettings(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{confirmed()}}
	if err := s.Stop(context.Background(), c, plan.Plan{}); err != nil {
		t.Fatal(err)
	}
	if len(c.started) != 1 || c.started[0].Op != guestlink.OpStop {
		t.Fatalf("started %+v", c.started)
	}
	st := c.started[0].Stop
	if st == nil || !st.Fence || !st.Quiesce || st.Hook != "" || st.WatchdogSeconds != 300 {
		t.Fatalf("settings %+v", st)
	}
}

func TestAgentStopperSendsTheFenceQuiesceHookAndWatchdogOfThePlan(t *testing.T) {
	s, _ := stopper()
	off := false
	p := plan.Plan{Agent: &plan.AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 10, WatchdogMinutes: 2, Fence: &off, Quiesce: &off, PreCutoverHook: "/opt/stop-db"}}
	c := &scriptedControl{script: []statusStep{confirmed()}}
	if err := s.Stop(context.Background(), c, p); err != nil {
		t.Fatal(err)
	}
	st := c.started[0].Stop
	if st.Fence || st.Quiesce || st.Hook != "/opt/stop-db" || st.WatchdogSeconds != 120 {
		t.Fatalf("settings %+v", st)
	}
}

func TestAgentStopperReturnsNilAsSoonAsTheAgentReportsTheFinalPassConfirmed(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{running(), running(), confirmed()}}
	if err := s.Stop(context.Background(), c, plan.Plan{}); err != nil {
		t.Fatal(err)
	}
	if c.looks != 3 {
		t.Fatalf("looks %d", c.looks)
	}
}

func TestAgentStopperKeepsLookingThroughAnswersThatFailWhileTheAgentRuns(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{err: errors.New("link busy")}, running(), confirmed()}}
	if err := s.Stop(context.Background(), c, plan.Plan{}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentStopperReturnsTheAbandonedCodeWhenTheAgentSaysItThawedAndUnfenced(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{running(), {st: AgentStatus{Report: guestlink.Report{Abandoned: true, Error: "the worker did not confirm the final pass in time"}}}}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	if help.CodeOf(err) != "agent-switchover-abandoned" {
		t.Fatalf("err %v", err)
	}
}

func TestAgentStopperReturnsAnAbandonedCodeWhenTheServerCouldNotBeMadeReady(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{st: AgentStatus{Report: guestlink.Report{Abandoned: true, Error: "the server could not be made ready for the final pass: hook /x: exit status 3"}}}}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	if help.CodeOf(err) != "agent-switchover-not-ready" || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("err %v", err)
	}
}

func TestAgentStopperDoesNotAbandonOnSilenceBecauseTheAgentMayHavePoweredOff(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{err: errors.New("no agent")}}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	if err == nil || strings.HasPrefix(help.CodeOf(err), "agent-switchover") {
		t.Fatalf("a silent agent might have confirmed and powered off; the move must fall back, not carry on: %v", err)
	}
}

func TestAgentStopperWaitsForTheWatchdogAndAGraceBeforeGivingUpOnSilence(t *testing.T) {
	s, clk := stopper()
	start := clk.Now()
	c := &scriptedControl{script: []statusStep{running()}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	waited := clk.Now().Sub(start)
	if err == nil || waited < 5*time.Minute || waited > 7*time.Minute {
		t.Fatalf("waited %v, err %v", waited, err)
	}
}

func TestAgentStopperReturnsAPlainErrorWhenTheAgentEndsWithoutConfirming(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{st: AgentStatus{Error: "power-off failed"}}}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	if err == nil || help.CodeOf(err) != "agent-command-failed" || !strings.Contains(err.Error(), "power-off failed") {
		t.Fatalf("err %v", err)
	}
	c = &scriptedControl{script: []statusStep{{}}}
	if err := s.Stop(context.Background(), c, plan.Plan{}); err == nil {
		t.Fatal("an agent that ended without confirming is not a stop")
	}
}

func TestAgentStopperReturnsAPlainErrorWhenTheStopCannotBeStarted(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{startErr: errors.New("agent not connected"), script: []statusStep{running()}}
	if err := s.Stop(context.Background(), c, plan.Plan{}); help.CodeOf(err) != "agent-command-failed" {
		t.Fatalf("err %v", err)
	}
}

func TestAgentStopperEndsWhenTheContextEnds(t *testing.T) {
	s, _ := stopper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &scriptedControl{script: []statusStep{running()}}
	if err := s.Stop(ctx, c, plan.Plan{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestAgentStopperReleaseSendsReleaseAndWaitsForTheAgentToAnswer(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{running(), {}}}
	if err := s.Release(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(c.started) != 1 || c.started[0].Op != guestlink.OpRelease || c.looks != 2 {
		t.Fatalf("started %+v looks %d", c.started, c.looks)
	}
}

func TestAgentStopperReleaseReportsAThawThatFailed(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{st: AgentStatus{Error: "thaw /var: EBUSY"}}}}
	err := s.Release(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "EBUSY") {
		t.Fatalf("err %v", err)
	}
}

func TestAgentStopperReleaseGivesUpWhenTheAgentNeverAnswers(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{{err: errors.New("no agent")}}}
	if err := s.Release(context.Background(), c); err == nil {
		t.Fatal("expected an error")
	}
}

func TestAgentStopperNamesThePlansDisksSoAnAgentThatRestartedCanFindThem(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{confirmed()}}
	p := plan.Plan{Disks: []plan.Disk{{Name: "boot", SizeBytes: 30 << 30}, {Name: "data", SizeBytes: 5 << 30}}}
	if err := s.Stop(context.Background(), c, p); err != nil {
		t.Fatal(err)
	}
	if got := c.started[0].Planned; len(got) != 2 || got[0] != 30<<30 || got[1] != 5<<30 {
		t.Fatalf("planned %v", got)
	}
}

// A stop that waited out the watchdog heard nothing, which is not the same as the agent saying it left the server frozen: the
// agent thaws and unfences the server itself at the limit (#658).
func TestAgentStopperSilenceNamesTheWatchdogAndDoesNotSayTheServerMayStillBeFrozen(t *testing.T) {
	s, _ := stopper()
	c := &scriptedControl{script: []statusStep{running()}}
	err := s.Stop(context.Background(), c, plan.Plan{})
	if help.CodeOf(err) != "agent-final-pass-silent" {
		t.Fatalf("code %q: %v", help.CodeOf(err), err)
	}
	for _, bad := range []string{"neither confirmed", "nor said it had thawed"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("%q in %q", bad, err.Error())
		}
	}
	if !strings.Contains(err.Error(), "5 minutes") {
		t.Errorf("the limit is not in %q", err.Error())
	}
}
