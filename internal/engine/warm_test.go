package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const mib = int64(1) << 20

// ---- a fake clock: After moves the time on and fires at once, so a test runs hours of timer in no time ----

type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	maxWait time.Duration
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	if d > c.maxWait {
		c.maxWait = d
	}
	c.t = c.t.Add(d)
	now := c.t
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- now
	return ch
}

// ---- a running vSphere VM: each snapshot holds the disks as they are now, with a new change ID ----

type taken struct {
	snap vsphere.MoveSnapshot
	at   time.Time
}

type warmSource struct {
	*fakeSource
	clock *fakeClock

	smu      sync.Mutex
	live     []vsphere.SnapshotDisk
	attempts int         // Snapshot calls; snapshot k is named sk, and PrepareWarm's is s0
	tried    []time.Time // when each Snapshot call was made, by attempt (index 0 is PrepareWarm)
	taken    []taken
	// changes says what changed in snapshot k on a disk; nil means one 64 MiB area at offset k*64 MiB
	changes    func(k int, key int32) *vsphere.Changes
	stopMethod vsphere.StopMethod
	tools      bool
	stopAt     time.Time
	// onSnapshot runs before Snapshot call k (k from 1); onStop runs inside Stop
	onSnapshot func(k int)
	onStop     func()
	onRemove   func(name string)
}

func defaultArea(k int) []vsphere.Area {
	return []vsphere.Area{{Offset: int64(k) * 64 * mib, Length: 64 * mib}}
}

func snapNumber(name string) int {
	var k int
	fmt.Sscanf(name, "s%d", &k)
	return k
}

func (s *warmSource) take(moref, moveID string, k int) vsphere.MoveSnapshot {
	s.smu.Lock()
	defer s.smu.Unlock()
	disks := make([]vsphere.SnapshotDisk, len(s.live))
	for i, d := range s.live {
		d.ChangeID = fmt.Sprintf("52 aa/%d", k)
		disks[i] = d
	}
	snap := vsphere.MoveSnapshot{VM: moref, Moref: fmt.Sprintf("snapshot-%d", k), Name: fmt.Sprintf("s%d", k), MoveID: moveID, Disks: disks}
	s.taken = append(s.taken, taken{snap, s.clock.Now()})
	return snap
}

func (s *warmSource) PrepareWarm(ctx context.Context, moref, moveID string) (source.Prepared, error) {
	if err := s.w.log("PrepareWarm"); err != nil {
		return source.Prepared{}, err
	}
	s.smu.Lock()
	s.tried = append(s.tried, s.clock.Now())
	s.smu.Unlock()
	p := source.Prepared{MoRef: moref, MoveID: moveID, Snapshot: s.take(moref, moveID, 0), EnabledTracking: !s.info.ChangeTracking}
	s.mu.Lock()
	s.prepared = append(s.prepared, p)
	s.mu.Unlock()
	return p, nil
}

func (s *warmSource) Snapshot(ctx context.Context, p source.Prepared) (vsphere.MoveSnapshot, error) {
	s.smu.Lock()
	s.attempts++
	k := s.attempts
	hook := s.onSnapshot
	s.smu.Unlock()
	if hook != nil {
		hook(k)
	}
	s.smu.Lock()
	s.tried = append(s.tried, s.clock.Now())
	s.smu.Unlock()
	if err := s.w.log("Snapshot"); err != nil {
		return vsphere.MoveSnapshot{}, err
	}
	return s.take(p.MoRef, p.MoveID, k), nil
}

func (s *warmSource) Changes(ctx context.Context, cur vsphere.MoveSnapshot, prev *vsphere.MoveSnapshot, key int32) (vsphere.Changes, error) {
	from := "nil"
	if prev != nil {
		from = prev.Name
	}
	if err := s.w.log(fmt.Sprintf("Changes:%s<-%s:%d", cur.Name, from, key)); err != nil {
		return vsphere.Changes{}, err
	}
	k := snapNumber(cur.Name)
	if s.changes != nil {
		if c := s.changes(k, key); c != nil {
			return *c, nil
		}
	}
	return vsphere.Changes{Areas: defaultArea(k)}, nil
}

func (s *warmSource) DiskFileAt(ctx context.Context, moref string, snap vsphere.MoveSnapshot, key int32) (nfc.DiskFile, error) {
	if err := s.w.log(fmt.Sprintf("DiskFileAt:%s:%d", snap.Name, key)); err != nil {
		return nfc.DiskFile{}, err
	}
	d, ok := snap.Disk(key)
	if !ok {
		return nfc.DiskFile{}, fmt.Errorf("no disk %d in %s", key, snap.Name)
	}
	return nfc.DiskFile{Path: fmt.Sprintf("[ds] vm/disk-%d.vmdk@%s", key, snap.Name), Size: d.CapacityBytes}, nil
}

func (s *warmSource) RemoveSnapshot(ctx context.Context, snap vsphere.MoveSnapshot) error {
	if s.onRemove != nil {
		s.onRemove(snap.Name)
	}
	return s.w.log("RemoveSnapshot:" + snap.Name)
}

func (s *warmSource) Stop(ctx context.Context, moref string, wait time.Duration) (vsphere.StopMethod, error) {
	s.smu.Lock()
	s.stopAt = s.clock.Now()
	hook := s.onStop
	s.smu.Unlock()
	if hook != nil {
		hook()
	}
	err := s.w.log("Stop")
	// as VVM's StopGuest: cancelled while it waits, it answers with no method, though the guest may still stop
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return s.stopMethod, nil
}

func (s *warmSource) ToolsRunning(ctx context.Context, moref string) (bool, error) {
	s.w.log("ToolsRunning")
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.tools, nil
}

func (s *warmSource) setLive(f func([]vsphere.SnapshotDisk) []vsphere.SnapshotDisk) {
	s.smu.Lock()
	s.live = f(s.live)
	s.smu.Unlock()
}

func (s *warmSource) snap(name string) (taken, bool) {
	s.smu.Lock()
	defer s.smu.Unlock()
	for _, t := range s.taken {
		if t.snap.Name == name {
			return t, true
		}
	}
	return taken{}, false
}

// ---- a worker whose readers report the bytes of their own job and take time at a set rate ----

type wjob struct {
	job          reader.Job
	polls        int
	done         bool
	bytes        int64
	differ, frst int64
	started      time.Time
}

type warmWorker struct {
	*fakeWorker
	clock *fakeClock
	rate  float64 // bytes per second

	jmu         sync.Mutex
	wjobs       []*wjob
	overlaps    int
	differ      []int64 // what each compare reader reports, in order; 0 after the list
	firstDiffer int64
	compares    int
	onStart     func(j reader.Job)
	// onStatus runs on every ReaderStatus poll, with no lock held
	onStatus func()
	// stuck readers report running, never done, while their device is listed; silent devices give no status
	stuck  map[string]bool
	silent map[string]bool
	// skew is how far the worker's clock runs ahead of the control side's; noPassID makes statuses name no pass,
	// as a reader built before pass ids would
	skew     time.Duration
	noPassID bool
	// the boot disk's copy reader of snapshot frozenSnap reports running with a status time that never changes, as a
	// reader whose process died; that of slowSnap reports running with a fresh status time, and each poll of it moves
	// the clock on by slowStep, as a live reader that is slow
	frozenSnap, slowSnap string
	slowStep             time.Duration
}

