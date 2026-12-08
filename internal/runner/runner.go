// Copied from veeam-vpc-restore@14e0e58 internal/runner/runner.go; changed: moves for restores, vSphere and Veeam; no queue, a limit that refuses, with refusals for NFC connections, a taken target and a taken VM; resume at start instead of tidy-and-interrupt; jobs share one cancel-with-cause context; the per-move pid lock; cancel-request polling; every log line redacted and kept with AppendLog; a cancel request that cannot be read is logged once per move.

// Package runner runs moves in the background inside v2vd: it starts, resumes, cancels and watches them, and resumes
// the moves left running when v2vd starts again. Each move holds the same pid lock the command line takes, so a move is
// never run by two processes.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// VeeamMoveLimit is the most Veeam moves v2vd runs at once from one VBR server, for the settings the page shows.
const VeeamMoveLimit = moves.VBRMax

// requestPoll is how often a job looks for its cancel request: the interval the engine's warm move uses.
const requestPoll = 5 * time.Second

// Config sets up a Runner.
type Config struct {
	Moves   moves.Deps
	DataDir string
	// Limit is how many moves may run at once; settings.DefaultMaxMoves when zero.
	Limit int
	Now   func() time.Time
	NewID func() string
	// NewBatchID makes the id of a batch; a random "b" and 8 hex digits when nil.
	NewBatchID func() string
	// Log, when set, receives what v2vd itself should log about the moves, such as a move it did not resume.
	Log func(string)
	// MoveEnded, when set, is called after a move's job has left the runner and after a cancel has ended a move from its
	// record, so v2vd can drop a source being removed once its last move ends.
	MoveEnded func()
}

// Attention is a move v2vd did not continue, and why.
type Attention struct {
	ID      string
	Message help.Message
}

// Event kinds.
const (
	EventRecord = "record" // the record changed
	EventLog    = "log"    // one log line
	EventEnd    = "end"    // the move's job ended; Record is the record as it ended
)

// Event is one thing that happened to a move.
type Event struct {
	Kind   string
	Record *store.Record
	Line   string
}

const subscriberBuffer = 1024

type sub struct {
	ch     chan Event
	closed bool
}

type job struct {
	id      string
	plan    plan.Plan
	ctx     context.Context
	cancel  context.CancelCauseFunc
	release func()
	// resume is true for a job that resumes a move, and atStart for one ResumeAll started.
	resume, atStart bool
}

// Runner runs moves.
type Runner struct {
	cfg     Config
	base    context.Context
	stop    context.CancelCauseFunc
	secrets []string
	poll    time.Duration

	// startMu makes each start or resume one step from its checks to its job being registered, so two calls at the
	// same moment cannot both pass the checks for one target, one VM or the last place.
	startMu   sync.Mutex
	mu        sync.Mutex
	jobs      map[string]*job
	attention map[string]help.Message
	// unreadable holds the ids of records already logged as unreadable.
	unreadable map[string]bool
	subs       map[string]map[*sub]struct{}
	// logs holds the log lines of each running job, so a watcher that joins late sees them too.
	logs map[string][]string
	wg   sync.WaitGroup

	// batchMu makes each pass of the batch scheduler, and each change to a saved batch, one step. It is taken before
	// startMu, which is taken before mu.
	batchMu       sync.Mutex
	batchFinished map[string]bool
	schedOnce     sync.Once
	kickCh        chan struct{}
}

