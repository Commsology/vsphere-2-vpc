// Package guestagent is the command loop of the agent that runs inside a Linux guest being moved warm (spec
// docs/specs/2026-12-04-warm-agent.md, 7.1 and 8.3). It dials the worker, runs each command the worker sends (the first
// copy, a pass, a compare, the stop of the source, a release) by calling guesttrack, guestcopy, guestcompare and
// guestcutover, and reports progress and the end of each command on the control stream.
//
// The agent keeps its state in memory only. A command carries the plan's disk sizes, so an agent that restarted rebuilds its
// disks from the command itself.
package guestagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcutover"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// Tracker is the write tracker as the agent uses it; *guesttrack.Tracker is the real one.
type Tracker interface {
	guestcutover.Tracker
	// Dirty is how many bytes of disk i are marked: what the next pass will send.
	Dirty(i int) (uint64, error)
	// Marked says whether the next pass would copy block of disk i, given the generation of the last confirmed pass. The compare
	// asks it of each block that differs, to find a write the tracker missed.
	Marked(i int, block uint64, confirmed byte) (bool, error)
	// Confirmed is the generation of the last pass the worker confirmed, which the tracker kept while the agent was away.
	Confirmed() (byte, error)
	Close() error
}

// Config is what an Agent is made of. Everything that touches the system is a field, so a test can replace it.
type Config struct {
	Settings guestlink.Settings
	Cert     tls.Certificate
	// Disks lists the guest's whole disks (guestcopy.ListDisks on the running system).
	Disks func() ([]guestcopy.Disk, error)
	// Mapper lists the extents a filesystem uses for the first copy.
	Mapper guestcopy.FSMapper
	// FinalMapper lists the extents for the final pass, which runs with every filesystem already frozen. Nil means Mapper.
	// A Mapper that freezes a filesystem to check its list (guestcopy.Verified) must not be used here: the freeze is held.
	FinalMapper guestcopy.FSMapper
	// Tracker starts the write tracker for the disks, in plan order. Nil, or a nil answer, means every pass is a compare.
	Tracker func(disks []guesttrack.Disk) Tracker
	// NewCutover makes the Cutover that stops the source, given the agent's final pass and the addresses the fence lets
	// through. guestcutover.NewSystem is the real one.
	NewCutover func(final guestcutover.Final, allow []string) (*guestcutover.Cutover, error)
	// System reads the facts of the running system that the plan's checks need (guestcheck.Read on the real one). Nil means the
	// agent cannot read them, and a check command fails.
	System func() guestlink.SystemFacts
	// CPUs is how many CPUs the guest has, for the number of data streams (D276); zero means runtime.NumCPU.
	CPUs int
	// LinkTimeout is the longest the agent waits for the worker to answer a data frame (default 2 minutes).
	LinkTimeout time.Duration
	// Window and Chunk tune the sender (guestcopy.Options).
	Window, Chunk uint64
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Logf writes a line to the agent's log; nil writes to standard error. It is silent while the source is held.
	Logf func(format string, a ...any)
}

// state is what the agent knows of this move's disks after a command has named them.
type state struct {
	planned []uint64
	disks   []guestcopy.Disk
	srcs    []*guestlink.Source
	tracker Tracker
	sender  *guestcopy.Sender
	final   *guestcutover.FinalPass
	data    []net.Conn
	// untrusted is the disks on which a compare found a write the tracker never marked (D254): every later pass on them is a
	// compare. It is read by the final pass, and written by the compare, one command at a time.
	untrusted map[uint8]bool
}

func (s *state) close() {
	for _, f := range s.srcs {
		f.Close()
	}
	for _, c := range s.data {
		c.Close()
	}
	if s.tracker != nil {
		s.tracker.Close()
	}
}

// Agent runs the commands of one move.
type Agent struct {
	cfg Config
	cut *guestcutover.Cutover

	mu       sync.Mutex // one command at a time owns the state
	st       *state
	progress func(disk uint8, offset uint64) // told by the sender after each confirmed window of the first copy
}

// New returns an Agent. It makes the Cutover now, so a stop cannot fail for want of one.
func New(cfg Config) (*Agent, error) {
	if cfg.Disks == nil || cfg.Mapper == nil || cfg.NewCutover == nil {
		return nil, errors.New("the agent needs its disks, its filesystem mapper and its cutover")
	}
	if cfg.LinkTimeout <= 0 {
		cfg.LinkTimeout = 2 * time.Minute
	}
	if cfg.FinalMapper == nil {
		cfg.FinalMapper = cfg.Mapper
	}
	a := &Agent{cfg: cfg}
	host, _, err := net.SplitHostPort(cfg.Settings.WorkerAddr)
	if err != nil {
		return nil, fmt.Errorf("the worker's address %q is not host:port", cfg.Settings.WorkerAddr)
	}
	if a.cut, err = cfg.NewCutover(finalFunc(a.finalRun), []string{host}); err != nil {
		return nil, err
	}
	return a, nil
}

type finalFunc func(ctx context.Context) (guestlink.Report, error)

