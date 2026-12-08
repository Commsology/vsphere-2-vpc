package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/client"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func (s *session) moveCmd() *cobra.Command {
	move := &cobra.Command{Use: "move", Short: "Start, watch, cancel or release a move"}
	move.AddCommand(s.startCmd(), s.switchoverCmd(), s.resumeCmd(), s.listCmd(), s.statusCmd(), s.cancelCmd(), s.releaseCmd(), s.keepCmd(), s.exportCmd(), s.agentCmd())
	return move
}

func (s *session) startCmd() *cobra.Command {
	var cold, warm, wait bool
	var batchFile, batchSource string
	cmd := &cobra.Command{
		Use:   "start (--cold | --warm) plan.yaml | start --batch batch.yaml",
		Short: "Start a move: v2vd runs it, or with --local this process runs it until it ends",
		Long: "Start the plan's move. With V2V_URL set, v2vd runs the move: this command prints the move's id once v2vd has started it " +
			"and returns, and --wait follows the move until it ends and exits as a local start would. Give --local to run the move in " +
			"this process instead (see \"With --local\" below). Give exactly one of --cold and --warm, and the plan's mode must match it.\n\n" +
			"A cold move needs the VM already powered off. Run v2v move cancel <id> to cancel: the move then removes everything it " +
			"made, except that a Veeam move whose new server passed its confirm step keeps the server and finishes. If a step after the copy fails, the move falls back: the target volumes are kept, and v2v move release <id> deletes them.\n\n" +
			"A warm move copies the disks while the VM runs, repeats the copy, and stops the VM only when you run " +
			"v2v move switchover <id>. It can take hours or days. v2vd keeps the move running when this command or your shell ends, " +
			"and resumes it when v2vd restarts; v2v move status <id> shows its progress.\n\n" +
			"With --local, this process runs the move until it ends, and Ctrl-C cancels it. Run a warm move so that it survives " +
			"your shell closing, on the control VSI: systemd-run --unit v2v-<id> v2v move start --local --warm " +
			"plan.yaml, or nohup v2v move start --local --warm plan.yaml &. If the process dies, v2v move resume <id> continues the move. " +
			"Ending the process with SIGTERM (systemctl stop, a reboot, kill) while the VM still runs leaves the move for " +
			"v2v move resume; Ctrl-C or v2v move cancel <id> cancels it.\n\n" +
			"With --batch, start the moves of a batch file instead (see \"v2v batch --help\"): v2vd checks the whole batch, starts nothing " +
			"if any entry is refused, and otherwise prints the batch's id.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			if batchFile != "" {
				if cold || warm || len(args) > 0 {
					return refusedError{help.Errorf("batch-invalid", "give --batch alone: the batch file sets each entry's mode, and its entries name their VMs or plans")}
				}
				return s.startBatch(cmd, local, batchFile, batchSource, wait)
			}
			if len(args) != 1 {
				return cobra.ExactArgs(1)(cmd, args)
			}
			if cold == warm {
				return refusedError{help.Errorf("move-needs-cold-or-warm")}
			}
			p, err := plan.Load(args[0])
			if err != nil {
				return err
			}
			if warm && p.SourceKind() == plan.SourceVeeam {
				return refusedError{help.Errorf("plan-veeam-cold-only")}
			}
			mode := plan.ModeCold
			if warm {
				mode = plan.ModeWarm
			}
			if p.Mode != mode {
				return refusedError{help.Errorf("move-mode-mismatch", mode, p.Mode)}
			}
			if !local {
				return s.startRemote(cmd, mode, p, wait)
			}
			if errs := p.CheckHooks(hook.Dir(s.dataDir)); len(errs) > 0 {
				var r help.Refusals
				for _, e := range errs {
					r = append(r, help.FromError(e))
				}
				return refusedError{r}
			}
			ctx := cmd.Context()
			// v2vd checks the plan before it starts the move and answers a refusal with status 422; a local start
			// checks it the same way, so a refused plan exits with ExitRefused and starts nothing
			// one set of sources for the check, the choice of source and the login
			md := s.moveDeps()
			if _, err := md.CheckPlan(ctx, p); err != nil {
				return asRefusal(err)
			}
			ref, err := md.SourceOf(p)
			if err != nil {
				return asRefusal(err)
			}
			mover, err := md.Prepare(ctx, p, ref)
			if err != nil {
				return err
			}
			defer moves.End(mover, s.logTo(cmd))
			id := s.d.NewID()
			if err := os.MkdirAll(filepath.Dir(s.pidPath(id)), 0o700); err != nil {
				return err
			}
			release, err := s.d.LockPid(s.pidPath(id), s.d.Pid())
			if err != nil {
				return err
			}
			defer release()
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "move %s started; follow it with: v2v move status %s\n", id, id)
			run := mover.Move
			if warm {
				run = mover.MoveWarm
			}
			rec, err := run(ctx, p, engine.Options{ID: id, Source: ref, Log: s.logTo(cmd)})
			return finish(out, rec, err, id)
		},
	}
	cmd.Flags().BoolVar(&cold, "cold", false, "run a cold move: the VM is already powered off")
	cmd.Flags().BoolVar(&warm, "warm", false, "run a warm move: the VM keeps running while its disks are copied")
	cmd.Flags().StringVar(&batchFile, "batch", "", "start the moves of this batch file (YAML or JSON) through v2vd, in waves; with --wait, follow until every move has ended")
	cmd.Flags().StringVar(&batchSource, "source-name", "", "with --batch: the source of every VM entry that names none, as the batch file's sourceName does; v2v sources list names them")
	cmd.Flags().BoolVar(&wait, "wait", false, "with v2vd: follow the move until it ends; the move's id is printed first, so a dropped connection never loses it. A --local start always runs until the move ends")
	return cmd
}

