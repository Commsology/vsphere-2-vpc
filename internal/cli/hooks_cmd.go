package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
)

func (s *session) hooksCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: "List the hooks a plan may name",
		Long: "A hook is an executable file in the hooks folder, hooks inside the data directory of v2vd. A plan's hooks section " +
			"names hooks by file name, and a move runs them on the control machine. v2v hooks list shows the installed ones. " +
			"With V2V_URL set, v2vd lists its own folder; with --local, this process lists the hooks folder of --data-dir.",
	}
	cmd.AddCommand(s.hooksListCmd())
	return cmd
}

func (s *session) hooksListCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the installed hooks",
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
			var names []string
			if local {
				names, err = hook.List(hook.Dir(s.dataDir))
			} else {
				names, err = s.hooksRemote(cmd)
			}
			if err != nil {
				return err
			}
			if names == nil {
				names = []string{}
			}
			if asJSON {
				return printJSON(cmd, names)
			}
			w := table(cmd)
			fmt.Fprintln(w, "NAME")
			for _, n := range names {
				fmt.Fprintln(w, n)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

func (s *session) hooksRemote(cmd *cobra.Command) ([]string, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	names, err := c.Hooks(cmd.Context())
	return names, remoteError(err)
}
