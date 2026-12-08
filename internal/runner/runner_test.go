// Copied from veeam-vpc-restore@14e0e58 internal/runner/runner_test.go; changed: a fake mover for moves in place of the fake restore engine; tests for the refusals at start, resume at start, terminate, cancel through the request file and the pid lock, and the redacted log; the queue tests removed.

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const (
	secretPW  = "s3cr3t-vc-password"
	secretKey = "s3cr3t-ibm-api-key"
	secretVBR = "s3cr3t-vbr-password"
)

var testEnv = map[string]string{
	"IC_API_KEY": secretKey, "GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": secretPW, "GOVC_THUMBPRINT": "AA:BB",
	"VBR_URL": "https://vbr.example:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": secretVBR,
}

type fakeSource struct{ moves.VMSource }
type fakeVPC struct{ moves.VPC }

// fakeMover saves records as the engine does and blocks each move until its context ends or the test releases it.
type fakeMover struct {
	st      *store.FileStore
	started chan string

	mu        sync.Mutex
	gates     map[string]chan struct{}
	opts      map[string]engine.Options
	causes    map[string]error
	resumes   map[string]int
	resumeErr map[string]error
	// logLine, when set, is a line every move writes to its log as it starts.
	logLine string
	// logAfter, when set, holds the move back from writing logLine until the test closes it, so a test can subscribe
	// first and see the line arrive as an event.
	logAfter chan struct{}
	// tidied are the moves Tidy was called for.
	tidied []string
	// tidyGate, when set, holds Tidy until it is closed; tidyCtx receives the context Tidy runs under.
	tidyGate chan struct{}
	tidyCtx  chan context.Context
}

func newFakeMover(st *store.FileStore) *fakeMover {
	return &fakeMover{st: st, started: make(chan string, 64), gates: map[string]chan struct{}{}, opts: map[string]engine.Options{},
		causes: map[string]error{}, resumes: map[string]int{}, resumeErr: map[string]error{}}
}

func (f *fakeMover) gate(id string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gates[id] == nil {
		f.gates[id] = make(chan struct{})
	}
	return f.gates[id]
}

func (f *fakeMover) release(id string) { close(f.gate(id)) }

func (f *fakeMover) run(ctx context.Context, rec store.Record, o engine.Options) (store.Record, error) {
	f.mu.Lock()
	f.opts[o.ID] = o
	line, logAfter := f.logLine, f.logAfter
	f.mu.Unlock()
	_ = f.st.SaveRecord(rec)
	if o.OnRecord != nil {
		o.OnRecord(rec)
	}
	if logAfter != nil {
		<-logAfter
	}
	if line != "" {
		o.Log(line)
	}
	f.started <- o.ID
	var err error
	select {
	case <-ctx.Done():
		cause := context.Cause(ctx)
		f.mu.Lock()
		f.causes[o.ID] = cause
		f.mu.Unlock()
		err = cause
		if !errors.Is(cause, engine.ErrTerminated) || rec.Warm == nil {
			rec.Outcome.Status, rec.Outcome.ErrorCode = store.StatusFailed, "move-cancelled"
		}
	case <-f.gate(o.ID):
		rec.Outcome.Status = store.StatusSucceeded
	}
	rec.Ended = time.Now().UTC()
	_ = f.st.SaveRecord(rec)
	return rec, err
}

func (f *fakeMover) Move(ctx context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	return f.run(ctx, store.Record{ID: o.ID, StartedBy: o.StartedBy, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}, o)
}

func (f *fakeMover) MoveWarm(ctx context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	return f.run(ctx, store.Record{ID: o.ID, StartedBy: o.StartedBy, Started: time.Now().UTC(), Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}, Warm: &store.Warm{}}, o)
}

