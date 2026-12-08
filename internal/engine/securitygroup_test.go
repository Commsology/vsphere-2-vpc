package engine

import (
	"context"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// FindSecurityGroup is the fake's answer for a security group of the plan's VPC: found unless it is listed in
// missingSG.
func (f *fakeVPC) FindSecurityGroup(_ context.Context, _, name string) (bool, error) {
	if err := f.w.log("FindSecurityGroup:" + name); err != nil {
		return false, err
	}
	return !f.missingSG[name], nil
}

var _ vpc.Client = (*fakeVPC)(nil)

// A security group the plan names, on the target or on the worker, that the VPC does not have stops the move in step
// 1, before the worker is built, as a missing image does.
func TestASecurityGroupTheVPCLacksStopsTheMoveInStepOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target []string
		worker []string
	}{{"target", []string{"sg-gone"}, nil}, {"worker", nil, []string{"sg-ok", "sg-gone"}}} {
		t.Run(tc.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.missingSG = map[string]bool{"sg-gone": true}
			p := testPlan()
			p.Target.SecurityGroups, p.Worker.SecurityGroups = tc.target, tc.worker
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || rec.Outcome.FailedStep != stepPlan || help.CodeOf(err) != "security-group-not-found" {
				t.Fatalf("err %v code %q step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
			}
		})
	}
}

func TestSecurityGroupsTheVPCHasLetTheMoveRun(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.SecurityGroups, p.Worker.SecurityGroups = []string{"sg-ok"}, []string{"sg-ok"}
	moveOK(t, w, e, p)
	if w.count("FindSecurityGroup:sg-ok") == 0 {
		t.Fatal("the security groups were not checked")
	}
}
