package moves

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// FindSecurityGroup is the fake VPC's answer: every group exists except those named gone-*.
func (f *fakeVPC) FindSecurityGroup(_ context.Context, _, name string) (bool, error) {
	return !strings.HasPrefix(name, "gone-"), nil
}

// The security groups a request names go to the new server and to the worker, for a vSphere plan and a Veeam plan
// (#141). Both lists are separate copies.
func TestProposeWritesTheSecurityGroupsToTheTargetAndTheWorker(t *testing.T) {
	want := []string{"v2v-sg", "ssh-in"}
	req := proposeRequest()
	req.SecurityGroups = want
	got, _, err := newHarness(t).deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Target.SecurityGroups, want) || !reflect.DeepEqual(got.Worker.SecurityGroups, want) {
		t.Fatalf("vSphere plan: target %v worker %v", got.Target.SecurityGroups, got.Worker.SecurityGroups)
	}
	got.Target.SecurityGroups[0] = "changed"
	if got.Worker.SecurityGroups[0] != "v2v-sg" {
		t.Fatal("the worker's list is the target's list, so an edit of one changes the other")
	}

	vreq := veeamRequest()
	vreq.SecurityGroups = want
	vp, _, err := newVeeamHarness(t).deps().Propose(context.Background(), vreq)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(vp.Target.SecurityGroups, want) || !reflect.DeepEqual(vp.Worker.SecurityGroups, want) {
		t.Fatalf("Veeam plan: target %v worker %v", vp.Target.SecurityGroups, vp.Worker.SecurityGroups)
	}
}

// A plan check refuses a security group the VPC does not have, on the target or the worker, like a missing name.
func TestCheckPlanRefusesASecurityGroupTheVPCLacks(t *testing.T) {
	d := newHarness(t).deps()
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	p.Target.SecurityGroups = []string{"ok"}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("an existing group: %v", err)
	}
	for _, edit := range []func(){
		func() { p.Target.SecurityGroups = []string{"ok", "gone-1"} },
		func() { p.Target.SecurityGroups, p.Worker.SecurityGroups = nil, []string{"gone-2"} },
	} {
		edit()
		_, err := d.CheckPlan(context.Background(), p)
		if !strings.Contains(err.Error(), "gone-") || help.CodeOf(err) != "security-group-not-found" {
			t.Fatalf("err %v code %q", err, help.CodeOf(err))
		}
	}
}

// The worker can have its own security groups and duplicate licence charges can be allowed in the request, so the
// plan v2vd saves holds them, for a vSphere plan and a Veeam plan.
func TestProposeTakesTheWorkersGroupsAndDuplicateCharges(t *testing.T) {
	check := func(name string, got planLike, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got.target, []string{"v2v-sg"}) || !reflect.DeepEqual(got.worker, []string{"ssh-in"}) || !got.double {
			t.Fatalf("%s: target %v worker %v double %v", name, got.target, got.worker, got.double)
		}
	}
	req := proposeRequest()
	req.SecurityGroups, req.WorkerSecurityGroups, req.AcceptDoubleCharge = []string{"v2v-sg"}, []string{"ssh-in"}, true
	p, _, err := newHarness(t).deps().Propose(context.Background(), req)
	check("vsphere", planLike{p.Target.SecurityGroups, p.Worker.SecurityGroups, p.Guest.AcceptDoubleCharge}, err)

	vreq := veeamRequest()
	vreq.SecurityGroups, vreq.WorkerSecurityGroups, vreq.AcceptDoubleCharge = []string{"v2v-sg"}, []string{"ssh-in"}, true
	vp, _, err := newVeeamHarness(t).deps().Propose(context.Background(), vreq)
	check("veeam", planLike{vp.Target.SecurityGroups, vp.Worker.SecurityGroups, vp.Guest.AcceptDoubleCharge}, err)

	// a worker group that does not exist is refused by the check, like a target group
	h := newHarness(t)
	req.WorkerSecurityGroups = []string{"gone-x"}
	gp, _, err := h.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.deps().CheckPlan(context.Background(), gp); err == nil || !strings.Contains(err.Error(), "gone-x") {
		t.Fatalf("want a refusal naming gone-x: %v", err)
	}
}

type planLike struct {
	target, worker []string
	double         bool
}