func snapOf(j reader.Job) string {
	if i := strings.LastIndex(j.Path, "@"); i >= 0 {
		return j.Path[i+1:]
	}
	return "s0"
}

func (f *warmWorker) StartReader(ctx context.Context, j reader.Job) error {
	if err := f.w.log("StartReader"); err != nil {
		return err
	}
	var err error
	if j.Compare {
		err = f.w.log("Compare:" + snapOf(j))
	} else {
		err = f.w.log("Read:" + snapOf(j))
	}
	if err != nil {
		return err
	}
	f.jmu.Lock()
	for _, o := range f.wjobs {
		if o.job.Device == j.Device && !o.done {
			f.overlaps++
		}
	}
	f.wjobs = append(f.wjobs, &wjob{job: j, started: f.clock.Now().Add(f.skew)})
	hook := f.onStart
	f.jmu.Unlock()
	if hook != nil {
		hook(j)
	}
	return nil
}

func jobBytes(j reader.Job) int64 {
	if j.Whole {
		return j.Size
	}
	var n int64
	for _, a := range j.Areas {
		n += a.Length
	}
	return n
}

func (f *warmWorker) ReaderStatus(ctx context.Context, device string) (reader.Status, error) {
	if err := f.w.log("ReaderStatus:" + device); err != nil {
		return reader.Status{}, err
	}
	f.jmu.Lock()
	hook := f.onStatus
	f.jmu.Unlock()
	if hook != nil {
		hook()
	}
	f.fakeWorker.mu.Lock()
	msg := f.readerErr[device]
	f.fakeWorker.mu.Unlock()
	f.jmu.Lock()
	defer f.jmu.Unlock()
	if f.silent[device] {
		return reader.Status{}, errors.New("the worker does not answer")
	}
	var cur *wjob
	for _, j := range f.wjobs {
		if j.job.Device == "/dev/"+device {
			cur = j
		}
	}
	if cur == nil {
		return reader.Status{}, errors.New("the reader has not written a status yet")
	}
	st := reader.Status{Total: cur.job.Size, FirstDiffer: -1, Started: cur.started, PassID: cur.job.PassID}
	if f.noPassID {
		st.PassID = ""
	}
	if msg != "" {
		st.Err = msg
		cur.done = true
		return st, nil
	}
	if bootJob := !cur.job.Compare && strings.Contains(cur.job.Path, "disk-2000"); bootJob && snapOf(cur.job) == f.frozenSnap {
		st.Updated = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
		return st, nil
	} else if bootJob && snapOf(cur.job) == f.slowSnap {
		f.clock.Add(f.slowStep)
		st.Updated = f.clock.Now()
		return st, nil
	}
	cur.polls++
	if cur.polls < 2 || f.stuck[strings.TrimPrefix(cur.job.Device, "/dev/")] {
		return st, nil
	}
	if !cur.done {
		cur.done, cur.bytes, cur.frst = true, jobBytes(cur.job), -1
		if cur.job.Compare {
			if f.compares < len(f.differ) && f.differ[f.compares] > 0 {
				cur.differ, cur.frst = f.differ[f.compares], f.firstDiffer
			}
			f.compares++
		}
		f.clock.Add(time.Duration(float64(cur.bytes) / f.rate * float64(time.Second)))
	}
	st.Done, st.BytesRead, st.Differ, st.FirstDiffer = true, cur.bytes, cur.differ, cur.frst
	if cur.job.ClearTail {
		st.Cleared = 8192
	}
	return st, nil
}

// reads are the copy jobs (not compare) that read from snapshot name.
func (f *warmWorker) reads(name string) []reader.Job {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	var out []reader.Job
	for _, j := range f.wjobs {
		if !j.job.Compare && snapOf(j.job) == name {
			out = append(out, j.job)
		}
	}
	return out
}

func (f *warmWorker) compareJobs() []reader.Job {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	var out []reader.Job
	for _, j := range f.wjobs {
		if j.job.Compare {
			out = append(out, j.job)
		}
	}
	return out
}

// ---- the world of a warm move ----

type warmWorld struct {
	*world
	e     *Engine
	clock *fakeClock
	src   *warmSource
	wk    *warmWorker
}

func newWarmWorld(t *testing.T) *warmWorld {
	t.Helper()
	w, e := newWorld(t)
	w.source.info.PowerState = "poweredOn"
	w.source.info.ToolsRunning = true
	clk := newClock()
	src := &warmSource{fakeSource: w.source, clock: clk, stopMethod: vsphere.StoppedByShutdown, tools: true}
	for _, d := range w.source.info.Disks {
		src.live = append(src.live, vsphere.SnapshotDisk{Key: d.Key, CapacityBytes: d.CapacityBytes, DatastoreType: plan.DatastoreVMFS,
			File: fmt.Sprintf("[ds] vm/disk-%d.vmdk", d.Key)})
	}
	wk := &warmWorker{fakeWorker: w.worker, clock: clk, rate: float64(100 * mib)}
	e.d.Source = src
	e.d.Dial = func(string, worker.KeyPair) Worker { return wk }
	e.d.Now = clk.Now
	e.d.After = clk.After
	return &warmWorld{world: w, e: e, clock: clk, src: src, wk: wk}
}

func warmPlan() plan.Plan {
	p := testPlan()
	p.Mode = plan.ModeWarm
	p.Guest.ToolsRunning = true
	return p
}

const warmID = "w1"

func (ww *warmWorld) run(t *testing.T, p plan.Plan, opts Options) (store.Record, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return ww.runCtx(ctx, p, opts)
}

func (ww *warmWorld) runCtx(ctx context.Context, p plan.Plan, opts Options) (store.Record, error) {
	if opts.ID == "" {
		opts.ID = warmID
	}
	return ww.e.MoveWarm(ctx, p, opts)
}

func (ww *warmWorld) request(t *testing.T, name string) {
	t.Helper()
	if err := ww.st.SetRequest(warmID, name); err != nil {
		t.Error(err)
	}
}

// failNext makes the next call of this name fail once.
func (ww *warmWorld) failNext(call string, err error) {
	ww.mu.Lock()
	ww.fail[call] = err
	ww.mu.Unlock()
}

// exactly counts the calls with exactly this name.
func (ww *warmWorld) exactly(call string) int {
	ww.mu.Lock()
	defer ww.mu.Unlock()
	n := 0
	for _, c := range ww.calls {
		if c == call {
			n++
		}
	}
	return n
}

// nth is the index of the nth call (from 1) with this name, or -1.
func (ww *warmWorld) nth(call string, n int) int {
	ww.mu.Lock()
	defer ww.mu.Unlock()
	for i, c := range ww.calls {
		if c == call {
			if n--; n == 0 {
				return i
			}
		}
	}
	return -1
}

func (ww *warmWorld) powerOns() int {
	ww.source.mu.Lock()
	defer ww.source.mu.Unlock()
	return ww.source.powerOns
}

