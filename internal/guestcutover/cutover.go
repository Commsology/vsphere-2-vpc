// Package guestcutover stops the source of a Linux warm move (spec docs/specs/2026-12-04-warm-agent.md, section 7.1 steps 3
// to 5): it fences the source, runs the plan's hook, freezes every filesystem, makes the final pass, powers the source off
// once the worker has confirmed the final pass, and thaws and unfences it if the worker does not confirm in time. Everything
// that needs the kernel sits behind an interface; the Linux implementations are in the files ending _linux.go.
package guestcutover

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// Mount is one filesystem to freeze.
type Mount struct {
	Path   string
	Source string
	FSType string
}

// Skipped is a mounted filesystem that is not frozen, with the reason.
type Skipped struct {
	Path, FSType, Reason string
}

// Fence drops inbound traffic to the source except from the addresses in allow.
type Fence interface {
	On(allow []string) error
	Off() error
}

// Freezer lists and freezes filesystems. Freeze blocks new writes and flushes dirty data (fsfreeze(8)).
type Freezer interface {
	// Mounts returns the filesystems to freeze, leaves first and the root last, and the ones left out.
	Mounts() ([]Mount, []Skipped, error)
	Freeze(Mount) error
	Thaw(Mount) error
}

// Power powers the machine off at once, with no further flush.
type Power interface{ PowerOff() error }

// Final makes the final pass: it switches the tracker's markers, sends the last changed blocks and returns nil only when the
// worker has confirmed them as written and flushed. It writes nothing to any disk.
type Final interface {
	Run(ctx context.Context) (guestlink.Report, error)
}

// Timer is a started watchdog.
type Timer interface{ Stop() bool }

// Config is what a Cutover uses. Every field is required except AfterFunc, Hook and HookTimeout.
type Config struct {
	Fence   Fence
	Freezer Freezer
	Power   Power
	Final   Final
	// Hook runs a program and returns when it ends; nil refuses a plan that names a hook.
	Hook func(ctx context.Context, program string) error
	// HookTimeout is the longest the hook may run (default 2 minutes, and never more than half the watchdog).
	HookTimeout time.Duration
	// Allow are the addresses the fence lets through: the worker's.
	Allow []string
	// AfterFunc starts the watchdog; the default is time.AfterFunc.
	AfterFunc func(d time.Duration, f func()) Timer
}

type state int

const (
	idle      state = iota
	holding         // fenced or frozen, the final pass not yet confirmed
	confirmed       // the worker confirmed; the source is never released after this
)

// Cutover runs the stop of one source. One Cutover serves one move.
type Cutover struct {
	cfg Config

	// mu guards everything below. It is the one place that decides whether a stop ends in a power-off or a thaw: the worker's
	// confirmation and the watchdog both take it, and whichever comes first wins.
	mu      sync.Mutex
	st      state
	fenced  bool
	frozen  []Mount
	timer   Timer
	cancel  context.CancelFunc
	log     []string
	aborted bool   // the watchdog or a release ended this stop
	why     string // and this is why
	run     int    // the number of the current stop, so a stop that was released cannot act on the next one
	notify  func(guestlink.Report)
}

// New returns a Cutover.
func New(cfg Config) *Cutover {
	if cfg.AfterFunc == nil {
		cfg.AfterFunc = func(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }
	}
	if cfg.HookTimeout <= 0 {
		cfg.HookTimeout = 2 * time.Minute
	}
	return &Cutover{cfg: cfg}
}

var quiet atomic.Bool

// Quiet is true while the source is fenced or frozen: the agent then writes nothing to its own log or standard output,
// because under systemd both go to a journal on a filesystem that may be frozen.
func Quiet() bool { return quiet.Load() }

func (c *Cutover) note(format string, a ...any) {
	c.log = append(c.log, fmt.Sprintf(format, a...))
}

