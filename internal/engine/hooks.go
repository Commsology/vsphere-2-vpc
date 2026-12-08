package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// The four points of a move where a hook runs, as the plan's hooks section names them.
const (
	pointBeforeFirstCopy = "beforeFirstCopy"
	pointBeforeStop      = "beforeStop"
	pointAfterAnswer     = "afterAnswer"
	pointAfterFallBack   = "afterFallBack"
)

// HookRunner runs one installed hook. The engine passes the hook's name as the plan gives it; the runner finds the
// file, refuses an unsafe one, and runs it. A non-nil error means the hook did not run, exited non-zero or timed out.
type HookRunner interface {
	Run(ctx context.Context, name string, in hook.Input, timeout time.Duration, logLine func(string)) (hook.Result, error)
}

// DirHooks runs hooks from the hooks folder Dir. It resolves the name each time it runs, because the file may have
// changed since the plan was checked.
type DirHooks struct{ Dir string }

// Run resolves name in the hooks folder and runs it.
func (d DirHooks) Run(ctx context.Context, name string, in hook.Input, timeout time.Duration, logLine func(string)) (hook.Result, error) {
	path, err := hook.Resolve(d.Dir, name)
	if err != nil {
		now := time.Now()
		return hook.Result{Start: now, End: now, ExitCode: -1}, err
	}
	return hook.Run(ctx, path, in, timeout, logLine)
}

func hookRef(p plan.Plan, point string) *plan.HookRef {
	if p.Hooks == nil {
		return nil
	}
	switch point {
	case pointBeforeFirstCopy:
		return p.Hooks.BeforeFirstCopy
	case pointBeforeStop:
		return p.Hooks.BeforeStop
	case pointAfterAnswer:
		return p.Hooks.AfterAnswer
	case pointAfterFallBack:
		return p.Hooks.AfterFallBack
	}
	return nil
}

// hookInput is what the hook reads on its standard input.
func (r *run) hookInput(p plan.Plan, point, step string) hook.Input {
	r.mu.Lock()
	target := r.target.PrimaryIP
	r.mu.Unlock()
	if target == "" {
		target = p.Target.IP
	}
	return hook.Input{MoveID: r.id, VM: p.VM.Name, ServerName: p.Target.Name, OldAddress: oldAddress(p), NewAddress: target,
		Step: step, Point: point, Mode: p.Mode, Warm: p.Mode == plan.ModeWarm}
}

// oldAddress is the source's address: the first IPv4 address VMware Tools reports on the carried card, or on any card.
// When Tools reported none (a VM that is off, or has no Tools), it is the plan's target address, because the move
// carries the source's address to the new server.
func oldAddress(p plan.Plan) string {
	for _, carried := range []bool{true, false} {
		for _, n := range p.VM.NICs {
			if n.Carried != carried {
				continue
			}
			if ip := firstIPv4(n.IPs); ip != "" {
				return ip
			}
		}
	}
	return p.Target.IP
}

// hookFailure is the result of a hook that did not succeed, in words: its exit code, "timed out", or why it could not run.
func hookFailure(res hook.Result, err error) string {
	switch {
	case res.TimedOut:
		return "timed out"
	case res.ExitCode > 0:
		return fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return err.Error()
}

// runHook runs the hook the plan names for point, in step. It returns nil when the plan names none or the point already
// finished (a resumed move does not run it again). It saves the run with its start before the hook starts, and with its
// end after, so a resume can tell a finished point from one that was running when v2vd stopped; that one runs again and
// the log says so. The error says how the hook failed; the caller decides what that means for the move. A move that is
// cancelled while the hook runs returns the cancel instead.
func (r *run) runHook(ctx context.Context, p plan.Plan, point, step string) (failure string, err error) {
	ref := hookRef(p, point)
	if ref == nil {
		return "", nil
	}
	start := r.e.d.Now().UTC()
	r.mu.Lock()
	idx := -1
	for i, h := range r.rec.HookRuns {
		if h.Point == point {
			idx = i
		}
	}
	if idx >= 0 && !r.rec.HookRuns[idx].End.IsZero() {
		r.mu.Unlock()
		return "", nil
	}
	if idx >= 0 {
		r.logf("hook %s (%s) runs again: it had started at %s and the control process stopped before it finished", point, ref.Name,
			r.rec.HookRuns[idx].Start.Format("2006-01-02T15:04:05Z"))
		r.rec.HookRuns[idx] = store.HookRun{Point: point, Name: ref.Name, Start: start}
	} else {
		r.rec.HookRuns = append(r.rec.HookRuns, store.HookRun{Point: point, Name: ref.Name, Start: start})
		idx = len(r.rec.HookRuns) - 1
	}
	r.mu.Unlock()
	r.save()

	timeout, terr := hook.ParsePointTimeout(ref.Timeout, point)
	var res hook.Result
	var herr error
	switch {
	case terr != nil:
		res, herr = hook.Result{Start: start, End: start, ExitCode: -1}, terr
	case r.e.d.Hooks == nil:
		res, herr = hook.Result{Start: start, End: start, ExitCode: -1}, help.Errorf("hook-not-installed", ref.Name, "a hooks folder (this control process has none)")
	default:
		r.logf("hook %s (%s) started", point, ref.Name)
		res, herr = r.e.d.Hooks.Run(ctx, ref.Name, r.hookInput(p, point, step), timeout, r.hookLine)
	}
	if res.End.IsZero() {
		res.End = r.e.d.Now().UTC()
	}
	r.mu.Lock()
	r.rec.HookRuns[idx] = store.HookRun{Point: point, Name: ref.Name, Start: start, End: res.End.UTC(), ExitCode: res.ExitCode, TimedOut: res.TimedOut}
	r.mu.Unlock()
	r.save()
	if herr == nil {
		r.logf("hook %s (%s) finished", point, ref.Name)
		return "", nil
	}
	if cerr := ctx.Err(); cerr != nil && !res.TimedOut {
		return "", cerr
	}
	failure = hookFailure(res, herr)
	r.logf("hook %s (%s) failed: %s", point, ref.Name, failure)
	return failure, herr
}

// hookLine puts one line of a hook's output in the move log, through the same filter as the engine's other log lines.
func (r *run) hookLine(line string) {
	line = r.redact(line)
	r.logf("hook: %s", line)
}

// hookBefore runs a hook whose failure ends the move: the error is a hook-failed failure that names the point, the hook
// and how it failed.
func (r *run) hookBefore(p plan.Plan, point string) error {
	step := r.currentStep()
	failure, err := r.runHook(r.ctx, p, point, step)
	if failure == "" {
		return err
	}
	return help.Errorf("hook-failed", point, hookRef(p, point).Name, failure)
}

// hookAfter runs a hook whose failure is only a warning on the record.
func (r *run) hookAfter(ctx context.Context, p plan.Plan, point, step, code string) {
	failure, _ := r.runHook(ctx, p, point, step)
	if failure != "" {
		r.warn(help.New(code, hookRef(p, point).Name, failure))
	}
}

func (r *run) currentStep() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Step
}