func mustOK(t *testing.T, ww *warmWorld, rec store.Record, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("move: %v\noutcome %+v\ncalls: %v", err, rec.Outcome, ww.calls)
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

func hasWarning(rec store.Record, part string) bool {
	for _, w := range rec.Warnings {
		if strings.Contains(w, part) {
			return true
		}
	}
	return false
}

// templateStart is the fixed text a help message starts with, before its first value.
func templateStart(code string) string {
	e, _ := help.Lookup(code)
	if i := strings.Index(e.Template, "%"); i >= 0 {
		return e.Template[:i]
	}
	return e.Template
}

func mustCancelled(t *testing.T, ww *warmWorld, rec store.Record, err error) {
	t.Helper()
	if err == nil || rec.Outcome.ErrorCode != "move-cancelled" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("want a cancelled move, got %v, outcome %+v\ncalls: %v", err, rec.Outcome, ww.calls)
	}
}

func vmUntouched(t *testing.T, ww *warmWorld) {
	t.Helper()
	if n := ww.exactly("Stop"); n != 0 {
		t.Errorf("the VM was stopped %d times; it must keep running", n)
	}
	if n := ww.powerOns(); n != 0 {
		t.Errorf("the VM was powered on %d times", n)
	}
}

// ---- tests ----

func TestMoveWarmRefusesAColdPlan(t *testing.T) {
	ww := newWarmWorld(t)
	rec, err := ww.run(t, testPlan(), Options{})
	if help.CodeOf(err) != "move-needs-warm" || rec.Outcome.ErrorCode != "move-needs-warm" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.count("CreateWorker") != 0 || ww.exactly("PrepareWarm") != 0 {
		t.Fatalf("nothing may be made for a refused plan: %v", ww.calls)
	}
}

func TestWarmRunsFirstCopyThenRepeatsOnTimer(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	var afterFirst *store.Warm
	var mu sync.Mutex
	rec, err := ww.run(t, warmPlan(), Options{OnRecord: func(r store.Record) {
		mu.Lock()
		defer mu.Unlock()
		if afterFirst == nil && r.Step == "6-repeat" && r.Warm != nil {
			c := *r.Warm
			afterFirst = &c
		}
	}})
	mustOK(t, ww, rec, err)
	want := []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-first-copy", "6-repeat", "7-catch-up", "8-stop",
		"9-final-pass", "10-convert", "11-detach", "12-vsi", "13-confirm", "14-finish"}
	if got := stepNames(rec); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("steps = %v", got)
	}
	if ww.exactly("PrepareWarm") != 1 {
		t.Fatalf("PrepareWarm must run once: %v", ww.calls)
	}
	mu.Lock()
	if afterFirst == nil || afterFirst.LastSnapshot == nil || afterFirst.LastSnapshot.Name != "s0" ||
		len(afterFirst.LastSnapshot.Disks) != 2 || afterFirst.LastSnapshot.Disks[0].ChangeID == "" {
		t.Errorf("after the first copy the record must hold its snapshot's disks and change IDs: %+v", afterFirst)
	}
	mu.Unlock()
	mustBefore(t, ww.world, "RemoveSnapshot:s0", "Snapshot")
	// the first copy is the cold copy, from the first snapshot, zero-fill rule unchanged
	first := ww.wk.reads("s0")
	if len(first) != 2 || !first[0].ZeroSkipped || first[1].ZeroSkipped {
		t.Errorf("first copy jobs %+v", first)
	}
	// the first copy clears what lies after each disk, once; the repeat passes and the compares never do (#581)
	for _, j := range first {
		if !j.ClearTail {
			t.Errorf("the first copy must clear the tail: %+v", j)
		}
	}
	// the repeats run on the timer, an hour apart
	s0, _ := ww.src.snap("s0")
	s1, ok1 := ww.src.snap("s1")
	s2, ok2 := ww.src.snap("s2")
	if !ok1 || !ok2 {
		t.Fatalf("two repeat passes were not made: %v", ww.calls)
	}
	for _, gap := range []time.Duration{s1.at.Sub(s0.at), s2.at.Sub(s1.at)} {
		if gap < time.Hour || gap > time.Hour+time.Minute {
			t.Errorf("a repeat pass ran %v after the one before; want an hour", gap)
		}
	}
	// each repeat reads only the areas that changed since the last snapshot
	for k, name := range []string{"s1", "s2"} {
		jobs := ww.wk.reads(name)
		if len(jobs) != 2 {
			t.Fatalf("pass %s jobs %+v", name, jobs)
		}
		for _, j := range jobs {
			if j.ClearTail {
				t.Errorf("pass %s job %+v must not clear the tail again", name, j)
			}
			if j.Whole || j.ZeroSkipped || len(j.Areas) != 1 || j.Areas[0] != defaultArea(k + 1)[0] {
				t.Errorf("pass %s job %+v must read only the changed area", name, j)
			}
		}
	}
	if ww.index(fmt.Sprintf("Changes:s2<-s1:%d", 2000)) < 0 {
		t.Errorf("the second pass must ask for the changes since the first: %v", ww.calls)
	}
	if ww.clock.maxWait > 5*time.Second {
		t.Errorf("the requests must be looked at every 5 s at most; a wait was %v", ww.clock.maxWait)
	}
	if len(rec.Passes) < 8 {
		t.Errorf("want a pass per disk per pass, got %d", len(rec.Passes))
	}
	if rec.Warm == nil || rec.Warm.Passes < 4 || rec.Warm.LastRate <= 0 {
		t.Errorf("warm state %+v", rec.Warm)
	}
	if left := ww.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestSwitchoverRequestDuringPassWaitsForPass(t *testing.T) {
	ww := newWarmWorld(t)
	asked := false
	ww.wk.onStart = func(j reader.Job) {
		if !asked && snapOf(j) == "s1" {
			asked = true
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if ww.wk.overlaps != 0 {
		t.Fatalf("a reader started on a device while another was still reading it (%d times)", ww.wk.overlaps)
	}
	if probe := ww.nth("Snapshot", 2); probe < 0 || ww.index("RemoveSnapshot:s1") > probe {
		t.Fatalf("the switchover's probe must wait for the pass to end: %v", ww.calls)
	}
	s1, _ := ww.src.snap("s1")
	s2, _ := ww.src.snap("s2")
	if s2.at.Sub(s1.at) >= time.Hour {
		t.Errorf("the switchover waited for the timer (%v); it starts when the pass ends", s2.at.Sub(s1.at))
	}
}

func TestCompareCheckRunsBeforeSwitchoverAndForcesFullCopyOnDifference(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.differ, ww.wk.firstDiffer = []int64{4096}, 8192
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	cmp := ww.wk.compareJobs()
	if len(cmp) != 2 {
		t.Fatalf("want a check after the first repeat and again after the full copy, got %d: %v", len(cmp), ww.calls)
	}
	boot := ww.wk.reads("s0")[0].Device
	for i, j := range cmp {
		want := fmt.Sprintf("s%d", i+1)
		if !j.Whole || !j.Compare || j.Device != boot || snapOf(j) != want || !strings.Contains(j.Path, "disk-2000") {
			t.Errorf("check %d %+v must read the whole boot disk from %s and compare it with %s", i, j, want, boot)
		}
	}
	mustBefore(t, ww.world, "Compare:s1", "RemoveSnapshot:s1")
	mustBefore(t, ww.world, "Compare:s2", "RemoveSnapshot:s2")
	if !hasWarning(rec, help.Text("cbt-check-differs", "root", int64(4096), int64(8192))) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	for _, j := range ww.wk.reads("s2") {
		if !j.Whole {
			t.Errorf("after a difference every disk must be read whole: %+v", j)
		}
	}
	if probe := ww.nth("Snapshot", 3); probe < 0 || ww.index("Compare:s2") > probe {
		t.Fatalf("the switchover must wait for a check that passed: %v", ww.calls)
	}
	mustBefore(t, ww.world, "Compare:s2", "Stop")
}

func TestCatchUpStopsWhenPredictedUnderLimit(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.rate = float64(50 * mib)
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	// the first probe holds 20 GiB, about 7 minutes at 50 MiB/s; the second the usual 128 MiB, about 3 seconds
	ww.src.changes = func(k int, key int32) *vsphere.Changes {
		if k == 2 && key == 2000 {
			return &vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: 20 * gib}}}
		}
		return nil
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if len(ww.wk.reads("s2")) != 2 {
		t.Errorf("the first probe was over the limit, so it must be copied as a catch-up pass: %v", ww.calls)
	}
	if len(ww.wk.reads("s3")) != 0 {
		t.Errorf("the second probe was under the limit, so it must not be copied: %v", ww.calls)
	}
	mustBefore(t, ww.world, "RemoveSnapshot:s3", "Stop")
	if ww.exactly("Stop") != 1 || len(ww.wk.reads("s4")) != 2 {
		t.Errorf("want one stop and a final pass from s4: %v", ww.calls)
	}
	if rec.Warm.Stop == nil || rec.Warm.Stop.Method != "shutdown" {
		t.Errorf("stop %+v", rec.Warm.Stop)
	}
}

