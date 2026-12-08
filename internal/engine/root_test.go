package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A guest with btrfs snapshots has two roots; the worker names the real one before conversion, and the same root is
// given to the network read and the guest fixes.
func TestColdLinuxGivesTheChosenRootToConversionReadAndFix(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	w.worker.netGuest = ifcfgGuest(macA)
	w.worker.root = "/dev/sda3"
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
	moveOK(t, w, e, p)
	mustBefore(t, w, "ChooseRoot", "StartInPlace")
	if w.worker.inPlaceRoot != "/dev/sda3" || w.worker.fixRoot != "/dev/sda3" {
		t.Errorf("conversion root %q, fix root %q", w.worker.inPlaceRoot, w.worker.fixRoot)
	}
	if got := w.worker.netReadRoots; len(got) != 1 || got[0] != "/dev/sda3" {
		t.Errorf("net read roots = %v", got)
	}
}

func TestColdLinuxWithOneRootPassesNone(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if w.worker.inPlaceRoot != "" || w.worker.fixRoot != "" {
		t.Errorf("conversion root %q, fix root %q", w.worker.inPlaceRoot, w.worker.fixRoot)
	}
}

func TestColdWindowsChoosesNoRoot(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	if _, err := e.Move(context.Background(), windowsPlan(), Options{}); err != nil {
		t.Fatalf("move: %v", err)
	}
	if w.count("ChooseRoot") != 0 {
		t.Errorf("a Windows guest has one root: %v", w.calls)
	}
}

func TestColdTwoRealRootsStopBeforeConversion(t *testing.T) {
	w, e := newWorld(t)
	w.worker.rootErr = help.Errorf("guest-multi-boot", "/dev/sda3, /dev/sda5")
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || !strings.Contains(err.Error(), "/dev/sda5") {
		t.Fatalf("err = %v", err)
	}
	if w.count("StartInPlace") != 0 {
		t.Errorf("nothing may be converted: %v", w.calls)
	}
	if rec.Outcome.Status == store.StatusSucceeded {
		t.Errorf("status = %s", rec.Outcome.Status)
	}
}

func TestVeeamLinuxGivesTheChosenRootToConversionAndFix(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.guest = worker.GuestOS{Distro: "ubuntu", Product: "Ubuntu 24.04.3 LTS", Major: 24, Root: "/dev/sda3"}
	if _, err := e.Move(context.Background(), p, Options{}); err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if got := w.wk.spec(t).Root; got != "/dev/sda3" {
		t.Errorf("conversion root = %q", got)
	}
	if w.wk.fixRoot != "/dev/sda3" {
		t.Errorf("fix root = %q", w.wk.fixRoot)
	}
}