func (f finalFunc) Run(ctx context.Context) (guestlink.Report, error) { return f(ctx) }

func (a *Agent) now() time.Time {
	if a.cfg.Now != nil {
		return a.cfg.Now()
	}
	return time.Now()
}

func (a *Agent) logf(format string, args ...any) {
	if guestcutover.Quiet() { // nothing is written while the source is frozen
		return
	}
	if a.cfg.Logf != nil {
		a.cfg.Logf(format, args...)
		return
	}
	fmt.Fprintf(os.Stderr, "v2v-guest: "+format+"\n", args...)
}

// Run dials the worker and serves its commands until ctx ends, dialling again with a growing pause when the worker cannot be
// reached or the link ends.
func (a *Agent) Run(ctx context.Context) {
	defer func() {
		a.mu.Lock()
		if a.st != nil {
			a.st.close()
			a.st = nil
		}
		a.mu.Unlock()
	}()
	for backoff := time.Second; ctx.Err() == nil; backoff = min(backoff*2, time.Minute) {
		c, err := guestlink.DialControl(ctx, a.cfg.Settings, a.cfg.Cert)
		if err != nil {
			a.logf("cannot reach the worker, will retry: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			continue
		}
		backoff = time.Second
		a.serve(ctx, c)
		c.Close()
	}
}

// serve reads commands from the control stream until it ends. A command runs while the stream is read, so a stream that ends
// cancels it: a worker that is gone must not leave a copy, or a freeze, running (the watchdog thaws what is frozen).
func (a *Agent) serve(ctx context.Context, c net.Conn) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-cctx.Done(); c.Close() }() // a read that waits for the worker ends when the agent is told to stop
	var wmu sync.Mutex
	send := func(u guestlink.Update) {
		j, _ := json.Marshal(u)
		wmu.Lock()
		defer wmu.Unlock()
		_ = guestlink.WriteFrame(c, guestlink.Frame{Type: guestlink.TControl, Payload: j})
	}
	var running sync.WaitGroup
	busy := false
	var bmu sync.Mutex
	defer running.Wait()
	for {
		f, err := guestlink.ReadFrame(c)
		if err != nil {
			return
		}
		var cmd guestlink.Command
		if f.Type != guestlink.TControl || json.Unmarshal(f.Payload, &cmd) != nil {
			return
		}
		if cmd.Op == guestlink.OpRelease {
			// a release answers at once, even while a stop is held: the cutover decides under its own lock
			rep := a.cut.Handle(cctx, cmd, nil)
			send(guestlink.Update{Report: rep, Done: true, Error: rep.Error})
			continue
		}
		bmu.Lock()
		if busy {
			bmu.Unlock()
			send(guestlink.Update{Done: true, Error: "the agent's last command is still running"})
			continue
		}
		busy = true
		bmu.Unlock()
		running.Add(1)
		go func() {
			defer running.Done()
			a.handle(cctx, cmd, send)
			bmu.Lock()
			busy = false
			bmu.Unlock()
		}()
	}
}

func (a *Agent) handle(ctx context.Context, cmd guestlink.Command, send func(guestlink.Update)) {
	var (
		rep guestlink.Report
		err error
	)
	switch cmd.Op {
	case guestlink.OpFirstCopy:
		rep, err = a.firstCopy(ctx, cmd, send)
	case guestlink.OpPass:
		rep, err = a.pass(ctx, cmd)
	case guestlink.OpCompare:
		rep, err = a.compare(ctx, cmd)
	case guestlink.OpStop:
		rep = a.stop(ctx, cmd, send)
	case guestlink.OpCheck:
		rep, err = a.check()
	default:
		err = fmt.Errorf("the agent does not know the command %q", cmd.Op)
	}
	u := guestlink.Update{Report: rep, Done: true}
	if err != nil {
		u.Error = err.Error()
	}
	send(u)
}

// check reports the facts of the system. It reads only; it opens no disk and starts no tracker.
func (a *Agent) check() (guestlink.Report, error) {
	if a.cfg.System == nil {
		return guestlink.Report{}, errors.New("this agent cannot read the facts of the system")
	}
	f := a.cfg.System()
	return guestlink.Report{System: &f}, nil
}

// stop runs the cutover's stop. A server that cannot be made ready is reported as abandoned, because nothing was held.
func (a *Agent) stop(ctx context.Context, cmd guestlink.Command, send func(guestlink.Update)) guestlink.Report {
	a.mu.Lock()
	_, err := a.ensure(ctx, cmd.Planned, false)
	a.mu.Unlock()
	if err != nil {
		return guestlink.Report{Abandoned: true, Error: "the disks could not be prepared for the final pass: " + err.Error()}
	}
	return a.cut.Handle(ctx, cmd, func(r guestlink.Report) { send(guestlink.Update{Report: r}) })
}

// finalRun is the cutover's final pass: the same pass as an ordinary one, on the state the stop's command prepared.
func (a *Agent) finalRun(ctx context.Context) (guestlink.Report, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil {
		return guestlink.Report{}, errors.New("the agent has no disks prepared for a final pass")
	}
	return a.runPass(ctx, a.st)
}