func (s *session) logTo(cmd *cobra.Command) func(string) {
	return func(l string) { fmt.Fprintln(cmd.ErrOrStderr(), l) }
}

// finish prints the summary of a move that ended and returns the error the command exits with: none for a move
// that succeeded.
func finish(out io.Writer, rec store.Record, err error, id string) error {
	printSummary(out, rec)
	if rec.Outcome.Status == store.StatusSucceeded && err == nil {
		return nil
	}
	if err == nil {
		err = help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	return err
}

// switchoverCmd asks a running warm move to stop the source and finish. The move's process reads the request
// file between steps.
func (s *session) switchoverCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "switchover <id>",
		Short: "Ask a running warm move to stop the VM and finish the move",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			id := args[0]
			if !local {
				return s.remoteAction(cmd, id, (*client.Client).Switchover,
					"move %s: switchover requested; v2vd reads it and goes on to stop the VM. Follow it with: v2v move status %s\n")
			}
			if _, err := moves.Switchover(s.store(), id); err != nil {
				return err
			}
			if !s.d.Held(s.pidPath(id)) {
				fmt.Fprintf(cmd.OutOrStdout(), "move %s: its process is not running, so nothing will act on the request; start it with: v2v move resume %s\n", id, id)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "move %s: switchover requested; the move's process reads it and goes on to stop the VM. Follow it with: v2v move status %s\n", id, id)
			return nil
		},
	}
}

// resumeCmd continues a move whose process died. It takes the same lock as move start.
func (s *session) resumeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "resume <id>",
		Short: "Continue a move whose process stopped",
		Long: "Continue a running move whose process died, from the step its record names. It refuses when a live process " +
			"still runs the move. A move with a cancel request is tidied up instead. Run it the way move start --warm is run.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			id := args[0]
			if !local {
				return s.remoteAction(cmd, id, (*client.Client).Resume, "move %s resumed by v2vd; follow it with: v2v move status %s\n")
			}
			md := s.moveDeps()
			rec, err := moves.CheckResume(md.Store, md.Locks, id)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			mover, err := md.Prepare(ctx, rec.Plan, rec.Source)
			if err != nil {
				return err
			}
			defer moves.End(mover, s.logTo(cmd))
			release, err := s.d.LockPid(s.pidPath(id), s.d.Pid())
			if err != nil {
				return help.Errorf("move-already-running", id)
			}
			defer release()
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "move %s resumed; follow it with: v2v move status %s\n", id, id)
			rec, err = mover.Resume(ctx, id, engine.Options{ID: id, Log: s.logTo(cmd)})
			return finish(out, rec, err, id)
		},
	}
}