func TestCatchUpAbandonsAfterMaxPassesAndKeepsCopying(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.rate = float64(50 * mib)
	p := warmPlan()
	p.Warm = &plan.WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 2, StopWaitMinutes: 10}
	ww.src.changes = func(k int, key int32) *vsphere.Changes {
		if k >= 2 && k <= 4 && key == 2000 {
			return &vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: 20 * gib}}}
		}
		return nil
	}
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.request(t, "switchover")
		case 5:
			ww.request(t, "cancel")
		}
	}
	abandoned := false
	var mu sync.Mutex
	rec, err := ww.run(t, p, Options{OnRecord: func(r store.Record) {
		if r.Warm != nil && r.Warm.Switchover == "abandoned" {
			mu.Lock()
			abandoned = true
			mu.Unlock()
		}
	}})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	if len(ww.wk.reads("s2")) != 2 || len(ww.wk.reads("s3")) != 2 || len(ww.wk.reads("s4")) != 0 {
		t.Fatalf("want two catch-up passes (s2, s3) and the third probe not copied: %v", ww.calls)
	}
	if ww.index("RemoveSnapshot:s4") < 0 {
		t.Error("the abandoned probe must be removed")
	}
	if !hasWarning(rec, templateStart("catch-up-not-converging")) || !hasWarning(rec, "start switchover again when it is quieter") {
		t.Errorf("warnings %v", rec.Warnings)
	}
	mu.Lock()
	if !abandoned {
		t.Error("the record never said the switchover was abandoned")
	}
	mu.Unlock()
	// the hourly copies carry on: the next pass runs on the timer, not at once
	s1, _ := ww.src.snap("s1")
	s5, ok := ww.src.snap("s5")
	if !ok || len(ww.wk.reads("s5")) != 2 {
		t.Fatalf("no repeat pass after the abandon: %v", ww.calls)
	}
	if s5.at.Sub(s1.at) < time.Hour {
		t.Errorf("the pass after the abandon ran %v after the one before the switchover; want the timer", s5.at.Sub(s1.at))
	}
	if ok, _ := ww.st.Request(warmID, "switchover"); ok {
		t.Error("the switchover request must be cleared once it is answered")
	}
	if left := ww.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestSwitchoverRefusedWhenToolsStopped(t *testing.T) {
	ww := newWarmWorld(t)
	p := windowsPlan()
	p.Mode = plan.ModeWarm
	p.Guest.ToolsRunning = true
	ww.src.tools = false
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.request(t, "switchover")
		case 3:
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.run(t, p, Options{})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	if ww.exactly("ToolsRunning") == 0 {
		t.Error("Tools must be checked again just before the stop")
	}
	if !hasWarning(rec, templateStart("switchover-tools-stopped")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	if len(ww.wk.reads("s3")) != 2 {
		t.Errorf("the copies must carry on after the refusal: %v", ww.calls)
	}
}

func TestSnapshotFailureSkipsPass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.failNext("Snapshot", errors.New("a backup product holds a snapshot"))
		case 2:
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if !hasWarning(rec, templateStart("warm-pass-skipped")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	if _, ok := ww.src.snap("s1"); ok || len(ww.wk.reads("s1")) != 0 {
		t.Error("a pass without a snapshot must read nothing")
	}
	ww.src.smu.Lock()
	failedAt := ww.src.tried[1]
	ww.src.smu.Unlock()
	s2, ok := ww.src.snap("s2")
	if !ok || s2.at.Sub(failedAt) < time.Hour {
		t.Errorf("the next pass must run at the next timer: failed at %v, next %v", failedAt, s2.at)
	}
	mustBefore(t, ww.world, "RemoveSnapshot:s2", "Stop")
}

func TestSwitchoverSnapshotFailureLeavesVMRunning(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.request(t, "switchover")
		case 2:
			ww.failNext("Snapshot", errors.New("the datastore is full"))
		case 3:
			ww.request(t, "cancel")
		}
	}
	var last store.Record
	var mu sync.Mutex
	rec, err := ww.run(t, warmPlan(), Options{OnRecord: func(r store.Record) {
		mu.Lock()
		if r.Step == "6-repeat" {
			last = r
		}
		mu.Unlock()
	}})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	if !hasWarning(rec, templateStart("switchover-ended")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	s1, _ := ww.src.snap("s1")
	s3, ok := ww.src.snap("s3")
	if !ok || s3.at.Sub(s1.at) < time.Hour {
		t.Errorf("after the switchover ended the copies carry on at the timer: %v", ww.calls)
	}
	if ok, _ := ww.st.Request(warmID, "switchover"); ok {
		t.Error("the switchover request must be cleared")
	}
	mu.Lock()
	if last.Warm == nil || last.Warm.Switchover != "abandoned" {
		t.Errorf("the record must say the switchover was abandoned: %+v", last.Warm)
	}
	mu.Unlock()
}

func TestDiskGrowsExpandsVolumeAndReadsWhole(t *testing.T) {
	ww := newWarmWorld(t)
	grown := 12*gib + gib/2
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 2:
			ww.src.setLive(func(d []vsphere.SnapshotDisk) []vsphere.SnapshotDisk { d[1].CapacityBytes = grown; return d })
		case 3:
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	mustBefore(t, ww.world, "ExpandVolume:13", "Read:s2")
	if ww.count("GetVolume") == 0 {
		t.Error("the engine must wait until VPC reports the new capacity")
	}
	var data reader.Job
	for _, j := range ww.wk.reads("s2") {
		if strings.Contains(j.Path, "disk-2001") {
			data = j
		}
	}
	if !data.Whole || data.Size != grown {
		t.Errorf("the grown disk must be read whole at its new size: %+v", data)
	}
	for _, j := range ww.wk.reads("s3") {
		if j.Whole {
			t.Errorf("once read whole, the grown disk is read by its changes again: %+v", j)
		}
	}
	if d := rec.Plan.Disks[1]; d.CapacityGB != 13 || d.SizeBytes != grown {
		t.Errorf("the record's plan must hold the new size: %+v", d)
	}
	if v := ww.vpc.byName("v2v-t-w1-data0"); v == nil || v.capGB != 13 {
		t.Errorf("the data volume must be 13 GB: %+v", v)
	}
}