// ensure makes the state for the plan's disks when there is none, or when fresh asks for a new one. A guest that lacks a
// planned disk, or has a disk the plan does not list, is an error. The caller holds a.mu.
func (a *Agent) ensure(ctx context.Context, planned []uint64, fresh bool) (*state, error) {
	if a.st != nil && !fresh && (len(planned) == 0 || equalSizes(a.st.planned, planned)) {
		return a.st, nil
	}
	if len(planned) == 0 {
		return nil, errors.New("the command names no disks")
	}
	raw, err := a.cfg.Disks()
	if err != nil {
		return nil, err
	}
	kept, err := guestcopy.WithoutConfigDisk(raw, guestlink.OpenSource)
	if err != nil {
		return nil, err
	}
	ordered, err := guestcopy.Assign(kept, planned)
	if err != nil {
		return nil, err
	}
	if a.st != nil {
		a.st.close()
		a.st = nil
	}
	st := &state{planned: append([]uint64(nil), planned...), disks: ordered}
	for _, d := range ordered {
		f, err := guestlink.OpenSource(d.Path)
		if err != nil {
			st.close()
			return nil, err
		}
		st.srcs = append(st.srcs, f)
	}
	// The tracker starts before anything is read, so a write made while the first copy runs is marked.
	if a.cfg.Tracker != nil {
		td := make([]guesttrack.Disk, len(ordered))
		for i, d := range ordered {
			td[i] = guesttrack.Disk{Name: d.Name, Dev: guesttrack.DevNumber(d.Major, d.Minor), Size: d.Size}
		}
		st.tracker = a.cfg.Tracker(td)
	}
	cpus := a.cfg.CPUs
	if cpus <= 0 {
		cpus = runtime.NumCPU()
	}
	var links []guestcopy.Link
	for range streamCount(a.cfg.Settings.Streams, cpus) {
		conn, err := guestlink.DialData(ctx, a.cfg.Settings, a.cfg.Cert)
		if err != nil {
			st.close()
			return nil, fmt.Errorf("a data stream to the worker: %w", err)
		}
		st.data = append(st.data, conn)
		links = append(links, st.link(conn, a.cfg.LinkTimeout))
	}
	st.sender = guestcopy.NewStreamSender(links, guestcopy.Options{
		Window: a.cfg.Window, Chunk: a.cfg.Chunk,
		// a stream that failed is closed by the sender and replaced by a new one; the others carry on
		Redial: func(ctx context.Context) (guestcopy.Link, error) {
			c, err := guestlink.DialData(ctx, a.cfg.Settings, a.cfg.Cert)
			if err != nil {
				return nil, err
			}
			st.data = append(st.data, c)
			return st.link(c, a.cfg.LinkTimeout), nil
		},
		Progress: func(disk uint8, offset uint64) {
			if a.progress != nil {
				a.progress(disk, offset)
			}
		},
	})
	fp := &guestcutover.FinalPass{Sender: st.sender, Now: a.cfg.Now, Untrusted: func(disk uint8) bool { return st.untrusted[disk] }}
	if st.tracker != nil {
		fp.Tracker = st.tracker
		// A first copy starts the move's record again. Any other command finds the pass the worker last confirmed where the
		// tracker kept it, so an agent that restarted does not send every block ever marked (#644).
		if fresh {
			_ = st.tracker.SetConfirmed(0)
		} else if g, err := st.tracker.Confirmed(); err == nil {
			fp.Confirmed = g
		}
	}
	for i, d := range ordered {
		fp.Disks = append(fp.Disks, guestcutover.FinalDisk{Index: i, Src: st.srcs[i], Size: d.Size,
			Regions: func() ([]guestcopy.Extent, error) { return guestcopy.UsedExtents(d.Size, d.Parts, a.cfg.FinalMapper) }})
	}
	st.final = fp
	a.st = st
	return st, nil
}

// streamLink is a data stream that drops itself from the state when the sender closes it, so the state holds only live streams.
type streamLink struct {
	guestcopy.ConnLink
	st *state
}

func (l streamLink) Close() error {
	l.st.data = slices.DeleteFunc(l.st.data, func(c net.Conn) bool { return c == l.Conn })
	return l.Conn.Close()
}

func (s *state) link(c net.Conn, timeout time.Duration) guestcopy.Link {
	return streamLink{ConnLink: guestcopy.ConnLink{Conn: c, Timeout: timeout}, st: s}
}

// maxStreams is the most data streams the agent opens whatever the move file says.
const maxStreams = 8

// streamCount is how many TLS streams carry the data: one for each two CPUs, so that the encryption of the streams stays under
// half the CPU, and no more than the move file allows (D276). Measured on a Classic Linux server at 4 vCPUs, one stream gave
// 612 MiB/s and two gave 727 MiB/s; on 1 vCPU the encryption alone took the whole CPU (spec 8.3).
func streamCount(setting, cpus int) int {
	return max(1, min(setting, cpus/2, maxStreams))
}

func equalSizes(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
