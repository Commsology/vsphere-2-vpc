package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const (
	ovaTestURL  = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRETSIG123&X-Amz-Expires=3600"
	ovaTestBare = "https://s3.eu-de.example/bucket/web01.ova"
)

// fakeOVAWorker is the fake worker that can also fetch an OVA. The fetch it reports is a script of statuses, consumed
// one per poll with the last repeating; by default the first poll says running and the second says done.
type fakeOVAWorker struct {
	*fakeWorker

	omu          sync.Mutex
	fetches      []worker.OVAFetch
	startErr     error
	statuses     []worker.OVAStatus
	statusErr    error
	cleanups     int
	cleanupErr   error
	cleanupCtxOK []bool
	onStart      func()
}

func (f *fakeOVAWorker) StartOVAFetch(ctx context.Context, fetch worker.OVAFetch) error {
	if err := f.w.log("StartOVAFetch"); err != nil {
		return err
	}
	f.omu.Lock()
	f.fetches = append(f.fetches, fetch)
	f.omu.Unlock()
	if f.onStart != nil {
		f.onStart()
	}
	return f.startErr
}

func (f *fakeOVAWorker) OVAStatus(ctx context.Context) (worker.OVAStatus, error) {
	f.w.log("OVAStatus")
	if f.statusErr != nil {
		return worker.OVAStatus{}, f.statusErr
	}
	f.omu.Lock()
	defer f.omu.Unlock()
	if len(f.statuses) == 0 {
		f.statuses = []worker.OVAStatus{{Phase: "download", Bytes: 10, Total: 100}, f.doneStatus()}
	}
	s := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return s, nil
}

// doneStatus is a finished fetch that wrote every disk of the last fetch started.
func (f *fakeOVAWorker) doneStatus() worker.OVAStatus {
	st := worker.OVAStatus{Done: true, Phase: "done"}
	if n := len(f.fetches); n > 0 {
		for _, d := range f.fetches[n-1].Disks {
			st.Disks = append(st.Disks, worker.OVADiskDone{Device: d.Device, Bytes: 30 << 30})
			st.Bytes += 30 << 30
		}
		st.Total = st.Bytes
	}
	return st
}

func (f *fakeOVAWorker) RemoveOVAScratch(ctx context.Context) error {
	f.omu.Lock()
	f.cleanups++
	f.cleanupCtxOK = append(f.cleanupCtxOK, ctx.Err() == nil)
	f.omu.Unlock()
	_ = f.w.log("RemoveOVAScratch")
	return f.cleanupErr
}

func (f *fakeOVAWorker) fetched() []worker.OVAFetch {
	f.omu.Lock()
	defer f.omu.Unlock()
	return append([]worker.OVAFetch(nil), f.fetches...)
}

func ovaTestPlan() plan.Plan {
	p := testPlan()
	p.Kind = plan.SourceOVA
	p.VM = plan.Source{Name: "web01"}
	p.Target.IP = "10.0.0.50"
	p.Worker.ScratchGB = 100
	p.OVA = &plan.OVA{URL: ovaTestURL, TotalFileBytes: 20 << 30}
	p.Disks = []plan.Disk{
		{Name: "web01-disk1.vmdk", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose"},
		{Name: "web01-disk2.vmdk", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
	}
	return p
}

func ovaWindowsPlan() plan.Plan {
	p := ovaTestPlan()
	p.Guest = plan.Guest{Family: "windows", OS: "Microsoft Windows Server 2022 (64-bit)", Firmware: "efi"}
	p.Target.Profile, p.Target.SSHKey, p.Target.StockImage = "bx3d-2x10", "winkey", imgWinName
	return p
}

// newOVAWorld is a world whose engine has no vCenter and no reader, so any call to a source would panic, and whose
// worker can fetch an OVA.
func newOVAWorld(t *testing.T) (*world, *fakeOVAWorker, *Engine) {
	t.Helper()
	w, _ := newWorld(t)
	ow := &fakeOVAWorker{fakeWorker: w.worker}
	n := 0
	e := New(Deps{
		VPC: w.vpc, Store: w.st,
		ResolveOVA: func(ctx context.Context, rawURL string) (string, error) { return "93.184.216.34", nil },
		NewKey:     func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-ed25519 AAAA test"}, nil },
		NewRSAKey:  func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test"}, nil },
		Dial:       func(ip string, kp worker.KeyPair) Worker { return ow },
		Probe:      func(ctx context.Context, addr string) error { w.log("Probe:" + addr); return w.probeErr },
		Now:        time.Now,
		NewID:      func() string { n++; return "r" + string(rune('0'+n)) },
		NamePrefix: "v2v-t",
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second},
	})
	return w, ow, e
}

var ovaSteps11 = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "6-fetch", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}

