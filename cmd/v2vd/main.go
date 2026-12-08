// Copied from veeam-vpc-restore@14e0e58 cmd/vvrd/main.go; changed: vCenter for VBR; the runner's ResumeAll at start; a lock on the data directory; the drain on SIGTERM and SIGINT, which stops the moves with engine.ErrTerminated and waits for each to return; no web interface or guide; browser sign-in (Sessions) built from the same verifier and group checker as the bearer check; the VPC lists and the settings answer are given to the API; the listener is bound before the moves are resumed; V2V_PRIVATE_ENDPOINTS and V2V_IAM_URL are given to the VPC client of every move (vvrd gave them to its own client).

// Command v2vd is the move server. It runs on the control VSI, holds the IBM Cloud and vCenter credentials, runs the
// moves and serves the REST API over HTTPS.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/tlsutil"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/web"
)

// keptSweepEvery is how often v2vd looks for kept failed bare metal servers whose time has come.
const keptSweepEvery = 5 * time.Minute

func main() {
	// SIGHUP is caught before anything else: its default action ends the process, so a reload sent while v2vd starts
	// would stop it. A SIGHUP that comes before the server is up is applied once it is.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "v2vd cannot start:")
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, stop := signalContext(context.Background())
	defer stop()
	d := realDeps(cfg)
	d.Hangup = hup
	if err := serve(ctx, cfg, d); err != nil {
		if code := help.CodeOf(err); code != "" {
			log.Fatalf("v2vd: %v (%s)", err, code)
		}
		log.Fatalf("v2vd: %v", err)
	}
}

// signalContext ends when the process gets SIGTERM or SIGINT. Both end serve the same way: the moves are stopped
// to be resumed, never cancelled.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// access is what serve needs from the access group: to check each caller, and to check once at start that the group exists.
type access interface {
	api.Authorizer
	CheckExists(ctx context.Context) error
}

// serveDeps are the outside systems serve uses, replaced in tests.
type serveDeps struct {
	Moves moves.Deps
	// Token is v2vd's own IAM token, made from IC_API_KEY.
	Token func(ctx context.Context) (string, error)
	// Account reads the account id from that token.
	Account func(token string) (string, error)
	// Access builds the caller check for the account, using v2vd's own token for the access group lookups.
	Access func(cfg config, token func(context.Context) (string, error), account string) access
	// Sessions builds the browser sign-in from the same access check as the bearer calls, so a cookie session and a
	// bearer token are checked against the same account and access group. Nil means bearer tokens only.
	Sessions func(cfg config, a access) api.Sessions
	// CheckVCenter says whether the vCenter named by GOVC_URL resolves and answers from this server.
	CheckVCenter func(ctx context.Context, govcURL string) error
	// CheckSource says whether a source's host resolves and its port answers, for the sources list. It never logs in.
	CheckSource func(ctx context.Context, src sources.Source) error
	// Lister builds the read-only VPC calls the page's lists use, for one region.
	Lister func(region string) (api.VPCLister, error)
	// Ready, when set, is called with the address once v2vd listens.
	Ready func(net.Addr)
	// Hangup delivers SIGHUP: each one reloads the sources and their logins without a restart (spec 3.4a).
	Hangup <-chan os.Signal
}

type realAccess struct {
	*auth.Authorizer
	*auth.GroupChecker
}

func realDeps(cfg config) serveDeps {
	return realDepsWith(cfg, func(key, region string, ep vpc.Endpoints) (moves.VPC, error) {
		return vpc.NewSDKClient(key, region, ep)
	})
}

