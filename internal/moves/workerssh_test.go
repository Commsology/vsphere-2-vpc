package moves

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// sshVPC is the fake VPC that can also read security group rules: SSHAdmitted answers admit (or err) and remembers
// what it was asked.
type sshVPC struct {
	*fakeVPC
	admit  vpc.Admit
	err    error
	groups []string
	ip     string
	asked  int
}

func (s *sshVPC) SSHAdmitted(_ context.Context, _ string, groups []string, ip string) (vpc.Admit, error) {
	s.asked++
	s.groups, s.ip = groups, ip
	return s.admit, s.err
}

func sshDeps(t *testing.T, s *sshVPC, controlAddr string) Deps {
	t.Helper()
	h := newHarness(t)
	s.fakeVPC = h.vpc
	d := h.deps()
	d.NewVPC = func(string, string) (VPC, error) { return s, nil }
	d.ControlAddr = func(cidr string) string {
		if cidr != "10.1.0.0/24" {
			t.Errorf("the control address was asked toward %q", cidr)
		}
		return controlAddr
	}
	return d
}

func TestProposeRefusesAWorkerGroupThatDoesNotAdmitSSHFromTheControlAddress(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitNo}
	req := proposeRequest()
	req.SecurityGroups = []string{"v2v-app"}
	_, _, err := sshDeps(t, s, "10.1.0.4").Propose(context.Background(), req)
	var r help.Refusals
	if !errors.As(err, &r) || len(r) != 1 || r[0].Code != "worker-ssh-refused" {
		t.Fatalf("err %v", err)
	}
	for _, want := range []string{"v2v-app", "tcp", "22", "10.1.0.4"} {
		if !strings.Contains(r[0].Message, want) {
			t.Errorf("the message %q lacks %q", r[0].Message, want)
		}
	}
	if len(s.groups) != 1 || s.groups[0] != "v2v-app" || s.ip != "10.1.0.4" {
		t.Fatalf("asked for %v from %q", s.groups, s.ip)
	}
}

func TestProposeRefusesTheDefaultGroupWhenNoGroupIsNamedAndItDoesNotAdmitSSH(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitNo}
	_, _, err := sshDeps(t, s, "").Propose(context.Background(), proposeRequest())
	var r help.Refusals
	if !errors.As(err, &r) || len(r) != 1 || r[0].Code != "worker-ssh-refused" {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(r[0].Message, "default security group") || !strings.Contains(r[0].Message, "the control VSI") {
		t.Fatalf("the message %q must name the default group and say the control VSI when its address is not known", r[0].Message)
	}
	if len(s.groups) != 0 {
		t.Fatalf("no groups named, asked for %v", s.groups)
	}
}

func TestProposeWarnsWhenTheRulesCannotSettleWhetherSSHGetsIn(t *testing.T) {
	for name, s := range map[string]*sshVPC{
		"a rule names another group": {admit: vpc.AdmitUnknown},
		"the rules cannot be read":   {err: errors.New("boom")},
	} {
		req := proposeRequest()
		req.SecurityGroups = []string{"v2v-app"}
		_, w, err := sshDeps(t, s, "10.1.0.4").Propose(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got *help.Message
		for i := range w {
			if w[i].Code == "worker-ssh-unconfirmed" {
				got = &w[i]
			}
		}
		if got == nil || !strings.Contains(got.Message, "tcp") || !strings.Contains(got.Message, "10.1.0.4") {
			t.Fatalf("%s: warnings %v", name, w)
		}
	}
}

func TestProposeSaysNothingWhenTheGroupsAdmitSSH(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitYes}
	req := proposeRequest()
	req.SecurityGroups = []string{"v2v-ssh"}
	_, w, err := sshDeps(t, s, "10.1.0.4").Propose(context.Background(), req)
	if err != nil || hasWarning(w, "worker-ssh-unconfirmed") {
		t.Fatalf("%v %v", w, err)
	}
}

func TestProposeChecksTheWorkersOwnGroupsNotTheNewServers(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitYes}
	req := proposeRequest()
	req.SecurityGroups, req.WorkerSecurityGroups = []string{"app"}, []string{"worker-ssh"}
	if _, _, err := sshDeps(t, s, "10.1.0.4").Propose(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(s.groups) != 1 || s.groups[0] != "worker-ssh" {
		t.Fatalf("asked for %v", s.groups)
	}
}

func TestCheckPlanRunsTheSameWorkerSSHCheck(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitNo}
	d := sshDeps(t, s, "10.1.0.4")
	p, _, err := newHarness(t).deps().Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	p.Worker.SecurityGroups = []string{"v2v-app"}
	_, err = d.CheckPlan(context.Background(), p)
	var r help.Refusals
	if !errors.As(err, &r) || r[0].Code != "worker-ssh-refused" {
		t.Fatalf("err %v", err)
	}
}

func TestAVPCThatCannotReadRulesIsNotChecked(t *testing.T) {
	h := newHarness(t)
	_, w, err := h.deps().Propose(context.Background(), proposeRequest())
	if err != nil || hasWarning(w, "worker-ssh-unconfirmed") {
		t.Fatalf("%v %v", w, err)
	}
	var _ plan.Plan
}

// With a subnet of their own for workers, the control address is the one toward that subnet's range, because that is
// where the worker answers SSH from.
func TestProposeChecksSSHTowardTheWorkerSubnetWhenTheInstallSetsOne(t *testing.T) {
	s := &sshVPC{admit: vpc.AdmitYes}
	d := sshDeps(t, s, "10.1.0.4")
	d.Getenv = func(k string) string {
		if k == WorkerSubnetSetting {
			return " v2v-workers "
		}
		return testEnv[k]
	}
	if _, _, err := d.Propose(context.Background(), proposeRequest()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.addressesOf, "v2v-workers") {
		t.Fatalf("the range of the worker subnet was never read: %v", s.addressesOf)
	}
}

func TestTheRealEnginesReadTheWorkerSubnetFromTheEnvironment(t *testing.T) {
	t.Setenv(WorkerSubnetSetting, " v2v-workers ")
	if got := workerSubnet(); got != "v2v-workers" {
		t.Fatalf("worker subnet %q", got)
	}
	t.Setenv(WorkerSubnetSetting, "")
	if got := workerSubnet(); got != "" {
		t.Fatalf("worker subnet %q", got)
	}
}
