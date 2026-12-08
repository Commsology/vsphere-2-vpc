// Copied from veeam-vpc-restore@14e0e58 internal/cli/restore.go (the export command); changed: named v2v move export; it takes move ids; it refuses a file that exists; with --local it writes the archive from the local store, through the filter v2vd uses; the message names the moves.

package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/export"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
)

func (s *session) exportCmd() *cobra.Command {
	var output, envFile, source string
	cmd := &cobra.Command{
		Use:   "export [<id>...] [--output <file>]",
		Short: "Save the records of chosen moves, of the moves from one source, or of every move, as one .tar.gz file",
		Long: "Save the records of the moves named, or of every move when none is named, as one .tar.gz file. Each move has a folder " +
			"holding its JSON record, a readable summary and its logs, and manifest.json lists a checksum of every file. The worker " +
			"key, the ticket token and every secret value are left out. --source limits the export to the moves from one source. The file is named v2v-records-<time>.tar.gz in the current " +
			"folder unless --output names another, and v2v refuses to overwrite a file that exists.",
		RunE: func(cmd *cobra.Command, ids []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			now := time.Now()
			var redact func(string) string
			if local {
				if redact, err = exportFilter(s.d.Getenv, envFile, cmd.Flags().Changed("env-file")); err != nil {
					return err
				}
			}
			if output == "" {
				output = export.FileName(ids, now)
			}
			f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				return refusedError{help.Errorf("cli-export-file-exists", output)}
			}
			if err != nil {
				return help.Errorf("cli-export-file-unwritable", output, err)
			}
			n, size, err := s.exportTo(cmd, redact, ids, source, f, now)
			if cerr := f.Close(); err == nil && cerr != nil {
				err = help.Errorf("cli-export-file-unwritable", output, cerr)
			}
			if err != nil {
				os.Remove(output)
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved %d moves to %s (%d bytes)\n", n, output, size)
			return nil
		},
	}
	cmd.Flags().StringVar(&envFile, "env-file", defaultEnvFile, "with --local, v2vd's settings file, read for the secret values the export hides; the file may be unreadable if the environment holds them")
	cmd.Flags().StringVar(&source, "source", "", "save only the moves from this source, as v2v sources list names it; with ids, the named moves that are from it")
	cmd.Flags().StringVar(&output, "output", "", "file to write; default v2v-records-<time>.tar.gz in the current folder")
	return cmd
}

// countWriter counts the bytes written through it.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// exportTo writes the archive to dst, from v2vd or, with --local, from the local store.
func (s *session) exportTo(cmd *cobra.Command, redact func(string) string, ids []string, source string, dst io.Writer, now time.Time) (int, int64, error) {
	if redact == nil {
		c, err := s.client()
		if err != nil {
			return 0, 0, err
		}
		n, size, err := c.ExportMovesFrom(cmd.Context(), ids, source, dst)
		return n, size, remoteError(err)
	}
	cw := &countWriter{w: dst}
	var keep func(store.Record) bool
	if source != "" {
		md := s.moveDeps()
		keep = func(r store.Record) bool { return md.RecordFrom(r, source) }
	}
	n, err := export.WriteWhere(cw, s.store(), ids, keep, redact, version.Version, now)
	return n, cw.n, err
}

// defaultEnvFile is the settings file that deploy/install.sh gives v2vd.
const defaultEnvFile = "/etc/v2vd.env"

// readSettingsFile reads v2vd's settings file, which has systemd's EnvironmentFile form: NAME=value lines, # and ;
// comments, and values that may be in single quotes (kept as they are) or double quotes (where \" and \\ stand for " and \).
func readSettingsFile(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	vars := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		name, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		if n := len(val); n >= 2 && val[0] == '"' && val[n-1] == '"' {
			val = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(val[1 : n-1])
		} else if n >= 2 && val[0] == '\'' && val[n-1] == '\'' {
			val = val[1 : n-1]
		}
		vars[strings.TrimSpace(name)] = val
	}
	return vars, nil
}

// exportFilter makes the filter of a local export from both sources of secrets: the environment and v2vd's settings
// file. Both values of every name are hidden, since the environment may hold a different key from the one v2vd used.
// It refuses when the file exists but cannot be read, when a file named with --env-file is missing, and when no secret
// is known at all, because an export then would not be filtered.
func exportFilter(getenv func(string) string, path string, named bool) (func(string) string, error) {
	vars, err := readSettingsFile(path)
	if err != nil && (named || !errors.Is(err, os.ErrNotExist)) {
		return nil, refusedError{help.Errorf("cli-export-settings-unreadable", path, err)}
	}
	fromFile := func(name string) string { return vars[name] }
	secrets := append(moves.SecretValues(getenv), moves.SecretValues(fromFile)...)
	// every named source's login in the file, even when its sources file is not on this machine
	for name, v := range vars {
		if sources.IsLoginSecret(name) {
			secrets = append(secrets, moves.SecretForms(v)...)
		}
	}
	if len(secrets) == 0 {
		return nil, refusedError{help.Errorf("cli-export-no-secrets", path)}
	}
	return moves.RedactorOf(secrets), nil
}
