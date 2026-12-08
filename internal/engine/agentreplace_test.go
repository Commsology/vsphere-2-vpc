package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// loseWorker is the loss of the worker while the n-th streamed pass runs: the server is gone from VPC and answers nothing. The
// new worker's receiver starts, and then answers.
func (a *agentWorld) loseWorker(t *testing.T, n int) {
	t.Helper()
	a.switchoverAfter(t, n+2)
	prev := a.aw.onCommand
	a.aw.onCommand = func(cmd guestlink.Command, k int) {
		prev(cmd, k)
		if cmd.Op == guestlink.OpPass && k == n {
			a.vpc.mu.Lock()
			var id string
			for i, in := range a.vpc.insts {
				if in.kind == "worker" {
					id = i
				}
			}
			a.vpc.mu.Unlock()
			if err := a.vpc.DeleteInstance(context.Background(), id); err != nil {
				t.Error(err)
			}
			a.aw.amu.Lock()
			a.aw.statusErr = errors.New("connection reset")
			a.aw.amu.Unlock()
		}
	}
	a.aw.onReceiver = func(job AgentReceiver) {
		if job.Rehash {
			a.aw.amu.Lock()
			a.aw.statusErr = nil
			a.aw.amu.Unlock()
		}
	}
}

func TestAgentWorkerLostIsReplacedAndTheNewReceiverRebuildsItsHashesFromTheVolumes(t *testing.T) {
	a := newAgentWorld(t)
	a.loseWorker(t, 1)
	rec, err := a.run(t, agentPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, a.calls)
	}
	if a.count("CreateWorker") != 2 {
		t.Fatalf("workers made: %d", a.count("CreateWorker"))
	}
	if len(a.aw.jobs) != 2 || a.aw.jobs[0].Rehash || !a.aw.jobs[1].Rehash {
		t.Fatalf("receivers %+v", a.aw.jobs)
	}
	for i, d := range a.aw.jobs[1].Disks {
		if d.Size == 0 || d.Size != uint64(agentPlan().Disks[i].SizeBytes) {
			t.Fatalf("the rehash is not told the size of disk %d: %+v", i, a.aw.jobs[1].Disks)
		}
	}
	// the volumes are the first worker's: they are attached to the new one, and none was made again
	if a.count("AttachVolume") != 2*len(agentPlan().Disks) {
		t.Fatalf("attachments %d", a.count("AttachVolume"))
	}
	// what the lost worker was doing is not known, so the new pair starts with a compare, and the stream goes on
	ops := opNames(a.aw.ops())
	if !strings.HasPrefix(ops, "first-copy pass compare") || !strings.Contains(ops, "pass compare pass") {
		t.Fatalf("agent commands %q", ops)
	}
	if len(a.pushes) != 2 || bytes.Equal(a.pushes[0].file, a.pushes[1].file) || a.pushes[1].cfg.HostKey != agentHostKey {
		t.Fatalf("pushes %d, second login's pinned key %q", len(a.pushes), a.pushes[len(a.pushes)-1].cfg.HostKey)
	}
	if len(a.aw.allowed) != 2 {
		t.Fatalf("agents allowed %v", a.aw.allowed)
	}
	found := false
	for _, w := range rec.Warnings {
		found = found || strings.Contains(w, "replaced")
	}
	if !found {
		t.Fatalf("no warning says the worker was replaced: %v", rec.Warnings)
	}
	a.agentFileGone(t)
	if left := a.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAgentWorkerThatIsSilentButStillRunningIsNotReplaced(t *testing.T) {
	a := newAgentWorld(t)
	a.aw.statusErr = errors.New("connection reset")
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "worker-silent" || rec.Outcome.FailedStep != "6-agent-first-copy" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("CreateWorker") != 1 {
		t.Fatalf("a worker that VPC says is running was replaced: %d made", a.count("CreateWorker"))
	}
}

func TestAgentWorkerLostAgainAndAgainEndsTheMoveAfterTwoReplacements(t *testing.T) {
	a := newAgentWorld(t)
	a.switchoverAfter(t, 99)
	lose := func() {
		a.vpc.mu.Lock()
		var id string
		for i, in := range a.vpc.insts {
			if in.kind == "worker" {
				id = i
			}
		}
		a.vpc.mu.Unlock()
		_ = a.vpc.DeleteInstance(context.Background(), id)
		a.aw.amu.Lock()
		a.aw.statusErr = errors.New("connection reset")
		a.aw.amu.Unlock()
	}
	a.aw.onCommand = func(cmd guestlink.Command, k int) {
		if cmd.Op == guestlink.OpPass || cmd.Op == guestlink.OpCompare {
			lose() // every command after the first copy loses its worker
		}
	}
	rec, err := a.run(t, agentPlan())
	if help.CodeOf(err) != "worker-silent" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if a.count("CreateWorker") != 3 {
		t.Fatalf("workers made: %d, want the first and two replacements", a.count("CreateWorker"))
	}
}