func printSummary(w io.Writer, rec store.Record) {
	o := rec.Outcome
	fmt.Fprintf(w, "move %s %s", rec.ID, o.Status)
	if o.Status == store.StatusSucceeded && o.TargetIP != "" {
		fmt.Fprintf(w, ": the new server %s answers at %s", o.TargetInstanceID, o.TargetIP)
	}
	fmt.Fprintln(w)
	if o.FailedStep != "" {
		fmt.Fprintf(w, "failed at step %s: %s\n", o.FailedStep, o.Error)
	}
	if o.Status == store.StatusFellBack {
		fmt.Fprintf(w, "the target volumes were kept for diagnosis; v2v move release %s deletes them\n", rec.ID)
	}
}

func (s *session) statusCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "status <id>",
		Short: "Show a move's steps, resources and outcome",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			var v statusView
			if local {
				rec, err := s.store().LoadRecord(args[0])
				if err != nil {
					return err
				}
				v = statusView{Record: rec, Predicted: moves.PredictStop(rec)}
				if d, ok := moves.MeasuredStop(rec); ok {
					v.Measured = &d
				}
			} else {
				c, err := s.client()
				if err != nil {
					return err
				}
				mv, err := c.Move(cmd.Context(), args[0])
				if err != nil {
					return remoteError(err)
				}
				v = statusView{Record: mv.Record, Predicted: mv.Predicted, Measured: mv.Measured, Attention: mv.Attention}
			}
			w := cmd.OutOrStdout()
			if asJSON {
				b, err := json.MarshalIndent(v.Record, "", "  ")
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(w, "%s\n", b)
				return err
			}
			printStatus(w, v)
			return nil
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

// statusView is what the status text is made from, whether the record was read here or v2vd sent it: the record and
// what the record cannot say by itself.
type statusView struct {
	Record store.Record
	// Predicted is how long a switchover would stop the VM, and Measured how long the VM was stopped.
	Predicted moves.Prediction
	Measured  *time.Duration
	// Attention is why v2vd did not continue a running move; only v2vd says it.
	Attention *help.Message
	// Now is the time a bare metal server's hours so far are counted to; the time of printing when zero.
	Now time.Time
}

