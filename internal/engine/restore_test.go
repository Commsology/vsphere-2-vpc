package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

var veeamStepNames = []string{"1-plan-check", "2-worker", "3-present", "4-volumes", "5-attach", "6-copy-convert", "7-detach", "8-release", "9-vsi", "10-confirm", "11-finish"}

func noVSphereCalls(t *testing.T, w *world) {
	t.Helper()
	for _, c := range w.calls {
		for _, p := range []string{"Describe", "Prepare", "InUse", "DiskFile", "Finish", "HostAddresses", "PowerOn", "Upload", "StartReader", "StartInPlace", "Forward", "Snapshot", "RemoveSnapshot", "Stop"} {
			if c == p || strings.HasPrefix(c, p+":") {
				t.Fatalf("a Veeam move called %s: %v", c, w.calls)
			}
		}
	}
}

func TestVeeamMoveRunsTheRestoreSteps(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if got := stepNames(rec); strings.Join(got, ",") != strings.Join(veeamStepNames, ",") {
		t.Fatalf("steps = %v", got)
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome: %+v", rec.Outcome)
	}
	noVSphereCalls(t, w.world)
	if w.vbr.allowedIP != w.vpc.workerIP || w.vbr.allowedIP == "" || w.vbr.rpID != "rp1" || !reflect.DeepEqual(w.vbr.diskNames, []string{"disk-a", "disk-b"}) {
		t.Fatalf("publish: rp %s ip %s (worker %s) disks %v", w.vbr.rpID, w.vbr.allowedIP, w.vpc.workerIP, w.vbr.diskNames)
	}
	if w.vbr.reason == "" || w.vbr.openMounts() != 0 || len(w.vbr.unpublished) != 1 {
		t.Fatalf("reason %q open %d unpublished %v", w.vbr.reason, w.vbr.openMounts(), w.vbr.unpublished)
	}
	for _, c := range [][2]string{{"ReserveIP", "CreateWorker"}, {"CreateWorker", "Publish"}, {"Publish", "WaitMounted"}, {"WaitMounted", "LoginISCSI:10.1.1.1"},
		{"LoginISCSI:10.1.1.1", "BootLayout:sdb"}, {"BootLayout:sdb", "CreateStockInstance"}, {"CreateStockInstance", "AttachVolume"}, {"AttachVolume", "StartConvert"},
		{"StartConvert", "FixGuest"}, {"FixGuest", "Flush"}, {"Flush", "Logout"}, {"Logout", "DetachVolume"}, {"DetachVolume", "Unpublish"},
		{"Unpublish", "DeleteInstance:worker"}, {"DeleteInstance:worker", "CreateTarget"}} {
		mustBefore(t, w.world, c[0], c[1])
	}
	if w.wk.spec(t).SourceDevs[0] != "sdb" || w.wk.spec(t).TargetDevs[0] == "" {
		t.Fatalf("convert spec %+v", w.wk.spec(t))
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left: %v", lo)
	}
	found := false
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted && en.State != store.EntryKept {
			t.Errorf("ledger entry not closed: %+v", en)
		}
		if en.Type == "vbr-publish" {
			found = en.Name == "v2v-t-r1-publish" && en.ID == "mount-1" && en.State == store.EntryDeleted
		}
	}
	if !found {
		t.Fatalf("the publish is not in the ledger as v2v-t-r1-publish: %+v", rec.Ledger.Entries)
	}
	if rec.Outcome.TargetIP != "10.0.0.77" {
		t.Fatalf("target: %+v", rec.Outcome)
	}
	if !strings.Contains(strings.Join(rec.Notes, "|"), "disk-a, disk-b") {
		t.Fatalf("notes: %v", rec.Notes)
	}
}

