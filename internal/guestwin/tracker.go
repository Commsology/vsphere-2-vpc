package guestwin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// The session the agent starts. It is the agent's own multiplexed system session, not the NT Kernel Logger that other
// tools use (spec 4.2, evidence 2), and it belongs to the system: it keeps recording when the agent stops.
const (
	SessionName = "v2v-guest-disk"
	// EtwDir is the folder of the session's files, inside the data folder.
	EtwDir = "etw"
	// FlushSeconds is the flush timer. One second grew the file to 146 MB for 11,438 events (S-515 W3), so it is longer;
	// each pass also asks for a flush of its own.
	FlushSeconds = 5
	// BufferKB is the size of each buffer; smaller buffers also keep the file small.
	BufferKB = 32
	// MaxFileMB is the size limit of one file. A session that reaches it stops, and the agent treats that as a loss.
	MaxFileMB = 256
	// MinBuffers and MaxBuffers bound the memory the session may use.
	MinBuffers = 16
	MaxBuffers = 128
)

// ErrNoSession is returned by Session.Stats when the session is not running.
var ErrNoSession = errors.New("the ETW session is not running")

// SessionConfig says how to start the session. File is a full path; the session writes a sequential file (not a circular
// one), and Config.Fence-driven passes keep it small by switching files.
type SessionConfig struct {
	Name         string
	File         string
	BufferKB     uint32
	MinBuffers   uint32
	MaxBuffers   uint32
	MaxFileMB    uint32
	FlushSeconds uint32
}

// Stats are what the system says about the running session.
type Stats struct {
	File   string // the file it is writing now
	Losses Losses
}

// Session is the ETW session. The Windows implementation calls the Event Tracing API; tests use a fake.
type Session interface {
	// Start starts the session with the DiskIo kernel flag, in sequential file mode with the system clock.
	Start(SessionConfig) error
	// Stats returns ErrNoSession when the session is not running.
	Stats() (Stats, error)
	// Flush writes the buffers held in memory to the file.
	Flush() error
	// Switch makes the running session write to another file; the buffers held so far go to the old one.
	Switch(file string) error
	// Stop stops the session. A session that is not running is not an error.
	Stop() error
}

// Source reads a session file.
type Source interface {
	// Read passes every event of the file after the first skip events to fn, in time order, and returns how many events
	// the file holds. It returns an error wrapping os.ErrNotExist when the file is gone.
	Read(file string, skip uint64, fn func(Event)) (uint64, error)
}

// Config says what to track and how to reach the system.
type Config struct {
	Dir     string // the data folder
	Disks   []DiskInfo
	Session Session
	Source  Source
	// Now is the system time as a FILETIME, the clock of the session's events.
	Now func() int64
	// Fence makes one small write in the data folder and flushes it, so the session records an event stamped after the
	// cut even when the machine is idle.
	Fence        func() error
	Sleep        func(time.Duration)
	PassTimeout  time.Duration
	RotateEvents uint64 // switch to a new file when the current one holds this many events
}

// Pass is one cut of the generation.
type Pass struct {
	Gen       byte
	Confirmed byte
	// ForceCompare is true when the stamps cannot be trusted for this pass: events were lost, the session stopped or the
	// agent was away through a reboot, a disk changed, or a disk is untrusted. The pass must compare every block.
	ForceCompare bool
	Reasons      []string
}

// Tracker finds the blocks that changed since the last confirmed pass.
type Tracker struct {
	mu          sync.Mutex // Pass and Maintain run on different goroutines
	cfg         Config
	core        *Core
	pos         Position
	cur         string // base name of the file the session writes
	baseline    Losses
	forceNext   bool
	reasons     []string
	restarted   bool
	last        Pass
	checkpoints []Checkpoint
}

const pollInterval = 100 * time.Millisecond

func fileName(seq int) string { return fmt.Sprintf("v2v-etw-%06d.etl", seq) }

func sequence(name string) int {
	var n int
	_, _ = fmt.Sscanf(name, "v2v-etw-%06d.etl", &n)
	return n
}

func (t *Tracker) path(name string) string { return filepath.Join(t.cfg.Dir, EtwDir, name) }

func (t *Tracker) lost(reason string) {
	t.forceNext = true
	t.reasons = append(t.reasons, reason)
}