func (f *fakeMover) Resume(ctx context.Context, id string, o engine.Options) (store.Record, error) {
	f.mu.Lock()
	f.resumes[id]++
	refuse := f.resumeErr[id]
	f.mu.Unlock()
	rec, err := f.st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if refuse != nil {
		return rec, refuse
	}
	// a cold move with a cancel request in place is ended by the engine's Resume at once, with the cancel as its error
	if cancel, _ := f.st.Request(id, "cancel"); cancel && rec.Warm == nil {
		f.holdEnding(ctx)
		rec.Outcome.Status, rec.Outcome.ErrorCode = store.StatusFailed, "move-cancelled"
		rec.Ended = time.Now().UTC()
		_ = f.st.SaveRecord(rec)
		return rec, context.Canceled
	}
	return f.run(ctx, rec, o)
}

// holdEnding is where a call that ends a move from its record waits when a test holds it: it hands over the context the
// call runs under and waits for the gate.
func (f *fakeMover) holdEnding(ctx context.Context) {
	f.mu.Lock()
	gate, seen := f.tidyGate, f.tidyCtx
	f.mu.Unlock()
	if seen != nil {
		seen <- ctx
	}
	if gate != nil {
		<-gate
	}
}

func (f *fakeMover) Tidy(ctx context.Context, id string) error {
	f.holdEnding(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tidied = append(f.tidied, id)
	return nil
}

func (f *fakeMover) Release(context.Context, string) error              { return nil }
func (f *fakeMover) ClosePublish(context.Context, string, string) error { return nil }

func (f *fakeMover) resumeCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resumes[id]
}

func (f *fakeMover) cause(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.causes[id]
}

type harness struct {
	dir string
	st  *store.FileStore
	fm  *fakeMover
	r   *Runner

	// backup is the VBR a Veeam move is prepared with; veeamEngine, when set, builds the engine a Veeam move runs on.
	backup engine.Backup
	deps   moves.Deps
	// sources is the set of sources in force; it holds none until a test puts one in
	sources     *sources.Holder
	veeamEngine func(engine.Backup, vpc.Client, *store.FileStore) moves.Mover

	mu      sync.Mutex
	signals []int
	logs    []string
}

func setup(t *testing.T, limit int) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{dir: dir, st: store.NewFileStore(dir), sources: sources.NewHolder(nil)}
	h.fm = newFakeMover(h.st)
	n := 0
	var idMu sync.Mutex
	d := moves.Deps{
		Store:     h.st,
		Sources:   h.sources,
		Getenv:    func(k string) string { return testEnv[k] },
		NewSource: func(context.Context, nfc.VCenterConfig) (moves.VMSource, error) { return fakeSource{}, nil },
		NewVPC:    func(string, string) (moves.VPC, error) { return fakeVPC{}, nil },
		NewEngine: func(source.Source, vpc.Client, *store.FileStore) moves.Mover { return h.fm },
		NewBackup: func(vbr.Config) (engine.Backup, error) { return h.backup, nil },
		NewVeeamEngine: func(bk engine.Backup, v vpc.Client, st *store.FileStore) moves.Mover {
			if h.veeamEngine != nil {
				return h.veeamEngine(bk, v, st)
			}
			return h.fm
		},
		Reader: func() []byte { return append([]byte("\x7fELF"), make([]byte, 64)...) },
		Locks: moves.Locks{Lock: moves.LockPid, Held: moves.PidFileHeld, Pid: os.Getpid,
			Signal: func(pid int) error { h.mu.Lock(); defer h.mu.Unlock(); h.signals = append(h.signals, pid); return nil }},
	}
	h.deps = d
	nb := 0
	h.r = New(context.Background(), Config{Moves: d, DataDir: dir, Limit: limit,
		NewID:      func() string { idMu.Lock(); defer idMu.Unlock(); n++; return fmt.Sprintf("m%d", n) },
		NewBatchID: func() string { idMu.Lock(); defer idMu.Unlock(); nb++; return fmt.Sprintf("b%d", nb) },
		Log:        func(l string) { h.mu.Lock(); defer h.mu.Unlock(); h.logs = append(h.logs, l) }})
	h.r.poll = 10 * time.Millisecond
	t.Cleanup(func() { h.r.Terminate(); h.r.Wait() })
	return h
}

