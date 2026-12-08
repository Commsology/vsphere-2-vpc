package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// stopGrace is how long beyond the plan's watchdog the control side waits for the agent to say it has thawed the source: the
// watchdog fires in the agent at the limit, and its report has to cross the link.
const stopGrace = 30 * time.Second

// releaseWait is how long Release waits for the agent to say the source is thawed and unfenced.
const releaseWait = time.Minute

// AgentStopper is the AgentCutover of production: it gives the agent the stop command of the plan (spec 7.1 steps 3 to 5),
// which the agent runs by itself (fence, hook, freeze of every filesystem, final pass, power-off after the worker's
// confirmation, watchdog), and reads the agent's report through the move's control path. It does not power the server off
// through Classic: the engine does that once Stop returns nil.
type AgentStopper struct {
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
	// Poll is the wait between looks at the agent's status.
	Poll time.Duration
}

func (s AgentStopper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s AgentStopper) after(d time.Duration) <-chan time.Time {
	if s.After != nil {
		return s.After(d)
	}
	return time.After(d)
}

func (s AgentStopper) poll() time.Duration {
	if s.Poll > 0 {
		return s.Poll
	}
	return time.Second
}

// Stop returns nil as soon as the agent reports that the worker confirmed the final pass; the agent powers the source off
// right after it says so. It returns an abandoned code only when the agent says it thawed and unfenced the source, which is
// the one case where the passes can carry on. Silence, a failed command and a deadline are plain errors, which fall back:
// the agent may have confirmed and powered off without its last report arriving, and a fall-back powers the server on
// whichever way it went.
func (s AgentStopper) Stop(ctx context.Context, link AgentControl, p plan.Plan) error {
	a := p.AgentSettings()
	watchdog := time.Duration(a.WatchdogMinutes) * time.Minute
	cmd := guestlink.Command{Op: guestlink.OpStop, Planned: plannedSizes(p), Stop: &guestlink.StopSettings{Fence: a.FenceOn(), Quiesce: a.QuiesceOn(), Hook: a.PreCutoverHook,
		WatchdogSeconds: int(watchdog / time.Second)}}
	if err := link.AgentStart(ctx, cmd); err != nil {
		return help.Errorf("agent-command-failed", "stop the server", err)
	}
	deadline := s.now().Add(watchdog + stopGrace)
	var last error
	for {
		st, err := link.AgentStatus(ctx)
		switch {
		case err != nil:
			last = err
		case st.Report.Final:
			return nil
		case st.Report.Abandoned:
			return abandoned(st.Report)
		case !st.Running && st.Error != "":
			return help.Errorf("agent-command-failed", "stop the server", st.Error)
		case !st.Running:
			return help.Errorf("agent-command-failed", "stop the server", "it ended without confirming the final pass")
		}
		if !s.now().Before(deadline) {
			return s.silent(watchdog, last)
		}
		select {
		case <-ctx.Done():
			return help.Errorf("agent-command-failed", "stop the server", ctx.Err())
		case <-s.after(s.poll()):
		}
	}
}

func (s AgentStopper) silent(limit time.Duration, last error) error {
	why := "the agent's status gave no report of it"
	if last != nil {
		why = last.Error()
	}
	return help.Errorf("agent-final-pass-silent", minutesText(limit), why)
}

func minutesText(d time.Duration) string {
	if m := int(d / time.Minute); m == 1 {
		return "1 minute"
	} else {
		return fmt.Sprintf("%d minutes", m)
	}
}

// abandoned is the error for a report that says the agent left the source running. Whether the agent never froze anything
// or thawed on the watchdog is in its own words.
func abandoned(r guestlink.Report) error {
	if r.Error != "" && r.Error != guestlink.WatchdogReason {
		return help.Errorf("agent-switchover-not-ready", r.Error)
	}
	return help.Errorf("agent-switchover-abandoned")
}

// isAbandon is whether an error from Stop says the source runs again and the switchover is given up.
func isAbandon(err error) bool {
	c := help.CodeOf(err)
	return c == "agent-switchover-abandoned" || c == "agent-switchover-not-ready"
}

// Release asks the agent to thaw every filesystem and remove the fence, and waits for its answer. It is safe at any time
// while the agent runs, and does nothing once a stop was confirmed: that stop is final.
func (s AgentStopper) Release(ctx context.Context, link AgentControl) error {
	if err := link.AgentStart(ctx, guestlink.Command{Op: guestlink.OpRelease}); err != nil {
		return help.Errorf("agent-command-failed", "thaw and unfence the server", err)
	}
	deadline := s.now().Add(releaseWait)
	var last error
	for {
		st, err := link.AgentStatus(ctx)
		switch {
		case err != nil:
			last = err
		case !st.Running && st.Error != "":
			return help.Errorf("agent-command-failed", "thaw and unfence the server", st.Error)
		case !st.Running:
			return nil
		}
		if !s.now().Before(deadline) {
			why := "it did not answer"
			if last != nil {
				why = last.Error()
			}
			return help.Errorf("agent-command-failed", "thaw and unfence the server", why)
		}
		select {
		case <-ctx.Done():
			return help.Errorf("agent-command-failed", "thaw and unfence the server", ctx.Err())
		case <-s.after(s.poll()):
		}
	}
}
