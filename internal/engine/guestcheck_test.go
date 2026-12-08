package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const imgRocky10Name = "ibm-rocky-linux-10-2-minimal-amd64-4"

// A disk that holds another system than the stock image fails the conversion step, and the move falls back as it
// does for any failed conversion: no server is created and the guest is not fixed.
func assertFellBackOnGuestMismatch(t *testing.T, w *world, rec store.Record, err error, wantInText ...string) {
	t.Helper()
	if err == nil || help.CodeOf(err) != "guest-os-disk-mismatch" {
		t.Fatalf("err %v (code %q)", err, help.CodeOf(err))
	}
	o := rec.Outcome
	if o.Status != store.StatusFellBack || o.ErrorCode != "guest-os-disk-mismatch" {
		t.Fatalf("outcome: %+v", o)
	}
	for _, s := range wantInText {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("message %q does not name %q", err.Error(), s)
		}
	}
	if w.count("FixGuest") != 0 || w.count("FixWindowsGuest") != 0 || w.count("CreateTarget") != 0 || w.vpc.target() != nil {
		t.Fatalf("no fix and no new server after a mismatch: %v", w.calls)
	}
	if w.count("Finish") != 1 {
		t.Fatalf("a failed conversion falls back and finishes the source: %v", w.calls)
	}
}

func TestColdConvertedRockyNineOnARockyTenImageFailsAndFallsBack(t *testing.T) {
	w, e := newWorld(t)
	w.worker.guest = worker.GuestOS{Distro: "rocky", Product: "Rocky Linux 9.4 (Blue Onyx)", Major: 9}
	p := testPlan()
	p.Target.StockImage = imgRocky10Name
	rec, err := e.Move(context.Background(), p, Options{})
	assertFellBackOnGuestMismatch(t, w, rec, err, "Rocky Linux 9", "Rocky Linux 10", imgRocky10Name)
	if rec.Outcome.FailedStep != "7-convert" {
		t.Fatalf("failed step %q", rec.Outcome.FailedStep)
	}
}

func TestColdAnImageNameThatNamesNoSystemFailsTheCheck(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.StockImage = "my-own-image"
	rec, err := e.Move(context.Background(), p, Options{})
	assertFellBackOnGuestMismatch(t, w, rec, err, "my-own-image", "Ubuntu 24.04")
}

func TestColdMatchingGuestGoesOnToTheFixesAfterTheInspection(t *testing.T) {
	w, e := newWorld(t)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	for _, pair := range [][2]string{{"StartInPlace", "InspectGuest"}, {"InspectGuest", "FixGuest"}, {"FixGuest", "CreateTarget"}} {
		mustBefore(t, w, pair[0], pair[1])
	}
	if w.count("InspectGuest") != 1 {
		t.Fatalf("one inspection: %v", w.calls)
	}
	found := false
	for _, n := range rec.Notes {
		found = found || strings.Contains(n, "Ubuntu 24.04") && strings.Contains(n, "matching")
	}
	if !found {
		t.Fatalf("the record should say what was found: %v", rec.Notes)
	}
}

func TestColdInspectsTheBootVolumeFirst(t *testing.T) {
	w, e := newWorld(t)
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	if len(w.worker.inspectDevs) != 2 || w.worker.inspectDevs[0] != w.worker.inPlaceDevs[0] {
		t.Fatalf("inspected %v, converted %v", w.worker.inspectDevs, w.worker.inPlaceDevs)
	}
}

func TestColdAnInspectionThatFailsStopsTheMove(t *testing.T) {
	w, e := newWorld(t)
	w.worker.inspectErr = help.Errorf("worker-silent", "boom")
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || w.count("FixGuest") != 0 || w.vpc.target() != nil {
		t.Fatalf("err %v outcome %+v calls %v", err, rec.Outcome, w.calls)
	}
}