// Stop runs steps 3 to 5 of spec 7.1 for the settings s. notify is told each report that the worker should see: the
// watchdog's abandon and the confirmed final pass (before the power-off). Stop returns the last report. A stop that ends
// in Abandoned left the source running, thawed and unfenced; one that ends in Final left it frozen and powered it off.
func (c *Cutover) Stop(ctx context.Context, s guestlink.StopSettings, notify func(guestlink.Report)) guestlink.Report {
	c.mu.Lock()
	if c.st != idle {
		c.mu.Unlock()
		return guestlink.Report{Error: "a stop is already running"}
	}
	c.st, c.log, c.aborted, c.notify = holding, nil, false, notify
	c.run++
	run := c.run
	ctx, c.cancel = context.WithCancel(ctx)
	quiet.Store(true)
	watchdog := time.Duration(s.WatchdogSeconds) * time.Second
	c.timer = c.cfg.AfterFunc(watchdog, c.expire)
	c.mu.Unlock()
	defer c.cancel()

	if err := c.prepare(ctx, s, watchdog); err != nil {
		return c.abandon(run, "the server could not be made ready for the final pass: "+err.Error())
	}
	rep, err := c.cfg.Final.Run(ctx)
	if err != nil {
		return c.abandon(run, "the final pass failed: "+err.Error())
	}
	return c.confirm(run, rep)
}

// prepare is the fence, the hook and the freeze. A failure leaves nothing frozen that the caller does not release.
func (c *Cutover) prepare(ctx context.Context, s guestlink.StopSettings, watchdog time.Duration) error {
	if s.Fence {
		if err := c.cfg.Fence.On(c.cfg.Allow); err != nil {
			return fmt.Errorf("fence: %w", err)
		}
		c.mu.Lock()
		c.fenced = true
		c.note("fenced: all inbound traffic dropped except from %v", c.cfg.Allow)
		c.mu.Unlock()
	}
	if !s.Quiesce {
		return ctx.Err()
	}
	if s.Hook != "" {
		if c.cfg.Hook == nil {
			return errors.New("this agent cannot run a hook")
		}
		hctx, cancel := context.WithTimeout(ctx, min(c.cfg.HookTimeout, watchdog/2))
		err := c.cfg.Hook(hctx, s.Hook)
		cancel()
		if err != nil {
			return fmt.Errorf("hook %s: %w", s.Hook, err)
		}
		c.mu.Lock()
		c.note("hook %s ended", s.Hook)
		c.mu.Unlock()
	}
	mounts, skipped, err := c.cfg.Freezer.Mounts()
	if err != nil {
		return fmt.Errorf("list filesystems: %w", err)
	}
	c.mu.Lock()
	for _, sk := range skipped {
		c.note("not frozen: %s (%s): %s", sk.Path, sk.FSType, sk.Reason)
	}
	c.mu.Unlock()
	for _, m := range mounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Record the mount before the freeze so a freeze that half works is thawed too.
		c.mu.Lock()
		c.frozen = append(c.frozen, m)
		c.mu.Unlock()
		if err := c.cfg.Freezer.Freeze(m); err != nil {
			return fmt.Errorf("freeze %s: %w", m.Path, err)
		}
		c.mu.Lock()
		c.note("froze %s", m.Path)
		c.mu.Unlock()
	}
	return nil
}

// confirm is the worker's confirmation of the final pass. If the watchdog or a release got there first the source is
// already thawed and must not be powered off. Otherwise the stop is final from here: the watchdog is stopped, the worker is
// told, and the source is powered off and never thawed.
func (c *Cutover) confirm(run int, rep guestlink.Report) guestlink.Report {
	c.mu.Lock()
	if c.run != run || c.st != holding || c.aborted {
		out := c.endReport(guestlink.Report{Abandoned: true, Error: c.why})
		c.mu.Unlock()
		return out
	}
	c.st = confirmed
	c.timer.Stop()
	c.note("final pass confirmed by the worker; powering off")
	rep.Final = true
	rep = c.endReport(rep)
	notify := c.notify
	c.mu.Unlock()
	if notify != nil {
		notify(rep)
	}
	if err := c.cfg.Power.PowerOff(); err != nil {
		c.mu.Lock()
		c.note("power-off failed: %v; the source stays frozen", err)
		rep.Error = "power-off failed: " + err.Error()
		rep = c.endReport(rep)
		c.mu.Unlock()
	}
	return rep
}

