// Package cli is the v2v command line. With V2V_URL set it is a client of v2vd; with --local it runs the move in the
// foreground, in this process, and keeps the move's record under the data directory. Credentials come only from the
// environment.
package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/client"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// The exit codes: 0 when the command did what was asked, 1 when it could not or the move did not succeed, 2 when a
// plan or a command was refused.
const (
	ExitFailure = 1
	ExitRefused = 2
)

// VMSource, VPC and Mover are the vSphere side, the IBM Cloud side and the engine as the move actions use them.
type (
	VMSource = moves.VMSource
	VPC      = moves.VPC
	Mover    = moves.Mover
)

var (
	lockPidFile = moves.LockPid
	pidFileHeld = moves.PidFileHeld
)

// Deps are the outside systems, replaced in tests.
type Deps struct {
	Getenv func(string) string
	// Exchange swaps the user's own IBM Cloud API key for an IAM access token, for a client of v2vd.
	Exchange  func(apiKey, iamURL string) (string, error)
	NewSource func(ctx context.Context, cfg nfc.VCenterConfig) (VMSource, error)
	NewVPC    func(apiKey, region string) (VPC, error)
	NewMover  func(src source.Source, v vpc.Client, st *store.FileStore, reader []byte) Mover
	// NewBackup logs in to VBR. The value it returns also lists machines and restore points.
	NewBackup func(cfg vbr.Config) (engine.Backup, error)
	// NewHyperV connects to the Hyper-V host of a Hyper-V plan or move.
	NewHyperV func(cfg hyperv.Config) (moves.HyperV, error)
	// NewOCPV connects to the cluster of an OpenShift Virtualization plan.
	NewOCPV func(cfg ocpv.Config) (moves.OCPV, error)
	// NewClassic connects to the Classic account of a Classic plan.
	NewClassic func(cfg classic.Config) (moves.Classic, error)
	// Reader returns the v2v-reader binary built into this program.
	Reader func() []byte
	// Signal asks the process with this pid to cancel its move. LockPid writes the pid file and holds a lock
	// on it while the move runs; Held says whether a live move still holds that lock, so a pid that the
	// system has since given to another process is never signalled.
	Signal  func(pid int) error
	LockPid func(path string, pid int) (release func(), err error)
	Held    func(path string) bool
	Pid     func() int
	NewID   func() string
	// HTTPClient reads the descriptor of an OVA; nil means the default client.
	HTTPClient *http.Client
}

// DefaultDeps are the real systems.
func DefaultDeps() Deps {
	d := moves.DefaultDeps("")
	return Deps{
		Getenv:    d.Getenv,
		Exchange:  exchangeAPIKey,
		NewSource: d.NewSource,
		NewVPC:    d.NewVPC,
		NewMover: func(src source.Source, v vpc.Client, st *store.FileStore, reader []byte) Mover {
			return moves.NewEngine(src, v, st, reader, moves.SecretFilter(d.Getenv, nil))
		},
		NewBackup:  d.NewBackup,
		NewHyperV:  d.NewHyperV,
		NewOCPV:    d.NewOCPV,
		NewClassic: d.NewClassic,
		Reader:     d.Reader,
		Signal:     d.Locks.Signal,
		LockPid:    lockPidFile,
		Held:       pidFileHeld,
		Pid:        d.Locks.Pid,
		NewID:      func() string { b := make([]byte, 4); _, _ = rand.Read(b); return hex.EncodeToString(b) },
	}
}

// refusedError is an error that exits with ExitRefused.
type refusedError struct{ err error }

func (e refusedError) Error() string { return e.err.Error() }
func (e refusedError) Unwrap() error { return e.err }

// liveRedact filters what it writes for secret values, and learns more secrets while the command runs: the token that
// the user's API key is exchanged for is known only after the command has started.
type liveRedact struct {
	raw     io.Writer
	mu      sync.Mutex
	secrets []string
	w       io.Writer
}

func newLiveRedact(raw io.Writer, secrets ...string) *liveRedact {
	r := &liveRedact{raw: raw}
	r.add(secrets...)
	return r
}

