package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A Linux move with no NewKey set must make its per-move key itself (#46).
func TestLinuxMoveWithNoNewKeyMakesItsOwnKey(t *testing.T) {
	w, _ := newWorld(t)
	e := New(Deps{Source: w.source, VPC: w.vpc, Store: w.st, Reader: []byte("r"),
		Dial:  func(ip string, kp worker.KeyPair) Worker { return w.worker },
		Probe: func(ctx context.Context, addr string) error { return nil },
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second}})
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateKey") != 1 {
		t.Fatalf("calls: %v", w.calls)
	}
}

// A boot volume smaller than the stock image's minimum is refused in step 1, before anything is created (#46).
func TestStepOneRefusesABootVolumeBelowTheImageMinimum(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageMin = map[string]int{testPlan().Target.StockImage: 100}
	p := testPlan()
	p.Disks[0].CapacityGB = 90
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "plan-boot-below-image-minimum" || rec.Outcome.FailedStep != stepPlan {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	for _, want := range []string{"root", "90", testPlan().Target.StockImage, "100"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err.Error(), want)
		}
	}
	if w.count("CreateKey")+w.count("CreateWorker") != 0 {
		t.Fatalf("nothing may be created: %v", w.calls)
	}
}

// A step that panics ends the move failed, with the tidy-up run (#46).
func TestAPanicInAStepFailsTheMoveAndTidies(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.onCreate = func(call string) {
		if call == "CreateWorker" {
			panic("boom")
		}
	}
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || !strings.Contains(err.Error(), "internal error") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != stepWorker || !strings.Contains(rec.Outcome.Error, "internal error") {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	if w.count("DeleteKey") != 1 {
		t.Fatalf("the key made before the panic must be deleted: %v", w.calls)
	}
}

// A volume smaller than its profile's minimum is refused in step 1, before anything is created (#63).
func TestStepOneRefusesAVolumeBelowTheProfileMinimum(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Disks[1].CapacityGB = 5
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "plan-volume-below-profile-minimum" || rec.Outcome.FailedStep != stepPlan {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	for _, want := range []string{"data", "5 GB", "general-purpose", "10"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err.Error(), want)
		}
	}
	if w.count("CreateKey")+w.count("CreateWorker") != 0 {
		t.Fatalf("nothing may be created: %v", w.calls)
	}
}