// printStatus is the one printer of a move's status.
func printStatus(w io.Writer, v statusView) {
	rec := v.Record
	fmt.Fprintf(w, "move %s of %s: %s\n", rec.ID, rec.Plan.VM.Name, rec.Outcome.Status)
	if !rec.Started.IsZero() {
		fmt.Fprintf(w, "started %s\n", rec.Started.UTC().Format(time.RFC3339))
	}
	if v.Attention != nil {
		fmt.Fprintf(w, "attention: %s\n", v.Attention.Message)
	}
	printWarm(w, v)
	printBareMetal(w, v)
	fmt.Fprintln(w, "steps:")
	for _, st := range rec.Steps {
		dur := "running"
		if !st.End.IsZero() {
			dur = st.End.Sub(st.Start).Round(time.Second).String()
		}
		line := fmt.Sprintf("  %-14s %s", st.Name, dur)
		if st.Err != "" {
			line += "  failed: " + st.Err
		}
		fmt.Fprintln(w, line)
	}
	if len(rec.HookRuns) > 0 {
		fmt.Fprintln(w, "hooks:")
		for _, h := range rec.HookRuns {
			result := fmt.Sprintf("exit %d", h.ExitCode)
			if h.TimedOut {
				result = "timed out"
			}
			end := "running"
			if !h.End.IsZero() {
				end = h.End.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(w, "  %s  %s  %s  %s to %s\n", h.Point, h.Name, result, h.Start.UTC().Format(time.RFC3339), end)
		}
	}
	if len(rec.Ledger.Entries) > 0 {
		fmt.Fprintln(w, "resources:")
		for _, e := range rec.Ledger.Entries {
			fmt.Fprintf(w, "  %-9s %-28s %-12s %s\n", e.Type, e.Name, e.State, e.ID)
		}
	}
	for _, m := range rec.Warnings {
		fmt.Fprintf(w, "warning: %s\n", m)
	}
	for _, m := range rec.Notes {
		fmt.Fprintf(w, "note: %s\n", m)
	}
	if o := rec.Outcome; o.Error != "" {
		fmt.Fprintf(w, "error at %s: %s\n", o.FailedStep, o.Error)
	}
	if b := rec.BareMetal; b != nil && !b.DeleteAt.IsZero() {
		fmt.Fprintf(w, "failed bare metal server kept stopped until %s, then deleted by v2vd; it bills until it is deleted\n", b.DeleteAt.UTC().Format(time.RFC3339))
		fmt.Fprintf(w, "v2v move release %s deletes it now; v2v move keep %s --hours <n> keeps it longer (up to 24 hours from %s)\n", rec.ID, rec.ID, b.FailedAt.UTC().Format(time.RFC3339))
	} else if rec.Outcome.Status == store.StatusFellBack {
		fmt.Fprintf(w, "v2v move release %s deletes the kept volumes\n", rec.ID)
	}
}

// heldByV2vd says whether pid is the pid of a v2vd that is running against this data directory: the pid is in
// <data-dir>/v2vd.pid and a live process holds the lock on that file. SIGINT would end v2vd and every move it runs, so a
// move that v2vd runs is cancelled by its cancel request alone.
func (s *session) heldByV2vd(pid int) bool {
	path := moves.V2vdPidPath(s.dataDir)
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	v2vd, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && v2vd == pid && s.d.Held(path)
}

// cancelCmd cancels a move. It first writes the move's cancel request. A move runs in the process that started it, so
// cancelling then sends that process SIGINT (never v2vd: see heldByV2vd; v2vd reads the request itself), which the process handles as its context being cancelled: the engine
// stops, removes what it made and records the cancellation. The pid is in the move's record folder. If that process is
// gone, a warm move is resumed in this process, and the resume ends it from its record as its own process would: it
// removes the move's snapshots, switches tracking off if the move switched it on, and, after the stop, keeps the new
// volumes and powers the VM on again if the tool stopped it. A cold move's ledger is tidied and its record marked
// cancelled.
func (s *session) cancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel a running move and remove what it made (a Veeam move whose server passed its confirm step keeps it)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			id := args[0]
			if !local {
				return s.remoteAction(cmd, id, (*client.Client).Cancel,
					"move %s: cancel accepted; v2vd removes what the move made and then stops, except a move whose new server passed its confirm step, which keeps the server and finishes. Follow it with: v2v move status %s\n")
			}
			md := s.moveDeps()
			rec, err := moves.CancelRequest(md.Store, id)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if b, err := os.ReadFile(s.pidPath(id)); err == nil && s.d.Held(s.pidPath(id)) {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
					if s.heldByV2vd(pid) {
						fmt.Fprintf(w, "move %s: v2vd runs this move; it acts on the cancel request within 5 s, removes what the move made and then stops, except a move whose new server passed its confirm step, which keeps the server and finishes. Follow it with: v2v move status %s\n", id, id)
						return nil
					}
					if err := s.d.Signal(pid); err != nil {
						return help.Errorf("move-cancel-failed", id, err)
					}
					fmt.Fprintf(w, "move %s: cancel sent to process %d; it removes what the move made and then stops, except a move whose new server passed its confirm step, which keeps the server and finishes\n", id, pid)
					return nil
				}
			}
			// the engine ends the move, and may keep what the move made, so the outcome it saved is shown rather than
			// assumed
			fmt.Fprintf(w, "move %s: its process was gone; ending the move from its record\n", id)
			rec, err = md.CancelFromRecord(cmd.Context(), id, s.logTo(cmd))
			if rec.ID != "" {
				printSummary(w, rec)
			}
			return err
		},
	}
}

// localOperator names the person who runs a --local command, for a record that must say who confirmed something by hand.
// Under sudo that is the user who ran sudo, with the account the command runs as in brackets.
func localOperator() string {
	account := ""
	if u, err := user.Current(); err == nil {
		account = u.Username
	}
	if person := os.Getenv("SUDO_USER"); person != "" && person != account {
		if account == "" {
			return person + " (local)"
		}
		return person + " [" + account + "] (local)"
	}
	if account != "" {
		return account + " (local)"
	}
	return "an unnamed local user"
}

