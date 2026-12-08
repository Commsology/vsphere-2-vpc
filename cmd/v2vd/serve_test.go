// Copied from veeam-vpc-restore@14e0e58 cmd/vvrd/engine.go and cmd/vvrd/main.go (their tests); changed: tests for the data-directory lock, the resume before listening and the drain on SIGTERM and SIGINT, in place of the VBR engine tests.

package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

type fakeSource struct{ moves.VMSource }
type fakeVPC struct{ moves.VPC }

// fakeMover resumes a move by waiting until its context ends, then taking fallback to end, as a move falling back does.
type fakeMover struct {
	st       *store.FileStore
	fallback time.Duration
	started  chan string
	mu       sync.Mutex
	causes   map[string]error
	finished map[string]bool
}

func (f *fakeMover) Move(context.Context, plan.Plan, engine.Options) (store.Record, error) {
	return store.Record{}, errors.New("not used")
}
func (f *fakeMover) MoveWarm(context.Context, plan.Plan, engine.Options) (store.Record, error) {
	return store.Record{}, errors.New("not used")
}
func (f *fakeMover) Tidy(context.Context, string) error                 { return nil }
func (f *fakeMover) Release(context.Context, string) error              { return nil }
func (f *fakeMover) ClosePublish(context.Context, string, string) error { return nil }
func (f *fakeMover) Resume(ctx context.Context, id string, o engine.Options) (store.Record, error) {
	rec, err := f.st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	f.started <- id
	<-ctx.Done()
	f.mu.Lock()
	f.causes[id] = context.Cause(ctx)
	f.mu.Unlock()
	time.Sleep(f.fallback)
	f.mu.Lock()
	f.finished[id] = true
	f.mu.Unlock()
	return rec, context.Cause(ctx)
}

func (f *fakeMover) cause(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.causes[id]
}

func (f *fakeMover) done(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.finished[id]
}

type fakeAccess struct {
	existsCalls *int
}

func (a fakeAccess) Authorize(context.Context, string) (auth.Identity, error) {
	return auth.Identity{}, nil
}
func (a fakeAccess) CheckExists(context.Context) error { *a.existsCalls++; return nil }

type rig struct {
	cfg   config
	deps  serveDeps
	fm    *fakeMover
	ready chan string
	calls *int
}

func newRig(t *testing.T, fallback time.Duration) *rig {
	t.Helper()
	dir := t.TempDir()
	st := store.NewFileStore(dir)
	fm := &fakeMover{st: st, fallback: fallback, started: make(chan string, 8), causes: map[string]error{}, finished: map[string]bool{}}
	calls := new(int)
	r := &rig{fm: fm, ready: make(chan string, 4), calls: calls}
	r.cfg = config{Listen: "127.0.0.1:0", DataDir: dir, AccessGroupID: "ag", IAMURL: "https://iam.invalid", MaxMoves: 4, APIKey: "k"}
	r.deps = serveDeps{
		Moves: moves.Deps{
			Store: st,
			Getenv: func(k string) string {
				return map[string]string{"GOVC_URL": "vc.example", "GOVC_USERNAME": "u", "GOVC_PASSWORD": "pw-secret", "GOVC_THUMBPRINT": "AA", "IC_API_KEY": "k"}[k]
			},
			NewSource: func(context.Context, nfc.VCenterConfig) (moves.VMSource, error) { return fakeSource{}, nil },
			NewVPC:    func(string, string) (moves.VPC, error) { return fakeVPC{}, nil },
			NewEngine: func(source.Source, vpc.Client, *store.FileStore) moves.Mover { return fm },
			Reader:    func() []byte { return append([]byte("\x7fELF"), make([]byte, 64)...) },
			Locks:     moves.Locks{Lock: moves.LockPid, Held: moves.PidFileHeld, Pid: os.Getpid, Signal: func(int) error { return nil }},
		},
		Token:   func(context.Context) (string, error) { return "tok", nil },
		Account: func(string) (string, error) { return "acct", nil },
		Access: func(config, func(context.Context) (string, error), string) access {
			return fakeAccess{existsCalls: calls}
		},
		Ready: func(a net.Addr) { r.ready <- a.String() },
	}
	return r
}