// realDepsWith is realDeps with the VPC client constructor given, so a test sees the endpoints every move's client gets.
func realDepsWith(cfg config, newVPC func(key, region string, ep vpc.Endpoints) (moves.VPC, error)) serveDeps {
	mv := moves.DefaultDeps(cfg.DataDir)
	ep := vpc.Endpoints{Private: cfg.PrivateEndpoints, IAMURL: cfg.IAMURL}
	mv.NewVPC = func(key, region string) (moves.VPC, error) { return newVPC(key, region, ep) }
	iam := &core.IamAuthenticator{ApiKey: cfg.APIKey, URL: cfg.IAMURL}
	return serveDeps{
		Moves: mv,
		CheckVCenter: func(ctx context.Context, govcURL string) error {
			return checkVCenter(ctx, govcURL, net.DefaultResolver.LookupHost, (&net.Dialer{Timeout: vcenterDialTimeout}).DialContext)
		},
		CheckSource: func(ctx context.Context, src sources.Source) error {
			return checkSource(ctx, src, net.DefaultResolver.LookupHost, (&net.Dialer{Timeout: vcenterDialTimeout}).DialContext)
		},
		Lister: func(region string) (api.VPCLister, error) {
			c, err := vpc.NewSDKClient(cfg.APIKey, region, ep)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		Sessions: func(cfg config, a access) api.Sessions {
			ra, ok := a.(realAccess)
			if !ok {
				return nil
			}
			// sessions are kept, sealed, in the data directory, so a restart signs nobody out (B-8 gap 4)
			return auth.NewSessions(auth.SessionConfig{IAMURL: cfg.IAMURL, Verifier: ra.Authorizer.Verifier, Groups: ra.GroupChecker,
				Dir: cfg.DataDir, Log: func(line string) { log.Print(line) }})
		},
		Token:   func(context.Context) (string, error) { return iam.GetToken() },
		Account: auth.AccountOf,
		Access: func(cfg config, token func(context.Context) (string, error), account string) access {
			groups := auth.NewGroupChecker(auth.GroupConfig{BaseURL: cfg.IAMURL, GroupID: cfg.AccessGroupID, Token: token})
			verifier := auth.NewVerifier(auth.VerifierConfig{KeysURL: cfg.IAMURL + "/identity/keys", AccountID: account})
			return realAccess{Authorizer: &auth.Authorizer{Verifier: verifier, Groups: groups}, GroupChecker: groups}
		},
	}
}

// lockDataDir takes the lock that makes one v2vd the only one on the data directory. A second v2vd would resume the
// same moves and keep its own list of what runs.
func lockDataDir(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := moves.V2vdPidPath(dir)
	release, err := moves.LockPid(path, os.Getpid())
	if err != nil {
		pid := 0
		if b, rerr := os.ReadFile(path); rerr == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		return nil, help.Errorf("server-already-running", dir, pid)
	}
	return release, nil
}

// checkVCenterAtStart looks for the control VSI's own DNS gap before any move needs vCenter. Every vCenter source is
// checked at once. When every source fails (the vCenters fail and there is no other kind of source), every move would
// fail, so v2vd does not start; a single vCenter's error is returned as it is. Otherwise each failure is logged as a
// warning and v2vd starts, because the moves of the other sources still work.
func checkVCenterAtStart(ctx context.Context, cfg config, d serveDeps) error {
	vcenters, others := startTargets(cfg)
	if len(vcenters) == 0 || d.CheckVCenter == nil {
		return nil
	}
	errs := make([]error, len(vcenters))
	var wg sync.WaitGroup
	for i, src := range vcenters {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			errs[i] = d.CheckVCenter(ctx, u)
		}(i, src.Address)
	}
	wg.Wait()
	var failed []error
	for i, err := range errs {
		if err != nil {
			failed = append(failed, help.Errorf("source-start-check-failed", vcenters[i].Name, err))
		}
	}
	if len(failed) == 0 {
		return nil
	}
	if len(failed) == len(vcenters) && !others {
		if len(vcenters) == 1 {
			return errs[0]
		}
		return errors.Join(failed...)
	}
	for i, err := range errs {
		switch {
		case err == nil:
		case len(vcenters) == 1:
			log.Printf("warning: %v (%s); vSphere moves will fail until this is fixed, Veeam, Hyper-V and OpenShift Virtualization moves are not affected", err, help.CodeOf(err))
		default:
			log.Printf("warning: source %s: %v (%s); moves from this source will fail until this is fixed, the other sources are not affected", vcenters[i].Name, err, help.CodeOf(err))
		}
	}
	return nil
}

// startTargets are the vCenter sources to check at start, and whether any other kind of source is set. Each is checked
// at its Address, which has no login, so a login written into GOVC_URL reaches neither the check nor its messages. A config built
// without a source set (a test's) gives the one vCenter in VCenterURL and the kinds its Set fields name.
func startTargets(cfg config) (vcenters []sources.Source, others bool) {
	if cfg.Sources == nil {
		if cfg.VCenterURL != "" {
			vcenters = []sources.Source{{Name: string(sources.VCenter), Kind: sources.VCenter, URL: cfg.VCenterURL, Address: sources.NormalizeAddress(cfg.VCenterURL)}}
		}
		return vcenters, cfg.VBRSet || cfg.HyperVSet || cfg.OCPVSet
	}
	vcenters = cfg.Sources.OfKind(sources.VCenter)
	return vcenters, len(cfg.Sources.All()) > len(vcenters)
}

// logSources writes every source, with its kind, host and certificate rule, and every warning about them to the log.
// A source holds no login, and its host has none, so no line shows one.
func logSources(set *sources.Set) { logSourcesTo(set, func(line string) { log.Print(line) }) }

