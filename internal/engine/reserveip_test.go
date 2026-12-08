package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// The planned address is the one VPC would hand the worker next, so only a reservation made before the worker
// exists keeps it for the new server (B-4, bug 2).
func TestColdMoveReservesTheTargetAddressBeforeTheWorkerAndBindsItByID(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20"
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	mustBefore(t, w, "ReserveIP", "CreateWorker")
	if w.count("ReserveIP") != 2 {
		t.Fatalf("one reservation for the new server and one for the worker wanted: %v", w.calls)
	}
	if got := w.vpc.reservedIPs(); len(got) != 1 || got[0] != "v2v-t-r1-ip=10.0.0.20" {
		t.Fatalf("reserved IPs (the worker's is released with the worker): %v", got)
	}
	if ip := w.vpc.workerSpec.Placement.ReservedIPID; ip == "" || ip == w.vpc.targetSpec.Placement.ReservedIPID {
		t.Errorf("the worker must bind a reserved IP of its own, got %q", ip)
	}
	if w.vpc.targetSpec.Placement.ReservedIPID == "" {
		t.Fatalf("the new server must bind the reserved IP by id: %+v", w.vpc.targetSpec.Placement)
	}
	if rec.Outcome.TargetIP != "10.0.0.20" {
		t.Errorf("the new server's address is %s", rec.Outcome.TargetIP)
	}
	en, ok := findLedger(rec.Ledger, "reserved-ip", "v2v-t-r1-ip")
	if !ok || en.ID == "" || en.State != store.EntryKept {
		t.Fatalf("ledger entry: %+v", en)
	}
	if w.count("SetReservedIPAutoDelete") != 1 {
		t.Errorf("auto delete is switched on once the server holds the address: %v", w.calls)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind: %v", lo)
	}
}

func TestAPlanWithNoFixedAddressReservesNothing(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if w.count("ReserveIP") != 1 || len(w.vpc.reservedIPs()) != 0 {
		t.Fatalf("no address planned: only the worker's address is reserved, and it is released: %v", w.calls)
	}
}

func TestTheWorkerNeverReceivesTheReservedAddress(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20" // the address the fake VPC gives the next automatic server
	moveOK(t, w, e, p)
	if got := w.vpc.workerIP; got == "10.0.0.20" || got == "" {
		t.Fatalf("worker address %q", got)
	}
}

func TestCancelledColdMoveDeletesTheReservedIP(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20"
	w.fail["CreateStockInstance"] = context.Canceled
	rec, _ := e.Move(context.Background(), p, Options{})
	if rec.Outcome.Status == store.StatusSucceeded {
		t.Fatal("the move should have failed")
	}
	if got := w.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("reserved IP left behind: %v", got)
	}
}

func TestFellBackColdMoveKeepsTheReservedIPUntilRelease(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20"
	w.probeErr = context.DeadlineExceeded
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if got := w.vpc.reservedIPs(); len(got) != 1 {
		t.Fatalf("the stopped server still holds its address: %v", got)
	}
	if err := e.Release(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := w.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("release leaves the reserved IP: %v", got)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	if w.count("DeleteReservedIP") != 2 {
		t.Fatalf("one delete for the worker's address and one for the new server's wanted: %v", w.calls)
	}
}

func TestResumeUsesTheExistingReservationAndMakesNoSecondOne(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20"
	id := crashedAtWith(t, w, e, p, stepCopy)
	if w.count("ReserveIP") != 2 {
		t.Fatalf("setup: %v", w.calls)
	}
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if w.count("ReserveIP") != 2 {
		t.Fatalf("resume must not reserve again: %v", w.calls)
	}
}

func TestReservingTwiceForTheSameMoveIsNotAnError(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.20"
	// a first attempt reserved the address but crashed before the ledger saved its id
	w.vpc.hideReserved = true // step 1 would refuse an address VPC lists as held; this move is the one that holds it
	if _, err := w.vpc.ReserveIP(context.Background(), placement(p, nil), "v2v-t-r1-ip", "10.0.0.20"); err != nil {
		t.Fatal(err)
	}
	moveOK(t, w, e, p)
	if got := w.vpc.reservedIPs(); len(got) != 1 {
		t.Fatalf("a second reservation was made: %v", got)
	}
}

func TestTidyOfAMoveThatCrashedAfterReservingFindsTheReservationByName(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	if _, err := w.vpc.ReserveIP(context.Background(), placement(p, nil), "v2v-t-r9-ip", "10.0.0.20"); err != nil {
		t.Fatal(err)
	}
	rec := store.Record{ID: "r9", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}, Ledger: store.Ledger{Entries: []store.Entry{
		{Type: "reserved-ip", Name: "v2v-t-r9-ip", State: store.EntryPlanned}}}}
	_ = w.st.SaveRecord(rec)
	if err := e.Tidy(context.Background(), "r9"); err != nil {
		t.Fatal(err)
	}
	if got := w.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestWarmMoveReservesBeforeTheWorkerAndKeepsTheAddressForTheNewServer(t *testing.T) {
	ww := newWarmWorld(t)
	p := warmPlan()
	p.Target.IP = "10.0.0.20"
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	mustBefore(t, ww.world, "ReserveIP", "CreateWorker")
	if ww.vpc.workerIP == "10.0.0.20" || rec.Outcome.TargetIP != "10.0.0.20" {
		t.Fatalf("worker %s, new server %s", ww.vpc.workerIP, rec.Outcome.TargetIP)
	}
	if lo := ww.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
}

func TestWarmFallBackKeepsTheReservedIPAndReleaseDeletesIt(t *testing.T) {
	ww := newWarmWorld(t)
	p := warmPlan()
	p.Target.IP = "10.0.0.20"
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	ww.probeErr = context.DeadlineExceeded
	rec, err := ww.run(t, p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep == "" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if got := ww.vpc.reservedIPs(); len(got) != 1 {
		t.Fatalf("the stopped server still holds its address until release: %v", got)
	}
	if err := ww.e.Release(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := ww.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("release leaves the reserved IP: %v", got)
	}
}

func TestWarmFallBackBeforeTheNewServerExistsDeletesTheReservedIP(t *testing.T) {
	ww := newWarmWorld(t)
	p := warmPlan()
	p.Target.IP = "10.0.0.20"
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	ww.failNext("StartInPlace", errors.New("the conversion could not start"))
	rec, err := ww.run(t, p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if got := ww.vpc.reservedIPs(); len(got) != 0 {
		t.Fatalf("no server holds the address, so the reservation goes: %v", got)
	}
}

func findLedger(l store.Ledger, typ, name string) (store.Entry, bool) {
	for _, en := range l.Entries {
		if en.Type == typ && en.Name == name {
			return en, true
		}
	}
	return store.Entry{}, false
}