// Open starts or finds the session, loads the saved state and reads every event the session recorded since the saved
// position, so a restarted agent loses nothing the session kept while it was away.
func Open(cfg Config) (*Tracker, error) {
	t := &Tracker{cfg: cfg, core: NewCore(cfg.Disks)}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, EtwDir), 0o700); err != nil {
		return nil, err
	}
	st, had, err := LoadState(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("the saved state is unreadable: %w", err)
	}
	if had {
		if t.core.Restore(st) {
			t.lost("a disk was added, removed or resized since the agent last ran")
		}
		if st.Lost {
			t.lost("events were lost before the agent last stopped")
		}
		t.pos, t.baseline, t.checkpoints = st.Position, st.Baseline, st.Checkpoints
	}
	stats, err := cfg.Session.Stats()
	switch {
	case errors.Is(err, ErrNoSession):
		if had {
			t.restarted = true
			t.lost("the event session was not running when the agent started (a reboot, or the session reached its size limit)")
		}
		if err := t.startSession(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		t.cur = filepath.Base(stats.File)
		if !had {
			t.lost("the event session was already running and the agent had no saved state, so its events cannot be placed")
			t.pos, t.baseline = Position{File: t.cur}, stats.Losses
		}
	}
	return t, t.drain()
}

func (t *Tracker) startSession() error {
	seq := 1
	if t.pos.File != "" {
		seq = sequence(t.pos.File) + 1
	}
	t.cur = fileName(seq)
	c := SessionConfig{
		Name: SessionName, File: t.path(t.cur), BufferKB: BufferKB, MinBuffers: MinBuffers, MaxBuffers: MaxBuffers,
		MaxFileMB: MaxFileMB, FlushSeconds: FlushSeconds,
	}
	if err := t.cfg.Session.Start(c); err != nil {
		return fmt.Errorf("start the event session: %w", err)
	}
	t.baseline = Losses{}
	if t.pos.File == "" {
		t.pos = Position{File: t.cur}
	}
	return nil
}

// drain applies every event after the saved position. Files before the current one are read to their end and deleted.
func (t *Tracker) drain() error {
	for t.pos.File != t.cur {
		_, err := t.cfg.Source.Read(t.path(t.pos.File), t.pos.Events, t.core.Apply)
		switch {
		case errors.Is(err, os.ErrNotExist):
			t.lost("the event file " + t.pos.File + " is gone")
		case err != nil:
			return err
		}
		if err := os.Remove(t.path(t.pos.File)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		t.pos = Position{File: fileName(sequence(t.pos.File) + 1)}
	}
	n, err := t.cfg.Source.Read(t.path(t.cur), t.pos.Events, t.core.Apply)
	if err != nil {
		return err
	}
	t.pos.Events = n
	return nil
}

// Restarted is true when the session was gone at Open although the agent had run before: the machine rebooted, or the
// session stopped. The agent then takes a first look at the USN journals.
func (t *Tracker) Restarted() bool { return t.restarted }

// Checkpoints are the USN journal positions saved when the agent last stopped.
func (t *Tracker) Checkpoints() []Checkpoint { return t.checkpoints }

// Pass cuts the generation and returns what the pass must know. confirmed is the generation of the last pass the worker
// confirmed, or 0 when there is none. Call Changed for each disk afterwards.
func (t *Tracker) Pass(confirmed byte) (Pass, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureSession(); err != nil {
		return Pass{}, err
	}
	at := t.cfg.Now()
	gen := t.core.Cut(at)
	defer t.core.Finish(at)
	if err := t.waitForLaterEvent(at); err != nil {
		return Pass{}, err
	}
	if err := t.checkLosses(); err != nil {
		return Pass{}, err
	}
	if t.pos.Events >= t.cfg.RotateEvents {
		if err := t.rotate(); err != nil {
			return Pass{}, err
		}
	}
	t.core.Finish(at)
	p := Pass{Gen: gen, Confirmed: confirmed}
	for i := range t.cfg.Disks {
		if t.core.Untrusted(i) {
			t.reasons = append(t.reasons, fmt.Sprintf("the tracker missed a write on disk %d", t.cfg.Disks[i].Number))
			t.forceNext = true
		}
	}
	p.ForceCompare, p.Reasons = t.forceNext, t.reasons
	t.forceNext, t.reasons, t.last = false, nil, p
	return p, t.save()
}

// ensureSession starts the session again if it stopped, which loses the events of the gap.
func (t *Tracker) ensureSession() error {
	if _, err := t.cfg.Session.Stats(); errors.Is(err, ErrNoSession) {
		t.lost("the event session had stopped")
		return t.startSession()
	}
	return nil
}

// Maintain is the work between passes: it restarts a stopped session, reads what the session recorded, notes losses for
// the next pass, switches to a new file when the current one is large and saves the state. Without it a busy machine
// would fill the file to its limit, which stops the session.
func (t *Tracker) Maintain() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureSession(); err != nil {
		return err
	}
	if err := t.cfg.Session.Flush(); err != nil {
		return fmt.Errorf("flush the event session: %w", err)
	}
	if err := t.drain(); err != nil {
		return err
	}
	if err := t.checkLosses(); err != nil {
		return err
	}
	if t.pos.Events >= t.cfg.RotateEvents {
		if err := t.rotate(); err != nil {
			return err
		}
	}
	return t.save()
}

