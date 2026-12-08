// Copied from veeam-vpc-restore@14e0e58 internal/cli/commands.go (the vms and restore-points commands); changed: named v2v backups list and v2v backups points --vm; they ask v2vd, or with --local this process asks VBR; the options use the table and the -o json of v2v move status; a machine with no restore points is the no-restore-points error in both modes.

package cli

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

const timeFmt = "2006-01-02 15:04:05"

func (s *session) backupsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backups",
		Short: "List the machines and restore points VBR holds, which a Veeam move restores",
		Long: "List what VBR holds, so that a plan can name a machine and a restore point: v2v backups list, and v2v backups points " +
			"--vm <machine>. With V2V_URL set, v2vd asks VBR; with --local, this process asks VBR with the VBR settings in the environment.",
	}
	cmd.AddCommand(s.backupsListCmd(), s.backupsPointsCmd())
	return cmd
}

func (s *session) backupsListCmd() *cobra.Command {
	var format, sourceName string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the machines VBR holds restore points of",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			var vms []vbr.VM
			if local {
				vms, err = s.moveDeps().Backups(cmd.Context(), sourceName)
			} else {
				vms, err = s.backupsRemote(cmd, sourceName)
			}
			if err != nil {
				return err
			}
			if vms == nil {
				vms = []vbr.VM{}
			}
			if asJSON {
				return printJSON(cmd, vms)
			}
			w := table(cmd)
			fmt.Fprintln(w, "NAME\tPLATFORM\tRESTORE POINTS\tLATEST\tLATEST ID")
			for _, v := range vms {
				fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", v.Name, v.Platform, v.RestorePoints, v.LatestRestorePoint.UTC().Format(timeFmt), v.LatestRestorePointID)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	cmd.Flags().StringVar(&sourceName, "source-name", "", sourceNameFlag("VBR server"))
	return cmd
}

// sourceNameFlag is the help of --source-name on a command that reads one source of a kind.
func sourceNameFlag(what string) string {
	return "the " + what + " to read, as v2v sources list names it; the default one when empty"
}

func (s *session) backupsPointsCmd() *cobra.Command {
	var vm, format, sourceName string
	cmd := &cobra.Command{
		Use:   "points --vm <machine>",
		Short: "List the restore points of a machine, newest first",
		Long: "List the restore points VBR holds of one machine, newest first, with whether VBR scanned " +
			"each. SCAN reads two things: the restore point's malware status (GET /api/v1/restorePoints), where VBR records its " +
			"inline scan during the backup, and VBR's scan task sessions (GET /api/v1/taskSessions). Scanned means the malware status is " +
			"Clean, Infected or Suspicious, or an antivirus scan finished with one of those results for that point. Not scanned means " +
			"the malware status is NotScanned, Unknown or empty and no antivirus scan gave a result. " +
			"The machine is named as v2v backups list names it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			if err := requireFlag(cmd, "vm"); err != nil {
				return err
			}
			asJSON, err := outputFormat(format)
			if err != nil {
				return err
			}
			var rps []moves.RestorePointView
			if local {
				rps, err = s.moveDeps().RestorePoints(cmd.Context(), sourceName, vm)
				if err == nil && len(rps) == 0 {
					err = help.Errorf("no-restore-points", `"`+vm+`"`)
				}
			} else {
				rps, err = s.restorePointsRemote(cmd, sourceName, vm)
			}
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd, rps)
			}
			w := table(cmd)
			fmt.Fprintln(w, "ID\tTIME\tTYPE\tMALWARE STATUS\tSCAN")
			for _, r := range rps {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.CreationTime.UTC().Format(timeFmt), r.Type, r.MalwareStatus, scanCell(r.Scanned))
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&vm, "vm", "", "the machine, as VBR names it")
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	cmd.Flags().StringVar(&sourceName, "source-name", "", sourceNameFlag("VBR server"))
	return cmd
}

func (s *session) backupsRemote(cmd *cobra.Command, sourceName string) ([]vbr.VM, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	vms, err := c.Backups(cmd.Context(), sourceName)
	return vms, remoteError(err)
}

func (s *session) restorePointsRemote(cmd *cobra.Command, sourceName, vm string) ([]moves.RestorePointView, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	rps, err := c.RestorePoints(cmd.Context(), sourceName, vm)
	return rps, remoteError(err)
}

// scanCell says whether VBR scanned the point, by its malware status or by an antivirus scan.
func scanCell(scanned bool) string {
	if scanned {
		return "Scanned"
	}
	return "Not scanned"
}

func table(cmd *cobra.Command) *tabwriter.Writer {
	return tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
}

func printJSON(cmd *cobra.Command, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", b)
	return err
}