func (r *liveRedact) add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secrets = append(r.secrets, secrets...)
	r.w = moves.NewRedactWriter(r.raw, r.secrets...)
}

func (r *liveRedact) Write(p []byte) (int, error) {
	r.mu.Lock()
	w := r.w
	r.mu.Unlock()
	n, err := w.Write(p)
	if err == nil {
		n = len(p) // the redacted text can be longer or shorter than p
	}
	return n, err
}

// session is one command line's state.
type session struct {
	d       Deps
	dataDir string
	local   bool
	out     *liveRedact
	errw    *liveRedact
}

func (s *session) store() *store.FileStore { return store.NewFileStore(s.dataDir) }

// localSources is the sources a --local command uses, read as v2vd reads them. When they do not load and no sources file
// is named, none is held, so the legacy variables are read as before sources were named and a missing one gives the same
// message. A sources file with a fault is returned as the fault, which every request that needs a source gives.
func (s *session) localSources() (*sources.Holder, error) {
	set, err := sources.Load(s.d.Getenv, os.ReadFile)
	if err == nil {
		return sources.NewHolder(set), nil
	}
	if strings.TrimSpace(s.d.Getenv(sources.FileVar)) == "" {
		return nil, nil
	}
	return nil, err
}

// moveDeps is the move actions, built on this command line's outside systems and data directory.
func (s *session) moveDeps() moves.Deps {
	held, fault := s.localSources()
	return moves.Deps{
		Sources:      held,
		SourcesFault: fault,
		Store:        s.store(),
		Getenv:       s.d.Getenv,
		NewSource:    s.d.NewSource,
		NewVPC:       s.d.NewVPC,
		NewEngine: func(src source.Source, v vpc.Client, st *store.FileStore) Mover {
			return s.d.NewMover(src, v, st, s.d.Reader())
		},
		NewBackup: s.d.NewBackup,
		NewVeeamEngine: func(bk engine.Backup, v vpc.Client, st *store.FileStore) Mover {
			return moves.NewBackupEngine(bk, v, st, s.d.Reader(), moves.SecretFilter(s.d.Getenv, nil))
		},
		NewOVAEngine: func(v vpc.Client, st *store.FileStore) Mover {
			return moves.NewOVAEngine(v, st, moves.SecretFilter(s.d.Getenv, nil))
		},
		NewHyperVEngine: func(src *engine.HyperVSource, v vpc.Client, st *store.FileStore) Mover {
			return moves.NewHyperVEngine(src, v, st, moves.SecretFilter(s.d.Getenv, nil))
		},
		NewOCPVEngine: func(src *engine.OCPVSource, v vpc.Client, st *store.FileStore) Mover {
			return moves.NewOCPVEngine(src, v, st, moves.SecretFilter(s.d.Getenv, nil))
		},
		NewClassicEngine: func(src *engine.ClassicSource, v vpc.Client, st *store.FileStore) Mover {
			return moves.NewClassicEngine(src, v, st, moves.SecretFilter(s.d.Getenv, nil))
		},
		NewHyperV:  s.d.NewHyperV,
		NewOCPV:    s.d.NewOCPV,
		NewClassic: s.d.NewClassic,
		Reader:     s.d.Reader,
		HTTPClient: s.d.HTTPClient,
		Locks:      moves.Locks{Lock: s.d.LockPid, Held: s.d.Held, Signal: s.d.Signal, Pid: s.d.Pid},
	}
}

func (s *session) pidPath(id string) string { return moves.PidPath(s.dataDir, id) }

// Execute runs the command line and returns the exit code. Output that holds a secret value, or a token, is redacted.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	secrets := append(moves.SecretValues(d.Getenv), d.Getenv("V2V_TOKEN"))
	s := &session{d: d, out: newLiveRedact(stdout, secrets...), errw: newLiveRedact(stderr, secrets...)}
	root := s.rootCmd()
	root.SetArgs(args)
	root.SetOut(s.out)
	root.SetErr(s.errw)
	if err := root.ExecuteContext(ctx); err != nil {
		printError(s.errw, err)
		var r refusedError
		if errors.As(err, &r) {
			return ExitRefused
		}
		return ExitFailure
	}
	return 0
}