func (s *session) releaseCmd() *cobra.Command {
	var publishWithdrawn bool
	cmd := &cobra.Command{
		Use:   "release <id>",
		Short: "Delete what a move kept for diagnosis",
		Long: "Delete what the move's ledger holds as kept for diagnosis: the target volumes of a move that fell back, " +
			"the stopped server and volumes of a Veeam move that failed its confirm step, or the stopped bare metal server of a move that failed its confirm step, which is otherwise deleted by v2vd at its deletion time. " +
			"It refuses a move that succeeded, because the new server is that move's result, and a move that is running. " +
			"With --publish-withdrawn it instead records that you withdrew by hand in VBR the publish of a Veeam move " +
			"whose answer was lost (error vbr-publish-unknown), and finishes the move's tidy-up.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			if publishWithdrawn {
				if !local {
					return s.remoteAction(cmd, args[0], (*client.Client).ClosePublish, "move %s: the publish is recorded as withdrawn and the tidy-up is done\n")
				}
				if err := s.moveDeps().ClosePublish(cmd.Context(), args[0], localOperator()); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "move %s: the publish is recorded as withdrawn and the tidy-up is done\n", args[0])
				return nil
			}
			if !local {
				return s.remoteAction(cmd, args[0], (*client.Client).Release, "move %s: kept resources deleted\n")
			}
			if err := s.moveDeps().Release(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "move %s: kept resources deleted\n", args[0])
			return nil
		},
	}
	cmd.Flags().BoolVar(&publishWithdrawn, "publish-withdrawn", false, "record that you withdrew the move's VBR publish by hand, then finish the tidy-up")
	return cmd
}

func (s *session) keepCmd() *cobra.Command {
	var hours int
	cmd := &cobra.Command{
		Use:   "keep <id> --hours <n>",
		Short: "Keep a failed bare metal server for more hours before it is deleted",
		Long: "A bare metal server that failed its confirm step is stopped at once, kept for the plan's keepFailedHours, and then deleted by v2vd. " +
			"This sets the deletion time to <n> hours from now, so you have longer to look at it, but never later than 24 hours after the failure. " +
			"The server bills until it is deleted, stopped or not. v2v move release <id> deletes it at once. " +
			"It refuses a move with no such server waiting to be deleted.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			var rec store.Record
			if local {
				rec, err = s.moveDeps().KeepFailed(cmd.Context(), args[0], hours)
			} else {
				var c *client.Client
				if c, err = s.client(); err != nil {
					return err
				}
				if rec, err = c.Keep(cmd.Context(), args[0], hours); err != nil {
					return remoteError(err)
				}
			}
			if err != nil {
				return err
			}
			until := "later"
			if rec.BareMetal != nil {
				until = rec.BareMetal.DeleteAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "move %s: the failed server is kept until %s, then deleted; it bills until it is deleted\n", args[0], until)
			return nil
		},
	}
	cmd.Flags().IntVar(&hours, "hours", 0, "hours from now until the server is deleted (1 to 24, and within 24 hours of the failure)")
	_ = cmd.MarkFlagRequired("hours")
	return cmd
}

// passRate is the rate of a pass from its bytes and its duration, or fallback when the records give no duration.
func passRate(bytes int64, dur time.Duration, fallback float64) float64 {
	if dur <= 0 {
		return fallback
	}
	return float64(bytes) / dur.Seconds()
}

func mib(b float64) string { return fmt.Sprintf("%.1f MiB", b/(1<<20)) }

