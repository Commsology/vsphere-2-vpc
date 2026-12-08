package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// agentCmd downloads a move's per-move agent file, for installing the warm-move agent by hand (spec 8.2).
func (s *session) agentCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "agent <id> [--output <file>]",
		Short: "Save the agent file of a move, to install the warm-move agent on a server by hand",
		Long: "Save the per-move agent file of a move. The tool installs the agent on a Classic server itself, with the password Classic " +
			"records; when the server refuses that password, or the machine is not a Classic server, copy this file to the machine and " +
			"run its install: sudo ./v2v-guest install on Linux, or v2v-guest.exe install in an administrator prompt on Windows. The " +
			"file holds the move's own key, so it is saved owner-only; keep it private. v2vd offers it while the move is running and " +
			"removes it when the move ends. The file is named as v2vd offers it in the current folder unless --output names another, " +
			"and v2v refuses to overwrite a file that exists.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			if local {
				return refusedError{help.Errorf("cli-agent-needs-v2vd")}
			}
			c, err := s.client()
			if err != nil {
				return err
			}
			id := args[0]
			// the file is written under a temporary name and moved into place when whole, so a failed download leaves nothing
			dir, name := filepath.Split(output)
			if output == "" {
				dir, name = "", ""
			}
			tmp, err := os.CreateTemp(dir, ".v2v-agent-*")
			if err != nil {
				return help.Errorf("cli-agent-file-unwritable", output, err)
			}
			defer os.Remove(tmp.Name())
			d, err := c.AgentFile(cmd.Context(), id, tmp)
			if cerr := tmp.Close(); err == nil && cerr != nil {
				err = help.Errorf("cli-agent-file-unwritable", output, cerr)
			}
			if err != nil {
				return remoteError(err)
			}
			if name == "" {
				if name = filepath.Base(d.Name); d.Name == "" || name == "." || name == string(filepath.Separator) {
					name = "v2v-guest"
				}
				output = filepath.Join(dir, name)
			}
			if err := os.Chmod(tmp.Name(), 0o700); err != nil {
				return help.Errorf("cli-agent-file-unwritable", output, err)
			}
			// a link, not a rename, so a file that exists is never replaced
			if err := os.Link(tmp.Name(), output); err != nil {
				if errors.Is(err, os.ErrExist) {
					return refusedError{help.Errorf("cli-export-file-exists", output)}
				}
				return help.Errorf("cli-agent-file-unwritable", output, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved the agent for move %s to %s (%d bytes); install it on the server with one command: %s\n", id, output, d.Size, d.Install)
			return nil
		},
	}
	cmd.Flags().StringVar(&output, "output", "", "file to write; default the name v2vd offers, in the current folder")
	return cmd
}
