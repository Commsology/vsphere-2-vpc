// Copied from veeam-vpc-restore@14e0e58 internal/api/session_test.go; changed: the cookie is v2v_session; the CSRF test cancels a move and checks that the runner was not called; the help routes need no sign-in; tests that the key is never logged cover the one-character echo of a bad body.

package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const goodKey = "sekret-api-key-DO-NOT-LEAK-77aa"

// fakeSessions stands in for auth.Sessions: one good key, and sessions it can end on demand.
type fakeSessions struct {
	mu       sync.Mutex
	signIns  int
	sessions map[string]auth.Session
	ended    map[string]error
	denyWith error // when set, SignIn refuses with it
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{sessions: map[string]auth.Session{}, ended: map[string]error{}}
}

func (f *fakeSessions) SignIn(_ context.Context, key string) (auth.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signIns++
	if f.denyWith != nil {
		return auth.Session{}, f.denyWith
	}
	if key != goodKey {
		return auth.Session{}, &auth.Error{Status: 401, Message: "IBM Cloud did not accept that API key", Next: "check the key", Code: "api-key-rejected", Help: help.Link("api-key-rejected")}
	}
	s := auth.Session{Cookie: fmt.Sprintf("cookie-%d", f.signIns), CSRF: fmt.Sprintf("csrf-%d", f.signIns),
		Identity: auth.Identity{IAMID: "IBMid-1", Email: "neil@example.com"}, Expires: time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC)}
	f.sessions[s.Cookie] = s
	return s, nil
}

func (f *fakeSessions) Lookup(_ context.Context, cookie string) (auth.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ended[cookie]; err != nil {
		return auth.Session{}, err
	}
	s, ok := f.sessions[cookie]
	if !ok {
		return auth.Session{}, &auth.Error{Status: 401, Message: "you are not signed in", Next: "sign in", Code: "not-signed-in"}
	}
	return s, nil
}

func (f *fakeSessions) SignOut(cookie string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, cookie)
}

// cancelCounter is the runner with a Cancel that only counts the calls: a cancel that got past the sign-in checks is
// seen, and no move is touched.
type cancelCounter struct {
	Runner
	mu     sync.Mutex
	cancel []string
}

func (c *cancelCounter) Cancel(_ context.Context, id string) (store.Record, error) {
	c.mu.Lock()
	c.cancel = append(c.cancel, id)
	c.mu.Unlock()
	return store.Record{ID: id}, nil
}

func (c *cancelCounter) cancels() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.cancel)
}

type sessionRig struct {
	*env
	h  http.Handler
	fs *fakeSessions
	rn *cancelCounter
}

func newSessionRig(t *testing.T) *sessionRig {
	t.Helper()
	e := newEnv(t, 0)
	r := &sessionRig{env: e, fs: newFakeSessions(), rn: &cancelCounter{Runner: e.run}}
	d := e.deps
	d.Sessions, d.Runner = r.fs, r.rn
	r.h = New(d)
	return r
}

func signIn(h http.Handler, key string) *httptest.ResponseRecorder {
	return call(h, "POST", "/session", fmt.Sprintf(`{"apiKey":%q}`, key), "")
}

func cookieOf(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if c.Name == SessionCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in %v", SessionCookie, rec.Header())
	return nil
}

type sessionBody struct {
	User    string `json:"user"`
	Email   string `json:"email"`
	CSRF    string `json:"csrf"`
	Expires string `json:"expires"`
}

// withCookie makes a call that carries only the session cookie and, when csrf is not empty, the CSRF header.
func withCookie(h http.Handler, method, path string, c *http.Cookie, csrf string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, Prefix+path, strings.NewReader(""))
	req.AddCookie(c)
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSignInSetsASecureHTTPOnlyCookie(t *testing.T) {
	r := newSessionRig(t)
	rec := signIn(r.h, goodKey)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	b := decode[sessionBody](t, rec)
	if b.User != "IBMid-1" || b.Email != "neil@example.com" || b.CSRF != "csrf-1" || b.Expires == "" {
		t.Fatalf("body %+v", b)
	}
	c := cookieOf(t, rec)
	if c.Value != "cookie-1" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 8*3600 || c.Path != "/api/v1" {
		t.Fatalf("cookie %+v", c)
	}
	if strings.Contains(rec.Body.String(), "cookie-1") {
		t.Fatal("the cookie value must not be in the body, where script could read it")
	}
	if auth.SessionLifetime != 8*time.Hour {
		t.Fatalf("lifetime %v", auth.SessionLifetime)
	}
}