// virt-v2v writes the converted disks onto volumes that can be larger than the disks, and a new volume can hold what an earlier
// user of its storage left, so what lies after each disk is cleared once the conversion is done and before the guest is fixed (#581).
func TestVeeamMoveClearsWhatLiesAfterEachDiskAfterTheConversionAndSaysSo(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	mustBefore(t, w.world, "StartConvert", "ClearTails")
	mustBefore(t, w.world, "ClearTails", "FixGuest")
	if !reflect.DeepEqual(w.wk.tailSizes, []int64{30 * gib, 5 * gib}) || !reflect.DeepEqual(w.wk.tailDevs, w.wk.spec(t).TargetDevs) {
		t.Fatalf("cleared %v after %v, want the plan's disk sizes on the target devices %v", w.wk.tailDevs, w.wk.tailSizes, w.wk.spec(t).TargetDevs)
	}
	n := 0
	for _, note := range rec.Notes {
		if strings.Contains(note, "the volume was cleared after the data of disk") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestVeeamMoveFailsWhenWhatLiesAfterADiskCannotBeCleared(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.clearErr = errors.New("blockdev refused")
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.Status == store.StatusSucceeded || w.count("FixGuest") != 0 {
		t.Fatalf("%v %+v %v", err, rec.Outcome, w.calls)
	}
}

func TestVeeamFailureCallsNoVSphere(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.states = []worker.ConvertStatus{{Done: true, ExitCode: 1, Tail: "boom"}}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "virt-v2v-failed" {
		t.Fatalf("err = %v", err)
	}
	o := rec.Outcome
	if o.Status != store.StatusFailed || o.FailedStep != "6-copy-convert" || o.ErrorCode != "virt-v2v-failed" {
		t.Fatalf("outcome %+v", o)
	}
	noVSphereCalls(t, w.world)
	if w.vbr.openMounts() != 0 {
		t.Fatalf("publish not withdrawn: %v", w.calls)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("the target volumes must go too: %v", lo)
	}
	if w.vpc.byName("v2v-t-r1-boot") != nil {
		t.Fatal("a failed Veeam move keeps no volumes")
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("ledger entry not removed: %+v", en)
		}
	}
	if w.count("IOLog") != 1 {
		t.Fatalf("the I/O samples are kept once: %v", w.calls)
	}
}

func TestVeeamTidyWithdrawsPublishFirst(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.states = []worker.ConvertStatus{{Done: true, ExitCode: 1}}
	if _, err := e.Move(context.Background(), p, Options{}); err == nil {
		t.Fatal("want a failure")
	}
	mustBefore(t, w.world, "Unpublish", "DeleteInstance:worker")
	mustBefore(t, w.world, "Unpublish", "DeleteVolume")
	mustBefore(t, w.world, "Unpublish", "DeleteKey")
}

func TestVeeamDiskMissingOrResizedRefusedAtStep1(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		change     func(*fakeVBR)
	}{
		{"missing", "vbr-disk-missing", func(f *fakeVBR) { f.disks = f.disks[:1] }},
		{"resized", "vbr-disk-size-changed", func(f *fakeVBR) { f.disks[1].Capacity += gib }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := veeamPlan()
			w, e := newVeeamWorld(t, p)
			tc.change(w.vbr)
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || help.CodeOf(err) != tc.code {
				t.Fatalf("err = %v", err)
			}
			if rec.Outcome.FailedStep != "1-plan-check" || rec.Outcome.Status != store.StatusFailed {
				t.Fatalf("outcome %+v", rec.Outcome)
			}
			if w.count("Create") != 0 || w.count("Publish") != 0 {
				t.Fatalf("nothing may be made: %v", w.calls)
			}
		})
	}
}

func TestVeeamBootLayoutRefusedBeforeVolumes(t *testing.T) {
	p := veeamPlan()
	p.Guest.BootLayout = ""
	w, e := newVeeamWorld(t, p)
	w.wk.layout = "gpt-efi"
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "boot-layout-efi-on-bios-profile" {
		t.Fatalf("err = %v", err)
	}
	if rec.Outcome.FailedStep != "3-present" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if w.count("CreateStockInstance") != 0 || w.count("AttachVolume") != 0 {
		t.Fatalf("no volume may exist: %v", w.calls)
	}
	if w.vbr.openMounts() != 0 || len(w.vpc.leftovers()) != 0 {
		t.Fatalf("open %d left %v", w.vbr.openMounts(), w.vpc.leftovers())
	}
}

