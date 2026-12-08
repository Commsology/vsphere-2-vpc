package engine

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func TestTheAgentsFactsAreAskedForAfterItConnectsAndBeforeTheFirstCopy(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.system = &guestlink.SystemFacts{Kernel: "6.8.0"}
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	mustBefore(t, a.world, "WaitAgent", "AgentStart:check")
	mustBefore(t, a.world, "AgentStart:check", "AgentStart:first-copy")
	if n := len(a.aw.checks); n != 1 {
		t.Fatalf("%d checks", n)
	}
}

func TestAHungTaskPanicEndsTheMoveBeforeAnyByteIsCopiedAndTakesTheAgentOff(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.system = &guestlink.SystemFacts{Kernel: "6.8.0", HungTaskPanic: true}
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-freeze-panic" || rec.Outcome.FailedStep != "6-agent-first-copy" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("AgentStart:first-copy") != 0 || a.count("ClassicPower") != 0 || a.api.state() != classic.PowerOn {
		t.Fatalf("calls %v", a.calls)
	}
	if len(a.uninstalls) != 1 || a.aw.stops != 1 {
		t.Fatalf("uninstalls %+v stops %d", a.uninstalls, a.aw.stops)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAFilesystemThatCannotBeFrozenEndsTheMoveUnlessAHookStopsTheApplication(t *testing.T) {
	facts := &guestlink.SystemFacts{Kernel: "6.8.0", Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}}}
	a := newAgentWorld(t)
	a.aw.system = facts
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "agent-unfreezable" || !strings.Contains(err.Error(), "/data (zfs)") || rec.Outcome.FailedStep != "6-agent-first-copy" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	b := newAgentWorld(t)
	b.switchoverAfter(t, 1)
	b.aw.system = facts
	p := agentPlan()
	p.Agent.PreCutoverHook = "/usr/local/bin/stop-db"
	if rec, err := b.run(t, p); err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("with a hook: %v %+v", err, rec.Outcome)
	}
}

func TestNoTrackerIsWarnedOfWithTheAgentsOwnReasonAndTheMoveGoesOn(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	a.aw.system = &guestlink.SystemFacts{Kernel: "3.10.0", NoTracker: "kernel 3.10 is older than 5.14, so changes are found by comparing every block"}
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if !hasWarningText(rec, "kernel 3.10 is older than 5.14") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestAnAgentThatReportsNoFactsDoesNotStopTheMove(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 1)
	if rec, err := a.run(t, agentPlan()); err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
}
