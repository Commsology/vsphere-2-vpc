package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// listRow is one move in v2v move list.
type listRow struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Source  string `json:"source"`
	Kind    string `json:"kind"`
	Mode    string `json:"mode"`
	Status  string `json:"status"`
	Started string `json:"started,omitempty"`
	// The rest is set only for a move onto a bare metal server.
	Target    string `json:"target,omitempty"`
	Server    string `json:"server,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Drives    string `json:"drives,omitempty"`
	Driver    string `json:"driver,omitempty"`
	KeptUntil string `json:"keptUntil,omitempty"`
}

func (s *session) listCmd() *cobra.Command {
	var format, source string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List every move, or those from one source: id, machine, source, kind, mode, status and start time, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			var recs []store.Record
			if local {
				var bad []store.Unreadable
				recs, bad, err = s.store().ListRecordsReport()
				if err != nil {
					return err
				}
				for _, u := range bad {
					fmt.Fprintf(cmd.ErrOrStderr(), "move %s cannot be read: %v\n", u.ID, u.Err)
				}
			} else {
				c, err := s.client()
				if err != nil {
					return err
				}
				if recs, err = c.MovesFrom(cmd.Context(), source); err != nil {
					return remoteError(err)
				}
			}
			if local && source != "" {
				kept := recs[:0]
				md := s.moveDeps()
				for _, r := range recs {
					if md.RecordFrom(r, source) {
						kept = append(kept, r)
					}
				}
				recs = kept
			}
			return printList(cmd.OutOrStdout(), rowsOf(recs), asJSON)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "only the moves from this source, as v2v sources list names it")
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

// rowsOf makes the rows of the list, newest start first.
func rowsOf(recs []store.Record) []listRow {
	sorted := append([]store.Record(nil), recs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Started.After(sorted[j].Started) })
	rows := make([]listRow, 0, len(sorted))
	for _, r := range sorted {
		name := "-"
		if r.Source != nil {
			name = r.Source.Name
		}
		row := listRow{ID: r.ID, Machine: r.Plan.VM.Name, Source: name, Kind: r.Plan.SourceKind(), Mode: r.Plan.Mode, Status: string(r.Outcome.Status)}
		if !r.Started.IsZero() {
			row.Started = r.Started.UTC().Format(time.RFC3339)
		}
		if b := r.BareMetal; r.Plan.Target.IsBareMetal() {
			row.Target, row.Profile, row.Driver = plan.TargetBareMetal, r.Plan.Target.Profile, driverResult(b)
			if b != nil {
				row.Server = b.ServerID
				if row.Profile == "" {
					row.Profile = b.Profile
				}
				if !b.DeleteAt.IsZero() {
					row.KeptUntil = b.DeleteAt.UTC().Format(time.RFC3339)
				}
			}
			if r.Plan.Target.BareMetal != nil {
				row.Drives = strconv.Itoa(len(r.Plan.Target.BareMetal.Disks))
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func printList(w io.Writer, rows []listRow, asJSON bool) error {
	if asJSON {
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\n", b)
		return err
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "no moves")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	// the bare metal columns appear only when a listed move has a bare metal server, so a list of virtual server
	// moves reads as it always did
	bm := false
	for _, r := range rows {
		bm = bm || r.Target != ""
	}
	head := "ID\tMACHINE\tSOURCE\tKIND\tMODE\tSTATUS\tSTARTED"
	if bm {
		head += "\tTARGET\tSERVER\tPROFILE\tDRIVES\tDRIVER\tKEPT UNTIL"
	}
	fmt.Fprintln(tw, head)
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	for _, r := range rows {
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s", r.ID, r.Machine, r.Source, r.Kind, r.Mode, r.Status, dash(r.Started))
		if bm {
			target := r.Target
			if target == "" {
				target = "vsi"
			}
			line += fmt.Sprintf("\t%s\t%s\t%s\t%s\t%s\t%s", target, dash(r.Server), dash(r.Profile), dash(r.Drives), dash(r.Driver), dash(r.KeptUntil))
		}
		fmt.Fprintln(tw, line)
	}
	return tw.Flush()
}