// New returns a Runner. Every job's context derives from one context made from parent, which Terminate cancels.
func New(parent context.Context, cfg Config) *Runner {
	if cfg.Limit < 1 {
		cfg.Limit = settings.DefaultMaxMoves
	}
	if cfg.NewBatchID == nil {
		cfg.NewBatchID = func() string {
			b := make([]byte, 4)
			_, _ = rand.Read(b)
			return "b" + hex.EncodeToString(b)
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = func() string {
			b := make([]byte, 4)
			_, _ = rand.Read(b)
			return hex.EncodeToString(b)
		}
	}
	base, stop := context.WithCancelCause(parent)
	return &Runner{cfg: cfg, base: base, stop: stop, poll: requestPoll,
		secrets: moves.SecretValues(cfg.Moves.Getenv),
		jobs:    map[string]*job{}, attention: map[string]help.Message{}, unreadable: map[string]bool{},
		subs: map[string]map[*sub]struct{}{}, logs: map[string][]string{},
		batchFinished: map[string]bool{}, kickCh: make(chan struct{}, 1)}
}

// redact removes every source secret and the API key from text: the filter the engine's logs go through. The secrets of
// the sources in force are read at each call, so a login a reload brings in is hidden at once.
func (r *Runner) redact(text string) string {
	var b strings.Builder
	secrets := append(r.secrets[:len(r.secrets):len(r.secrets)], moves.SetSecretValues(r.cfg.Moves.Sources.Current())...)
	_, _ = moves.NewRedactWriter(&b, secrets...).Write([]byte(text))
	return b.String()
}

func (r *Runner) say(m help.Message) {
	if r.cfg.Log != nil {
		r.cfg.Log(m.Message)
	}
}

// journal writes one line to v2vd's own log, never to a move's log.
func (r *Runner) journal(format string, a ...any) {
	if r.cfg.Log != nil {
		r.cfg.Log(r.redact(fmt.Sprintf(format, a...)))
	}
}

// Terminate ends every job as SIGTERM ends the command line: each job's context is cancelled with the cause
// engine.ErrTerminated, so a warm move that is copying is left running for resume.
func (r *Runner) Terminate() { r.stop(engine.ErrTerminated) }

// Wait returns when every job has returned.
func (r *Runner) Wait() { r.wg.Wait() }

// Running says whether this runner runs the move now.
func (r *Runner) Running(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[id] != nil
}

// Attention is why a resume at start, or through the API, did not continue the move. A later Resume that runs clears it.
func (r *Runner) Attention(id string) (help.Message, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.attention[id]
	return m, ok
}

// Start saves the move as running and returns its record at once; the move runs in the background. It refuses a
// move over the limit, a vSphere move that would take the running moves past the NFC connections one vCenter allows,
// a Veeam move when two Veeam moves already run, and one whose target or VM (for a Veeam move, the backed-up machine)
// a running move already has. A refused move saves nothing.
func (r *Runner) Start(mode string, p plan.Plan, startedBy string) (store.Record, error) {
	return r.StartWith(mode, p, startedBy, StartOptions{})
}

// StartOptions are what a start knows beyond its plan.
type StartOptions struct {
	// SourceName is the source the plan was proposed from, kept with a saved plan or a batch entry, for a plan that names
	// none: the plan then starts on that source, or not at all, never on whatever source is the default by now.
	SourceName string
	// Sources is the set of sources the caller checked the plan against; nil means the set in force now. Every step of
	// the start uses this one set.
	Sources *sources.Set
}

// StartWith is Start with what the caller knows beyond the plan (StartOptions).
func (r *Runner) StartWith(mode string, p plan.Plan, startedBy string, o StartOptions) (store.Record, error) {
	md := r.cfg.Moves.Pinned()
	if o.Sources != nil {
		md.Sources = sources.NewHolder(o.Sources)
	}
	if mode != plan.ModeCold && mode != plan.ModeWarm {
		return store.Record{}, help.Errorf("plan-mode-unknown", mode)
	}
	if p.Mode != mode {
		return store.Record{}, help.Errorf("move-mode-mismatch", mode, p.Mode)
	}
	named := p
	if named.SourceName == "" {
		named.SourceName = o.SourceName
	}
	ref, err := md.SourceOf(named)
	if err != nil {
		return store.Record{}, err
	}
	mover, err := md.Prepare(r.base, named, ref)
	if err != nil {
		return store.Record{}, err
	}
	started := false
	defer func() {
		if !started {
			moves.End(mover, func(l string) { r.journal("%s", l) })
		}
	}()
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if err := r.checkStart(md.SourceSet(), moves.RunningMove{Plan: p, Source: ref}); err != nil {
		return store.Record{}, err
	}
	id := r.cfg.NewID()
	release, err := r.lock(id)
	if err != nil {
		return store.Record{}, err
	}
	rec := store.Record{ID: id, StartedBy: startedBy, Started: r.cfg.Now().UTC(), Plan: p, Source: ref, Outcome: store.Outcome{Status: store.StatusRunning}}
	run := mover.Move
	if mode == plan.ModeWarm {
		rec.Warm = &store.Warm{}
		run = mover.MoveWarm
	}
	if err := r.cfg.Moves.Store.SaveRecord(rec); err != nil {
		release()
		return store.Record{}, err
	}
	j := r.addJob(id, p, release, false, false)
	started = true
	sourceName := "-"
	if ref != nil {
		sourceName = ref.Name
	}
	r.journal("move %s started: %s, source=%s", id, p.VM.Name, sourceName)
	go r.run(j, func(ctx context.Context, o engine.Options) (store.Record, error) {
		defer moves.End(mover, o.Log)
		o.StartedBy, o.Source = startedBy, ref
		return run(ctx, p, o)
	})
	return rec, nil
}

// checkStart refuses a plan the running moves leave no room for. A move is running when its record says so: a move
// this runner runs, one another process runs, and one no process runs yet whose resources the record still holds.
// Only a move whose lock a live process holds, or that this runner runs, is reading disks or feeding VBR, so only
// those count towards the NFC connections and the Veeam limit. set is the one snapshot of the sources the start uses, and
// m the move about to start with the source it was resolved to.
func (r *Runner) checkStart(set *sources.Set, m moves.RunningMove) error {
	r.mu.Lock()
	n := len(r.jobs)
	r.mu.Unlock()
	if n >= r.cfg.Limit {
		return help.Errorf("move-limit-reached", n)
	}
	recs, err := r.listRecords()
	if err != nil {
		return err
	}
	var running []moves.RunningMove
	for _, rec := range recs {
		if rec.Outcome.Status != store.StatusRunning {
			continue
		}
		live := r.Running(rec.ID) || r.cfg.Moves.Locks.Held(moves.PidPath(r.cfg.DataDir, rec.ID))
		running = append(running, moves.RunningMove{ID: rec.ID, Plan: rec.Plan, Source: rec.Source, Live: live})
	}
	return moves.CheckFit(set, m, running)
}

// lock takes the move's pid lock, the one the command line takes, for this process.
func (r *Runner) lock(id string) (func(), error) {
	path := moves.PidPath(r.cfg.DataDir, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	release, err := r.cfg.Moves.Locks.Lock(path, r.cfg.Moves.Locks.Pid())
	if err != nil {
		return nil, help.Errorf("move-already-running", id)
	}
	return release, nil
}

func (r *Runner) addJob(id string, p plan.Plan, release func(), resume, atStart bool) *job {
	ctx, cancel := context.WithCancelCause(r.base)
	j := &job{id: id, plan: p, ctx: ctx, cancel: cancel, release: release, resume: resume, atStart: atStart}
	r.wg.Add(1)
	r.mu.Lock()
	r.jobs[id] = j
	r.mu.Unlock()
	return j
}

// Resume continues a running move that no live process holds, in the background.
func (r *Runner) Resume(id string) (store.Record, error) { return r.resume(id, false) }

func (r *Runner) resume(id string, atStart bool) (store.Record, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	rec, err := moves.CheckResume(r.cfg.Moves.Store, r.cfg.Moves.Locks, id)
	if err != nil {
		return rec, err
	}
	md := r.cfg.Moves.Pinned()
	// a move whose source is gone, or now at another address, is refused here with the reason, not in the background
	if err := md.CheckRecordSource(rec); err != nil {
		return rec, err
	}
	release, err := r.lock(id)
	if err != nil {
		return rec, err
	}
	r.mu.Lock()
	delete(r.attention, id)
	r.mu.Unlock()
	j := r.addJob(id, rec.Plan, release, true, atStart)
	go r.run(j, func(ctx context.Context, o engine.Options) (store.Record, error) {
		mover, err := md.Prepare(ctx, rec.Plan, rec.Source)
		if err != nil {
			return store.Record{}, err
		}
		defer moves.End(mover, o.Log)
		return mover.Resume(ctx, id, o)
	})
	return rec, nil
}

// listRecords lists the moves and logs each record that cannot be read, once for the life of this runner, so that a
// move v2vd cannot see does not pass without a word.
func (r *Runner) listRecords() ([]store.Record, error) {
	recs, skipped, err := r.cfg.Moves.Store.ListRecordsReport()
	for _, u := range skipped {
		r.mu.Lock()
		seen := r.unreadable[u.ID]
		r.unreadable[u.ID] = true
		r.mu.Unlock()
		if !seen {
			m := help.New("record-unreadable", u.ID, u.Err)
			m.Message = r.redact(m.Message)
			r.say(m)
		}
	}
	return recs, err
}

// ResumeAll is called once when v2vd starts. Every move whose record says running and whose lock no live process
// holds is resumed in the background, and ResumeAll returns at once. A move an earlier resume in this process could
// not continue is not tried again; it is returned with why, as is a move whose resume could not be started.
func (r *Runner) ResumeAll() []Attention {
	// the batches go on once the moves are resumed, so the scheduler counts them as running
	defer r.ResumeBatches()
	recs, err := r.listRecords()
	if err != nil {
		m := help.New("moves-unlistable", err)
		m.Message = r.redact(m.Message)
		r.say(m)
		return nil
	}
	var out []Attention
	for _, rec := range recs {
		if rec.Outcome.Status != store.StatusRunning || r.Running(rec.ID) {
			continue
		}
		if m, ok := r.Attention(rec.ID); ok {
			out = append(out, Attention{ID: rec.ID, Message: m})
			continue
		}
		if r.cfg.Moves.Locks.Held(moves.PidPath(r.cfg.DataDir, rec.ID)) {
			continue
		}
		if _, err := r.resume(rec.ID, true); err == nil {
			r.journal("move %s resumed at start in step %s", rec.ID, rec.Step)
		} else {
			m := r.refusal(rec.ID, err, true)
			r.mu.Lock()
			r.attention[rec.ID] = m
			r.mu.Unlock()
			r.say(m)
			out = append(out, Attention{ID: rec.ID, Message: m})
		}
	}
	return out
}

// SweepKept deletes every kept failed bare metal server whose deletion time has come (spec 3.9) and logs each. A release
// that fails is logged, and tried again by the next sweep, because the record keeps the time.
func (r *Runner) SweepKept() {
	swept, err := r.cfg.Moves.SweepKept(context.WithoutCancel(r.base), r.cfg.Now())
	if err != nil {
		m := help.New("bm-sweep-failed", err)
		m.Message = r.redact(m.Message)
		r.say(m)
		return
	}
	for _, s := range swept {
		if s.Err != nil {
			m := help.New("move-release-failed", s.ID, r.redact(s.Err.Error()))
			m.Message = r.redact(m.Message)
			r.say(m)
			continue
		}
		r.journal("move %s: the failed bare metal server was kept until its time, and is deleted", s.ID)
	}
}

// KeepSweeping sweeps for kept servers now and then every interval, until Terminate. v2vd calls it once at start, so a
// time that passed while v2vd was stopped is carried out at once.
func (r *Runner) KeepSweeping(every time.Duration) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			r.SweepKept()
			select {
			case <-r.base.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// refusal is why a resume did not continue the move, with any secret removed from the error's text.
func (r *Runner) refusal(id string, err error, atStart bool) help.Message {
	var m help.Message
	if atStart {
		m = help.New("resume-at-start-refused", id, err)
	} else {
		m = help.FromError(err)
	}
	m.Message = r.redact(m.Message)
	return m
}

// logger is the log of one move: each line is redacted, kept with AppendLog and sent to the watchers, one line at a time.
func (r *Runner) logger(id string) func(string) {
	var mu sync.Mutex
	return func(line string) {
		line = r.redact(line)
		mu.Lock()
		defer mu.Unlock()
		_ = r.cfg.Moves.Store.AppendLog(id, line)
		r.publish(id, Event{Kind: EventLog, Line: line})
	}
}

func (r *Runner) run(j *job, fn func(context.Context, engine.Options) (store.Record, error)) {
	defer r.wg.Done()
	done := make(chan struct{})
	polled := make(chan struct{})
	go r.pollCancel(j, done, polled)
	final, err := fn(j.ctx, engine.Options{
		ID:       j.id,
		Log:      r.logger(j.id),
		OnRecord: func(rec store.Record) { r.publish(j.id, Event{Kind: EventRecord, Record: &rec}) },
	})
	close(done)
	<-polled
	if saved, lerr := r.cfg.Moves.Store.LoadRecord(j.id); lerr == nil {
		final = saved
	}
	terminated := errors.Is(context.Cause(j.ctx), engine.ErrTerminated)
	if terminated {
		if final.Outcome.Status == store.StatusRunning {
			r.journal("move %s stopped at shutdown in step %s; it is left running and v2vd resumes it at the next start", j.id, final.Step)
		} else {
			r.journal("move %s ended at shutdown: %s", j.id, final.Outcome.Status)
		}
	}
	j.cancel(nil)
	// The lock is released before the job leaves the map, so a cancel never finds the lock held by this process
	// without the job to cancel.
	j.release()
	r.mu.Lock()
	if j.resume && err != nil && final.Outcome.Status == store.StatusRunning && !terminated {
		m := r.refusal(j.id, err, j.atStart)
		r.attention[j.id] = m
		defer r.say(m)
	}
	delete(r.jobs, j.id)
	r.mu.Unlock()
	r.publish(j.id, Event{Kind: EventEnd, Record: &final})
	r.closeSubscribers(j.id)
	r.ended()
	// a place and a wave may have opened for a batch
	r.kick()
}

func (r *Runner) ended() {
	if r.cfg.MoveEnded != nil {
		r.cfg.MoveEnded()
	}
}

// pollCancel cancels the job when its cancel request appears, so a cancel written by another process, such as
// v2v --local move cancel, reaches a move v2vd runs.
func (r *Runner) pollCancel(j *job, done <-chan struct{}, polled chan<- struct{}) {
	defer close(polled)
	t := time.NewTicker(r.poll)
	defer t.Stop()
	told := false
	for {
		select {
		case <-done:
			return
		case <-t.C:
			ok, err := r.cfg.Moves.Store.Request(j.id, "cancel")
			if ok {
				j.cancel(nil)
				return
			}
			// A request that exists but cannot be read, for example one written by another user, would otherwise
			// leave the person who asked believing the move is being cancelled.
			if err != nil && !told {
				told = true
				if r.cfg.Log != nil {
					r.cfg.Log(r.redact(help.Text("cancel-request-unreadable", j.id, err)))
				}
			}
		}
	}
}

// Cancel writes the move's cancel request and then stops the move where it runs: a job of this runner has its
// context cancelled with no cause; a move another live process runs is signalled as v2v move cancel signals it; a
// move no process runs is ended from its record. ctx is the caller's: it never aborts the ending, which runs under the
// runner's context until it is done.
func (r *Runner) Cancel(ctx context.Context, id string) (store.Record, error) {
	st := r.cfg.Moves.Store
	rec, err := moves.CancelRequest(st, id)
	if err != nil {
		return rec, err
	}
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j != nil {
		j.cancel(nil)
		return rec, nil
	}
	path := moves.PidPath(r.cfg.DataDir, id)
	if b, err := os.ReadFile(path); err == nil && r.cfg.Moves.Locks.Held(path) {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			// this process holds the lock with no job while it ends the move from its record, or just before a
			// resume registers its job: the request is written, and a signal would end v2vd itself
			if pid == r.cfg.Moves.Locks.Pid() {
				return rec, nil
			}
			if err := r.cfg.Moves.Locks.Signal(pid); err != nil {
				return rec, help.Errorf("move-cancel-failed", id, err)
			}
			return rec, nil
		}
	}
	// a job that ended between the request and here has a final record, which is not tidied again
	if rec, err = st.LoadRecord(id); err != nil {
		return rec, err
	}
	if rec.Outcome.Status != store.StatusRunning {
		return rec, help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	// Ending a warm move from its record can be its fallback, which powers the VM on again. It runs under the
	// runner's context, not the caller's, so a caller that goes away cannot cut it short, Terminate reaches it with
	// engine.ErrTerminated as it reaches a job, and Wait waits for it.
	r.wg.Add(1)
	defer r.wg.Done()
	endCtx, stop := context.WithCancelCause(r.base)
	defer stop(nil)
	defer r.ended()
	return r.cfg.Moves.CancelFromRecord(endCtx, id, r.logger(id))
}

// Subscribe returns the log lines a running job has written so far, a channel of the events that follow, and a
// function that stops the delivery. The channel is closed after the end event, or when the subscriber falls too far
// behind. A move with no job has no history; its log is in the store.
func (r *Runner) Subscribe(id string) ([]string, <-chan Event, func()) {
	s := &sub{ch: make(chan Event, subscriberBuffer)}
	r.mu.Lock()
	if r.subs[id] == nil {
		r.subs[id] = map[*sub]struct{}{}
	}
	r.subs[id][s] = struct{}{}
	history := append([]string(nil), r.logs[id]...)
	r.mu.Unlock()
	return history, s.ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.dropLocked(id, s)
	}
}

func (r *Runner) dropLocked(id string, s *sub) {
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
	delete(r.subs[id], s)
	if len(r.subs[id]) == 0 {
		delete(r.subs, id)
	}
}

func (r *Runner) publish(id string, ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch ev.Kind {
	case EventLog:
		if r.jobs[id] != nil {
			r.logs[id] = append(r.logs[id], ev.Line)
		}
	case EventEnd:
		delete(r.logs, id)
	}
	for s := range r.subs[id] {
		select {
		case s.ch <- ev:
		default:
			r.dropLocked(id, s)
		}
	}
}

func (r *Runner) closeSubscribers(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for s := range r.subs[id] {
		r.dropLocked(id, s)
	}
}