// asRefusal marks an error from planning or checking a plan as a refusal when it is one: a list of reasons, or a coded
// error whose code is a refusal. v2vd answers both with status 422, which the command line shows with ExitRefused, so
// a command that runs in this process (--local) must exit the same way. Any other error is returned as it is.
func asRefusal(err error) error {
	var r help.Refusals
	if errors.As(err, &r) {
		return refusedError{err}
	}
	if e, ok := help.Lookup(help.CodeOf(err)); ok && e.Kind == help.Refusal {
		return refusedError{err}
	}
	return err
}

func printError(w io.Writer, err error) {
	var refusals help.Refusals
	if errors.As(err, &refusals) {
		for _, m := range refusals {
			fmt.Fprintf(w, "refused: %s\n  see %s\n", m.Message, m.Help)
		}
		return
	}
	fmt.Fprintf(w, "error: %s\n", err)
	var ae *client.APIError
	switch next := help.NextOf(err); {
	case errors.As(err, &ae) && ae.Next != "":
		fmt.Fprintf(w, "  next: %s\n", ae.Next)
	case next != "":
		fmt.Fprintf(w, "  next: %s\n", next)
	}
	if code := help.CodeOf(err); code != "" {
		fmt.Fprintf(w, "  see %s\n", help.Link(code))
	}
}

// useLocal says whether the command runs in this process. --local does, whatever V2V_URL says; with neither --local
// nor V2V_URL there is nothing to run the command with, and it is refused.
func (s *session) useLocal() (bool, error) {
	url := s.d.Getenv("V2V_URL")
	switch {
	case s.local && url != "":
		fmt.Fprintln(s.errw, "note: --local is set, so V2V_URL is ignored and the command runs in this process")
		return true, nil
	case s.local:
		return true, nil
	case url == "":
		return false, refusedError{help.Errorf("cli-url-not-set")}
	}
	return false, nil
}

// client connects to v2vd with the login in the environment. A token that came from exchanging the user's API key is
// added to what the command never prints.
func (s *session) client() (*client.Client, error) {
	exchange := func(apiKey, iamURL string) (string, error) {
		tok, err := s.d.Exchange(apiKey, iamURL)
		if tok != "" {
			s.out.add(tok)
			s.errw.add(tok)
		}
		return tok, err
	}
	return clientFromEnvWith(s.d.Getenv, exchange)
}

// remoteError is the error of a call to v2vd as the command line shows it: a refused plan exits with ExitRefused, as a
// local refusal does.
func remoteError(err error) error {
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return err
	}
	switch {
	case len(ae.Refusals) > 0:
		return refusedError{help.Refusals(ae.Refusals)}
	case ae.Status == http.StatusUnprocessableEntity:
		return refusedError{err}
	}
	return err
}