// printWarm shows a warm move's passes, its switchover and its stop: the predicted stop while the move is still
// copying, the stop so far while the VM is stopped, and the measured stop once the new server has answered.
func printWarm(w io.Writer, v statusView) {
	rec := v.Record
	wm := rec.Warm
	if wm == nil {
		return
	}
	running := rec.Outcome.Status == store.StatusRunning
	fmt.Fprintf(w, "warm move: %d passes made", wm.Passes)
	// the passes made are the finished ones; the pass in flight is shown by its own records, never added to theirs
	if bytes, dur, ok := moves.PassFigures(rec.Passes, wm.Passes); ok {
		fmt.Fprintf(w, "; last pass %s at %s/s", mib(float64(bytes)), mib(passRate(bytes, dur, wm.LastRate)))
	} else if len(rec.Passes) > 0 {
		bytes, _ := moves.LastPass(rec.Passes)
		fmt.Fprintf(w, "; last pass %s at %s/s", mib(float64(bytes)), mib(wm.LastRate))
	}
	if running && wm.InFlight != nil {
		fmt.Fprintf(w, "; pass %d in progress", wm.Passes+1)
		if bytes, dur, ok := moves.PassFigures(rec.Passes, wm.Passes+1); ok {
			fmt.Fprintf(w, ": %s read so far at %s/s", mib(float64(bytes)), mib(passRate(bytes, dur, 0)))
		}
	}
	fmt.Fprintln(w)
	if running && wm.Activity != "" {
		fmt.Fprintf(w, "now: %s\n", wm.Activity)
	}
	if running && wm.Stop == nil {
		checked := "not passed yet"
		if wm.Checked {
			checked = "passed"
		}
		fmt.Fprintf(w, "check against the source: %s\n", checked)
		if wm.Switchover != "" {
			fmt.Fprintf(w, "switchover: %s\n", wm.Switchover)
		}
		if wm.Switchover == "catching-up" || wm.CatchUpPasses > 0 {
			fmt.Fprintf(w, "catch-up passes: %d\n", wm.CatchUpPasses)
		}
	}
	if running && wm.Stop == nil && (rec.Step == "6-repeat" || rec.Step == "7-catch-up") {
		if !wm.NextPassAt.IsZero() {
			fmt.Fprintf(w, "next pass at %s\n", wm.NextPassAt.UTC().Format(time.RFC3339))
		}
		// the first copy reads every block in use, so its length says nothing about the final pass
		if p := v.Predicted; !p.Known {
			fmt.Fprintln(w, "predicted stop: not known until a repeat pass has finished")
		} else {
			fmt.Fprintf(w, "predicted stop: %s (estimate: shutdown %s + final pass %s, taken as long as the last one + conversion %s + new server %s)\n",
				p.Total.Round(time.Second), p.Shutdown, p.FinalPass.Round(time.Second), p.Convert, p.Create)
		}
	}
	if running && wm.Stop != nil && !wm.Stop.Started.IsZero() {
		fmt.Fprintf(w, "stop so far: %s (the VM was stopped at %s)\n", time.Since(wm.Stop.Started).Round(time.Second),
			wm.Stop.Started.UTC().Format(time.RFC3339))
	}
	if !running && v.Measured != nil {
		fmt.Fprintf(w, "measured stop: %s\n", v.Measured.Round(time.Second))
	}
}

// startRemote asks v2vd to start the move. It prints the move's id as soon as v2vd has started it, so a dropped
// connection never loses it; with wait it then follows the move and ends as a local start does.
func (s *session) startRemote(cmd *cobra.Command, mode string, p plan.Plan, wait bool) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	rec, err := c.StartMove(ctx, api.StartRequest{Mode: mode, Plan: &p})
	if err != nil {
		return remoteError(err)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "move %s started; follow it with: v2v move status %s\n", rec.ID, rec.ID)
	if !wait {
		return nil
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "move %s is being followed; if this command stops, the move carries on: see it with \"v2v move status %s\"\n", rec.ID, rec.ID)
	final, err := c.Watch(ctx, rec.ID, s.logTo(cmd))
	if err != nil {
		if ctx.Err() != nil {
			return help.Errorf("cli-stopped-watching", rec.ID)
		}
		return remoteError(err)
	}
	return finish(out, final, nil, rec.ID)
}

// remoteAction makes one call on a move of v2vd and prints done, which takes the move's id twice.
func (s *session) remoteAction(cmd *cobra.Command, id string, call func(*client.Client, context.Context, string) (store.Record, error), done string) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	if _, err := call(c, cmd.Context(), id); err != nil {
		return remoteError(err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), strings.ReplaceAll(done, "%s", "%[1]s"), id)
	return nil
}