func TestDiskAddedStopsMoveWithoutTouchingVM(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.src.setLive(func(d []vsphere.SnapshotDisk) []vsphere.SnapshotDisk {
				return append(d, vsphere.SnapshotDisk{Key: 2002, CapacityBytes: gib, DatastoreType: plan.DatastoreVMFS})
			})
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if help.CodeOf(err) != "vm-disks-changed" || rec.Outcome.ErrorCode != "vm-disks-changed" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	vmUntouched(t, ww)
	if ww.index("RemoveSnapshot:s2") < 0 || ww.index("Finish") < 0 {
		t.Errorf("the pass's snapshot and the move's snapshots must be removed: %v", ww.calls)
	}
	if len(ww.wk.reads("s2")) != 0 {
		t.Error("nothing may be read once the disks changed")
	}
	if left := ww.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestHostAddressesRefreshedEachPass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.source.hosts = map[string]string{"esx1": "10.9.0.1", "esx2": "10.9.0.2"}
		case 2:
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	for _, j := range ww.wk.reads("s1") {
		if len(j.ESXiHosts) != 1 {
			t.Errorf("pass s1 hosts %v", j.ESXiHosts)
		}
	}
	for _, name := range []string{"s2", "s4"} {
		for _, j := range ww.wk.reads(name) {
			if j.ESXiHosts["esx2"] != "10.9.0.2" {
				t.Errorf("pass %s must carry the host addresses read for it, got %v", name, j.ESXiHosts)
			}
		}
	}
	if n := ww.count("HostAddresses"); n < 5 {
		t.Errorf("the host addresses must be read for every pass: %d reads", n)
	}
}