// testPlan is a cold plan for VM moref on the vCenter of testEnv, making server name at address ip, with one disk.
func testPlan(name, moref, ip string, disks int) plan.Plan {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, VM: plan.Source{VCenter: "https://vc.example/sdk", MoRef: moref, Name: "vm-" + name},
		Target: plan.Target{Region: "eu-de", VPC: "vpc-1", Subnet: "sn-1", IP: ip, Name: name}}
	for i := 0; i < disks; i++ {
		role := plan.RoleData
		if i == 0 {
			role = plan.RoleBoot
		}
		p.Disks = append(p.Disks, plan.Disk{Role: role})
	}
	return p
}

func expectStarted(t *testing.T, fm *fakeMover, ids ...string) {
	t.Helper()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	for range ids {
		select {
		case got := <-fm.started:
			if !want[got] {
				t.Fatalf("move %s started, want one of %v", got, ids)
			}
			delete(want, got)
		case <-time.After(3 * time.Second):
			t.Fatalf("moves %v did not all start", ids)
		}
	}
}

func waitStatus(t *testing.T, st *store.FileStore, id, want string) store.Record {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec, err := st.LoadRecord(id)
		if err == nil && rec.Outcome.Status == want {
			return rec
		}
		if time.Now().After(deadline) {
			t.Fatalf("move %s: want status %s, have %q (%v)", id, want, rec.Outcome.Status, err)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitEnded(t *testing.T, r *Runner, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for r.Running(id) {
		if time.Now().After(deadline) {
			t.Fatalf("move %s did not end", id)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStartReturnsAtOnceAndRunsInBackground(t *testing.T) {
	h := setup(t, 0)
	rec, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 1), "neil@example.com IBMid-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID != "m1" || rec.Outcome.Status != store.StatusRunning || rec.StartedBy != "neil@example.com IBMid-1" {
		t.Fatalf("record = %+v", rec)
	}
	saved, err := h.st.LoadRecord("m1")
	if err != nil || saved.Outcome.Status != store.StatusRunning {
		t.Fatalf("saved record %+v (%v)", saved, err)
	}
	expectStarted(t, h.fm, "m1")
	if !h.r.Running("m1") {
		t.Fatal("the move is not running")
	}
	h.fm.mu.Lock()
	o := h.fm.opts["m1"]
	h.fm.mu.Unlock()
	if o.ID != "m1" || o.StartedBy != "neil@example.com IBMid-1" {
		t.Fatalf("options = %+v", o)
	}
	h.fm.release("m1")
	waitStatus(t, h.st, "m1", store.StatusSucceeded)
	waitEnded(t, h.r, "m1")
}

func TestStartRunsWarmMoveWithMoveWarm(t *testing.T) {
	h := setup(t, 0)
	p := testPlan("app01", "vm-1", "", 1)
	p.Mode = plan.ModeWarm
	if _, err := h.r.Start(plan.ModeCold, p, ""); help.CodeOf(err) != "move-mode-mismatch" {
		t.Fatalf("cold start of a warm plan: %v", err)
	}
	if _, err := h.r.Start(plan.ModeWarm, p, ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	if rec, _ := h.st.LoadRecord("m1"); rec.Warm == nil {
		t.Fatal("the warm plan did not run as a warm move")
	}
	h.fm.release("m1")
	waitStatus(t, h.st, "m1", store.StatusSucceeded)
}

func TestStartRefusesSameTargetOrVM(t *testing.T) {
	h := setup(t, 0)
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "10.0.0.5", 1), ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	cases := []struct {
		name string
		p    plan.Plan
		code string
	}{
		{"same server name", testPlan("app01", "vm-2", "", 1), "move-target-in-use"},
		{"same address", testPlan("other", "vm-2", "10.0.0.5", 1), "move-target-in-use"},
		{"same VM", testPlan("other", "vm-1", "", 1), "move-vm-in-use"},
	}
	for _, c := range cases {
		_, err := h.r.Start(plan.ModeCold, c.p, "")
		if help.CodeOf(err) != c.code {
			t.Errorf("%s: code %q (%v), want %s", c.name, help.CodeOf(err), err, c.code)
		}
		if err != nil && !strings.Contains(err.Error(), "m1") {
			t.Errorf("%s: the refusal does not name the move that holds it: %v", c.name, err)
		}
	}
	// the same name in another VPC, and the same moref on another vCenter, are other targets
	other := testPlan("app01", "vm-1", "", 1)
	h.holdSecondVCenter(t)
	other.Target.VPC, other.VM.VCenter = "vpc-2", "https://vc2/sdk"
	if _, err := h.r.Start(plan.ModeCold, other, ""); err != nil {
		t.Fatalf("a different VPC and vCenter was refused: %v", err)
	}
	expectStarted(t, h.fm, "m2")
	if _, err := os.Stat(filepath.Join(h.dir, "moves", "m3")); !os.IsNotExist(err) {
		t.Fatalf("a refused start left a folder: %v", err)
	}
}

func TestStartRefusesTargetOfRunningMoveNoJobRuns(t *testing.T) {
	h := setup(t, 0)
	held := testPlan("app01", "vm-1", "", 1)
	if err := h.st.SaveRecord(store.Record{ID: "local", Plan: held, Outcome: store.Outcome{Status: store.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-2", "", 1), ""); help.CodeOf(err) != "move-target-in-use" {
		t.Fatalf("code %q (%v)", help.CodeOf(err), err)
	}
}

func TestStartRefusesOverLimitWithoutQueueing(t *testing.T) {
	h := setup(t, 1)
	if _, err := h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	_, err := h.r.Start(plan.ModeCold, testPlan("b", "vm-2", "", 1), "")
	if help.CodeOf(err) != "move-limit-reached" {
		t.Fatalf("code %q (%v)", help.CodeOf(err), err)
	}
	recs, _ := h.st.ListRecords()
	if len(recs) != 1 {
		t.Fatalf("%d records saved, want 1", len(recs))
	}
	select {
	case id := <-h.fm.started:
		t.Fatalf("move %s started after the refusal", id)
	case <-time.After(50 * time.Millisecond):
	}
	h.fm.release("m1")
	waitEnded(t, h.r, "m1")
	if _, err := h.r.Start(plan.ModeCold, testPlan("b", "vm-2", "", 1), ""); err != nil {
		t.Fatalf("a start after the first move ended was refused: %v", err)
	}
	expectStarted(t, h.fm, "m2")
}

func TestStartCountsNFCConnectionsAcrossMoves(t *testing.T) {
	h := setup(t, 0)
	for i := 1; i <= 5; i++ {
		if _, err := h.r.Start(plan.ModeCold, testPlan(fmt.Sprintf("s%d", i), fmt.Sprintf("vm-%d", i), "", 1), ""); err != nil {
			t.Fatal(err)
		}
	}
	expectStarted(t, h.fm, "m1", "m2", "m3", "m4", "m5")
	_, err := h.r.Start(plan.ModeCold, testPlan("two", "vm-20", "", 2), "")
	if help.CodeOf(err) != "nfc-connections-over-limit" {
		t.Fatalf("code %q (%v)", help.CodeOf(err), err)
	}
	if want := help.Text("nfc-connections-over-limit", 16, "https://vc.example", 40, 48); err.Error() != want {
		t.Fatalf("refusal %q, want %q", err.Error(), want)
	}
	// another vCenter has its own limit
	elsewhere := testPlan("two", "vm-20", "", 2)
	h.holdSecondVCenter(t)
	elsewhere.VM.VCenter = "https://vc2/sdk"
	if _, err := h.r.Start(plan.ModeCold, elsewhere, ""); err != nil {
		t.Fatalf("a move on another vCenter was refused: %v", err)
	}
	if _, err := h.r.Start(plan.ModeCold, testPlan("one", "vm-21", "", 1), ""); err != nil {
		t.Fatalf("a one-disk move, 48 connections in all, was refused: %v", err)
	}
	expectStarted(t, h.fm, "m6", "m7")
}

// runningRecord saves a move left running by a process that stopped.
func runningRecord(t *testing.T, st *store.FileStore, id string, p plan.Plan) {
	t.Helper()
	if err := st.SaveRecord(store.Record{ID: id, Plan: p, Step: "6-copy", Outcome: store.Outcome{Status: store.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
}

func TestStartupResumesRunningMovesWithoutBlockingListen(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "a", testPlan("a", "vm-1", "", 1))
	runningRecord(t, h.st, "b", testPlan("b", "vm-2", "", 1))
	if err := h.st.SaveRecord(store.Record{ID: "done", Plan: testPlan("c", "vm-3", "", 1), Outcome: store.Outcome{Status: store.StatusSucceeded}}); err != nil {
		t.Fatal(err)
	}
	returned := make(chan []Attention)
	go func() { returned <- h.r.ResumeAll() }()
	select {
	case att := <-returned:
		if len(att) != 0 {
			t.Fatalf("attention = %+v", att)
		}
	case <-time.After(time.Second):
		t.Fatal("ResumeAll blocked on the resumes")
	}
	expectStarted(t, h.fm, "a", "b")
	if !h.r.Running("a") || !h.r.Running("b") || h.r.Running("done") {
		t.Fatal("the running moves are not both resumed, or the finished one was")
	}
	if h.fm.resumeCount("done") != 0 {
		t.Fatal("a finished move was resumed")
	}
}

func TestStartupSkipsMoveHeldByAnotherProcess(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "local", testPlan("a", "vm-1", "", 1))
	release, err := moves.LockPid(moves.PidPath(h.dir, "local"), 999999)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if att := h.r.ResumeAll(); len(att) != 0 {
		t.Fatalf("attention = %+v", att)
	}
	time.Sleep(50 * time.Millisecond)
	if h.r.Running("local") || h.fm.resumeCount("local") != 0 {
		t.Fatal("v2vd resumed a move another process runs")
	}
}

func TestStartupDoesNotRetryUnresumableMove(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "stuck", testPlan("a", "vm-1", "", 1))
	h.fm.resumeErr["stuck"] = help.Errorf("resume-key-missing", "stuck")
	h.r.ResumeAll()
	waitEnded(t, h.r, "stuck")
	if rec, _ := h.st.LoadRecord("stuck"); rec.Outcome.Status != store.StatusRunning {
		t.Fatalf("status %q, want running", rec.Outcome.Status)
	}
	m, ok := h.r.Attention("stuck")
	if !ok || m.Code != "resume-at-start-refused" || !strings.Contains(m.Message, help.Text("resume-key-missing", "stuck")) {
		t.Fatalf("attention %+v %v", m, ok)
	}
	att := h.r.ResumeAll()
	time.Sleep(50 * time.Millisecond)
	if n := h.fm.resumeCount("stuck"); n != 1 {
		t.Fatalf("the engine was asked to resume %d times, want 1", n)
	}
	if len(att) != 1 || att[0].ID != "stuck" || att[0].Message.Code != "resume-at-start-refused" {
		t.Fatalf("the second ResumeAll returned %+v", att)
	}
	// a resume through the API runs again, and clears the attention once it runs
	h.fm.mu.Lock()
	delete(h.fm.resumeErr, "stuck")
	h.fm.mu.Unlock()
	if _, err := h.r.Resume("stuck"); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "stuck")
	if _, ok := h.r.Attention("stuck"); ok {
		t.Fatal("the attention was kept after a resume that runs")
	}
}

func TestTerminateGivesEveryJobErrTerminatedAndWaitReturnsAfterAll(t *testing.T) {
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	warm := testPlan("b", "vm-2", "", 1)
	warm.Mode = plan.ModeWarm
	h.r.Start(plan.ModeWarm, warm, "")
	expectStarted(t, h.fm, "m1", "m2")
	h.r.Terminate()
	done := make(chan struct{})
	go func() { h.r.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not return")
	}
	for _, id := range []string{"m1", "m2"} {
		if !errors.Is(h.fm.cause(id), engine.ErrTerminated) {
			t.Errorf("move %s ended with cause %v, want ErrTerminated", id, h.fm.cause(id))
		}
		if h.r.Running(id) {
			t.Errorf("move %s still runs after Wait", id)
		}
		if _, ok := h.r.Attention(id); ok {
			t.Errorf("move %s was given attention for a terminate", id)
		}
	}
	if rec, _ := h.st.LoadRecord("m2"); rec.Outcome.Status != store.StatusRunning {
		t.Fatalf("the warm move is %q after terminate, want running for resume", rec.Outcome.Status)
	}
}

func TestCancelOfOwnJobWritesRequestAndCancelsWithoutCause(t *testing.T) {
	h := setup(t, 0)
	h.r.poll = time.Hour
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	expectStarted(t, h.fm, "m1")
	if _, err := h.r.Cancel(context.Background(), "m1"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := h.st.Request("m1", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
	waitStatus(t, h.st, "m1", store.StatusFailed)
	waitEnded(t, h.r, "m1")
	if c := h.fm.cause("m1"); !errors.Is(c, context.Canceled) || errors.Is(c, engine.ErrTerminated) {
		t.Fatalf("cause %v, want a plain cancel", c)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.signals) != 0 {
		t.Fatalf("v2vd signalled %v for its own job", h.signals)
	}
}

func TestCancelOfMoveNoJobRunsEndsFromRecord(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "gone", testPlan("a", "vm-1", "", 1))
	rec, err := h.r.Cancel(context.Background(), "gone")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("record %+v", rec.Outcome)
	}
	h.fm.mu.Lock()
	defer h.fm.mu.Unlock()
	// a plain tidy-up would leave a server the move kept running (#127), so the engine ends the move through Resume
	if h.fm.resumes["gone"] != 1 || len(h.fm.tidied) != 0 {
		t.Fatalf("resumed %d times, tidied %v", h.fm.resumes["gone"], h.fm.tidied)
	}
}

func TestCancelOfMoveHeldByAnotherProcessSignalsIt(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "local", testPlan("a", "vm-1", "", 1))
	release, err := moves.LockPid(moves.PidPath(h.dir, "local"), 31337)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := h.r.Cancel(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.signals) != 1 || h.signals[0] != 31337 {
		t.Fatalf("signals %v, want [31337]", h.signals)
	}
	if ok, _ := h.st.Request("local", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
}

func TestCancelRequestFileCancelsJob(t *testing.T) {
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	expectStarted(t, h.fm, "m1")
	if _, err := moves.CancelRequest(store.NewFileStore(h.dir), "m1"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, h.st, "m1", store.StatusFailed)
	if c := h.fm.cause("m1"); !errors.Is(c, context.Canceled) {
		t.Fatalf("cause %v, want a plain cancel", c)
	}
}

func TestJobLogIsRedacted(t *testing.T) {
	h := setup(t, 0)
	h.fm.logLine = "2026-11-26T10:00:00Z login to https://admin:" + secretPW + "@vc.example failed; key " + secretKey
	h.fm.logAfter = make(chan struct{})
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	_, ch, stop := h.r.Subscribe("m1")
	defer stop()
	close(h.fm.logAfter) // the move writes its line only now that the subscription exists
	expectStarted(t, h.fm, "m1")
	var line string
	for line == "" {
		select {
		case ev := <-ch:
			if ev.Kind == EventLog {
				line = ev.Line
			}
		case <-time.After(30 * time.Second):
			t.Fatal("no log event")
		}
	}
	history, _, stop2 := h.r.Subscribe("m1")
	stop2()
	logged, err := h.st.ReadLog("m1")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"event": line, "history": strings.Join(history, "\n"), "log file": logged} {
		if strings.Contains(text, secretPW) || strings.Contains(text, secretKey) {
			t.Errorf("the %s holds a secret: %q", name, text)
		}
		if !strings.Contains(text, "****") {
			t.Errorf("the %s is not the redacted line: %q", name, text)
		}
	}
	if strings.Count(logged, "2026-11-26T10:00:00Z") != 1 || !strings.HasPrefix(logged, "2026") {
		t.Errorf("the log line was given a second time stamp: %q", logged)
	}
}

func TestJobTakesAndReleasesThePidLock(t *testing.T) {
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	expectStarted(t, h.fm, "m1")
	pid := moves.PidPath(h.dir, "m1")
	if !moves.PidFileHeld(pid) {
		t.Fatal("the running move's pid file is not locked")
	}
	if b, _ := os.ReadFile(pid); strings.TrimSpace(string(b)) != fmt.Sprint(os.Getpid()) {
		t.Fatalf("pid file holds %q", b)
	}
	h.fm.release("m1")
	waitEnded(t, h.r, "m1")
	if moves.PidFileHeld(pid) {
		t.Fatal("the pid lock was kept after the move ended")
	}
}

func TestEventsEndWithTheFinalRecord(t *testing.T) {
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	_, ch, stop := h.r.Subscribe("m1")
	defer stop()
	expectStarted(t, h.fm, "m1")
	h.fm.release("m1")
	var last Event
	for ev := range ch {
		last = ev
	}
	if last.Kind != EventEnd || last.Record == nil || last.Record.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("last event %+v", last)
	}
}

// While this process ends a move from its record it holds the move's lock with no job; a second cancel must not signal
// this process, which would end v2vd and every move it runs.
func TestCancelOfMoveThisProcessHoldsWithoutAJobNeverSignalsItself(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "ending", testPlan("a", "vm-1", "", 1))
	release, err := moves.LockPid(moves.PidPath(h.dir, "ending"), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := h.r.Cancel(context.Background(), "ending"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := h.st.Request("ending", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.signals) != 0 {
		t.Fatalf("v2vd signalled itself: %v", h.signals)
	}
}

// Ending a move from its record can be a warm move's fallback, which powers the VM on again: Terminate and Wait must
// wait for it, and the caller going away (an HTTP client that disconnects) must not cut it short.
func TestWaitWaitsForCancelFromRecordAndTheCallerCannotAbortIt(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "gone", testPlan("a", "vm-1", "", 1))
	gate := make(chan struct{})
	seen := make(chan context.Context, 1)
	h.fm.mu.Lock()
	h.fm.tidyGate, h.fm.tidyCtx = gate, seen
	h.fm.mu.Unlock()
	caller, hangUp := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() { _, err := h.r.Cancel(caller, "gone"); cancelled <- err }()
	var tidyCtx context.Context
	select {
	case tidyCtx = <-seen:
	case <-time.After(3 * time.Second):
		t.Fatal("the tidy-up did not start")
	}
	hangUp()
	if tidyCtx.Err() != nil {
		t.Fatalf("the caller going away cancelled the tidy-up: %v", context.Cause(tidyCtx))
	}
	h.r.Terminate()
	if !errors.Is(context.Cause(tidyCtx), engine.ErrTerminated) {
		t.Fatalf("Terminate did not reach the tidy-up: cause %v", context.Cause(tidyCtx))
	}
	waited := make(chan struct{})
	go func() { h.r.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("Wait returned while the tidy-up still ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(gate)
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not return after the tidy-up ended")
	}
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
}

// A cancel request v2vd cannot read is not ignored: the person who wrote it is told nothing else, so v2vd logs it.
func TestUnreadableCancelRequestIsLoggedOncePerMove(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	expectStarted(t, h.fm, "m1")
	p, _ := h.st.LogPath("m1", "cancel")
	if err := os.WriteFile(p, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // about thirty polls
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, l := range h.logs {
		if strings.Contains(l, "m1") && strings.Contains(l, "cancel request") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, h.logs)
	}
	if h.r.Running("m1") == false {
		t.Fatal("the move was stopped by a request nobody could read")
	}
}

// A record v2vd cannot read is not a move it can resume or count, so each one is logged once, with the move id.
func TestUnreadableRecordIsLoggedOnceAtStartAndAtEveryStartCheck(t *testing.T) {
	h := setup(t, 0)
	if err := os.MkdirAll(filepath.Join(h.dir, "moves", "locked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "moves", "locked", "record.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.r.ResumeAll()
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 1), ""); err != nil {
		t.Fatal(err)
	}
	h.r.ResumeAll()
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, l := range h.logs {
		if strings.Contains(l, "locked") && strings.Contains(l, "cannot be read") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, h.logs)
	}
	want := help.Text("record-unreadable", "locked", "")
	if !strings.Contains(strings.Join(h.logs, "\n"), want[:strings.Index(want, ":")]) {
		t.Fatalf("log lacks the table text: %q", h.logs)
	}
}

func TestResumeAllLogsAListError(t *testing.T) {
	h := setup(t, 0)
	if err := os.WriteFile(filepath.Join(h.dir, "moves"), []byte("a file, not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.r.ResumeAll()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.logs) == 0 || !strings.Contains(strings.Join(h.logs, "\n"), "moves") {
		t.Fatalf("a failed list was not logged: %q", h.logs)
	}
}

func TestUnreadableRecordLogIsRedacted(t *testing.T) {
	h := setup(t, 0)
	pw := testEnv["GOVC_PASSWORD"]
	if pw == "" {
		t.Skip("no password in the test environment")
	}
	if err := os.MkdirAll(filepath.Join(h.dir, "moves", "x"+pw), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "moves", "x"+pw, "record.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.r.ResumeAll()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.logs {
		if strings.Contains(l, pw) {
			t.Fatalf("log holds the password: %q", l)
		}
	}
}

func (h *harness) logLines(id, word string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, l := range h.logs {
		if strings.Contains(l, id) && strings.Contains(l, word) {
			out = append(out, l)
		}
	}
	return out
}

// The v2vd journal has one line per move stopped at shutdown, and says whether it is left for resume (#114).
func TestTerminateLogsOneLinePerMoveStoppedAtShutdown(t *testing.T) {
	h := setup(t, 0)
	h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "")
	warm := testPlan("b", "vm-2", "", 1)
	warm.Mode = plan.ModeWarm
	h.r.Start(plan.ModeWarm, warm, "")
	expectStarted(t, h.fm, "m1", "m2")
	h.r.Terminate()
	h.r.Wait()
	if got := h.logLines("m2", "shutdown"); len(got) != 1 || !strings.Contains(got[0], "left running") {
		t.Fatalf("warm move: %q", got)
	}
	if got := h.logLines("m1", "shutdown"); len(got) != 1 || strings.Contains(got[0], "left running") {
		t.Fatalf("cold move: %q", got)
	}
}

// Each move start is one line in v2vd's journal that names the source (spec 3.8).
func TestStartLogsOneLineNamingTheSource(t *testing.T) {
	h := setup(t, 0)
	rec, err := h.r.Start(plan.ModeCold, testPlan("a", "vm-1", "", 1), "ann")
	if err != nil {
		t.Fatal(err)
	}
	name := "-"
	if rec.Source != nil {
		name = rec.Source.Name
	}
	got := h.logLines(rec.ID, "started")
	if len(got) != 1 || !strings.Contains(got[0], " source="+name) || !strings.Contains(got[0], "vm-a") {
		t.Fatalf("lines %q (source %q)", got, name)
	}
	expectStarted(t, h.fm, rec.ID)
}

func TestResumeAllLogsOneLinePerMoveResumedAtStart(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "a", testPlan("a", "vm-1", "", 1))
	h.r.ResumeAll()
	expectStarted(t, h.fm, "a")
	if got := h.logLines("move a", "resumed at start"); len(got) != 1 {
		t.Fatalf("lines: %q (all %q)", got, h.logs)
	}
}