func TestVeeamBootLayoutNotesDifferAndFamily(t *testing.T) {
	p := veeamPlan()
	p.Guest.BootLayout = "gpt-bios"
	w, e := newVeeamWorld(t, p)
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v %v", err, w.calls)
	}
	notes := strings.Join(rec.Notes, "|")
	if !strings.Contains(notes, "plan said boot layout gpt-bios but the boot disk is mbr") || !strings.Contains(notes, "boot layout mbr on profile bx2-2x8") {
		t.Fatalf("notes: %v", rec.Notes)
	}
}

func TestVeeamWindowsUsesOverlaysAndIdentityFix(t *testing.T) {
	p := veeamWindowsPlan()
	w, e := newVeeamWorld(t, p)
	w.vpc.imageOS = imgWinStock
	w.wk.layout = "gpt-efi"
	windowsProbe(w.world, e)
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v %v", err, w.calls)
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	wk := w.wk
	if !wk.spec(t).Windows || len(wk.spec(t).Overlays) != 2 || wk.overlays[0] != wk.spec(t).Overlays[0] {
		t.Fatalf("spec %+v overlays %v", wk.spec(t), wk.overlays)
	}
	if !wk.restored || len(wk.winDevs) != 2 || wk.winDevs[0] != wk.spec(t).TargetDevs[0] {
		t.Fatalf("identity fix devices %v", wk.winDevs)
	}
	if w.count("FixWindowsGuest") != 0 || w.count("FixGuest") != 0 {
		t.Fatalf("a restored Windows guest is fixed by FixRestoredWindowsGuest only (it is inspected, for the licence check): %v", w.calls)
	}
	mustBefore(t, w.world, "PrepareWindowsSources", "StartConvert")
	mustBefore(t, w.world, "StartConvert", "FixRestoredWindowsGuest")
}

func TestVeeamLinuxLicenceFromTheInspectedGuest(t *testing.T) {
	p := veeamPlan()
	p.Target.StockImage = "ibm-redhat-9-6-minimal-amd64-3"
	w, e := newVeeamWorld(t, p)
	w.vpc.imageOS = imgRHELBYOL
	w.wk.guest = worker.GuestOS{Distro: "rhel", Product: "rhel", Major: 9}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) == "" {
		t.Fatalf("a RHEL guest on a BYOL image with licence ibm is refused: %v", err)
	}
	if rec.Outcome.FailedStep != "6-copy-convert" || w.count("StartConvert") != 0 {
		t.Fatalf("outcome %+v calls %v", rec.Outcome, w.calls)
	}
}

func TestVeeamNeedsARestoreWorker(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return w.worker }
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "worker-no-windows-support" || rec.Outcome.FailedStep != "3-present" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.vbr.openMounts() != 0 || len(w.vpc.leftovers()) != 0 {
		t.Fatalf("tidy: %v %v", w.vbr.open, w.vpc.leftovers())
	}
}

func TestVSphereMoveNeverCallsBackup(t *testing.T) {
	w, e := newWorld(t)
	vb := &fakeVBR{w: w}
	e.d.Backup = vb
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatalf("%v %v", err, w.calls)
	}
	for _, c := range []string{"RestorePointDisks", "Publish", "WaitMounted", "Unpublish", "LoginISCSI"} {
		if w.count(c) != 0 {
			t.Fatalf("a vSphere move called %s", c)
		}
	}
}