func (c *Cutover) endReport(r guestlink.Report) guestlink.Report {
	r.Log = append(append([]string(nil), c.log...), r.Log...)
	return r
}

// abandon releases what is held and reports that the source runs again.
func (c *Cutover) abandon(run int, reason string) guestlink.Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run == run && c.st == holding {
		c.releaseLocked()
	}
	c.note("abandoned: %s", reason)
	return c.endReport(guestlink.Report{Abandoned: true, Error: reason})
}

// expire is the watchdog: the worker did not confirm in time.
func (c *Cutover) expire() {
	c.mu.Lock()
	if c.st != holding {
		c.mu.Unlock()
		return
	}
	c.aborted, c.why = true, guestlink.WatchdogReason
	c.releaseLocked()
	c.note("abandoned: %s", guestlink.WatchdogReason)
	rep := c.endReport(guestlink.Report{Abandoned: true, Error: guestlink.WatchdogReason})
	notify := c.notify
	cancel := c.cancel
	c.mu.Unlock()
	cancel()
	if notify != nil {
		notify(rep)
	}
}

// Release thaws every filesystem and removes the fence. It works at any time and does nothing when nothing is held. After
// the worker confirmed the final pass the source is never released: that stop is final.
func (c *Cutover) Release() error {
	c.mu.Lock()
	if c.st != holding {
		c.mu.Unlock()
		return nil
	}
	c.aborted, c.why = true, "the stop was released by a release command"
	err := c.releaseLocked()
	cancel := c.cancel
	c.mu.Unlock()
	cancel()
	return err
}

// releaseLocked thaws in the reverse of the freeze order, so the root is thawed first and everything above it can write
// again, and only then removes the fence: the fence's own tool is a program on the root filesystem. Every step is tried even
// after one fails. The caller holds mu.
func (c *Cutover) releaseLocked() error {
	var errs []error
	for i := len(c.frozen) - 1; i >= 0; i-- {
		m := c.frozen[i]
		if err := c.cfg.Freezer.Thaw(m); err != nil {
			errs = append(errs, fmt.Errorf("thaw %s: %w", m.Path, err))
			c.note("thaw %s failed: %v", m.Path, err)
		} else {
			c.note("thawed %s", m.Path)
		}
	}
	c.frozen = nil
	if c.fenced {
		if err := c.cfg.Fence.Off(); err != nil {
			errs = append(errs, fmt.Errorf("remove the fence: %w", err))
			c.note("removing the fence failed: %v", err)
		} else {
			c.note("fence removed")
		}
		c.fenced = false
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	c.st = idle
	quiet.Store(false)
	return errors.Join(errs...)
}

// Handle runs a stop or a release command and returns the agent's answer. It takes no other command. A stop needs its
// settings and a watchdog: a frozen source with no watchdog could never be thawed if the worker went away.
func (c *Cutover) Handle(ctx context.Context, cmd guestlink.Command, notify func(guestlink.Report)) guestlink.Report {
	switch cmd.Op {
	case guestlink.OpStop:
		if cmd.Stop == nil {
			return guestlink.Report{Error: "the stop command carries no settings"}
		}
		if cmd.Stop.WatchdogSeconds < 1 {
			return guestlink.Report{Error: "the stop command sets no watchdog, so nothing would thaw the source if the worker went away"}
		}
		return c.Stop(ctx, *cmd.Stop, notify)
	case guestlink.OpRelease:
		err := c.Release()
		c.mu.Lock()
		defer c.mu.Unlock()
		rep := c.endReport(guestlink.Report{})
		if err != nil {
			rep.Error = err.Error()
		}
		return rep
	}
	return guestlink.Report{Error: "this part of the agent takes only the stop and release commands, not " + string(cmd.Op)}
}