func (r *rig) addRunningMove(t *testing.T, id string) {
	t.Helper()
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, VM: plan.Source{VCenter: "https://vc.example/sdk", MoRef: "vm-" + id, Name: id},
		Target: plan.Target{Region: "eu-de", VPC: "vpc-1", Subnet: "sn-1", Name: "t-" + id}}
	if err := r.deps.Moves.Store.SaveRecord(store.Record{ID: id, Plan: p, Step: "6-copy", Outcome: store.Outcome{Status: store.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) start(ctx context.Context) <-chan error {
	out := make(chan error, 1)
	go func() { out <- serve(ctx, r.cfg, r.deps) }()
	return out
}

func (r *rig) addr(t *testing.T, out <-chan error) string {
	t.Helper()
	select {
	case a := <-r.ready:
		return a
	case err := <-out:
		t.Fatalf("serve ended before it listened: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not listen")
	}
	return ""
}

func health(addr string) (int, error) {
	c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Get("https://" + addr + "/api/v1/healthz")
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func within(t *testing.T, out <-chan error, d time.Duration) error {
	t.Helper()
	select {
	case err := <-out:
		return err
	case <-time.After(d):
		t.Fatal("serve did not return")
	}
	return nil
}

func TestServeRefusesSecondServerOnSameDataDir(t *testing.T) {
	r := newRig(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := r.start(ctx)
	r.addr(t, first)
	err := serve(context.Background(), r.cfg, r.deps)
	if err == nil || help.CodeOf(err) != "server-already-running" {
		t.Fatalf("second serve: %v (code %q)", err, help.CodeOf(err))
	}
	if !strings.Contains(err.Error(), r.cfg.DataDir) || !strings.Contains(err.Error(), "process "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("the refusal does not name the data directory and the process: %v", err)
	}
	cancel()
	within(t, first, 5*time.Second)
	// With the first server gone the lock is free again.
	again := r.start(context.Background())
	r.addr(t, again)
}

func TestServeResumesBeforeListeningAndDoesNotWait(t *testing.T) {
	r := newRig(t, 0)
	r.addRunningMove(t, "a")
	var lockedAtListen bool
	inner := r.deps.Ready
	r.deps.Ready = func(a net.Addr) {
		_, err := os.Stat(moves.PidPath(r.cfg.DataDir, "a"))
		lockedAtListen = err == nil
		inner(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := r.start(ctx)
	addr := r.addr(t, out)
	if !lockedAtListen {
		t.Fatal("the running move was not taken before the server listened")
	}
	select {
	case id := <-r.fm.started:
		if id != "a" {
			t.Fatalf("resumed %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the running move was not resumed")
	}
	// The resume blocks until its move ends, and the API answers meanwhile.
	if code, err := health(addr); err != nil || code != http.StatusOK {
		t.Fatalf("healthz: %d %v", code, err)
	}
	if *r.calls != 1 {
		t.Fatalf("access group checked %d times, want 1", *r.calls)
	}
	cancel()
	within(t, out, 5*time.Second)
}

func TestServeStopsBeforeListeningWhenTheAccessGroupIsMissing(t *testing.T) {
	r := newRig(t, 0)
	r.deps.Access = func(config, func(context.Context) (string, error), string) access { return missingGroup{} }
	err := serve(context.Background(), r.cfg, r.deps)
	if err == nil || help.CodeOf(err) != "access-group-missing" {
		t.Fatalf("err = %v", err)
	}
	select {
	case a := <-r.ready:
		t.Fatalf("listened on %s", a)
	default:
	}
}

type missingGroup struct{ fakeAccess }

func (missingGroup) CheckExists(context.Context) error {
	return help.Errorf("access-group-missing", "ag")
}

// A signal ends serve the way main wires it: main's own context function, with the real signal sent to this process.
func signalDrain(t *testing.T, sig syscall.Signal) {
	r := newRig(t, 2*time.Second)
	r.addRunningMove(t, "a")
	r.addRunningMove(t, "b")
	ctx, stop := signalContext(context.Background())
	defer stop()
	out := r.start(ctx)
	addr := r.addr(t, out)
	for i := 0; i < 2; i++ {
		select {
		case <-r.fm.started:
		case <-time.After(3 * time.Second):
			t.Fatal("moves not resumed")
		}
	}
	begin := time.Now()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
	if err := within(t, out, 10*time.Second); err != nil {
		t.Fatalf("serve returned %v", err)
	}
	if took := time.Since(begin); took < 1900*time.Millisecond {
		t.Fatalf("serve returned after %v, before the moves finished falling back", took)
	}
	for _, id := range []string{"a", "b"} {
		if !r.fm.done(id) {
			t.Errorf("move %s had not finished when serve returned", id)
		}
		if !errors.Is(r.fm.cause(id), engine.ErrTerminated) {
			t.Errorf("move %s was stopped with cause %v, want ErrTerminated", id, r.fm.cause(id))
		}
		if rec, _ := r.deps.Moves.Store.LoadRecord(id); rec.Outcome.Status != store.StatusRunning {
			t.Errorf("move %s is %q after the drain, want running", id, rec.Outcome.Status)
		}
	}
	if _, err := health(addr); err == nil {
		t.Fatal("the server still answers after it returned")
	}
}

func TestSigtermWaitsForEveryMove(t *testing.T) { signalDrain(t, syscall.SIGTERM) }

func TestSigintBehavesAsSigterm(t *testing.T) { signalDrain(t, syscall.SIGINT) }

// A port that is already in use stops v2vd before any move is resumed: a cold move that resumed would be cancelled
// and tidied when serve then gave up.
func TestListenFailureHappensBeforeAnyResume(t *testing.T) {
	r := newRig(t, 0)
	r.addRunningMove(t, "a")
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	r.cfg.Listen = busy.Addr().String()
	if err := serve(context.Background(), r.cfg, r.deps); err == nil {
		t.Fatal("serve listened on a busy port")
	}
	select {
	case id := <-r.fm.started:
		t.Fatalf("move %s was resumed", id)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(moves.PidPath(r.cfg.DataDir, "a")); err == nil {
		t.Fatal("the move was taken before the listener was bound")
	}
}

// V2V_PRIVATE_ENDPOINTS and V2V_IAM_URL reach the VPC client every move builds.
func TestMovesBuildTheirVPCClientWithTheConfiguredEndpoints(t *testing.T) {
	var got vpc.Endpoints
	var key, region string
	cfg := config{DataDir: t.TempDir(), PrivateEndpoints: true, IAMURL: "https://private.iam.cloud.ibm.com"}
	d := realDepsWith(cfg, func(k, r string, ep vpc.Endpoints) (moves.VPC, error) {
		key, region, got = k, r, ep
		return fakeVPC{}, nil
	})
	if _, err := d.Moves.NewVPC("the-key", "eu-de"); err != nil {
		t.Fatal(err)
	}
	if !got.Private || got.IAMURL != "https://private.iam.cloud.ibm.com" || key != "the-key" || region != "eu-de" {
		t.Fatalf("endpoints %+v key %q region %q", got, key, region)
	}
}

// fakeSessions is the sign-in store of a test: one good key gives a cookie and a CSRF token.
type fakeSessions struct{}

func (fakeSessions) SignIn(_ context.Context, key string) (auth.Session, error) {
	if key != "good-key" {
		return auth.Session{}, &auth.Error{Status: 401, Message: "IBM Cloud did not accept that API key", Next: "check the key", Code: "api-key-rejected"}
	}
	return auth.Session{Cookie: "c1", CSRF: "x1", Identity: auth.Identity{IAMID: "IBMid-1"}, Expires: time.Now().Add(time.Hour)}, nil
}
func (fakeSessions) Lookup(_ context.Context, cookie string) (auth.Session, error) {
	if cookie != "c1" {
		return auth.Session{}, &auth.Error{Status: 401, Message: "you are not signed in", Next: "sign in", Code: "not-signed-in"}
	}
	return auth.Session{Cookie: "c1", CSRF: "x1", Identity: auth.Identity{IAMID: "IBMid-1"}, Expires: time.Now().Add(time.Hour)}, nil
}
func (fakeSessions) SignOut(string) {}

// A cookie from POST /session reads GET /moves, and the Sessions come from the same access check as the bearer calls.
func TestServeWiresSessionsFromTheSameAccessCheck(t *testing.T) {
	r := newRig(t, 0)
	var got access
	r.deps.Sessions = func(_ config, a access) api.Sessions {
		got = a
		return fakeSessions{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := r.start(ctx)
	addr := r.addr(t, out)
	if got == nil || *r.calls == 0 {
		t.Fatalf("Sessions was not built from the access check serve made: %v", got)
	}
	c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Post("https://"+addr+"/api/v1/session", "application/json", strings.NewReader(`{"apiKey":"good-key"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var cookie *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == api.SessionCookie {
			cookie = ck
		}
	}
	if resp.StatusCode != 200 || cookie == nil || !cookie.Secure || !cookie.HttpOnly {
		t.Fatalf("sign-in: %d %+v", resp.StatusCode, cookie)
	}
	req, _ := http.NewRequest("GET", "https://"+addr+"/api/v1/moves", nil)
	req.AddCookie(cookie)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /moves with the session cookie: %d", resp.StatusCode)
	}
	// The client may hold a connection it opened and never used (it dials again while the first is busy). The server
	// does not call such a connection idle until it is 5 seconds old, so Shutdown would wait out its own 5 seconds.
	c.CloseIdleConnections()
	cancel()
	within(t, out, 5*time.Second)
}

// fakeIAM answers what a real sign-in asks IAM: the token endpoint (the user's API key for a signed token), the
// published signing keys, and the access group's member check.
type fakeIAM struct {
	*httptest.Server
	key     *rsa.PrivateKey
	members map[string]bool
}

const (
	e2eKey  = "e2e-user-api-key-DO-NOT-LEAK"
	e2eUser = "IBMid-e2e"
)

func newFakeIAM(t *testing.T) *fakeIAM {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIAM{key: key, members: map[string]bool{e2eUser: true}}
	enc := base64.RawURLEncoding
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/identity/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
				"n": enc.EncodeToString(key.N.Bytes()), "e": enc.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
		case r.URL.Path == "/identity/token" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			if r.PostForm.Get("apikey") != e2eKey {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			exp := time.Now().Add(time.Hour)
			head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k1"})
			body, _ := json.Marshal(map[string]any{"iam_id": e2eUser, "email": "e2e@example.com", "account": map[string]string{"bss": "acct-e2e"}, "exp": exp.Unix()})
			in := enc.EncodeToString(head) + "." + enc.EncodeToString(body)
			sum := sha256.Sum256([]byte(in))
			sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": in + "." + enc.EncodeToString(sig), "expiration": exp.Unix()})
		case strings.HasPrefix(r.URL.Path, "/v2/groups/ag/members/"):
			if f.members[strings.TrimPrefix(r.URL.Path, "/v2/groups/ag/members/")] {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/v2/groups/ag":
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// The real sign-in wiring (realDeps' Verifier, group checker and Sessions) against a fake IAM, through the real
// server: sign in with an API key, read with the cookie, be refused a change without the CSRF token, and sign out.
func TestRealSignInWiringEndToEnd(t *testing.T) {
	iam := newFakeIAM(t)
	r := newRig(t, 0)
	r.cfg.IAMURL = iam.URL
	// The rig's one-letter IC_API_KEY would be redacted out of every answer, tokens included.
	r.deps.Moves.Getenv = func(k string) string {
		return map[string]string{"GOVC_URL": "vc.example", "GOVC_USERNAME": "u", "GOVC_PASSWORD": "pw-secret", "GOVC_THUMBPRINT": "AA", "IC_API_KEY": "server-key-not-in-any-token"}[k]
	}
	real := realDeps(r.cfg)
	r.deps.Access, r.deps.Sessions = real.Access, real.Sessions
	r.deps.Account = func(string) (string, error) { return "acct-e2e", nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := r.start(ctx)
	addr := r.addr(t, out)
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	do := func(method, path, body string, cookie *http.Cookie, csrf string) (*http.Response, string) {
		req, _ := http.NewRequest(method, "https://"+addr+"/api/v1"+path, strings.NewReader(body))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	if resp, _ := do("POST", "/session", `{"apiKey":"wrong"}`, nil, ""); resp.StatusCode != 401 {
		t.Fatalf("wrong key: %d", resp.StatusCode)
	}
	resp, body := do("POST", "/session", `{"apiKey":"`+e2eKey+`"}`, nil, "")
	if resp.StatusCode != 200 || strings.Contains(body, e2eKey) {
		t.Fatalf("sign-in: %d %s", resp.StatusCode, body)
	}
	var info api.SessionInfo
	_ = json.Unmarshal([]byte(body), &info)
	var cookie *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == api.SessionCookie {
			cookie = ck
		}
	}
	if cookie == nil || info.User != e2eUser || info.CSRF == "" {
		t.Fatalf("cookie %v info %+v", cookie, info)
	}
	if resp, _ := do("GET", "/moves", "", cookie, ""); resp.StatusCode != 200 {
		t.Fatalf("GET /moves with the cookie: %d", resp.StatusCode)
	}
	if resp, _ := do("POST", "/moves/x/cancel", "", cookie, ""); resp.StatusCode != 403 {
		t.Fatalf("a change without the CSRF token: %d", resp.StatusCode)
	}
	if resp, b := do("DELETE", "/session", "", cookie, info.CSRF); resp.StatusCode != 204 {
		t.Fatalf("sign-out: %d %s", resp.StatusCode, b)
	}
	if resp, _ := do("GET", "/moves", "", cookie, ""); resp.StatusCode != 401 {
		t.Fatalf("after sign-out: %d", resp.StatusCode)
	}
	cancel()
	within(t, out, 5*time.Second)
}

// B-8 gap 4: browser sessions are kept in the data directory, so a restart does not sign people out.
func TestBrowserSessionsAreKeptInTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	cfg := config{DataDir: dir, IAMURL: "https://iam.example"}
	d := realDeps(cfg)
	if d.Sessions(cfg, realAccess{Authorizer: &auth.Authorizer{}}) == nil {
		t.Fatal("no sessions")
	}
	if fi, err := os.Stat(filepath.Join(dir, "sessions.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the sessions key is not in the data directory with mode 0600: %v", err)
	}
}