func TestVeeamConfirmFailureKeepsServerStoppedAndReleaseDeletesIt(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.probeErr = context.DeadlineExceeded
	rec, err := e.Move(context.Background(), p, Options{ID: "c1"})
	if err == nil || rec.Outcome.FailedStep != "10-confirm" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StopInstance:target") != 1 || w.vpc.target() == nil || w.vpc.byName("v2v-t-c1-boot") == nil {
		t.Fatalf("the server is stopped and kept with its volumes: %v", w.calls)
	}
	noVSphereCalls(t, w.world)
	if err := e.Release(context.Background(), "c1"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if w.vpc.target() != nil || w.vpc.byName("v2v-t-c1-boot") != nil || len(w.vpc.leftovers()) != 0 {
		t.Fatalf("release removes the server and volumes: %v", w.vpc.leftovers())
	}
	if w.vpc.reservedIPs() != nil {
		t.Fatalf("release removes the reserved address too: %v", w.vpc.reservedIPs())
	}
	if err := e.Release(context.Background(), "c1"); err != nil {
		t.Fatalf("a second release is a no-op: %v", err)
	}
}

func TestVeeamCancelRemovesEverything(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(w *veeamWorld, e *Engine, cancel func())
	}{
		{"during present", func(w *veeamWorld, e *Engine, cancel func()) { w.vbr.waitHook = cancel }},
		{"during copy", func(w *veeamWorld, e *Engine, cancel func()) {
			w.wk.states = []worker.ConvertStatus{{}}
			w.wk.onStatus = cancel
		}},
		{"during confirm", func(w *veeamWorld, e *Engine, cancel func()) {
			e.d.Probe = func(ctx context.Context, addr string) error { cancel(); return errors.New("closed") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := veeamPlan()
			w, e := newVeeamWorld(t, p)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.set(w, e, cancel)
			rec, err := e.Move(ctx, p, Options{})
			if err == nil {
				t.Fatal("want an error")
			}
			if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
				t.Fatalf("outcome %+v", rec.Outcome)
			}
			noVSphereCalls(t, w.world)
			if w.vbr.openMounts() != 0 {
				t.Fatalf("publish still open: %v", w.calls)
			}
			if lo := w.vpc.leftovers(); len(lo) != 0 || w.vpc.target() != nil || w.vpc.byName("v2v-t-r1-boot") != nil {
				t.Fatalf("left behind: %v", lo)
			}
			if rec.Outcome.TargetInstanceID != "" {
				t.Fatalf("the record names a server that was removed: %+v", rec.Outcome)
			}
			for _, en := range rec.Ledger.Entries {
				if en.State != store.EntryDeleted {
					t.Errorf("ledger entry not removed: %+v", en)
				}
			}
		})
	}
}