func TestFallbackPowersOnOnlyWhatToolStopped(t *testing.T) {
	for _, tc := range []struct {
		method   vsphere.StopMethod
		powerOns int
	}{{vsphere.StoppedByShutdown, 1}, {vsphere.StoppedByPowerOff, 1}, {vsphere.AlreadyStopped, 0}} {
		t.Run(string(tc.method), func(t *testing.T) {
			ww := newWarmWorld(t)
			ww.src.stopMethod = tc.method
			ww.src.onSnapshot = func(k int) {
				if k == 1 {
					ww.request(t, "switchover")
				}
			}
			ww.failNext("StartInPlace", errors.New("the conversion could not start"))
			rec, err := ww.run(t, warmPlan(), Options{})
			if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "10-convert" {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			if got := ww.powerOns(); got != tc.powerOns {
				t.Errorf("powered on %d times, want %d", got, tc.powerOns)
			}
			if tc.powerOns > 0 {
				mustBefore(t, ww.world, "Stop", "PowerOn")
			}
			if rec.Warm.Stop == nil || rec.Warm.Stop.Method != string(tc.method) {
				t.Errorf("stop %+v", rec.Warm.Stop)
			}
			volumesKeptAndNothingElseLeft(t, ww.world)
		})
	}
}

func TestCancelBeforeStopLeavesVMRunningAndRemovesSnapshots(t *testing.T) {
	for _, tracking := range []bool{false, true} {
		t.Run(fmt.Sprintf("request,tracking-was-on=%v", tracking), func(t *testing.T) {
			ww := newWarmWorld(t)
			ww.source.info.ChangeTracking = tracking
			ww.src.onSnapshot = func(k int) {
				if k == 2 {
					ww.request(t, "cancel")
				}
			}
			rec, err := ww.run(t, warmPlan(), Options{})
			mustCancelled(t, ww, rec, err)
			vmUntouched(t, ww)
			for _, s := range []string{"s0", "s1", "s2"} {
				if ww.index("RemoveSnapshot:"+s) < 0 {
					t.Errorf("snapshot %s was not removed: %v", s, ww.calls)
				}
			}
			ww.source.mu.Lock()
			fin := ww.source.finished
			ww.source.mu.Unlock()
			if len(fin) != 1 || fin[0].EnabledTracking != !tracking {
				t.Errorf("Finish must remove the move's snapshots and switch tracking off only if the move switched it on: %+v", fin)
			}
			if left := ww.vpc.leftovers(); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
	t.Run("context during a pass", func(t *testing.T) {
		ww := newWarmWorld(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ww.wk.onStart = func(j reader.Job) {
			if snapOf(j) == "s1" {
				cancel()
			}
		}
		rec, err := ww.runCtx(ctx, warmPlan(), Options{})
		mustCancelled(t, ww, rec, err)
		vmUntouched(t, ww)
		if ww.index("Finish") < 0 {
			t.Error("the move's snapshots must be removed")
		}
		if left := ww.vpc.leftovers(); len(left) != 0 {
			t.Fatalf("left behind: %v", left)
		}
	})
}

func TestCancelAfterStopFallsBack(t *testing.T) {
	ww := newWarmWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ww.src.onStop = cancel
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.runCtx(ctx, warmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v\ncalls %v", err, rec.Outcome, ww.calls)
	}
	if ww.powerOns() != 1 {
		t.Errorf("the tool stopped the VM, so the fallback must power it on: %v", ww.calls)
	}
	volumesKeptAndNothingElseLeft(t, ww.world)
}

// crashWarmAt runs a warm move until the call block is made, and leaves it blocked there, as if the control process had
// died: the record says running and the resources and the saved key stay in place.
func crashWarmAt(t *testing.T, ww *warmWorld, block string) {
	t.Helper()
	ww.e.d.NewKey = worker.NewKeyPair
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	ch := make(chan struct{})
	ww.mu.Lock()
	ww.block[block] = ch
	ww.mu.Unlock()
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for ww.index(block) < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached %s: %v", block, ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, block)
	ww.mu.Unlock()
}

func TestResumeAfterStopFinishesOrPowersOn(t *testing.T) {
	t.Run("during the conversion: falls back and powers the VM on", func(t *testing.T) {
		ww := newWarmWorld(t)
		crashWarmAt(t, ww, "StartInPlace")
		rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
		if err == nil || rec.Outcome.Status != store.StatusFellBack {
			t.Fatalf("err %v outcome %+v\ncalls %v", err, rec.Outcome, ww.calls)
		}
		if ww.powerOns() != 1 {
			t.Errorf("the VM must not stay off: powered on %d times", ww.powerOns())
		}
		if ww.exactly("StartInPlace") != 1 {
			t.Error("the resumed move must not convert again")
		}
		volumesKeptAndNothingElseLeft(t, ww.world)
	})
	t.Run("during the confirm: finishes and leaves the VM off", func(t *testing.T) {
		ww := newWarmWorld(t)
		crashWarmAt(t, ww, "Probe:10.0.0.77:22")
		rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
		mustOK(t, ww, rec, err)
		if ww.powerOns() != 0 {
			t.Error("a move that finished must not power the source on")
		}
		names := stepNames(rec)
		if strings.Join(names[len(names)-2:], ",") != "13-confirm,14-finish" {
			t.Errorf("steps %v", names)
		}
		if st := rec.Warm.Stop; st == nil || st.Answered.IsZero() || st.Answered.Before(st.Started) {
			t.Errorf("stop %+v", st)
		}
		if left := ww.vpc.leftovers(); len(left) != 0 {
			t.Fatalf("left behind: %v", left)
		}
	})
}

func TestMeasuredStopRecorded(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onStop = func() { ww.clock.Add(90 * time.Second) }
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	st := rec.Warm.Stop
	if st == nil || st.Method != "shutdown" {
		t.Fatalf("stop %+v", st)
	}
	ww.src.smu.Lock()
	stopAt := ww.src.stopAt
	ww.src.smu.Unlock()
	if !st.Started.Equal(stopAt) {
		t.Errorf("the stop started at %v, the record says %v", stopAt, st.Started)
	}
	var confirm store.Step
	for _, s := range rec.Steps {
		if s.Name == "13-confirm" {
			confirm = s
		}
	}
	if st.Answered.Sub(st.Started) < 90*time.Second || st.Answered.Before(confirm.Start) || st.Answered.After(confirm.End) {
		t.Errorf("answered %v must be when the confirm step saw the server answer (%v to %v), after the stop at %v",
			st.Answered, confirm.Start, confirm.End, st.Started)
	}
}

func TestResumeDuringRepeatPassRejoinsReadersWithoutRestartingThem(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ch := make(chan struct{})
	started, atBlock := 0, -1
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if started++; started == 2 {
				ww.mu.Lock()
				ww.block["ReaderStatus:vdb"] = ch
				atBlock = countLocked(ww.calls, "ReaderStatus:vdb")
				ww.mu.Unlock()
			}
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for {
		// the original run is blocked once it has polled vdb again after the block was set
		ww.mu.Lock()
		blockedRun := atBlock >= 0 && countLocked(ww.calls, "ReaderStatus:vdb") > atBlock
		ww.mu.Unlock()
		if blockedRun {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the repeat pass: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "ReaderStatus:vdb")
	ww.mu.Unlock()
	if rec, _ := ww.st.LoadRecord(warmID); rec.Step != "6-repeat" || rec.Warm.InFlight == nil || rec.Warm.InFlight.Name != "s1" {
		t.Fatalf("the record must say a pass from s1 is in flight: step %s warm %+v", rec.Step, rec.Warm)
	}
	ww.wk.onStart = nil
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	if n := len(ww.wk.reads("s1")); n != 2 {
		t.Errorf("the readers of the pass in flight were started again: %d jobs from s1", n)
	}
	if ww.index("RemoveSnapshot:s1") < 0 {
		t.Error("the rejoined pass's snapshot must be removed")
	}
	if ww.index("Changes:s2<-s1:2000") < 0 {
		t.Errorf("the next pass must read the changes since the rejoined pass: %v", ww.calls)
	}
}

func (f *warmWorker) setStuck(dev string, on bool) {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	if f.stuck == nil {
		f.stuck = map[string]bool{}
	}
	f.stuck[strings.TrimPrefix(dev, "/dev/")] = on
}

func (f *warmWorker) setReaderErr(dev, msg string) {
	f.fakeWorker.mu.Lock()
	defer f.fakeWorker.mu.Unlock()
	if f.readerErr == nil {
		f.readerErr = map[string]string{}
	}
	f.readerErr[strings.TrimPrefix(dev, "/dev/")] = msg
}

// devices are the boot and data devices, from the first copy's jobs.
func (ww *warmWorld) devices() (boot, data string) {
	first := ww.wk.reads("s0")
	return first[0].Device, first[1].Device
}

// ---- fix round 1 ----

func TestStopErrorWithoutAMethodStillPowersOnInTheFallback(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	ww.failNext("Stop", errors.New("the power-off did not finish"))
	rec, err := ww.run(t, warmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 {
		t.Errorf("a stop that failed may still have stopped the VM, so the fallback must power it on: %v", ww.calls)
	}
	volumesKeptAndNothingElseLeft(t, ww.world)
}

func TestResumeDuringStopPowersOn(t *testing.T) {
	ww := newWarmWorld(t)
	crashWarmAt(t, ww, "Stop")
	if rec, _ := ww.st.LoadRecord(warmID); rec.Warm.Stop == nil || rec.Warm.Stop.Method != "pending" {
		t.Fatalf("the stop must be recorded as pending before Stop is called: %+v", rec.Warm.Stop)
	}
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 {
		t.Error("a move that stopped during the stop must power the VM on when it resumes")
	}
}

func TestCancelFileAfterStopFallsBack(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onStop = func() { ww.request(t, "cancel") }
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 || ww.index("StartInPlace") >= 0 {
		t.Errorf("a cancel request after the stop must fall back at once and power the VM on: %v", ww.calls)
	}
}

func TestCancelFileDuringAPassStopsWaiting(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" {
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustCancelled(t, ww, rec, err)
	vmUntouched(t, ww)
	if ww.index("Compare:s1") >= 0 {
		t.Errorf("the move must stop waiting for the pass once a cancel request is made: %v", ww.calls)
	}
}

func TestFailedPassWaitsForItsOtherReadersBeforeRemovingTheSnapshot(t *testing.T) {
	ww := newWarmWorld(t)
	early := false
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare && strings.Contains(j.Path, "disk-2001") {
			ww.wk.setReaderErr(j.Device, "the NFC connection was refused")
		}
	}
	ww.src.onRemove = func(name string) {
		if name != "s1" {
			return
		}
		ww.wk.jmu.Lock()
		for _, j := range ww.wk.wjobs {
			if snapOf(j.job) == "s1" && !j.done {
				early = true
			}
		}
		ww.wk.jmu.Unlock()
		_, data := ww.devices()
		ww.wk.setReaderErr(data, "")
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if early {
		t.Error("the failed pass's snapshot was removed while another of its readers still ran")
	}
	if !hasWarning(rec, templateStart("warm-pass-skipped")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
}

func TestPassSkippedWhileAnEarlierReaderStillRuns(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if strings.Contains(j.Path, "disk-2000") {
				ww.wk.setStuck(j.Device, true)
			} else {
				ww.wk.setReaderErr(j.Device, "the NFC connection was refused")
			}
		}
	}
	ww.src.onSnapshot = func(k int) {
		boot, data := ww.devices()
		switch k {
		case 2:
			ww.wk.setReaderErr(data, "")
		case 3:
			ww.wk.setStuck(boot, false)
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if ww.wk.overlaps != 0 {
		t.Fatalf("a reader started on a device whose reader was still running (%d times)", ww.wk.overlaps)
	}
	if len(ww.wk.reads("s2")) != 0 || !hasWarning(rec, templateStart("reader-still-running")) {
		t.Errorf("the pass must be skipped with a warning: reads %v warnings %v", ww.wk.reads("s2"), rec.Warnings)
	}
}

func TestResumeIgnoresAStatusFromAnEarlierPass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ch := make(chan struct{})
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.mu.Lock()
			ww.block["Forward"] = ch // the pass is in flight, but no reader has started
			ww.mu.Unlock()
		case 2:
			ww.request(t, "switchover")
		}
	}
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for ww.nth("Forward", 2) < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the pass: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "Forward")
	ww.mu.Unlock()
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	if ww.index("Changes:s1<-s0:2000") < 0 || ww.index("Changes:s2<-s1:2000") >= 0 || ww.index("Changes:s2<-s0:2000") < 0 {
		t.Errorf("the pass that never read must not count: the next pass reads the changes since s0: %v", ww.calls)
	}
}

func TestResumeDuringCatchUpKeepsCountingPasses(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ww.wk.rate = float64(50 * mib)
	p := warmPlan()
	p.Warm = &plan.WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 2, StopWaitMinutes: 10}
	ww.src.changes = func(k int, key int32) *vsphere.Changes {
		if k >= 2 && k <= 6 && key == 2000 {
			return &vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: 20 * gib}}}
		}
		return nil
	}
	ch := make(chan struct{})
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.request(t, "switchover")
		case 3: // the second probe, after one catch-up pass: the control process stops here
			ww.mu.Lock()
			ww.block["Snapshot"] = ch
			ww.mu.Unlock()
		}
	}
	go ww.runCtx(withDeadline(t), p, Options{})
	deadline := time.Now().Add(10 * time.Second)
	for {
		ww.mu.Lock()
		_, blocked := ww.block["Snapshot"]
		ww.mu.Unlock()
		if blocked && ww.nth("Snapshot", 3) >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the second probe: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "Snapshot")
	ww.mu.Unlock()
	ww.src.onSnapshot = func(k int) {
		if k == 6 {
			ww.request(t, "cancel")
		}
	}
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustCancelled(t, ww, rec, err)
	// before the stop: s2 copied; after the resume: s4 copied (the second pass), s5 abandoned
	if len(ww.wk.reads("s4")) != 2 || len(ww.wk.reads("s5")) != 0 {
		t.Errorf("the resumed catch-up must count the pass made before the stop: %v", ww.calls)
	}
}

