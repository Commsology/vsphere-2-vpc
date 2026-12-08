package engine

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

func testPlan() plan.Plan {
	return plan.Plan{
		Version: 1, Mode: plan.ModeCold,
		VM:    plan.Source{VCenter: "vc", MoRef: "vm-1", Name: "app01"},
		Guest: plan.Guest{Family: "linux", OS: "Ubuntu Linux (64-bit)", Firmware: "bios"},
		Target: plan.Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn",
			Name: "app01-moved", Profile: "bx2-2x8", StockImage: "ibm-ubuntu-24-04-3-minimal-amd64-2"},
		Worker: plan.Worker{Profile: "bx2-4x16", Image: "ubuntu-img", BootGB: 50},
		Disks: []plan.Disk{
			{Key: 2000, Name: "root", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose", Datastore: "ds1", DatastoreType: plan.DatastoreVMFS},
			{Key: 2001, Name: "data", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose", Datastore: "ds1", DatastoreType: plan.DatastoreVMFS},
		},
	}
}

func testInfo() source.VMInfo {
	return source.VMInfo{VM: vsphere.VM{Moref: "vm-1", Name: "app01", PowerState: "poweredOff", ChangeTracking: true, Firmware: "bios",
		Disks: []vsphere.Disk{{Key: 2000, CapacityBytes: 30 * gib}, {Key: 2001, CapacityBytes: 5 * gib}}}}
}

func newWorld(t *testing.T) (*world, *Engine) {
	t.Helper()
	w := &world{fail: map[string]error{}, block: map[string]chan struct{}{}, console: "app01 login: ", st: store.NewFileStore(t.TempDir())}
	w.vpc = &fakeVPC{w: w, insts: map[string]*finst{}, vols: map[string]*fvol{}, keys: map[string]string{}, unlisted: map[string]bool{}}
	w.source = &fakeSource{w: w, info: testInfo(), hosts: map[string]string{"esx1": "10.9.0.1"}}
	w.worker = &fakeWorker{w: w}
	n := 0
	e := New(Deps{
		Source: w.source, VPC: w.vpc, Store: w.st, Reader: []byte("reader-binary"),
		NewKey:    func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-ed25519 AAAA test"}, nil },
		NewRSAKey: func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test"}, nil },
		Dial:      func(ip string, kp worker.KeyPair) Worker { return w.worker },
		Probe: func(ctx context.Context, addr string) error {
			w.log("Probe:" + addr)
			if w.probeClock != nil {
				w.probeClock.Add(probeStep)
			}
			if w.answerAfterTypes > 0 && w.vpc.typedCount() < w.answerAfterTypes {
				return errors.New("no answer yet")
			}
			w.mu.Lock()
			silent := w.silentProbes > 0
			if silent {
				w.silentProbes--
			}
			w.mu.Unlock()
			if silent {
				return errors.New("no answer yet")
			}
			return w.probeErr
		},
		Now: time.Now,
		ConfirmNow: func() time.Time {
			if w.probeClock != nil {
				return w.probeClock.Now()
			}
			return time.Now()
		},
		NewID:      func() string { n++; return "r" + string(rune('0'+n)) },
		NamePrefix: "v2v-t",
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second},
	})
	return w, e
}

func stepNames(r store.Record) []string {
	var out []string
	for _, s := range r.Steps {
		out = append(out, s.Name)
	}
	return out
}

func mustBefore(t *testing.T, w *world, a, b string) {
	t.Helper()
	ia, ib := w.index(a), w.index(b)
	if ia < 0 || ib < 0 || ia >= ib {
		t.Fatalf("want %s before %s, calls were: %v", a, b, w.calls)
	}
}

func volumesKeptAndNothingElseLeft(t *testing.T, w *world) {
	t.Helper()
	var left []string
	for _, l := range w.vpc.leftovers() {
		if !strings.HasPrefix(l, "volume v2v-t-") {
			left = append(left, l)
		}
	}
	if len(left) != 0 {
		t.Fatalf("left behind besides the kept volumes: %v", left)
	}
}