func TestMoveWarmRefusesVeeamPlan(t *testing.T) {
	p := veeamPlan()
	p.Mode = plan.ModeWarm
	w, e := newVeeamWorld(t, p)
	rec, err := e.MoveWarm(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "move-warm-needs-vsphere" {
		t.Fatalf("err = %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-warm-needs-vsphere" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if w.count("Create") != 0 {
		t.Fatalf("%v", w.calls)
	}
}

func TestVeeamPlanWithoutBackupDepsRefused(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	e.d.Backup = nil
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "veeam plan") && !strings.Contains(err.Error(), "Veeam plan") {
		t.Fatalf("message %q", err)
	}
	if rec.Outcome.FailedStep != "1-plan-check" || w.count("Create") != 0 || w.count("Reserve") != 0 {
		t.Fatalf("outcome %+v calls %v", rec.Outcome, w.calls)
	}
}

func TestResumeOfVeeamMoveTidiesAndEnds(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	id := "vr1"
	r := newRun(e, context.Background(), Options{}, id)
	r.kind, r.sd = plan.SourceVeeam, restoreSteps
	r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	for _, s := range r.stepList() {
		if s.name == stepRelease {
			break
		}
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			t.Fatalf("step %s: %v", s.name, err)
		}
	}
	r.mu.Lock()
	r.rec.Step = stepRelease
	r.mu.Unlock()
	r.save()
	if w.vbr.openMounts() != 1 {
		t.Fatalf("setup: the backup is presented")
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	o := rec.Outcome
	if o.Status != store.StatusFailed || o.ErrorCode != "veeam-move-interrupted" || !strings.Contains(o.Error, "restore is not resumed") || !strings.Contains(o.Error, id) {
		t.Fatalf("outcome %+v", o)
	}
	if w.vbr.openMounts() != 0 || len(w.vbr.unpublished) != 1 || w.vbr.unpublished[0] != "mount-1" {
		t.Fatalf("unpublished %v", w.vbr.unpublished)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	noVSphereCalls(t, w.world)
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("ledger entry not removed: %+v", en)
		}
	}
}

// finishFailsAfterConfirm makes a Veeam move that passes 10-confirm and fails in 11-finish (the tidy-up cannot delete the key).
func finishFailsAfterConfirm(t *testing.T, id string) (*veeamWorld, *Engine, store.Record) {
	t.Helper()
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.fail["DeleteKey"] = errors.New("vpc said no")
	rec, err := e.Move(context.Background(), p, Options{ID: id})
	if err == nil || rec.Outcome.FailedStep != "11-finish" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	return w, e, rec
}

func TestReleaseRefusesAVeeamMoveThatPassedConfirm(t *testing.T) {
	w, e, _ := finishFailsAfterConfirm(t, "f1")
	err := e.Release(context.Background(), "f1")
	if err == nil || help.CodeOf(err) != "release-move-not-fell-back" {
		t.Fatalf("release: %v", err)
	}
	if w.vpc.target() == nil || w.vpc.byName("v2v-t-f1-boot") == nil {
		t.Fatal("the working server must stay")
	}
}

func TestResumeOfVeeamMoveInterruptedInFinishKeepsTheServer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failKey bool
		status  string
	}{{"tidy ok", false, store.StatusSucceeded}, {"tidy fails", true, store.StatusFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			p := veeamPlan()
			w, e := newVeeamWorld(t, p)
			id := "vf1"
			r := newRun(e, context.Background(), Options{}, id)
			r.kind, r.sd = plan.SourceVeeam, restoreSteps
			r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
			r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
			r.save()
			for _, s := range r.stepList() {
				if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
					t.Fatalf("step %s: %v", s.name, err)
				}
			}
			r.mu.Lock()
			r.rec.Step = stepFinish
			r.mu.Unlock()
			r.save()
			if tc.failKey {
				w.fail["DeleteKey"] = errors.New("vpc said no")
			}
			rec, err := e.Resume(context.Background(), id, Options{})
			if (err != nil) != tc.failKey {
				t.Fatalf("resume err %v", err)
			}
			if rec.Outcome.Status != tc.status || rec.Outcome.ErrorCode == "veeam-move-interrupted" {
				t.Fatalf("outcome %+v", rec.Outcome)
			}
			if w.vpc.target() == nil || w.vpc.byName("v2v-t-vf1-boot") == nil {
				t.Fatal("the working server and its volumes must stay")
			}
			if w.vpc.reservedIPs() == nil {
				t.Fatal("the reserved address stays with the server")
			}
		})
	}
}

func TestVeeamRefusedPublishLeavesNoTidyFailure(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.fail["Publish"] = &vbr.AnsweredError{Err: errors.New("HTTP 409")}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "3-present" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("entry not closed: %+v", en)
		}
	}
	if last := rec.Steps[len(rec.Steps)-1]; last.Err != "" {
		t.Fatalf("the tidy-up must not complain: %+v", last)
	}
}