// logSourcesTo writes the sources, as logSources does, to out. A source being removed says so.
func logSourcesTo(set *sources.Set, out func(string)) {
	if set == nil {
		return
	}
	for _, src := range set.All() {
		line := fmt.Sprintf("source %s: %s, %s, certificate %s", src.Name, src.Kind, src.Host(), src.Certificate())
		if src.State == sources.Removing {
			line += ", removing"
		}
		out(line)
	}
	for _, w := range set.Warnings() {
		out("warning: " + w)
	}
}

func serve(ctx context.Context, cfg config, d serveDeps) error {
	release, err := lockDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer release()
	logSources(cfg.Sources)
	if err := checkVCenterAtStart(ctx, cfg, d); err != nil {
		return err
	}
	cert, fingerprint, err := tlsutil.LoadOrCreate(cfg.DataDir, cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return err
	}
	token := d.Token
	own, err := token(ctx)
	if err != nil {
		return help.Errorf("v2vd-api-key-exchange-failed", err)
	}
	account, err := d.Account(own)
	if err != nil {
		return err
	}
	gate := d.Access(cfg, token, account)
	if err := gate.CheckExists(ctx); err != nil {
		return err
	}

	// The listener is bound before any move is resumed: a port that is taken, or a wrong V2V_LISTEN, must stop v2vd
	// while it has touched no move, because stopping resumed cold moves cancels and tidies them.
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	// One holder of the sources in force serves the engines' secret filters (DefaultDeps made it), the runner's and the
	// API's, so each filter hides every source's login, and a reload changes them all at once.
	if d.Moves.Sources == nil {
		d.Moves.Sources = sources.NewHolder(cfg.Sources)
	} else {
		d.Moves.Sources.Swap(cfg.Sources)
	}
	// A listing or proposal that fails checks its source as the sources list does, so a source that does not answer
	// is named in the answer (spec 3.4).
	if d.Moves.Reach == nil {
		d.Moves.Reach = d.CheckSource
	}
	// The runner's jobs do not derive from ctx: ctx ending is the signal to stop them with engine.ErrTerminated
	// through Terminate, not to cancel them.
	reload := newReloader(d.Moves.Sources, d.Moves.Getenv, os.ReadFile, d.Moves.Store.ListRecords, func(line string) { log.Print(line) })
	run := runner.New(context.Background(), runner.Config{Moves: d.Moves, DataDir: cfg.DataDir, Limit: cfg.MaxMoves,
		Log: func(line string) { log.Print(line) }, MoveEnded: reload.sweep})
	// Each move ResumeAll does not continue is logged by the runner as it refuses it, with the reason and the way
	// forward; the API shows the same reason in the move's status.
	run.ResumeAll()
	// a failed bare metal server is kept for a few hours and then deleted by the tool: the time is in the record, so the
	// first sweep carries out one that came while v2vd was stopped (spec 3.9)
	run.KeepSweeping(keptSweepEvery)
	deps := api.Deps{Auth: gate, Moves: d.Moves, Runner: run, VPC: d.Lister, Settings: settingsOf(cfg), UI: web.Dist(),
		Sources: d.Moves.Sources, AgentFiles: moves.AgentFiles(d.Moves.Store.Dir())}
	if d.CheckSource != nil {
		deps.SourceCheck = &sources.Checker{Check: d.CheckSource, Now: time.Now}
	}
	if d.Sessions != nil {
		deps.Sessions = d.Sessions(cfg, gate)
	}
	handler := api.New(deps)

	srv := &http.Server{
		Handler:           handler,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("v2vd %s serving https on %s; certificate SHA-256 fingerprint: %s", version.Version, ln.Addr(), fingerprint)
	if d.Ready != nil {
		d.Ready(ln.Addr())
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ServeTLS(ln, "", "") }()
	go func() {
		for {
			select {
			case <-d.Hangup:
				reload.reload()
			case <-ctx.Done():
				return
			}
		}
	}()
	select {
	case err := <-errc:
		run.Terminate()
		run.Wait()
		return err
	case <-ctx.Done():
	}
	// Stop accepting calls, then stop the moves as the command line does on SIGTERM: a warm move that copies is left
	// for resume, a cold move is cancelled and tidied, a move past the stop falls back. Then wait for every one to
	// return; the unit's stop timeout (3 hours 30 minutes) is longer than the longest wait: a stop wait of 120 minutes plus 5, then three 20-minute tidy limits, with margin.
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		_ = srv.Close()
		if !errors.Is(err, context.DeadlineExceeded) {
			log.Printf("closing the API: %v", err)
		}
	}
	run.Terminate()
	run.Wait()
	return nil
}