func TestSignInRefusalsSetNoCookie(t *testing.T) {
	r := newSessionRig(t)
	rec := signIn(r.h, "wrong")
	if rec.Code != 401 || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	wantErrorCode(t, decodeError(t, rec), "api-key-rejected")
	r.fs.denyWith = &auth.Error{Status: 403, Message: "you are not in the IBM Cloud access group ag-1", Next: "ask an administrator", Code: "not-in-access-group"}
	rec = signIn(r.h, goodKey)
	if rec.Code != 403 || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCookieSessionReadsMoves(t *testing.T) {
	r := newSessionRig(t)
	r.runningRecord(t, "c1", false)
	c := cookieOf(t, signIn(r.h, goodKey))
	if rec := withCookie(r.h, "GET", "/moves", c, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "c1") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := withCookie(r.h, "GET", "/moves/c1", c, ""); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestNoCookieAndNoTokenIsRefused(t *testing.T) {
	r := newSessionRig(t)
	if rec := call(r.h, "GET", "/moves", "", ""); rec.Code != 401 {
		t.Fatalf("%d", rec.Code)
	}
	if rec := withCookie(r.h, "GET", "/moves", &http.Cookie{Name: SessionCookie, Value: "forged"}, ""); rec.Code != 401 {
		t.Fatalf("an unknown cookie must be refused, got %d", rec.Code)
	}
}

func TestCookieCallThatChangesSomethingNeedsTheCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	r.runningRecord(t, "c1", false)
	c := cookieOf(t, signIn(r.h, goodKey))

	rec := withCookie(r.h, "POST", "/moves/c1/cancel", c, "")
	if rec.Code != 403 {
		t.Fatalf("no CSRF header: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "csrf-token-missing")
	rec = withCookie(r.h, "POST", "/moves/c1/cancel", c, "csrf-9")
	if rec.Code != 403 {
		t.Fatalf("wrong CSRF header: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "csrf-token-missing")
	if n := r.rn.cancels(); n != 0 {
		t.Fatalf("the runner was asked to cancel %d times by calls with no valid CSRF token", n)
	}

	// The same call with the right token goes through to the runner.
	withCookie(r.h, "POST", "/moves/c1/cancel", c, "csrf-1")
	if n := r.rn.cancels(); n != 1 {
		t.Fatalf("with the right token the runner was asked %d times, want 1", n)
	}
}

func TestEveryChangingMethodNeedsTheCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	for _, rt := range (&Server{}).routes() {
		if rt.public || safeMethod(rt.method) {
			continue
		}
		rec := withCookie(r.h, rt.method, concretePath(rt.path), c, "")
		if rec.Code != 403 {
			t.Errorf("%s %s with a cookie and no CSRF token: %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
	if n := r.rn.cancels(); n != 0 {
		t.Fatalf("runner asked to cancel %d times", n)
	}
}

func TestBearerCallNeedsNoCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	r.runningRecord(t, "c1", false)
	rec := post(r.h, "/moves/c1/cancel", "")
	if rec.Code == 403 || r.rn.cancels() != 1 {
		t.Fatalf("%d %s, cancels %d", rec.Code, rec.Body, r.rn.cancels())
	}
	if rec := get(r.h, "/moves"); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestABearerHeaderWinsOverACookie(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	req := httptest.NewRequest("GET", Prefix+"/moves", nil)
	req.AddCookie(c)
	req.Header.Set("Authorization", "Bearer outsider")
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("the bearer check decides when a bearer header is sent: %d", rec.Code)
	}
}

func TestEndedSessionIs401WithThePlainReason(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	r.fs.ended[c.Value] = &auth.Error{Status: 401, Message: "Your sign-in has expired; sign in again.", Next: "sign in again", Code: "sign-in-expired", Help: help.Link("sign-in-expired")}
	rec := withCookie(r.h, "GET", "/moves", c, "")
	if rec.Code != 401 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "sign-in-expired")
}

func TestWhoAmIWithACookieReturnsTheCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	b := decode[sessionBody](t, withCookie(r.h, "GET", "/session", c, ""))
	if b.CSRF != "csrf-1" || b.User != "IBMid-1" || b.Expires == "" {
		t.Fatalf("%+v", b)
	}
}

func TestWhoAmIWithABearerTokenHasNoCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	b := decode[sessionBody](t, get(r.h, "/session"))
	if b.User != "IBMid-1" || b.CSRF != "" {
		t.Fatalf("%+v", b)
	}
}

func TestSignOutEndsTheSessionAndClearsTheCookie(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	if rec := withCookie(r.h, "DELETE", "/session", c, ""); rec.Code != 403 {
		t.Fatalf("sign-out without the CSRF token: %d", rec.Code)
	}
	rec := withCookie(r.h, "DELETE", "/session", c, "csrf-1")
	if rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if cleared := cookieOf(t, rec); cleared.MaxAge >= 0 || cleared.Value != "" || !cleared.HttpOnly || !cleared.Secure {
		t.Fatalf("cookie not cleared: %+v", cleared)
	}
	if rec := withCookie(r.h, "GET", "/moves", c, ""); rec.Code != 401 {
		t.Fatalf("session still works after sign-out: %d", rec.Code)
	}
}

func TestSignInNotSetUpAnswers503(t *testing.T) {
	e := newEnv(t, 0) // no Sessions
	rec := signIn(e.h, goodKey)
	if rec.Code != 503 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "signin-not-set-up")
	// A cookie means nothing without Sessions: bearer tokens only.
	if rec := withCookie(e.h, "GET", "/moves", &http.Cookie{Name: SessionCookie, Value: "x"}, ""); rec.Code != 401 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestSignInBodyIsNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	r := newSessionRig(t)
	var seen []string
	note := func(rec *httptest.ResponseRecorder) { seen = append(seen, rec.Body.String(), fmt.Sprint(rec.Header())) }
	note(signIn(r.h, goodKey))
	note(signIn(r.h, goodKey+"x"))
	// Bodies that are not valid, with the key in them, must not echo the key.
	for _, body := range []string{
		fmt.Sprintf(`{"apikey":%q}`, goodKey),
		fmt.Sprintf(`{"apiKey":%q`, goodKey),
		fmt.Sprintf(`{"apiKey":%q,"extra":1}`, goodKey),
		fmt.Sprintf(`{"apiKey":[%q]}`, goodKey),
		goodKey,
	} {
		note(call(r.h, "POST", "/session", body, ""))
	}
	seen = append(seen, logs.String())
	if all := strings.Join(seen, "|"); strings.Contains(all, goodKey) || strings.Contains(all, goodKey[:20]) {
		t.Fatalf("the API key leaked: %s", all)
	}
}

func TestHelpNeedsNoSignIn(t *testing.T) {
	e := newEnv(t, 0)
	for _, path := range []string{"/help", "/help/plan-no-zone"} {
		if rec := call(e.h, "GET", path, "", ""); rec.Code != 200 {
			t.Errorf("GET %s with no login: %d, want 200", path, rec.Code)
		}
	}
	if rec := call(e.h, "GET", "/help/nope", "", ""); rec.Code != 404 {
		t.Errorf("an unknown code: %d, want 404", rec.Code)
	}
}

func TestSignOutWithAnEndedCookieStillClearsIt(t *testing.T) {
	r := newSessionRig(t)
	c := cookieOf(t, signIn(r.h, goodKey))
	r.fs.ended[c.Value] = &auth.Error{Status: 401, Message: "Your sign-in has expired; sign in again.", Next: "sign in again", Code: "sign-in-expired", Help: help.Link("sign-in-expired")}
	rec := withCookie(r.h, "DELETE", "/session", c, "csrf-1")
	if cleared := cookieOf(t, rec); cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("an expired session's cookie must still be cleared: %d %+v", rec.Code, cleared)
	}
	// An unknown cookie too.
	rec = withCookie(r.h, "DELETE", "/session", &http.Cookie{Name: SessionCookie, Value: "forged"}, "x")
	if cleared := cookieOf(t, rec); cleared.MaxAge >= 0 {
		t.Fatalf("%d %+v", rec.Code, cleared)
	}
}

// streamEnds opens the live stream of c1 with the cookie and reports whether the server closes it within d.
func streamEnds(t *testing.T, r *sessionRig, c *http.Cookie, change func(), d time.Duration) bool {
	t.Helper()
	srv := httptest.NewServer(r.h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+Prefix+"/moves/c1/events", nil)
	req.AddCookie(c)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("stream: %v %v", resp, err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
		t.Fatal("the stream ended before the session did")
	case <-time.After(150 * time.Millisecond):
	}
	change()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestLiveStreamEndsWhenItsSessionExpiresOrIsSignedOutOrLosesTheGroup(t *testing.T) {
	old := streamRecheck
	streamRecheck = 50 * time.Millisecond
	t.Cleanup(func() { streamRecheck = old })
	for name, change := range map[string]func(r *sessionRig, c *http.Cookie){
		"expired": func(r *sessionRig, c *http.Cookie) {
			r.fs.mu.Lock()
			r.fs.ended[c.Value] = &auth.Error{Status: 401, Message: "Your sign-in has expired", Next: "sign in again", Code: "sign-in-expired"}
			r.fs.mu.Unlock()
		},
		"signed out": func(r *sessionRig, c *http.Cookie) { r.fs.SignOut(c.Value) },
		"left the group": func(r *sessionRig, c *http.Cookie) {
			r.fs.mu.Lock()
			r.fs.ended[c.Value] = &auth.Error{Status: 403, Message: "not in the group", Next: "ask", Code: "not-in-access-group"}
			r.fs.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSessionRig(t)
			r.runningRecord(t, "c1", false)
			c := cookieOf(t, signIn(r.h, goodKey))
			if !streamEnds(t, r, c, func() { change(r, c) }, 3*time.Second) {
				t.Fatal("the stream stayed open after its session ended")
			}
		})
	}
}

func TestLiveStreamOfABearerCallKeepsRunning(t *testing.T) {
	old := streamRecheck
	streamRecheck = 50 * time.Millisecond
	t.Cleanup(func() { streamRecheck = old })
	r := newSessionRig(t)
	r.runningRecord(t, "c1", false)
	srv := httptest.NewServer(r.h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+Prefix+"/moves/c1/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
		t.Fatal("a bearer stream must not be ended by the session check")
	case <-time.After(400 * time.Millisecond):
	}
}

func TestSignInIsLimitedPerClientAddress(t *testing.T) {
	r := newSessionRig(t)
	from := func(addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", Prefix+"/session", strings.NewReader(`{"apiKey":"wrong"}`))
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		r.h.ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < signInsPerMinute; i++ {
		if rec := from("192.0.2.7:1000"); rec.Code != 401 {
			t.Fatalf("attempt %d: %d", i+1, rec.Code)
		}
	}
	rec := from("192.0.2.7:2000") // same address, another port
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over the budget: %d %v", rec.Code, rec.Header())
	}
	wantErrorCode(t, decodeError(t, rec), "signin-rate-limited")
	if r.fs.signIns != signInsPerMinute {
		t.Fatalf("a limited attempt must not reach IAM: %d sign-ins", r.fs.signIns)
	}
	if rec := from("192.0.2.8:1000"); rec.Code != 401 {
		t.Fatalf("another address has its own budget: %d", rec.Code)
	}
}

func TestSignInBudgetRefillsAfterAMinute(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	l := &signInLimiter{now: func() time.Time { return at }, windows: map[string]signInWindow{}}
	for i := 0; i < signInsPerMinute; i++ {
		if !l.allow("a") {
			t.Fatalf("attempt %d refused", i+1)
		}
	}
	if l.allow("a") {
		t.Fatal("over budget allowed")
	}
	at = at.Add(61 * time.Second)
	if !l.allow("a") {
		t.Fatal("the budget must refill after a minute")
	}
	if len(l.windows) != 1 {
		t.Fatalf("old windows must be dropped: %d", len(l.windows))
	}
}