func TestColdMoveRunsStepsInOrder(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.ChangeTracking = false
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	want := []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-snapshot", "6-copy", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}
	if got := stepNames(rec); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("steps = %v", got)
	}
	for _, s := range rec.Steps {
		if s.Start.IsZero() || s.End.IsZero() || s.End.Before(s.Start) {
			t.Errorf("step %s has no usable times: %+v", s.Name, s)
		}
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome: %+v", rec.Outcome)
	}
	for _, p := range [][2]string{
		{"Describe", "CreateKey"}, {"CreateKey", "CreateWorker"}, {"WaitReady", "Upload"}, {"Upload", "HostAddresses"}, {"HostAddresses", "CreateStockInstance"},
		{"CreateStockInstance", "AttachVolume"}, {"AttachVolume", "Prepare"}, {"Prepare", "Forward"}, {"Forward", "StartReader"},
		{"StartReader", "StartInPlace"}, {"StartInPlace", "FixGuest"}, {"FixGuest", "Flush"}, {"Flush", "DetachVolume"},
		{"DetachVolume", "DeleteInstance:worker"}, {"DeleteInstance:worker", "CreateTarget"}, {"CreateTarget", "SerialConsole"},
		{"SerialConsole", "Finish"},
	} {
		mustBefore(t, w, p[0], p[1])
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("temporary resources left: %v", lo)
	}
	tgt := w.vpc.target()
	if tgt == nil || len(tgt.data) != 1 || tgt.boot == "" {
		t.Fatalf("target = %+v", tgt)
	}
	if rec.Outcome.TargetIP != "10.0.0.77" || rec.Outcome.TargetInstanceID != tgt.id {
		t.Fatalf("outcome target: %+v", rec.Outcome)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted && en.State != store.EntryKept {
			t.Errorf("ledger entry not closed: %+v", en)
		}
	}
	if len(rec.Passes) != 2 {
		t.Fatalf("one pass per disk wanted: %+v", rec.Passes)
	}
	// the reader is on the worker, the tickets go through the forward, one reader per disk, all started before any status is read
	wk := w.worker
	if string(wk.uploaded) != "reader-binary" || wk.uploadPath != "/usr/local/bin/v2v-reader" {
		t.Fatalf("upload %q to %q", wk.uploaded, wk.uploadPath)
	}
	if len(wk.jobs) != 2 || w.count("StartReader") != 2 {
		t.Fatalf("jobs: %+v", wk.jobs)
	}
	first := -1
	for i, c := range w.calls {
		if strings.HasPrefix(c, "ReaderStatus:") {
			first = i
			break
		}
	}
	if first < 0 || w.calls[first-1] != "StartReader" || w.count("StartReader") != 2 {
		t.Fatalf("both readers must start before the first status poll: %v", w.calls)
	}
	tokenRE := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for _, j := range wk.jobs {
		if !tokenRE.MatchString(j.Token) || j.ESXiHosts["esx1"] != "10.9.0.1" || j.TicketURL != "http://127.0.0.1:17902/ticket" || j.StatusFile != worker.ReaderStatusPath(j.Device) {
			t.Errorf("job: %+v", j)
		}
	}
	// the worker converts the boot volume first
	if len(wk.inPlaceDevs) != 2 || wk.inPlaceDevs[0] == wk.inPlaceDevs[1] || wk.inPlaceWindows {
		t.Fatalf("in place: %v windows %v", wk.inPlaceDevs, wk.inPlaceWindows)
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`).MatchString(wk.inPlaceDomain) {
		t.Fatalf("domain %q would be refused by the worker", wk.inPlaceDomain)
	}
	if wk.fixDev != wk.inPlaceDevs[0] {
		t.Fatalf("fix on %q, boot is %q", wk.fixDev, wk.inPlaceDevs[0])
	}
	if len(w.source.finished) != 1 || !w.source.finished[0].EnabledTracking {
		t.Fatalf("Finish must get what Prepare returned: %+v", w.source.finished)
	}
	if w.source.powerOns != 0 {
		t.Fatal("a cold move never powers the source on or off")
	}
}

func TestColdMoveRefusesVMSwitchedOn(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.PowerState = "poweredOn"
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" || help.CodeOf(err) != "vm-powered-on" || rec.Outcome.ErrorCode != "vm-powered-on" {
		t.Fatalf("err %v code %q step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
	}
	for _, c := range []string{"CreateKey", "CreateWorker", "CreateStockInstance", "Prepare", "Finish"} {
		if w.count(c) != 0 {
			t.Fatalf("%s ran after the refusal: %v", c, w.calls)
		}
	}
}

func TestColdMoveRefusesAWarmPlan(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Mode = plan.ModeWarm
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "move-needs-cold" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v code %q step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
	}
	if len(w.calls) != 0 {
		t.Fatalf("something ran for a warm plan: %v", w.calls)
	}
}

func TestColdMoveRefusesAVMSwitchedOnBetweenPlanAndSnapshot(t *testing.T) {
	w, e := newWorld(t)
	w.source.prepErr = help.Errorf("vm-powered-on", "vm-1")
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "5-snapshot" || rec.Outcome.ErrorCode != "vm-powered-on" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("a refusal before the copy is a failure, not a fall-back: %+v", rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	if w.count("Finish") != 1 {
		t.Fatalf("Finish must run once Prepare was tried: %v", w.calls)
	}
}

func TestColdMoveRefusesForeignSnapshotWhenTrackingOff(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.ChangeTracking = false
	w.source.info.SnapshotCount = 1
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "1-plan-check" || help.CodeOf(err) != "snapshot-blocks-tracking" {
		t.Fatalf("err %v code %q step %q", err, help.CodeOf(err), rec.Outcome.FailedStep)
	}
	if !strings.Contains(err.Error(), "1 snapshot") {
		t.Fatalf("the message must name the cause: %v", err)
	}
	for _, c := range []string{"CreateKey", "CreateWorker", "Prepare"} {
		if w.count(c) != 0 {
			t.Fatalf("%s ran after the refusal: %v", c, w.calls)
		}
	}
}

func TestForeignSnapshotAtPrepareWhenTrackingOffStopsTheMoveAndTidies(t *testing.T) {
	w, e := newWorld(t)
	w.source.prepErr = help.Errorf("snapshot-blocks-tracking", "vm-1", 1)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.ErrorCode != "snapshot-blocks-tracking" || rec.Outcome.FailedStep != "5-snapshot" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
}

func jobsByRole(t *testing.T, w *world, p plan.Plan) (boot, data reader.Job) {
	t.Helper()
	if len(w.worker.jobs) != 2 {
		t.Fatalf("jobs: %+v", w.worker.jobs)
	}
	for _, j := range w.worker.jobs {
		if strings.HasSuffix(j.Path, "disk-2000.vmdk") {
			boot = j
		} else {
			data = j
		}
	}
	return boot, data
}

func TestBootDiskOnVMFSZerosSkipped(t *testing.T) {
	w, e := newWorld(t)
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	boot, _ := jobsByRole(t, w, testPlan())
	if !boot.ZeroSkipped || boot.Whole || boot.Size != 30*gib || len(boot.Areas) != 1 {
		t.Fatalf("boot job: %+v", boot)
	}
}

// A new volume can hold what an earlier user of its storage left after the disk, such as a backup GPT header in its last
// sector, so every disk of a cold copy, and of a warm move's first copy, is written with the tail cleared (#581).
func TestColdCopyClearsWhatLiesAfterEachDiskAndSaysSo(t *testing.T) {
	w, e := newWorld(t)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	boot, data := jobsByRole(t, w, testPlan())
	if !boot.ClearTail || !data.ClearTail {
		t.Fatalf("boot %+v data %+v", boot, data)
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

func TestDataDiskNoZeros(t *testing.T) {
	w, e := newWorld(t)
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	_, data := jobsByRole(t, w, testPlan())
	if data.ZeroSkipped || data.Size != 5*gib {
		t.Fatalf("data job: %+v", data)
	}
}

func TestNFSReadsWhole(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	for i := range p.Disks {
		p.Disks[i].DatastoreType = plan.DatastoreNFS
	}
	whole := func(size int64) vsphere.Changes {
		return vsphere.Changes{Areas: []vsphere.Area{{Length: size}}, Whole: true, Cause: vsphere.WholeCause("nfs")}
	}
	w.source.changes = map[int32]vsphere.Changes{2000: whole(30 * gib), 2001: whole(5 * gib)}
	if _, err := e.Move(context.Background(), p, Options{}); err != nil {
		t.Fatal(err)
	}
	boot, data := jobsByRole(t, w, p)
	if !boot.Whole || !data.Whole || boot.ZeroSkipped {
		t.Fatalf("boot %+v data %+v", boot, data)
	}
}

func TestWholeDiskOnVMFSIsNotZeroSkipped(t *testing.T) {
	w, e := newWorld(t)
	w.source.changes = map[int32]vsphere.Changes{2000: {Areas: []vsphere.Area{{Length: 30 * gib}}, Whole: true, Cause: vsphere.WholeCause("all-in-use")}}
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	boot, _ := jobsByRole(t, w, testPlan())
	if !boot.Whole || boot.ZeroSkipped {
		t.Fatalf("a whole read covers every byte, so there is nothing to zero: %+v", boot)
	}
}

func TestReaderFailureStopsTheCopyAndTidiesEverything(t *testing.T) {
	w, e := newWorld(t)
	w.worker.readerErr = map[string]string{"vdc": "ticket source down"}
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "6-copy" || help.CodeOf(err) != "reader-failed" || !strings.Contains(err.Error(), "ticket source down") {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("a copy failure is not a fall-back: nothing was converted: %+v", rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	if w.count("Finish") != 1 || !w.worker.stopped {
		t.Fatalf("Finish and the forward's stop must run: %v", w.calls)
	}
}

func TestAWorkerThatStaysSilentFailsTheCopy(t *testing.T) {
	w, e := newWorld(t)
	w.worker.statusErr = context.DeadlineExceeded
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || help.CodeOf(err) != "reader-unreachable" || rec.Outcome.FailedStep != "6-copy" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
}

func windowsPlan() plan.Plan {
	p := testPlan()
	p.Guest = plan.Guest{Family: "windows", OS: "Microsoft Windows Server 2022 (64-bit)", Firmware: "efi"}
	p.Target.Profile, p.Target.SSHKey, p.Target.StockImage = "bx3d-2x10", "winkey", imgWinName
	return p
}

func TestNTFSDirtyFallsBackAndKeepsVolumes(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	w.worker.convStatus = []worker.ConvertStatus{{Done: true, ExitCode: 1, Dirty: true, Tail: "not cleanly unmounted"}}
	rec, err := e.Move(context.Background(), windowsPlan(), Options{})
	if err == nil || help.CodeOf(err) != "ntfs-dirty" {
		t.Fatalf("err %v", err)
	}
	o := rec.Outcome
	if o.Status != store.StatusFellBack || o.FailedStep != "7-convert" || o.ErrorCode != "ntfs-dirty" ||
		o.Error != "the source was not shut down cleanly; start it, shut it down from inside the guest, and start the move again" {
		t.Fatalf("outcome: %+v", o)
	}
	if w.worker.fixWinDevs != nil {
		t.Fatal("the guest must not be fixed after a refused conversion")
	}
	kept := 0
	for _, en := range rec.Ledger.Entries {
		if en.Type == "volume" && en.State == store.EntryKept {
			kept++
		}
	}
	if kept != 2 || w.vpc.byName("v2v-t-r1-boot") == nil || w.vpc.byName("v2v-t-r1-data0") == nil {
		t.Fatalf("both target volumes must be kept (kept %d): %+v", kept, rec.Ledger)
	}
	volumesKeptAndNothingElseLeft(t, w)
	if w.count("Finish") != 1 || w.source.powerOns != 0 {
		t.Fatalf("Finish once, no power change: %v", w.calls)
	}
}

func TestConvertFailureKeepsVolumesAndFinishesSource(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convStatus = []worker.ConvertStatus{{}, {Done: true, ExitCode: 1, Tail: "boom"}}
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "7-convert" || !strings.Contains(rec.Outcome.Error, "boom") {
		t.Fatalf("outcome: %+v", rec.Outcome)
	}
	volumesKeptAndNothingElseLeft(t, w)
	if w.vpc.byName("v2v-t-r1-boot") == nil || w.count("Finish") != 1 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestVSIAndConfirmFailuresKeepVolumes(t *testing.T) {
	for _, step := range []string{"CreateTarget", "Probe:10.0.0.77:22"} {
		t.Run(step, func(t *testing.T) {
			w, e := newWorld(t)
			if step == "CreateTarget" {
				w.fail["CreateTarget"] = help.Errorf("tidy-failed", "quota")
			} else {
				w.probeErr = context.DeadlineExceeded
			}
			rec, err := e.Move(context.Background(), testPlan(), Options{})
			if err == nil || rec.Outcome.Status != store.StatusFellBack {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			for _, name := range []string{"v2v-t-r1-boot", "v2v-t-r1-data0"} {
				if w.vpc.byName(name) == nil {
					t.Fatalf("volume %s was deleted; calls %v", name, w.calls)
				}
			}
			if w.count("Finish") != 1 {
				t.Fatalf("calls %v", w.calls)
			}
		})
	}
}

func TestTidyAfterCancelDuringPrepare(t *testing.T) {
	w, e := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.source.onPrepare = cancel
	w.source.prepErr = context.Canceled
	rec, err := e.Move(ctx, testPlan(), Options{})
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("a worker, volume or key was left behind: %v", lo)
	}
	if w.count("Finish") != 1 {
		t.Fatalf("Finish must run after a cancelled Prepare, in case the snapshot was taken: %v", w.calls)
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("ledger entry not closed: %+v", en)
		}
	}
}

func TestTidyDeletesEverythingInLedger(t *testing.T) {
	w, e := newWorld(t)
	// a move that was running when the control side stopped: its ledger holds a worker, a volume and a key
	key, _ := w.vpc.CreateKey(context.Background(), placementFor(testPlan()), "v2v-t-rx-key", "pub")
	wi, _ := w.vpc.CreateWorker(context.Background(), workerSpecFor("v2v-t-rx-worker"))
	vol := w.vpc.addVol("v2v-t-rx-boot", 30, false)
	rec := store.Record{ID: "rx", Plan: testPlan(), Outcome: store.Outcome{Status: store.StatusRunning}, Ledger: store.Ledger{Entries: []store.Entry{
		{Type: "ssh-key", Name: "v2v-t-rx-key", ID: key, State: store.EntryCreated},
		{Type: "instance", Name: "v2v-t-rx-worker", ID: wi.ID, State: store.EntryCreated},
		{Type: "volume", Name: "v2v-t-rx-boot", ID: vol.id, State: store.EntryCreated},
		{Type: "volume", Name: "v2v-t-rx-data0", State: store.EntryPlanned},
		{Type: "instance", Name: "app01-moved", ID: "inst-keep", State: store.EntryKept},
	}}}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := e.Tidy(context.Background(), "rx"); err != nil {
		t.Fatal(err)
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Fatalf("left behind: %v", lo)
	}
	got, _ := w.st.LoadRecord("rx")
	for _, en := range got.Ledger.Entries {
		if en.State != store.EntryDeleted && en.State != store.EntryKept {
			t.Errorf("not closed: %+v", en)
		}
	}
}

func TestFinishCalledOnEveryExitAfterTheSnapshotStep(t *testing.T) {
	cases := map[string]func(w *world){
		"success":       func(w *world) {},
		"prepare fails": func(w *world) { w.source.prepErr = help.Errorf("source-prepare-failed", "vm-1", "x", context.Canceled) },
		"copy fails":    func(w *world) { w.worker.readerErr = map[string]string{"vdb": "bad"} },
		"convert fails": func(w *world) { w.worker.convStatus = []worker.ConvertStatus{{Done: true, ExitCode: 2}} },
		"detach fails":  func(w *world) { w.fail["DetachVolume"] = help.Errorf("tidy-failed", "x") },
		"vsi fails":     func(w *world) { w.fail["CreateTarget"] = help.Errorf("tidy-failed", "x") },
		"confirm fails": func(w *world) { w.probeErr = context.DeadlineExceeded },
		"InUse fails":   func(w *world) { w.fail["InUse:2000"] = help.Errorf("tidy-failed", "x") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			setup(w)
			rec, _ := e.Move(context.Background(), testPlan(), Options{})
			if w.count("Finish") != 1 {
				t.Fatalf("Finish ran %d times; calls %v", w.count("Finish"), w.calls)
			}
			if w.source.finished[0].EnabledTracking != !w.source.info.ChangeTracking {
				t.Fatalf("Finish got %+v", w.source.finished[0])
			}
			last := rec.Steps[len(rec.Steps)-1]
			if last.Name != "11-finish" {
				t.Fatalf("the last step is %s", last.Name)
			}
		})
	}
}

func TestAFinishFailureFailsTheMoveWithItsCode(t *testing.T) {
	w, e := newWorld(t)
	w.fail["Finish"] = help.Errorf("source-finish-failed", "vm-1", context.Canceled)
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "source-finish-failed" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
}

func placementFor(p plan.Plan) vpc.Placement { return placement(p, p.Target.SecurityGroups) }

func workerSpecFor(name string) vpc.WorkerSpec {
	return vpc.WorkerSpec{Name: name, Image: "ubuntu-img", Profile: "bx2-4x16", BootGB: 50}
}

func TestStartedBySurvivesTheFirstSave(t *testing.T) {
	var first, last store.Record
	n := 0
	_, e := newWorld(t)
	rec, err := e.Move(context.Background(), testPlan(), Options{StartedBy: "a@b.c (IBMid-1)", OnRecord: func(r store.Record) {
		if n == 0 {
			first = r
		}
		n++
		last = r
	}})
	if err != nil {
		t.Fatal(err)
	}
	if first.StartedBy != "a@b.c (IBMid-1)" || last.StartedBy != first.StartedBy || rec.StartedBy != first.StartedBy {
		t.Fatalf("StartedBy: first %q last %q final %q", first.StartedBy, last.StartedBy, rec.StartedBy)
	}
}

// A cancel at any point of step 2 removes the SSH key. A cancel that lands while the key is being created must not
// lose the key: VPC makes it, but the key list does not show it yet, so the tidy-up cannot find it by name (#112).
func TestCancelDuringStepTwoRemovesTheKey(t *testing.T) {
	for _, at := range []string{"CreateKey", "CreateWorker"} {
		t.Run(at, func(t *testing.T) {
			w, e := newWorld(t)
			ctx, cancel := context.WithCancel(context.Background())
			w.vpc.onCreate = func(call string) {
				if call == at {
					cancel()
				}
			}
			rec, err := e.Move(ctx, testPlan(), Options{})
			if err == nil || rec.Outcome.ErrorCode != "move-cancelled" {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			if lo := w.vpc.leftovers(); len(lo) != 0 {
				t.Fatalf("left behind in VPC: %v", lo)
			}
			for _, en := range rec.Ledger.Entries {
				if en.State != store.EntryDeleted {
					t.Errorf("ledger entry not closed: %+v", en)
				}
			}
			if en, ok := ledgerEntry(rec, "ssh-key"); !ok || en.ID == "" {
				t.Errorf("the ledger must hold the key's id: %+v", en)
			}
		})
	}
}

func ledgerEntry(rec store.Record, typ string) (store.Entry, bool) {
	for _, en := range rec.Ledger.Entries {
		if en.Type == typ {
			return en, true
		}
	}
	return store.Entry{}, false
}

func TestTheSourceSurvivesTheFirstSave(t *testing.T) {
	var first store.Record
	n := 0
	_, e := newWorld(t)
	ref := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	rec, err := e.Move(context.Background(), testPlan(), Options{Source: ref, OnRecord: func(r store.Record) {
		if n == 0 {
			first = r
		}
		n++
	}})
	if err != nil {
		t.Fatal(err)
	}
	if first.Source == nil || *first.Source != *ref || rec.Source == nil || *rec.Source != *ref {
		t.Fatalf("Source: first %+v final %+v", first.Source, rec.Source)
	}
}