func TestCheckThatDidNotRunWarnsAndRunsAgain(t *testing.T) {
	ww := newWarmWorld(t)
	ww.failNext("Compare:s1", errors.New("the worker refused the reader"))
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if !hasWarning(rec, templateStart("cbt-check-not-run")) {
		t.Errorf("warnings %v", rec.Warnings)
	}
	mustBefore(t, ww.world, "Compare:s2", "Stop")
}

func (f *warmWorker) setSilent(dev string, on bool) {
	f.jmu.Lock()
	defer f.jmu.Unlock()
	if f.silent == nil {
		f.silent = map[string]bool{}
	}
	f.silent[strings.TrimPrefix(dev, "/dev/")] = on
}

// ---- fix round 2 ----

// crashBeforeReaders runs a warm move until its first repeat pass is recorded as in flight and stops it there, before
// any reader of that pass starts.
func crashBeforeReaders(t *testing.T, ww *warmWorld) {
	t.Helper()
	ww.e.d.NewKey = worker.NewKeyPair
	ch := make(chan struct{})
	ww.src.onSnapshot = func(k int) {
		switch k {
		case 1:
			ww.mu.Lock()
			ww.block["Forward"] = ch
			ww.mu.Unlock()
		case 2:
			ww.request(t, "switchover")
		}
	}
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for ww.nth("Forward", 2) < 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the pass: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "Forward")
	ww.mu.Unlock()
}

func mustReadSinceS0(t *testing.T, ww *warmWorld) {
	t.Helper()
	if ww.index("Changes:s2<-s1:2000") >= 0 || ww.index("Changes:s2<-s0:2000") < 0 {
		t.Errorf("the pass that never read must not count: the next pass reads the changes since s0: %v", ww.calls)
	}
}

func TestResumeIgnoresAnEarlierPassStatusWhenTheWorkerClockRunsAhead(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.skew = 2 * time.Hour
	crashBeforeReaders(t, ww)
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	mustReadSinceS0(t, ww)
}

func TestResumeIgnoresAnEarlierPassStatusAfterAFailedFirstRead(t *testing.T) {
	ww := newWarmWorld(t)
	crashBeforeReaders(t, ww)
	boot, data := ww.devices()
	ww.failNext("ReaderStatus:"+strings.TrimPrefix(boot, "/dev/"), errors.New("ssh: connection reset"))
	ww.failNext("ReaderStatus:"+strings.TrimPrefix(data, "/dev/"), errors.New("ssh: connection reset"))
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	mustReadSinceS0(t, ww)
}

func TestNoDrainAfterTheWorkerWentSilent(t *testing.T) {
	ww := newWarmWorld(t)
	// a drain after the silence would poll the readers again and log that they had not ended; the log check below sees it
	ww.e.d.Timeouts.Copy = 10 * time.Second
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" {
			ww.wk.setSilent(j.Device, true)
		}
	}
	ww.src.onRemove = func(name string) {
		if name == "s1" {
			boot, data := ww.devices()
			ww.wk.setSilent(boot, false)
			ww.wk.setSilent(data, false)
		}
	}
	// the readers of the silent pass need two more polls each to report done, so the switchover comes a pass later
	ww.src.onSnapshot = func(k int) {
		if k == 3 {
			ww.request(t, "switchover")
		}
	}
	var log strings.Builder
	rec, err := ww.run(t, warmPlan(), Options{Log: func(l string) { log.WriteString(l + "\n") }})
	mustOK(t, ww, rec, err)
	if strings.Contains(log.String(), "had not ended when its pass was dropped") {
		t.Errorf("after the worker went silent the move waited for its readers:\n%s", log.String())
	}
}