func TestOVAMoveRunsFetchInPlaceOfSnapshotAndCopyThenTheColdConvertOnward(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(ovaSteps11, " ") {
		t.Fatalf("steps %s", got)
	}
	mustBefore(t, w, "AttachVolume", "StartOVAFetch")
	mustBefore(t, w, "StartOVAFetch", "StartInPlace")
	mustBefore(t, w, "StartInPlace", "CreateTarget")
	for _, call := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "Upload", "StartReader", "Forward"} {
		if w.count(call) != 0 {
			t.Errorf("an OVA move has no source and no reader, but %s was called", call)
		}
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if rec.Outcome.TargetInstanceID == "" {
		t.Fatal("no new server")
	}
	// the fetch writes each disk onto the device of its own volume, boot disk first
	f := ow.fetched()
	if len(f) != 1 || len(f[0].Disks) != 2 || f[0].Disks[0].File != "web01-disk1.vmdk" || f[0].Disks[1].File != "web01-disk2.vmdk" {
		t.Fatalf("fetches %+v", f)
	}
	if f[0].URL != ovaTestURL || f[0].TotalBytes != 20<<30 || f[0].ScratchBytes != 100<<30 {
		t.Fatalf("fetch %+v", f[0])
	}
	if want := w.worker.inPlaceDevs; len(want) != 2 || want[0] != f[0].Disks[0].Device || want[1] != f[0].Disks[1].Device {
		t.Fatalf("the fetch wrote %v but the conversion reads %v", f[0].Disks, want)
	}
	// like the copy step, each disk written is a pass with its bytes
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "web01-disk1.vmdk" || rec.Passes[0].Bytes != 30<<30 {
		t.Fatalf("passes %+v", rec.Passes)
	}
}

func TestOVAMoveGivesTheWorkerAScratchVolumeSizedFromThePlanAndDeletesItWithTheWorker(t *testing.T) {
	w, _, e := newOVAWorld(t)
	if _, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	if got := w.vpc.workerSpec.ScratchGB; got != 100 {
		t.Fatalf("scratch GB %d", got)
	}
	if w.vpc.byName("v2v-t-o1-worker-scratch") != nil {
		t.Fatal("the scratch volume must be deleted with the worker")
	}
	p := ovaTestPlan()
	p.Worker.ScratchGB = 0
	w, _, e = newOVAWorld(t)
	if _, err := e.Move(context.Background(), p, Options{ID: "o2"}); err != nil {
		t.Fatal(err)
	}
	if got := w.vpc.workerSpec.ScratchGB; got != plan.DefaultScratchGB {
		t.Fatalf("with no setting the scratch is %d GB, want %d", got, plan.DefaultScratchGB)
	}
}

func TestAVSphereMoveGivesItsWorkerNoScratchVolume(t *testing.T) {
	w, e := newWorld(t)
	if _, err := e.Move(context.Background(), testPlan(), Options{ID: "v1"}); err != nil {
		t.Fatal(err)
	}
	if w.vpc.workerSpec.ScratchGB != 0 {
		t.Fatalf("scratch GB %d", w.vpc.workerSpec.ScratchGB)
	}
}

func TestOVAFetchSendsTheChecksumTheDiskDevicesAndNothingElseSecret(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	p := ovaTestPlan()
	p.OVA.SHA256 = strings.Repeat("ab", 32)
	if _, err := e.Move(context.Background(), p, Options{ID: "o1"}); err != nil {
		t.Fatalf("%v\n%v", err, w.calls)
	}
	if got := ow.fetched()[0].SHA256; got != strings.Repeat("ab", 32) {
		t.Fatalf("sha256 %q", got)
	}
}