func TestColdWindows2019DiskOnA2016ImageFails(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	w.worker.guest = worker.GuestOS{Distro: "windows", Product: "Windows Server 2019 Standard", Major: 10}
	p := windowsPlan()
	p.Target.StockImage = "ibm-windows-server-2016-full-standard-amd64-49"
	rec, err := e.Move(context.Background(), p, Options{})
	assertFellBackOnGuestMismatch(t, w, rec, err, "Windows Server 2019", "Windows Server 2016")
}

func TestColdWindowsMatchingDiskIsInspectedBeforeTheWindowsFixes(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	if _, err := e.Move(context.Background(), windowsPlan(), Options{}); err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	mustBefore(t, w, "StartInPlace", "InspectGuest")
	mustBefore(t, w, "InspectGuest", "FixWindowsGuest")
}

func TestWarmConvertedGuestOfAnotherSystemFailsAndFallsBack(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	ww.world.worker.guest = worker.GuestOS{Distro: "debian", Product: "Debian GNU/Linux 12", Major: 12}
	rec, err := ww.run(t, warmPlan(), Options{})
	if err == nil || help.CodeOf(err) != "guest-os-disk-mismatch" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.count("FixGuest") != 0 || ww.vpc.target() != nil {
		t.Fatalf("no fix and no new server: %v", ww.calls)
	}
}

func TestWarmMatchingGuestIsInspectedBetweenConvertAndFix(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	mustBefore(t, ww.world, "StartInPlace", "InspectGuest")
	mustBefore(t, ww.world, "InspectGuest", "FixGuest")
}

func TestResumePastTheConversionDoesNotInspectAgain(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepConfirm)
	if w.count("InspectGuest") != 1 {
		t.Fatalf("the steps before the crash inspect once: %v", w.calls)
	}
	before := len(w.calls)
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v", err, rec.Outcome)
	}
	for _, c := range w.calls[before:] {
		if c == "InspectGuest" {
			t.Fatalf("the check ran again after a resume past the conversion: %v", w.calls[before:])
		}
	}
}

func TestVeeamSourceDiskOfAnotherSystemFailsBeforeAnythingIsWritten(t *testing.T) {
	p := veeamPlan()
	p.Target.StockImage = imgRocky10Name
	w, e := newVeeamWorld(t, p)
	w.wk.guest = worker.GuestOS{Distro: "rocky", Product: "Rocky Linux 9.4", Major: 9}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "guest-os-disk-mismatch" || rec.Outcome.FailedStep != "6-copy-convert" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if !strings.Contains(err.Error(), "Rocky Linux 9") || !strings.Contains(err.Error(), "Rocky Linux 10") {
		t.Errorf("message must name both: %v", err)
	}
	if w.count("StartConvert") != 0 || w.count("FixGuest") != 0 || w.vpc.target() != nil {
		t.Fatalf("nothing is written: %v", w.calls)
	}
}

func TestVeeamWindowsSourceOfAnotherVersionFailsBeforeAnythingIsWritten(t *testing.T) {
	p := veeamWindowsPlan()
	p.Target.StockImage = "ibm-windows-server-2016-full-standard-amd64-49"
	w, e := newVeeamWorld(t, p)
	w.wk.guest = worker.GuestOS{Distro: "windows", Product: "Windows Server 2019 Standard", Major: 10}
	_, err := e.Move(context.Background(), p, Options{})
	if help.CodeOf(err) != "guest-os-disk-mismatch" || w.count("PrepareWindowsSources") != 0 || w.count("StartConvert") != 0 {
		t.Fatalf("err %v calls %v", err, w.calls)
	}
}

func TestVeeamMatchingGuestIsInspectedOnceBeforeTheConversion(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	if _, err := e.Move(context.Background(), p, Options{}); err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if w.count("InspectGuest") != 1 {
		t.Fatalf("one inspection: %v", w.calls)
	}
	mustBefore(t, w.world, "InspectGuest", "StartConvert")
}
