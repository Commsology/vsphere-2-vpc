package guestwin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// fakeSession is the ETW session as the system keeps it: it runs on after the agent stops. Events it records are held in
// a buffer and reach the file only when the session flushes, as the real one does (its flush timer is seconds).
type fakeSession struct {
	running bool
	file    string
	losses  Losses
	started []SessionConfig
	flushes int
	stops   int
	buf     []Event
	src     *fakeSource
}

func (s *fakeSession) flushBuffer() {
	s.src.files[s.file] = append(s.src.files[s.file], s.buf...)
	s.buf = nil
}

func (s *fakeSession) Start(c SessionConfig) error {
	s.started = append(s.started, c)
	s.running, s.file, s.losses = true, c.File, Losses{}
	s.src.files[c.File] = nil
	return nil
}
func (s *fakeSession) Stats() (Stats, error) {
	if !s.running {
		return Stats{}, ErrNoSession
	}
	return Stats{File: s.file, Losses: s.losses}, nil
}
func (s *fakeSession) Flush() error { s.flushes++; s.flushBuffer(); return nil }
func (s *fakeSession) Switch(file string) error {
	s.flushBuffer() // the buffers held so far go to the old file
	s.file = file
	s.src.files[file] = nil
	return nil
}
func (s *fakeSession) Stop() error { s.flushBuffer(); s.running = false; s.stops++; return nil }

// fakeSource is the files of the session. Writing an event to the session appends it to the current file.
type fakeSource struct {
	files map[string][]Event
	reads []string
}

func (f *fakeSource) Read(file string, skip uint64, fn func(Event)) (uint64, error) {
	f.reads = append(f.reads, fmt.Sprintf("%s@%d", file, skip))
	evs, ok := f.files[file]
	if !ok {
		return 0, fmt.Errorf("open %s: %w", file, os.ErrNotExist)
	}
	for _, e := range evs[min(skip, uint64(len(evs))):] {
		fn(e)
	}
	return uint64(len(evs)), nil
}

type rig struct {
	t      *testing.T
	dir    string
	clock  int64
	sess   *fakeSession
	src    *fakeSource
	fences int
	cfg    Config
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, dir: t.TempDir(), clock: 1000}
	r.src = &fakeSource{files: map[string][]Event{}}
	r.sess = &fakeSession{src: r.src}
	r.cfg = Config{
		Dir:          r.dir,
		Disks:        []DiskInfo{{Number: 0, Size: 10 * blk}},
		Session:      r.sess,
		Source:       r.src,
		Now:          func() int64 { return r.clock },
		Sleep:        func(d time.Duration) { r.clock += d.Nanoseconds() / 100 },
		PassTimeout:  time.Second,
		RotateEvents: 1000,
		Fence: func() error {
			r.fences++
			r.emit(Event{Time: r.clock + 1}) // the agent's own write to its folder, stamped after the cut
			return nil
		},
	}
	return r
}

// emit records an event in the session; it reaches the file at the next flush.
func (r *rig) emit(e Event) { r.sess.buf = append(r.sess.buf, e) }