func TestOVAChecksumMismatchFailsTheFetchStepAndTheMoveRemovesEverything(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ow.statuses = []worker.OVAStatus{{Done: true, ExitCode: 3, Tail: "sha256 mismatch: want aa11 got bb22"}}
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ova-checksum-mismatch" {
		t.Fatalf("err %v", err)
	}
	o := rec.Outcome
	if o.Status != store.StatusFailed || o.FailedStep != "6-fetch" || o.ErrorCode != "ova-checksum-mismatch" ||
		!strings.Contains(o.Error, "aa11") || !strings.Contains(o.Error, "bb22") {
		t.Fatalf("outcome %+v", o)
	}
	if w.count("StartInPlace") != 0 || w.count("CreateTarget") != 0 {
		t.Fatalf("nothing may be converted or created after a bad checksum: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if got := w.vpc.target(); got != nil {
		t.Fatal("a new server exists")
	}
	for _, en := range rec.Ledger.Entries {
		if en.State != store.EntryDeleted {
			t.Errorf("ledger entry %s %s is %s", en.Type, en.Name, en.State)
		}
	}
}

func TestOVAScratchIsRemovedAfterTheFetchOnSuccessAndOnFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []worker.OVAStatus
		startErr error
	}{
		"success":      {},
		"fetch failed": {statuses: []worker.OVAStatus{{Done: true, ExitCode: 4, Tail: "curl: (22) 403"}}},
		"start failed": {startErr: errors.New("could not start the OVA fetch: no scratch device")},
	} {
		t.Run(name, func(t *testing.T) {
			w, ow, e := newOVAWorld(t)
			ow.statuses, ow.startErr = tc.statuses, tc.startErr
			_, _ = e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
			if ow.cleanups != 1 {
				t.Fatalf("scratch removed %d times: %v", ow.cleanups, w.calls)
			}
			mustBefore(t, w, "RemoveOVAScratch", "DeleteInstance:worker")
			if w.count("StartInPlace") > 0 {
				mustBefore(t, w, "RemoveOVAScratch", "StartInPlace")
			}
		})
	}
}

func TestOVAScratchIsRemovedWhenTheMoveIsCancelledDuringTheFetchAndWithAContextThatIsNotCancelled(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	ow.statuses = []worker.OVAStatus{{Phase: "download", Bytes: 1, Total: 100}}
	ow.onStart = cancel
	rec, err := e.Move(ctx, ovaTestPlan(), Options{ID: "o1"})
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ow.cleanups != 1 || !ow.cleanupCtxOK[0] {
		t.Fatalf("cleanups %d, contexts alive %v", ow.cleanups, ow.cleanupCtxOK)
	}
	if left := w.vpc.leftovers(); len(left) != 0 || w.vpc.target() != nil {
		t.Fatalf("left behind: %v", left)
	}
}

func TestOVATidyUpDeletesTheWorkerAndWithItTheScratchVolume(t *testing.T) {
	w, _, e := newOVAWorld(t)
	id := crashedAtOVA(t, w, e, ovaTestPlan(), stepFetch)
	if w.vpc.byName("v2v-t-"+id+"-worker-scratch") == nil {
		t.Fatal("the worker has no scratch volume before the tidy-up")
	}
	if err := e.Tidy(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind after the tidy-up: %v", left)
	}
}

