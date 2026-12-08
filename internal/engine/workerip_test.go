package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// planAt is a plan that keeps the address ip in the subnet sn of the test VPC.
func planAt(sn, ip string) plan.Plan {
	p := testPlan()
	p.Target.Subnet, p.Target.IP = sn, ip
	return p
}

// a /28 has the usable addresses .4 to .14: .0 to .3 and .15 are VPC's own.
func smallSubnet(w *world) {
	w.vpc.subnet = vpc.SubnetAddresses{Name: "sn", CIDR: "10.0.0.0/28"}
}

// A worker is a short-lived server. If it drew its address from the subnet's pool it could take the address that
// another move keeps, and that move would then be refused for as long as the conversion ran (#320).
func TestTheWorkerNeverTakesAnAddressThatAPlanABatchEntryOrARunningMoveNames(t *testing.T) {
	w, e := newWorld(t)
	smallSubnet(w)
	now := time.Now()
	// .14 is the first free address from the top, and a saved plan names it
	if err := w.st.SavePlan(store.SavedPlan{ID: "pl1", Created: now, Plan: planAt("sn", "10.0.0.14")}); err != nil {
		t.Fatal(err)
	}
	// .13 is named by a batch entry that has not started
	if err := w.st.SaveBatch(store.SavedBatch{ID: "b1", Created: now, Entries: []store.BatchEntry{
		{Index: 0, State: store.BatchWaiting, Plan: planAt("sn", "10.0.0.13")},
	}}); err != nil {
		t.Fatal(err)
	}
	// .12 is kept by a move that is running
	if err := w.st.SaveRecord(store.Record{ID: "other", Plan: planAt("sn", "10.0.0.12"), Outcome: store.Outcome{Status: store.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
	// the move's own address is named too
	moveOK(t, w, e, planAt("sn", "10.0.0.11"))
	if got := w.vpc.workerIP; got != "10.0.0.10" {
		t.Fatalf("the worker took %s; .14, .13, .12 and .11 are named by other work", got)
	}
	if w.vpc.workerSpec.Placement.ReservedIPID == "" {
		t.Fatal("the worker must bind an address reserved for it, not take an automatic one")
	}
	mustBefore(t, w, "ReserveIP", "CreateWorker")
}

func TestAWorkerAddressIsTakenFromTheTopOfTheRangeAndSkipsWhatVPCHolds(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.subnet = vpc.SubnetAddresses{Name: "sn", CIDR: "10.0.0.0/28",
		Reserved: []vpc.ReservedIP{{Address: "10.0.0.14", Name: "someone", Holder: "virtual server x"}}}
	moveOK(t, w, e, testPlan())
	if got := w.vpc.workerIP; got != "10.0.0.13" {
		t.Fatalf("worker address %s, want .13: .14 is held, .15 is VPC's own", got)
	}
}

// Work that is finished no longer needs its address, so it must not shrink the pool for ever.
func TestAnAddressOfFinishedWorkDoesNotBlockTheWorker(t *testing.T) {
	w, e := newWorld(t)
	smallSubnet(w)
	now := time.Now()
	_ = w.st.SaveRecord(store.Record{ID: "done", Plan: planAt("sn", "10.0.0.14"), Outcome: store.Outcome{Status: store.StatusSucceeded}})
	_ = w.st.SaveBatch(store.SavedBatch{ID: "b1", Created: now, Entries: []store.BatchEntry{
		{Index: 0, State: store.BatchFailed, Plan: planAt("sn", "10.0.0.13")},
		{Index: 1, State: store.BatchCancelled, Plan: planAt("sn", "10.0.0.12")},
		{Index: 2, State: store.BatchStarted, MoveID: "done", Plan: planAt("sn", "10.0.0.14")},
	}})
	moveOK(t, w, e, testPlan())
	if got := w.vpc.workerIP; got != "10.0.0.14" {
		t.Fatalf("worker address %s, want .14", got)
	}
}

func TestAStartedBatchEntryWhoseMoveIsStillRunningKeepsItsAddress(t *testing.T) {
	w, e := newWorld(t)
	smallSubnet(w)
	_ = w.st.SaveRecord(store.Record{ID: "m1", Plan: planAt("sn", "10.0.0.14"), Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = w.st.SaveBatch(store.SavedBatch{ID: "b1", Created: time.Now(), Entries: []store.BatchEntry{
		{Index: 0, State: store.BatchStarted, MoveID: "m1", Plan: planAt("sn", "10.0.0.14")},
	}})
	moveOK(t, w, e, testPlan())
	if got := w.vpc.workerIP; got != "10.0.0.13" {
		t.Fatalf("worker address %s, want .13", got)
	}
}

func TestTheWorkersAddressIsReleasedWithTheWorker(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if got := w.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("reserved IPs left behind: %v", got)
	}
}

func TestAMoveWhoseWorkerFindsNoFreeAddressFailsBeforeCreatingTheWorker(t *testing.T) {
	w, e := newWorld(t)
	smallSubnet(w)
	for i := 4; i <= 14; i++ {
		_ = w.st.SavePlan(store.SavedPlan{ID: fmt.Sprintf("p%d", i), Created: time.Now(), Plan: planAt("sn", fmt.Sprintf("10.0.0.%d", i))})
	}
	rec, _ := e.Move(context.Background(), testPlan(), Options{})
	if rec.Outcome.Status != store.StatusFailed || w.count("CreateWorker") != 0 {
		t.Fatalf("outcome %+v, calls %v", rec.Outcome, w.calls)
	}
	if !strings.Contains(rec.Outcome.Error, "no free address") {
		t.Fatalf("error %q", rec.Outcome.Error)
	}
}

// An install can give workers a subnet of their own, so that they cannot touch the address pool of the subnets the
// moved servers keep their addresses in. The address of the worker is still chosen and reserved there.
func TestWorkersGoToTheWorkersSubnetWhenTheInstallSetsOne(t *testing.T) {
	w, e := newWorld(t)
	e.d.WorkerSubnet = "wsn"
	moveOK(t, w, e, planAt("sn", "10.0.0.20"))
	if got := w.vpc.workerSpec.Placement.Subnet; got != "wsn" {
		t.Fatalf("the worker went to subnet %q", got)
	}
	if got := w.vpc.targetSpec.Placement.Subnet; got != "sn" {
		t.Fatalf("the new server went to subnet %q", got)
	}
	if w.index("SubnetAddresses:wsn") < 0 {
		t.Fatalf("the worker's address is chosen in its own subnet: %v", w.calls)
	}
	if got := w.vpc.reservedIPs(); len(got) != 1 || !strings.HasPrefix(got[0], "v2v-t-r1-ip=") {
		t.Fatalf("reserved IPs left: %v", got)
	}
}

func TestWorkersStayInTheTargetSubnetWhenTheInstallSetsNone(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if got := w.vpc.workerSpec.Placement.Subnet; got != "sn" {
		t.Fatalf("the worker went to subnet %q", got)
	}
}