func (r *rig) open() *Tracker {
	tr, err := Open(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	return tr
}

func TestOpenStartsTheSessionWithALongFlushTimerSequentialFileAndASizeLimit(t *testing.T) {
	r := newRig(t)
	r.open()
	if len(r.sess.started) != 1 {
		t.Fatalf("started %d sessions", len(r.sess.started))
	}
	c := r.sess.started[0]
	if c.Name != SessionName || c.File != filepath.Join(r.dir, EtwDir, "v2v-etw-000001.etl") {
		t.Fatalf("%+v", c)
	}
	if c.FlushSeconds < 2 || c.MaxFileMB == 0 || c.BufferKB > 64 {
		t.Fatalf("a flush timer under 2 s grew the file to 146 MB for 11,438 events (S-515 W3): %+v", c)
	}
}

func TestAPassCopiesWhatWasWrittenBeforeTheCutAndWaitsForALaterEvent(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.emit(write(500, 0, 2*blk, blk))
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if p.ForceCompare {
		t.Fatalf("compare forced: %v", p.Reasons)
	}
	got, _ := tr.Changed(p, 0)
	if want := []guesttrack.Range{{Block: 2, Count: 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if r.sess.flushes != 1 || r.fences != 1 {
		t.Fatalf("flushes %d fences %d: a pass flushes the session and makes its own write", r.sess.flushes, r.fences)
	}
}

func TestAnEventStampedBeforeTheCutButDeliveredAfterIsInThePassNotTheNext(t *testing.T) {
	r := newRig(t)
	r.cfg.Fence = func() error {
		r.emit(write(r.clock-5, 0, 0, 512)) // delivered by the flush, stamped before the cut
		r.emit(Event{Time: r.clock + 1})
		return nil
	}
	tr := r.open()
	p, _ := tr.Pass(0)
	if got, _ := tr.Changed(p, 0); len(got) != 1 || got[0].Block != 0 {
		t.Fatalf("%v", got)
	}
}

func TestThePassFlushesAfterTheFenceSoTheFenceEventIsDeliveredAtOnce(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if p.ForceCompare {
		t.Fatalf("an idle machine's pass was not trusted: %v (the fence event sat in a buffer)", p.Reasons)
	}
	if r.clock != 1000 {
		t.Fatalf("the pass waited %d ticks: the fence must be flushed, not wait for the flush timer", r.clock-1000)
	}
}

func TestAFenceStampedAtTheCutIsTriedAgainAfterAPause(t *testing.T) {
	r := newRig(t)
	calls := 0
	r.cfg.Fence = func() error {
		calls++
		stamp := r.clock // the session's clock is coarser: the first fence carries the cut's own time
		if calls > 1 {
			stamp = r.clock + 1
		}
		r.emit(Event{Time: stamp})
		return nil
	}
	tr := r.open()
	p, _ := tr.Pass(0)
	if p.ForceCompare || calls != 2 {
		t.Fatalf("compare %v after %d fences: %v", p.ForceCompare, calls, p.Reasons)
	}
}

func TestAPassThatNeverSeesALaterEventIsACompare(t *testing.T) {
	r := newRig(t)
	r.cfg.Fence = func() error { return nil }
	tr := r.open()
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if !p.ForceCompare || len(p.Reasons) == 0 {
		t.Fatalf("%+v", p)
	}
}

func TestAnyLostEventOrBufferMakesThePassACompareOnce(t *testing.T) {
	for name, l := range map[string]Losses{"events": {Events: 3}, "buffers": {Buffers: 1}, "real time": {RealTime: 2}} {
		r := newRig(t)
		tr := r.open()
		r.sess.losses = l
		p, _ := tr.Pass(0)
		if !p.ForceCompare {
			t.Fatalf("%s: a loss did not force a compare", name)
		}
		if p, _ = tr.Pass(p.Gen); p.ForceCompare {
			t.Fatalf("%s: the same loss forced a second compare: %v", name, p.Reasons)
		}
	}
}

func TestASessionThatStoppedIsStartedAgainInTheNextFileAndThePassIsACompare(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.emit(write(500, 0, 0, 512))
	_ = r.sess.Stop() // it reached its file limit
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if !p.ForceCompare || len(r.sess.started) != 2 {
		t.Fatalf("%+v started %d", p, len(r.sess.started))
	}
	if filepath.Base(r.sess.started[1].File) != "v2v-etw-000002.etl" {
		t.Fatalf("%s", r.sess.started[1].File)
	}
	if got, _ := tr.Changed(p, 0); len(got) != 1 {
		t.Fatalf("events written before the stop were lost: %v", got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, EtwDir, "v2v-etw-000001.etl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the consumed file was not deleted")
	}
}

func TestARestartedAgentFindsTheSessionRunningAndResumesFromTheSavedPosition(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.emit(write(500, 0, 0, 512))
	p, _ := tr.Pass(0)
	tr.Close(nil)

	r.emit(write(2000, 0, 4*blk, 512)) // written while the agent was down
	r.clock = 3000
	tr2 := r.open()
	if len(r.sess.started) != 1 {
		t.Fatal("a running session was started again")
	}
	p2, _ := tr2.Pass(p.Gen)
	if p2.ForceCompare {
		t.Fatalf("%v", p2.Reasons)
	}
	got, _ := tr2.Changed(p2, 0)
	if want := []guesttrack.Range{{Block: 0, Count: 1}, {Block: 4, Count: 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first pass after restart must hold both what was saved and what came while away: %v", got)
	}
}

func TestTheSavedStateRecordsTheClosedCutSoLateEventsAreSeenAfterARestart(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	if _, err := tr.Pass(0); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := LoadState(r.dir); st.ClosedUpTo != 1000 {
		t.Fatalf("closed up to %d, want the cut time 1000", st.ClosedUpTo)
	}
}

func TestResumeSkipsEventsAlreadyConsumed(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.emit(write(500, 0, 0, 512))
	r.emit(write(600, 0, blk, 512))
	if _, err := tr.Pass(0); err != nil {
		t.Fatal(err)
	}
	tr.Close(nil)
	r.src.reads = nil
	r.open()
	want := filepath.Join(r.dir, EtwDir, "v2v-etw-000001.etl") + "@3"
	if len(r.src.reads) == 0 || r.src.reads[0] != want {
		t.Fatalf("reads %v, want the first to be %s: the saved position is two writes and the fence", r.src.reads, want)
	}
}

func TestASessionGoneAtRestartMeansARebootAndTheFirstPassIsACompare(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	p, _ := tr.Pass(0)
	tr.Close(nil)
	_ = r.sess.Stop() // the machine rebooted: sessions do not survive it
	tr2 := r.open()
	if !tr2.Restarted() {
		t.Fatal("a session that was gone is a restart")
	}
	p2, _ := tr2.Pass(p.Gen)
	if !p2.ForceCompare {
		t.Fatal("no compare after the session was gone")
	}
	if p3, _ := tr2.Pass(p2.Gen); p3.ForceCompare {
		t.Fatalf("the compare was forced twice: %v", p3.Reasons)
	}
}

func TestRunningSessionWithNoSavedStateCannotBeTrusted(t *testing.T) {
	r := newRig(t)
	r.sess.running, r.sess.file = true, filepath.Join(r.dir, EtwDir, "v2v-etw-000001.etl")
	r.src.files[r.sess.file] = nil
	tr := r.open()
	if p, _ := tr.Pass(0); !p.ForceCompare {
		t.Fatal("events before the agent's state began are unknown")
	}
}

func TestAMissingFileMeansEventsWereLost(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	if _, err := tr.Pass(0); err != nil {
		t.Fatal(err)
	}
	tr.Close(nil)
	delete(r.src.files, filepath.Join(r.dir, EtwDir, "v2v-etw-000001.etl"))
	r.sess.file = filepath.Join(r.dir, EtwDir, "v2v-etw-000002.etl")
	r.src.files[r.sess.file] = nil
	tr2 := r.open()
	if p, _ := tr2.Pass(0); !p.ForceCompare {
		t.Fatal("a consumed-position file that is gone must force a compare")
	}
}

func TestTheFileIsSwitchedWhenItHoldsManyEventsAndTheOldOneIsDeletedOnceRead(t *testing.T) {
	r := newRig(t)
	r.cfg.RotateEvents = 3
	tr := r.open()
	old := r.sess.file
	if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		r.emit(write(int64(500+i), 0, uint64(i)*blk, 512))
	}
	p, _ := tr.Pass(0)
	if filepath.Base(r.sess.file) != "v2v-etw-000002.etl" {
		t.Fatalf("session file %s", r.sess.file)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old file was not deleted")
	}
	if got, _ := tr.Changed(p, 0); len(got) != 1 || got[0].Count != 4 {
		t.Fatalf("events of the old file were dropped: %v", got)
	}
	if p.ForceCompare {
		t.Fatalf("a switch is not a loss: %v", p.Reasons)
	}
}

func TestADiskThatChangedSizeBetweenRunsForcesACompare(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	if _, err := tr.Pass(0); err != nil {
		t.Fatal(err)
	}
	tr.Close(nil)
	r.cfg.Disks = []DiskInfo{{Number: 0, Size: 20 * blk}}
	tr2 := r.open()
	if p, _ := tr2.Pass(0); !p.ForceCompare {
		t.Fatal("a resized disk must be compared")
	}
}

func TestAnUntrustedDiskForcesACompareForever(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	tr.MarkUntrusted(0)
	for range 2 {
		if p, _ := tr.Pass(0); !p.ForceCompare {
			t.Fatal("an untrusted disk was trusted again")
		}
	}
}

func TestMarkedAndMarkUntrustedTakeTheDiskIndexTheCompareUses(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.emit(write(500, 0, 6*blk, 512))
	p, _ := tr.Pass(0)
	if !tr.Marked(0, 6) || tr.Marked(0, 7) {
		t.Fatalf("marked wrong after pass %d", p.Gen)
	}
	tr.MarkUntrusted(0)
	if !tr.Untrusted(0) {
		t.Fatal("not untrusted")
	}
}

func TestMaintainKeepsTheFileSmallAndTheStampsCurrentBetweenPasses(t *testing.T) {
	r := newRig(t)
	r.cfg.RotateEvents = 3
	tr := r.open()
	for i := range 4 {
		r.emit(write(int64(500+i), 0, uint64(i)*blk, 512))
	}
	if err := tr.Maintain(); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(r.sess.file) != "v2v-etw-000002.etl" {
		t.Fatalf("the file was not switched: %s", r.sess.file)
	}
	p, _ := tr.Pass(0)
	if got, _ := tr.Changed(p, 0); len(got) != 1 || got[0].Count != 4 || p.ForceCompare {
		t.Fatalf("%v %v", got, p)
	}
}

func TestMaintainStartsAStoppedSessionAgainAndTheNextPassIsACompare(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	_ = r.sess.Stop()
	if err := tr.Maintain(); err != nil {
		t.Fatal(err)
	}
	if len(r.sess.started) != 2 {
		t.Fatalf("started %d", len(r.sess.started))
	}
	if p, _ := tr.Pass(0); !p.ForceCompare {
		t.Fatal("a session that stopped lost events: the next pass must compare")
	}
}

func TestMaintainNotesLostEventsForTheNextPass(t *testing.T) {
	r := newRig(t)
	tr := r.open()
	r.sess.losses = Losses{Events: 2}
	if err := tr.Maintain(); err != nil {
		t.Fatal(err)
	}
	if p, _ := tr.Pass(0); !p.ForceCompare {
		t.Fatal("a loss seen between passes was forgotten")
	}
}