// crashedAtOVA runs an OVA move up to the start of a step and stops there, as a dead control process would.
func crashedAtOVA(t *testing.T, w *world, e *Engine, p plan.Plan, stop string) string {
	t.Helper()
	e.d.NewKey = worker.NewKeyPair
	id := "rs1"
	r := newRun(e, context.Background(), Options{}, id)
	r.kind, r.sd = plan.SourceOVA, ovaSteps
	r.rec = store.Record{ID: id, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	r.led = newLedger(store.Ledger{}, r.setLedger, e.d.Now)
	r.save()
	for _, s := range r.stepList() {
		if s.name == stop {
			break
		}
		if err := r.step(s.name, func() error { return s.fn(p) }); err != nil {
			t.Fatalf("step %s: %v", s.name, err)
		}
	}
	r.mu.Lock()
	r.rec.Step = stop
	r.rec.Steps = append(r.rec.Steps, store.Step{Name: stop, Start: time.Now().UTC()})
	r.mu.Unlock()
	r.save()
	return id
}

func TestResumeAtFetchStartsTheFetchAgainAndGoesOn(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	id := crashedAtOVA(t, w, e, ovaTestPlan(), stepFetch)
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("resume: %v %+v\ncalls: %v", err, rec.Outcome, w.calls)
	}
	if n := len(ow.fetched()); n != 1 {
		t.Fatalf("the fetch was started %d times; a resumed fetch starts again once", n)
	}
	if ow.fetched()[0].URL != ovaTestURL {
		t.Fatal("the resumed fetch must send the plan's address again")
	}
	n := 0
	for _, s := range rec.Steps {
		if s.Name == stepFetch {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the interrupted fetch step must continue, not start a second entry; got %d", n)
	}
	for _, call := range []string{"HostAddresses", "Describe"} {
		if w.count(call) != 0 {
			t.Errorf("an OVA move has no source, but %s was called", call)
		}
	}
	if w.count("StartInPlace") != 1 || w.vpc.target() == nil {
		t.Fatalf("the move did not go on to convert and create the server: %v", w.calls)
	}
}

func TestResumeOfAnOVAMoveBeforeTheFetchRefusesLikeAnyEarlyStep(t *testing.T) {
	w, _, e := newOVAWorld(t)
	id := crashedAtOVA(t, w, e, ovaTestPlan(), stepAttach)
	_, err := e.Resume(context.Background(), id, Options{})
	if help.CodeOf(err) != "resume-step-not-resumable" {
		t.Fatalf("err %v", err)
	}
}

func TestOVAMoveChecksTheGuestOperatingSystemAndRunsTheGuestFixesAsForVSphere(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if err != nil {
		t.Fatal(err)
	}
	if w.count("InspectGuest") != 1 || w.count("FixGuest") != 1 || ow.fixDev == "" {
		t.Fatalf("the OS check and the guest fixes must run: %v", w.calls)
	}
	mustBefore(t, w, "InspectGuest", "FixGuest")
	found := false
	for _, n := range rec.Notes {
		found = found || strings.Contains(n, "matching the stock image")
	}
	if !found {
		t.Fatalf("no note that the operating system matches: %v", rec.Notes)
	}
	// a Linux OVA has no MAC addresses to carry, so the guest's network files are read to rewrite them, as for a backup
	if w.count("ReadGuestNet") != 1 {
		t.Fatalf("the guest's network was not read: %v", w.calls)
	}
}

func TestOVAWindowsGuestRunsTheWindowsFixes(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	w.vpc.imageOS = imgWinStock
	rec, err := e.Move(context.Background(), ovaWindowsPlan(), Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v %+v\n%v", err, rec.Outcome, w.calls)
	}
	if len(ow.fixWinDevs) != 2 || w.count("FixGuest") != 0 {
		t.Fatalf("Windows fixes %v, calls %v", ow.fixWinDevs, w.calls)
	}
}

func TestOVAGuestMismatchFallsBackAndDeletesEverythingWithoutTouchingASource(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "guest-os-disk-mismatch" {
		t.Fatalf("err %v", err)
	}
	o := rec.Outcome
	if o.Status != store.StatusFellBack || o.FailedStep != "7-convert" {
		t.Fatalf("outcome %+v", o)
	}
	if w.count("FixGuest") != 0 || w.count("CreateTarget") != 0 {
		t.Fatalf("the guest must not be fixed after a refused conversion: %v", w.calls)
	}
	for _, call := range []string{"PowerOn", "Finish", "Describe", "Prepare"} {
		if w.count(call) != 0 {
			t.Errorf("the fall-back of an OVA move calls no source, but %s was called", call)
		}
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("a fall-back deletes everything the move made, left: %v", left)
	}
	if w.vpc.byName("v2v-t-o1-boot") != nil || w.vpc.byName("v2v-t-o1-data0") != nil {
		t.Fatal("the target volumes must be deleted, not kept")
	}
	if o.TargetInstanceID != "" {
		t.Fatalf("target %q", o.TargetInstanceID)
	}
}

func TestOVAFallBackAfterTheServerWasMadeDeletesTheServerAndItsVolumes(t *testing.T) {
	w, _, e := newOVAWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "10-confirm" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if left := w.vpc.leftovers(); len(left) != 0 || w.vpc.target() != nil {
		t.Fatalf("left: %v", left)
	}
	if w.vpc.byName("v2v-t-o1-boot") != nil {
		t.Fatal("the target volumes must be deleted")
	}
	if rec.Outcome.TargetInstanceID != "" || rec.Outcome.TargetIP != "" {
		t.Fatalf("the removed server is still named: %+v", rec.Outcome)
	}
}

func TestOVAHooksRunAtTheRightPlaces(t *testing.T) {
	w, _, e := newOVAWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	p := ovaTestPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	mustBefore(t, w, "Hook:beforeFirstCopy", "StartOVAFetch")
	mustBefore(t, w, "SerialConsole", "Hook:afterAnswer")
	if fh.ran("afterFallBack") != 0 {
		t.Fatal("no fall-back, so no afterFallBack hook")
	}
	if got := strings.Join(hookRunsOf(rec), " "); got != "beforeFirstCopy:drain afterAnswer:smoke" {
		t.Fatalf("hook runs %s", got)
	}
}

func TestOVABeforeFirstCopyHookFailureStopsTheMoveBeforeTheFetch(t *testing.T) {
	w, _, e := newOVAWorld(t)
	fh := newFakeHooks(w)
	fh.exit["beforeFirstCopy"] = 1
	e.d.Hooks = fh
	p := ovaTestPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if help.CodeOf(err) != "hook-failed" || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StartOVAFetch") != 0 {
		t.Fatal("the fetch started after a failed hook")
	}
}

