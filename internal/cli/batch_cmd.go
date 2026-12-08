package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"
	"github.com/neil1taylor/vsphere-2-vpc/internal/client"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// batchPoll is how often --wait asks v2vd how the batch is going.
var batchPoll = 3 * time.Second

func (s *session) batchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "batch",
		Short: "Follow, switch over or cancel a batch of moves",
		Long: "A batch is a file that names many VMs, each with a wave and a mode, and optionally a saved mapping for all of them:\n\n" +
			"  mapping: lab\n  mode: cold\n  vms:\n    - vm: db01\n      wave: 1\n    - vm: app01\n      wave: 2\n      mode: warm\n    - plan: web01.yaml\n\n" +
			"Start it with v2v move start --batch batch.yaml. v2vd checks every entry and the batch as a whole and starts nothing if " +
			"any is refused; otherwise it starts a cold move of wave N when the moves of the earlier waves have ended, and warm moves at " +
			"once. A plan: entry names a plan file, which this command reads, relative to the batch file, and sends. Batches need v2vd.",
	}
	cmd.AddCommand(s.batchStatusCmd(), s.batchSwitchoverCmd(), s.batchCancelCmd(), s.batchListCmd())
	return cmd
}

// batchClient is the client for a batch command, which only v2vd can serve.
func (s *session) batchClient() (*client.Client, error) {
	local, err := s.useLocal()
	if err != nil {
		return nil, err
	}
	if local {
		return nil, refusedError{help.Errorf("cli-batch-needs-v2vd")}
	}
	return s.client()
}

// readBatch reads and checks the batch file and the plan files its entries name, and makes the request v2vd takes.
func readBatch(path string) (api.BatchRequest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return api.BatchRequest{}, err
	}
	parsed, err := batch.Parse(b)
	if err != nil {
		return api.BatchRequest{}, refusedError{err}
	}
	req := api.BatchRequest{Batch: parsed}
	for _, e := range parsed.VMs {
		if e.Plan == "" {
			continue
		}
		file := e.Plan
		if !filepath.IsAbs(file) {
			file = filepath.Join(filepath.Dir(path), file)
		}
		p, err := plan.Load(file)
		if err != nil {
			return api.BatchRequest{}, err
		}
		if req.Plans == nil {
			req.Plans = map[string]plan.Plan{}
		}
		req.Plans[e.Plan] = p
	}
	return req, nil
}

// startBatch asks v2vd to check and start the batch. It prints the batch's id as soon as v2vd has saved it; with wait
// it then follows the batch until every move has ended.
// sourceName, from --source-name, is the batch's source; a batch file that names another is refused.
func (s *session) startBatch(cmd *cobra.Command, local bool, file, sourceName string, wait bool) error {
	if local {
		return refusedError{help.Errorf("cli-batch-needs-v2vd")}
	}
	req, err := readBatch(file)
	if err != nil {
		return err
	}
	if sourceName != "" {
		if req.SourceName != "" && req.SourceName != sourceName {
			return refusedError{help.Errorf("batch-invalid", fmt.Sprintf("the batch file names source %s and --source-name names %s; use one", req.SourceName, sourceName))}
		}
		req.SourceName = sourceName
	}
	c, err := s.client()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	id, err := c.StartBatch(ctx, req)
	if err != nil {
		return remoteError(err)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "batch %s started; follow it with: v2v batch status %s\n", id, id)
	if !wait {
		return nil
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "batch %s is being followed; if this command stops, the batch carries on: see it with \"v2v batch status %s\"\n", id, id)
	last := ""
	for {
		v, err := c.Batch(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return help.Errorf("cli-stopped-watching", id)
			}
			return remoteError(err)
		}
		if sig := fmt.Sprint(v.Entries); sig != last {
			last = sig
			printBatch(out, v)
		}
		if v.Finished {
			return batchResult(out, v)
		}
		select {
		case <-ctx.Done():
			return help.Errorf("cli-stopped-watching", id)
		case <-time.After(batchPoll):
		}
	}
}

// batchResult says how a finished batch ended: no error when every entry started and its move succeeded.
func batchResult(out io.Writer, v runner.View) error {
	bad := 0
	for _, e := range v.Entries {
		if e.State != store.BatchStarted || e.Status != store.StatusSucceeded {
			bad++
		}
	}
	if bad > 0 {
		return help.Errorf("batch-moves-not-succeeded", v.ID, bad, len(v.Entries), v.ID)
	}
	fmt.Fprintf(out, "every move of batch %s succeeded\n", v.ID)
	return nil
}

func printBatch(out io.Writer, v runner.View) {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "WAVE\tVM\tMODE\tMOVE\tSTATE\tSTATUS")
	for _, e := range v.Entries {
		status := e.Status
		if e.Step != "" && status == store.StatusRunning {
			status += " (" + e.Step + ")"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", e.Wave, e.VM, e.Mode, dash(e.MoveID), e.State, dash(status))
		if e.Reason != "" {
			fmt.Fprintf(w, "\t%s\n", e.Reason)
		}
	}
	_ = w.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (s *session) batchStatusCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "status <id>",
		Short: "Show each entry of a batch: wave, VM, mode, move and the move's status",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := s.batchClient()
			if err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			v, err := c.Batch(cmd.Context(), args[0])
			if err != nil {
				return remoteError(err)
			}
			if asJSON {
				return printJSON(cmd, v)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "batch %s%s\n", v.ID, batchNote(v))
			printBatch(cmd.OutOrStdout(), v)
			return nil
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

func batchNote(v runner.View) string {
	switch {
	case v.Cancelled:
		return " (cancelled)"
	case v.Finished:
		return " (finished)"
	case v.Switchover:
		return " (switchover requested)"
	}
	return ""
}

func (s *session) batchListCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the batches, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := s.batchClient()
			if err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			all, err := c.Batches(cmd.Context())
			if err != nil {
				return remoteError(err)
			}
			if asJSON {
				return printJSON(cmd, all)
			}
			w := table(cmd)
			fmt.Fprintln(w, "ID\tCREATED\tENTRIES\tSTATE")
			for _, v := range all {
				state := "running"
				switch {
				case v.Cancelled:
					state = "cancelled"
				case v.Finished:
					state = "finished"
				}
				fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", v.ID, v.Created.UTC().Format(time.RFC3339), len(v.Entries), state)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

func (s *session) batchSwitchoverCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "switchover <id>",
		Short: "Ask for the batch's warm moves to switch over, wave by wave",
		Long: "The warm moves of the lowest wave switch over first, and those of the next wave only when they have all ended. " +
			"A cold move needs no switchover; it follows the waves.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := s.batchClient()
			if err != nil {
				return err
			}
			if _, err := c.SwitchoverBatch(cmd.Context(), args[0]); err != nil {
				return remoteError(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "batch %s: switchover requested; v2vd switches the warm moves over wave by wave. Follow it with: v2v batch status %s\n", args[0], args[0])
			return nil
		},
	}
}

func (s *session) batchCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel the batch's running moves and start no more",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := s.batchClient()
			if err != nil {
				return err
			}
			if _, err := c.CancelBatch(cmd.Context(), args[0]); err != nil {
				return remoteError(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "batch %s: cancel accepted; the running moves are cancelled and the waiting entries will not start. Follow it with: v2v batch status %s\n", args[0], args[0])
			return nil
		},
	}
}