// waitForLaterEvent reads the session until it has delivered an event stamped later than the cut, so no event stamped
// before the cut is still on its way. Each round writes the fence and then flushes, in that order, because the fence's
// own event sits in a session buffer until a flush; a fence stamped at the cut (the session's clock is coarser than the
// agent's) is followed by another after a pause. If no later event comes in time the pass cannot be trusted.
func (t *Tracker) waitForLaterEvent(at int64) error {
	deadline := t.cfg.Now() + t.cfg.PassTimeout.Nanoseconds()/100
	for {
		if err := t.cfg.Fence(); err != nil {
			return fmt.Errorf("write the fence: %w", err)
		}
		if err := t.cfg.Session.Flush(); err != nil {
			return fmt.Errorf("flush the event session: %w", err)
		}
		if err := t.drain(); err != nil {
			return err
		}
		if t.core.Ready(at) {
			return nil
		}
		if t.cfg.Now() >= deadline {
			t.lost("no disk event stamped after the cut arrived in time, so earlier events may still be missing")
			return nil
		}
		t.cfg.Sleep(pollInterval)
	}
}

func (t *Tracker) checkLosses() error {
	s, err := t.cfg.Session.Stats()
	if errors.Is(err, ErrNoSession) {
		t.lost("the event session stopped during the pass")
		return nil
	}
	if err != nil {
		return err
	}
	var more []string
	if s.Losses.Events > t.baseline.Events {
		more = append(more, fmt.Sprintf("%d events lost", s.Losses.Events-t.baseline.Events))
	}
	if s.Losses.Buffers > t.baseline.Buffers {
		more = append(more, fmt.Sprintf("%d buffers lost", s.Losses.Buffers-t.baseline.Buffers))
	}
	if s.Losses.RealTime > t.baseline.RealTime {
		more = append(more, fmt.Sprintf("%d real-time buffers lost", s.Losses.RealTime-t.baseline.RealTime))
	}
	if len(more) > 0 {
		t.lost("the event session lost data: " + strings.Join(more, ", "))
	}
	t.baseline = s.Losses
	return nil
}

// rotate switches the session to a new file and reads the old one to its end before deleting it, so the file stays small
// and no event falls between the files.
func (t *Tracker) rotate() error {
	next := fileName(sequence(t.cur) + 1)
	if err := t.cfg.Session.Switch(t.path(next)); err != nil {
		return fmt.Errorf("switch the event file: %w", err)
	}
	t.cur = next
	return t.drain()
}

// Changed returns the blocks of disk i (the index in Config.Disks) that the pass must copy.
func (t *Tracker) Changed(p Pass, i int) ([]guesttrack.Range, error) {
	if i < 0 || i >= len(t.cfg.Disks) {
		return nil, fmt.Errorf("no tracked disk %d", i)
	}
	return t.core.Changed(i, p.Confirmed, p.Gen), nil
}

// Marked says whether the tracker has marked the block since the generation the worker last confirmed. It is the
// guestcompare.Tracker method of the self-check.
func (t *Tracker) Marked(disk uint8, block uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.core.Marked(int(disk), block, t.last.Confirmed, t.last.Gen)
}

// MarkUntrusted records that the tracker missed a write on the disk: every later pass on it is a checksum compare.
func (t *Tracker) MarkUntrusted(disk uint8) { t.core.MarkUntrusted(int(disk)) }

// Untrusted reports whether the disk was marked untrusted.
func (t *Tracker) Untrusted(disk uint8) bool { return t.core.Untrusted(int(disk)) }

func (t *Tracker) save() error {
	st := t.core.Export()
	st.Position, st.Baseline, st.Lost, st.Checkpoints = t.pos, t.baseline, t.forceNext, t.checkpoints
	return SaveState(t.cfg.Dir, st)
}

// Close saves the state with the USN journal positions at this moment. The session keeps recording.
func (t *Tracker) Close(checkpoints []Checkpoint) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.checkpoints = checkpoints
	return t.save()
}