func TestOVAAfterFallBackHookRunsAfterAFallBackAndAfterAnswerFailureIsOnlyAWarning(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	fh := newFakeHooks(w)
	e.d.Hooks = fh
	ow.guest = worker.GuestOS{Distro: "rhel", Product: "Red Hat Enterprise Linux 9.3", Major: 9}
	p := ovaTestPlan()
	p.Hooks = coldHooks()
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if fh.ran("afterFallBack") != 1 || fh.ran("afterAnswer") != 0 {
		t.Fatalf("hooks %v", hookRunsOf(rec))
	}

	w2, _, e2 := newOVAWorld(t)
	fh2 := newFakeHooks(w2)
	fh2.exit["afterAnswer"] = 2
	e2.d.Hooks = fh2
	rec, err = e2.Move(context.Background(), p, Options{ID: "o2"})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || len(rec.Warnings) == 0 {
		t.Fatalf("err %v outcome %+v warnings %v", err, rec.Outcome, rec.Warnings)
	}
}

func TestOVAMoveNeedsAWorkerThatCanFetch(t *testing.T) {
	w, e := newWorld(t)
	e.d.Source = nil // no source: an OVA move has none
	e.d.ResolveOVA = func(context.Context, string) (string, error) { return "93.184.216.34", nil }
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "worker-no-ova-support" || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestOVAMoveIsRefusedWhenWarm(t *testing.T) {
	_, _, e := newOVAWorld(t)
	_, err := e.MoveWarm(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if err == nil {
		t.Fatal("an OVA move is always cold")
	}
}

// ---- the URL's query never reaches a log, a record or a message ----

const ovaSecretSig = "SECRETSIG123"

func assertNoQuery(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range []string{ovaSecretSig, "X-Amz-Signature=", "X-Amz-Expires"} {
		if strings.Contains(text, leak) {
			t.Errorf("%s shows the URL's query (%q):\n%s", what, leak, text)
		}
	}
}

func TestACurlErrorThatEchoesTheURLIsRedactedInLogsRecordsAndMessages(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ow.statuses = []worker.OVAStatus{{Done: true, ExitCode: 4, Tail: "curl: (22) The requested URL returned error: 403 for " + ovaTestURL}}
	var logs []string
	var mu sync.Mutex
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }})
	if help.CodeOf(err) != "ova-download-failed" {
		t.Fatalf("err %v", err)
	}
	assertNoQuery(t, "the returned error", err.Error())
	assertNoQuery(t, "the outcome", rec.Outcome.Error)
	for _, s := range rec.Steps {
		assertNoQuery(t, "step "+s.Name, s.Err)
	}
	assertNoQuery(t, "the log", strings.Join(logs, "\n"))
	assertNoQuery(t, "the notes", strings.Join(rec.Notes, "\n"))
	assertNoQuery(t, "the warnings", strings.Join(rec.Warnings, "\n"))
	if !strings.Contains(rec.Outcome.Error, "403") || !strings.Contains(rec.Outcome.Error, ovaTestBare) {
		t.Fatalf("the error should still say what happened: %s", rec.Outcome.Error)
	}
	_ = w
}