func (s *session) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "v2v",
		Short: "Move a vSphere VM, or a machine restored from a Veeam backup, to an IBM Cloud VPC virtual server",
		Long: "Move a powered-off vSphere VM to an IBM Cloud VPC virtual server.\n\n" +
			"With V2V_URL set, v2v asks v2vd to plan and run the move and shows what v2vd answers. With --local, v2v does the " +
			"work in this process. With neither, v2v refuses and says how to choose.\n\n" +
			"Credentials are read from the environment, never from options. To use v2vd:\n" +
			"  V2V_URL                  address of v2vd, for example https://10.0.0.5:8443\n" +
			"  V2V_TOKEN                IBM Cloud IAM access token, for example from \"ibmcloud iam oauth-tokens\"\n" +
			"  IC_API_KEY               your own API key, exchanged for a token when V2V_TOKEN is not set\n" +
			"  V2V_IAM_URL              the IAM address for that exchange\n" +
			"  V2V_CA_FILE              PEM file with the certificate of v2vd, or of the authority that signed it\n" +
			"  V2V_TLS_FINGERPRINT      SHA-256 fingerprint of the certificate of v2vd, as v2vd prints it at start\n" +
			"V2V_DATA_DIR, when set, is where --local keeps the move records unless --data-dir is given.\n" +
			"With --local, v2v needs IC_API_KEY, and the vCenter, VBR, Hyper-V, OpenShift Virtualization or Classic settings (one group, or more):\n" +
			"  IC_API_KEY        IBM Cloud API key\n" +
			"  GOVC_URL          vCenter address\n" +
			"  GOVC_USERNAME     vCenter user\n" +
			"  GOVC_PASSWORD     vCenter password\n" +
			"  GOVC_THUMBPRINT   vCenter certificate fingerprint\n" +
			"  VBR_URL           VBR server address\n" +
			"  VBR_USERNAME      VBR user\n" +
			"  VBR_PASSWORD      VBR password\n" +
			"  VBR_CA_FILE       PEM file with the VBR certificate, or VBR_INSECURE_TLS=true, not both\n" +
			"  HYPERV_URL        Hyper-V host WinRM address, https://host:5986/wsman\n" +
			"  HYPERV_USERNAME   Hyper-V host user\n" +
			"  HYPERV_PASSWORD   Hyper-V host password\n" +
			"  HYPERV_SHARE      SMB path that holds the host's VM folders\n" +
			"  HYPERV_CA_FILE    PEM file with the host's certificate, or HYPERV_CERT_SHA256, or HYPERV_INSECURE_TLS=true, only one\n" +
			"  HYPERV_CERT_SHA256  SHA-256 fingerprint of the host's own WinRM certificate (64 hex digits); needs no SAN. openssl s_client -connect HOST:5986 </dev/null | openssl x509 -noout -fingerprint -sha256\n" +
			"  HYPERV_AUTH       basic (default) or kerberos; kerberos needs HYPERV_KRB_REALM and HYPERV_KRB_KDC, and host names, not IP addresses\n" +
			"  HYPERV_KRB_REALM  Active Directory domain of the Hyper-V login, with HYPERV_AUTH=kerberos\n" +
			"  HYPERV_KRB_KDC    domain controller, host or host:port (TCP 88), with HYPERV_AUTH=kerberos\n" +
			"  HYPERV_HOST_ADDR  IP address of the share's host; the worker pins the host name to it, with HYPERV_AUTH=kerberos\n" +
			"  HYPERV_SMB_NO_ENCRYPTION  true mounts the share without SMB encryption (lab hosts only)\n\n" +
			"Exit codes: 0 success; 1 error, or a move that did not succeed; 2 a plan or command was refused.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	home, _ := os.UserHomeDir()
	dataDir := filepath.Join(home, ".v2v")
	if s.d.Getenv != nil { // nil only in a bare session that reads the command tree
		if v := s.d.Getenv("V2V_DATA_DIR"); v != "" {
			dataDir = v
		}
	}
	root.PersistentFlags().StringVar(&s.dataDir, "data-dir", dataDir, "folder that holds the move records; the default is V2V_DATA_DIR, or .v2v in the home directory")
	root.PersistentFlags().BoolVar(&s.local, "local", false, "run the command in this process, with the IBM Cloud key and the vCenter or VBR login in the environment, instead of asking v2vd")
	root.AddCommand(s.planCmd(), s.moveCmd(), s.backupsCmd(), s.hooksCmd(), s.mappingCmd(), s.batchCmd(), s.sourcesCmd())
	return root
}

func requireFlag(cmd *cobra.Command, name string) error {
	if v, _ := cmd.Flags().GetString(name); v == "" {
		return help.Errorf("cli-flag-missing", "--"+name)
	}
	return nil
}

func outputFormat(f string) (json bool, err error) {
	switch f {
	case "table", "":
		return false, nil
	case "json":
		return true, nil
	}
	return false, help.Errorf("cli-output-unknown", f)
}
