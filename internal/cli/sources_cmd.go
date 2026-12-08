package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

func (s *session) sourcesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sources",
		Short: "List the sources v2vd moves from",
		Long: "A source is a vCenter, VBR server, Hyper-V host or OpenShift cluster that v2vd holds a connection to. The GOVC_*, " +
			"VBR_*, HYPERV_* and OCPV_* settings make the sources named vcenter, vbr, hyperv and ocpv; the file named by " +
			"V2V_SOURCES_FILE adds more. With V2V_URL set, v2vd lists its sources and whether each answered its last check; " +
			"with --local, this process reads the same settings and file and lists them without checking them.",
	}
	cmd.AddCommand(s.sourcesListCmd())
	return cmd
}

func (s *session) sourcesListCmd() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the sources, with their address, certificate rule and reachability",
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
			var list []api.SourceView
			if local {
				list, err = s.sourcesLocal()
			} else {
				list, err = s.sourcesRemote(cmd)
			}
			if err != nil {
				return err
			}
			if list == nil {
				list = []api.SourceView{}
			}
			if asJSON {
				return printJSON(cmd, list)
			}
			w := table(cmd)
			fmt.Fprintln(w, "NAME\tKIND\tADDRESS\tCERTIFICATE\tDEFAULT\tSTATE\tREACHABLE")
			for _, v := range list {
				reach := "not checked"
				if v.Reachable != nil {
					reach = yesNo(*v.Reachable)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Kind, v.Address, v.Certificate, yesNo(v.Default), v.State, reach)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&format, "output", "o", "table", "format of the answer: table or json")
	return cmd
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// sourcesLocal reads the sources as v2vd does, from the environment and the sources file, and checks none of them.
func (s *session) sourcesLocal() ([]api.SourceView, error) {
	set, err := sources.Load(s.d.Getenv, os.ReadFile)
	if err != nil {
		return nil, err
	}
	var out []api.SourceView
	for _, src := range set.All() {
		out = append(out, api.SourceView{Name: src.Name, Kind: string(src.Kind), Address: src.Address, Certificate: src.Certificate(),
			Default: src.Default, State: string(src.State)})
	}
	return out, nil
}

func (s *session) sourcesRemote(cmd *cobra.Command) ([]api.SourceView, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	list, err := c.Sources(cmd.Context())
	return list, remoteError(err)
}