func TestTheConversionLogOfAnOVAMoveIsRedactedToo(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ow.convLog = "reading " + ovaTestURL + " done"
	if _, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	p, _ := w.st.LogPath("o1", "convert.log")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	assertNoQuery(t, "convert.log", string(b))
	if !strings.Contains(string(b), "****") {
		t.Fatalf("convert.log: %s", b)
	}
}

func TestEveryLogLineOfAnOVAMoveIsFilteredEvenWhenItQuotesTheURL(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	ow.statuses = []worker.OVAStatus{{Phase: "download", Bytes: 5, Total: 10, Tail: "fetching " + ovaTestURL}, {Done: true, Phase: "done"}}
	ow.onStart = func() {}
	var logs []string
	var mu sync.Mutex
	_, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }})
	if err != nil {
		t.Fatalf("%v %v", err, w.calls)
	}
	assertNoQuery(t, "the log", strings.Join(logs, "\n"))
}

func TestARecordedFailureOfAnotherStepThatQuotesTheURLIsRedactedToo(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	w.fail["StartOVAFetch"] = errors.New("ssh: could not run for " + ovaTestURL)
	_ = ow
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if err == nil {
		t.Fatal("must fail")
	}
	assertNoQuery(t, "the returned error", err.Error())
	assertNoQuery(t, "the outcome", rec.Outcome.Error)
	for _, s := range rec.Steps {
		assertNoQuery(t, "step "+s.Name, s.Err)
	}
}

func TestOVAPlanWithADiskFileNameTheWorkerWouldRefuseFailsAtStepOneBeforeAnythingIsMade(t *testing.T) {
	w, _, e := newOVAWorld(t)
	p := ovaTestPlan()
	p.Disks[1].Name = "../etc/passwd"
	rec, err := e.Move(context.Background(), p, Options{ID: "o1"})
	if help.CodeOf(err) != "ova-disk-name-unsafe" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateWorker") != 0 {
		t.Fatalf("a worker was made: %v", w.calls)
	}
}

// ---- the destination is checked again when the fetch starts ----

func TestTheFetchIsPinnedToTheAddressTheControlSideChecked(t *testing.T) {
	_, ow, e := newOVAWorld(t)
	if _, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"}); err != nil {
		t.Fatal(err)
	}
	if got := ow.fetched()[0].IP; got != "93.184.216.34" {
		t.Fatalf("the worker was given address %q", got)
	}
}

func TestAURLThatResolvesToARefusedAddressIsRefusedAtStepOneBeforeAnythingIsMade(t *testing.T) {
	w, _, e := newOVAWorld(t)
	e.d.ResolveOVA = func(ctx context.Context, rawURL string) (string, error) {
		return "", help.Errorf("ova-url-refused", ova.SafeURL(rawURL))
	}
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ova-url-refused" || rec.Outcome.FailedStep != "1-plan-check" || w.count("CreateWorker") != 0 {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	assertNoQuery(t, "the error", err.Error())
}

func TestAURLThatNowResolvesToARefusedAddressFailsTheFetchStepAndNothingIsFetched(t *testing.T) {
	w, ow, e := newOVAWorld(t)
	calls := 0
	e.d.ResolveOVA = func(ctx context.Context, rawURL string) (string, error) {
		calls++
		if calls == 1 {
			return "93.184.216.34", nil // the plan check
		}
		return "", help.Errorf("ova-url-refused", ova.SafeURL(rawURL)) // the fetch, hours later: DNS now points at the metadata address
	}
	rec, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1"})
	if help.CodeOf(err) != "ova-url-refused" || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if len(ow.fetched()) != 0 || w.count("StartOVAFetch") != 0 {
		t.Fatal("the fetch must not start")
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestAFetchThatStaysAtOneProgressFigureStillLogsThatItIsWriting(t *testing.T) {
	_, ow, e := newOVAWorld(t)
	stuck := worker.OVAStatus{Phase: "write", Bytes: 99 << 30, Total: 100 << 30}
	ow.statuses = []worker.OVAStatus{stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, stuck, {Done: true, Phase: "done"}}
	var mu sync.Mutex
	var logs []string
	if _, err := e.Move(context.Background(), ovaTestPlan(), Options{ID: "o1", Log: func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() }}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "still in the write phase") {
			n++
		}
	}
	if n == 0 {
		t.Fatalf("no sign of life while the figure stood still:\n%s", strings.Join(logs, "\n"))
	}
}