func TestDrainIsBoundedByTheUnreachableTimeout(t *testing.T) {
	ww := newWarmWorld(t)
	var began, ended time.Time
	ww.e.d.Timeouts.Copy = 10 * time.Second
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if began.IsZero() {
				began = ww.clock.Now()
			}
			if strings.Contains(j.Path, "disk-2000") {
				ww.wk.setStuck(j.Device, true)
			} else {
				ww.wk.setReaderErr(j.Device, "the NFC connection was refused")
			}
		}
	}
	ww.src.onRemove = func(name string) {
		if name == "s1" {
			ended = ww.clock.Now()
			boot, data := ww.devices()
			ww.wk.setStuck(boot, false)
			ww.wk.setReaderErr(data, "")
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	// the move's clock is the fake one, so this is the time the move spent between starting the failed pass and removing
	// its snapshot, however busy the machine is
	d := ww.e.d.Timeouts
	if took := ended.Sub(began); took > d.Unreachable+d.Poll {
		t.Errorf("the drain waited %v of the move's time; it is bounded by the unreachable timeout %v", took, d.Unreachable)
	}
}

func TestDrainStopsForACancelRequest(t *testing.T) {
	ww := newWarmWorld(t)
	var began, ended time.Time
	ww.e.d.Timeouts.Unreachable = 10 * time.Second
	ww.e.d.Timeouts.Copy = 30 * time.Second
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if began.IsZero() {
				began = ww.clock.Now()
			}
			if strings.Contains(j.Path, "disk-2000") {
				ww.wk.setStuck(j.Device, true)
			} else {
				ww.wk.setReaderErr(j.Device, "the NFC connection was refused")
				ww.request(t, "cancel")
			}
		}
	}
	ww.src.onRemove = func(name string) {
		if name == "s1" && ended.IsZero() {
			ended = ww.clock.Now()
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustCancelled(t, ww, rec, err)
	if took := ended.Sub(began); took >= ww.e.d.Timeouts.Unreachable {
		t.Errorf("the drain did not see the cancel request: %v", took)
	}
}

func TestRejoinThatFailsDrainsItsReaders(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ch := make(chan struct{})
	started, atBlock := 0, -1
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if started++; started == 2 {
				ww.mu.Lock()
				ww.block["ReaderStatus:vdb"] = ch
				atBlock = countLocked(ww.calls, "ReaderStatus:vdb")
				ww.mu.Unlock()
			}
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for {
		// the original run is blocked once it has polled vdb again after the block was set
		ww.mu.Lock()
		blockedRun := atBlock >= 0 && countLocked(ww.calls, "ReaderStatus:vdb") > atBlock
		ww.mu.Unlock()
		if blockedRun {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the repeat pass: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "ReaderStatus:vdb")
	ww.mu.Unlock()
	ww.wk.onStart = nil
	boot, data := ww.devices()
	ww.wk.setStuck(boot, true)
	ww.wk.setReaderErr(data, "the NFC connection was refused")
	resumedAt := len(ww.calls)
	ww.src.onRemove = func(name string) {
		if name == "s1" {
			ww.wk.setStuck(boot, false)
			ww.wk.setReaderErr(data, "")
		}
	}
	rec, err := ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	ww.mu.Lock()
	polls := 0
	for _, c := range ww.calls[resumedAt:] {
		if c == "RemoveSnapshot:s1" {
			break
		}
		if c == "ReaderStatus:"+strings.TrimPrefix(boot, "/dev/") {
			polls++
		}
	}
	ww.mu.Unlock()
	if polls < 3 { // one poll in the wait, the rest only if the pass's readers are drained
		t.Errorf("the failed rejoin must wait for the pass's other readers before it drops the pass (%d polls)", polls)
	}
}

func TestStopWithNeitherMethodNorErrorFallsBack(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.stopMethod = ""
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "8-stop" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if ww.powerOns() != 1 {
		t.Error("a stop that says nothing may have stopped the VM: the fallback must power it on")
	}
}

// withDeadline is a context that ends the call after 30 s, so a bug fails the test instead of hanging it.
func withDeadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// countLocked counts the calls named call; the caller holds the world's lock.
func countLocked(calls []string, call string) int {
	n := 0
	for _, c := range calls {
		if c == call {
			n++
		}
	}
	return n
}

// ---- fix round 3 ----

func TestEveryWarmReaderJobCarriesAPassID(t *testing.T) {
	ww := newWarmWorld(t)
	ww.src.onSnapshot = func(k int) {
		if k == 1 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	ww.wk.jmu.Lock()
	defer ww.wk.jmu.Unlock()
	for _, j := range ww.wk.wjobs {
		if j.job.PassID == "" {
			t.Errorf("a warm reader job has no pass id: %s", j.job.Path)
		}
	}
}

func TestWarmRejectsAStatusThatNamesNoPass(t *testing.T) {
	ww := newWarmWorld(t)
	ww.wk.noPassID = true
	rec, err := ww.run(t, warmPlan(), Options{})
	if help.CodeOf(err) != "reader-status-stale" || rec.Outcome.FailedStep != "5-first-copy" {
		t.Fatalf("a status that names no pass must never count: err %v outcome %+v", err, rec.Outcome)
	}
}

func TestRejoinOfAPassWithNoIDCopiesItAgain(t *testing.T) {
	ww := newWarmWorld(t)
	ww.e.d.NewKey = worker.NewKeyPair
	ch := make(chan struct{})
	started, atBlock := 0, -1
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if started++; started == 2 {
				ww.mu.Lock()
				ww.block["ReaderStatus:vdb"] = ch
				atBlock = countLocked(ww.calls, "ReaderStatus:vdb")
				ww.mu.Unlock()
			}
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	go ww.runCtx(withDeadline(t), warmPlan(), Options{})
	deadline := time.Now().Add(10 * time.Second)
	for {
		ww.mu.Lock()
		blockedRun := atBlock >= 0 && countLocked(ww.calls, "ReaderStatus:vdb") > atBlock
		ww.mu.Unlock()
		if blockedRun {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the move never reached the repeat pass: %v", ww.calls)
		}
		time.Sleep(time.Millisecond)
	}
	ww.mu.Lock()
	delete(ww.block, "ReaderStatus:vdb")
	ww.mu.Unlock()
	ww.wk.onStart = nil
	rec, err := ww.st.LoadRecord(warmID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Warm.InFlightPass = "" // a record that does not say which pass is in flight
	if err := ww.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	rec, err = ww.e.Resume(withDeadline(t), warmID, Options{})
	mustOK(t, ww, rec, err)
	mustReadSinceS0(t, ww)
}

func TestDrainKeepsGoingWhenTheCancelFileCannotBeRead(t *testing.T) {
	ww := newWarmWorld(t)
	var began, ended time.Time
	ww.e.d.Timeouts.Unreachable = 2 * time.Second
	ww.e.d.Timeouts.Copy = 30 * time.Second
	cancelPath, _ := ww.st.LogPath(warmID, "cancel")
	ww.wk.onStart = func(j reader.Job) {
		if snapOf(j) == "s1" && !j.Compare {
			if began.IsZero() {
				began = ww.clock.Now()
			}
			if strings.Contains(j.Path, "disk-2000") {
				ww.wk.setStuck(j.Device, true)
			} else {
				ww.wk.setReaderErr(j.Device, "the NFC connection was refused")
				// a folder where the request file goes: reading the request fails
				if err := os.MkdirAll(cancelPath, 0o700); err != nil {
					t.Error(err)
				}
			}
		}
	}
	ww.src.onRemove = func(name string) {
		if name == "s1" {
			ended = ww.clock.Now()
			boot, data := ww.devices()
			ww.wk.setStuck(boot, false)
			ww.wk.setReaderErr(data, "")
			os.Remove(cancelPath)
		}
	}
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	rec, err := ww.run(t, warmPlan(), Options{})
	mustOK(t, ww, rec, err)
	if took := ended.Sub(began); took < ww.e.d.Timeouts.Unreachable {
		t.Errorf("the drain ended after %v, when the cancel file could not be read; it must go on until its bound", took)
	}
}

func TestWarmStartedBySurvivesTheFirstSave(t *testing.T) {
	ww := newWarmWorld(t)
	var first store.Record
	n := 0
	rec, _ := ww.run(t, testPlan(), Options{StartedBy: "a@b.c (IBMid-1)", OnRecord: func(r store.Record) {
		if n == 0 {
			first = r
		}
		n++
	}})
	if n == 0 || first.StartedBy != "a@b.c (IBMid-1)" || rec.StartedBy != first.StartedBy {
		t.Fatalf("StartedBy: first %q final %q (saves %d)", first.StartedBy, rec.StartedBy, n)
	}
}

func TestWarmSourceSurvivesTheFirstSave(t *testing.T) {
	ww := newWarmWorld(t)
	var first store.Record
	n := 0
	ref := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	rec, _ := ww.run(t, testPlan(), Options{Source: ref, OnRecord: func(r store.Record) {
		if n == 0 {
			first = r
		}
		n++
	}})
	if n == 0 || first.Source == nil || *first.Source != *ref || rec.Source == nil || *rec.Source != *ref {
		t.Fatalf("Source: first %+v final %+v (saves %d)", first.Source, rec.Source, n)
	}
}
