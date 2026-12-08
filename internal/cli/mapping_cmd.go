package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
)

func (s *session) mappingCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mapping",
		Short: "Manage saved mappings of vCenter networks and datastores to VPC",
		Long: "A mapping is a named record of the VPC subnet for each vCenter network, the volume profile for each datastore, " +
			"and the resource group and tags of the new resources. With V2V_URL set, v2vd keeps the mappings; with --local, " +
			"this process keeps them in the mappings folder of --data-dir.",
	}
	cmd.AddCommand(s.mappingListCmd(), s.mappingShowCmd(), s.mappingSaveCmd(), s.mappingDeleteCmd())
	return cmd
}

// mappingFailure marks an invalid mapping as a refusal, so the command exits with ExitRefused.
func mappingFailure(err error) error {
	if code := help.CodeOf(err); code == "mapping-invalid" || code == "mapping-source-unknown" {
		return refusedError{err}
	}
	return err
}

func (s *session) mappingListCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the saved mappings",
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
			var all []mapping.Mapping
			if local {
				all, err = mapping.NewStore(s.dataDir).List()
			} else {
				var c, cerr = s.client()
				if cerr != nil {
					return cerr
				}
				all, err = c.Mappings(cmd.Context())
				err = remoteError(err)
			}
			if err != nil {
				return err
			}
			if all == nil {
				all = []mapping.Mapping{}
			}
			if asJSON {
				return printJSON(cmd, all)
			}
			w := table(cmd)
			fmt.Fprintln(w, "NAME\tNETWORKS\tDATASTORES\tRESOURCE GROUP")
			for _, m := range all {
				fmt.Fprintf(w, "%s\t%d\t%d\t%s\n", m.Name, len(m.Networks), len(m.Datastores), m.ResourceGroup)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

func (s *session) mappingShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show a saved mapping as YAML",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			var m mapping.Mapping
			if local {
				m, err = mapping.NewStore(s.dataDir).Load(args[0])
			} else {
				c, cerr := s.client()
				if cerr != nil {
					return cerr
				}
				m, err = c.Mapping(cmd.Context(), args[0])
				err = remoteError(err)
			}
			if err != nil {
				return mappingFailure(err)
			}
			b, err := mapping.Marshal(m)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(b)
			return err
		},
	}
}

func (s *session) mappingSaveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "save <file>",
		Short: "Save the mapping in a YAML or JSON file",
		Long: "The file is checked here first, and nothing is sent or written when it is not valid. The mapping is saved " +
			"under the name inside the file, replacing any mapping of that name.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			m, err := mapping.Parse(b)
			if err != nil {
				return mappingFailure(err)
			}
			if local {
				if err = s.moveDeps().CheckMappingSources(m); err == nil {
					err = mapping.NewStore(s.dataDir).Save(m)
				}
			} else {
				c, cerr := s.client()
				if cerr != nil {
					return cerr
				}
				_, err = c.SaveMapping(cmd.Context(), m)
				err = remoteError(err)
			}
			if err != nil {
				return mappingFailure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved the mapping %s\n", m.Name)
			return nil
		},
	}
}

func (s *session) mappingDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a saved mapping",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			if local {
				err = mapping.NewStore(s.dataDir).Delete(args[0])
			} else {
				c, cerr := s.client()
				if cerr != nil {
					return cerr
				}
				err = remoteError(c.DeleteMapping(cmd.Context(), args[0]))
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted the mapping %s\n", args[0])
			return nil
		},
	}
}