func TestVeeamPublishWithNoMountIdIsNotMarkedDeleted(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.fail["Publish"] = errors.New("reply lost")
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil {
		t.Fatal("want a failure")
	}
	found := false
	for _, en := range rec.Ledger.Entries {
		if en.Type == "vbr-publish" {
			found = en.State == store.EntryTidyFailed
		}
	}
	last := rec.Steps[len(rec.Steps)-1]
	if !found || last.Name != "11-finish" || !strings.Contains(last.Err, "v2v move r1") || !strings.Contains(last.Err, "v2v-t-r1-publish") {
		t.Fatalf("entries %+v last step %+v", rec.Ledger.Entries, last)
	}
}

// A login that failed before VBR was sent the publish request presented nothing, so there is nothing to withdraw (#118).
func TestVeeamPublishNeverSentLeavesNoTidyFailure(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.fail["Publish"] = &vbr.NotSentError{Err: errors.New("VBR login failed")}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "3-present" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("entry not closed: %+v", en)
		}
	}
	if last := rec.Steps[len(rec.Steps)-1]; last.Err != "" {
		t.Fatalf("the tidy-up must not complain: %+v", last)
	}
}

// The operator withdrew a publish whose answer was lost, and says so: the entry closes without a call to VBR, the
// rest of the tidy-up runs, and the SSH key and token that the first tidy-up kept are removed (#118).
func TestClosePublishClosesAnEntryTheOperatorWithdrewByHand(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.fail["Publish"] = errors.New("reply lost")
	rec, _ := e.Move(context.Background(), p, Options{ID: "c1"})
	if en, _ := findLedger(rec.Ledger, "vbr-publish", "v2v-t-c1-publish"); en.State != store.EntryTidyFailed {
		t.Fatalf("setup: %+v", en)
	}
	// the tidy-up of the move that failed has not deleted its key and token, so the operator's call must
	if err := e.Release(context.Background(), "c1"); help.CodeOf(err) != "tidy-failed" {
		t.Fatalf("release does not close the entry by itself: %v", err)
	}
	if err := e.ClosePublish(context.Background(), "c1", "ann@example.com (iam-1)"); err != nil {
		t.Fatalf("close: %v", err)
	}
	got, _ := w.st.LoadRecord("c1")
	en, _ := findLedger(got.Ledger, "vbr-publish", "v2v-t-c1-publish")
	if en.State != store.EntryDeleted || !strings.Contains(en.Note, "by hand") || !strings.Contains(en.Note, "ann@example.com (iam-1)") {
		t.Fatalf("the entry must say who confirmed the withdrawal: %+v", en)
	}
	if len(w.vbr.unpublished) != 0 {
		t.Fatalf("VBR was called: %v", w.vbr.unpublished)
	}
	if err := e.Release(context.Background(), "c1"); err != nil {
		t.Fatalf("release after the close: %v", err)
	}
}

func TestClosePublishRefusesWhenThereIsNothingToClose(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	rec, err := e.Move(context.Background(), p, Options{ID: "c2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ClosePublish(context.Background(), rec.ID, "ann@example.com (iam-1)"); help.CodeOf(err) != "release-move-no-publish" {
		t.Fatalf("a move with no failed publish: %v", err)
	}
	run := keptRecord(w.world, "c3", store.StatusRunning)
	if err := w.st.SaveRecord(run); err != nil {
		t.Fatal(err)
	}
	if err := e.ClosePublish(context.Background(), "c3", "ann@example.com (iam-1)"); help.CodeOf(err) != "release-move-running" {
		t.Fatalf("a running move: %v", err)
	}
}

func TestVeeamLinuxRewritesWithNoMACs(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.netGuest = ifcfgGuest(macA)
	if _, err := e.Move(context.Background(), p, Options{}); err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	mustBefore(t, w.world, "ReadGuestNet", "FixGuest")
	if w.count("ReadGuestNet") != 1 {
		t.Fatalf("calls: %v", w.calls)
	}
	// VBR reports no MAC addresses, so the one MAC the guest's settings name is the carried one
	if !writes(w.wk.fixNet, guestnet.RenameRulePath) {
		t.Errorf("no rewrite: %+v", w.wk.fixNet)
	}
}
