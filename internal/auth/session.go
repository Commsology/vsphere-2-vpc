// Copied from veeam-vpc-restore@14e0e58 internal/auth/session.go; changed: v2vd and v2v in the texts; a session lasts SessionLifetime and is not cut short at the expiry of the IAM token, which v2vd uses once and drops.

package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SessionLifetime is how long a sign-in lasts.
const SessionLifetime = 8 * time.Hour

const grantAPIKey = "urn:ibm:params:oauth:grant-type:apikey"

// SessionConfig sets up Sessions.
type SessionConfig struct {
	// IAMURL is the IAM address, for example https://iam.cloud.ibm.com.
	IAMURL   string
	Verifier *Verifier
	Groups   *GroupChecker
	HTTP     *http.Client
	Now      func() time.Time
	// Dir is the records folder. When set, sessions are kept there, sealed, so a restart of v2vd keeps every sign-in;
	// empty keeps them in memory only.
	Dir string
	// Log reports a sessions file that could not be written; nil drops the report.
	Log func(string)
}

// Session is what a browser is given after it signs in. It never holds the API key.
type Session struct {
	// Cookie names the session and is sent as an HTTP-only cookie.
	Cookie string
	// CSRF must be sent in a header on every call that changes something.
	CSRF     string
	Identity Identity
	Expires  time.Time
}

// Sessions keeps signed-in users in memory and, with SessionConfig.Dir, in a sealed file there, so a restart of v2vd
// ends no session.
type Sessions struct {
	cfg SessionConfig
	mu  sync.Mutex
	// byCookie holds the sessions by the SHA-256 of their cookie (cookieHash). A session read from the file has no Cookie.
	byCookie map[string]Session
}

// NewSessions returns an empty Sessions.
func NewSessions(cfg SessionConfig) *Sessions {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.IAMURL = strings.TrimRight(cfg.IAMURL, "/")
	s := &Sessions{cfg: cfg, byCookie: map[string]Session{}}
	if cfg.Dir != "" {
		s.byCookie = loadSessions(cfg.Dir, cfg.Now())
	}
	return s
}

// save writes the sessions to the folder, when there is one. The caller holds mu. A failure keeps the sessions in
// memory and is reported: the cost is a sign-in after the next restart. After a removal (removed true) a failure
// deletes the file instead, so a session that was signed out or ran out can never come back with a restart.
func (s *Sessions) save(removed bool) {
	if s.cfg.Dir == "" {
		return
	}
	err := saveSessions(s.cfg.Dir, s.byCookie)
	if err == nil {
		return
	}
	line := "sessions could not be saved, so a restart of v2vd will sign people out: " + err.Error()
	if removed {
		if rmErr := os.Remove(filepath.Join(s.cfg.Dir, sessionsFile)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			line += "; the sessions file could not be deleted either, so a restart may restore a session that ended: " + rmErr.Error()
		} else {
			line += "; the sessions file was deleted, so a session that ended cannot come back"
		}
	}
	if s.cfg.Log != nil {
		s.cfg.Log(line)
	}
}

type iamToken struct {
	Access string `json:"access_token"`
}

// exchange asks IAM for the user's token. The form carries the API key, so no error made here includes
// the request or the answer. No Authorization header is sent: IAM refuses the API-key grant when client
// credentials come with it (BXNIM0309E, checked 17 November 2026). The refresh token IAM returns is not
// kept, because IAM refuses it without client credentials (BXNIM0407E), so a session cannot be renewed.
func (s *Sessions) exchange(ctx context.Context, form url.Values) (iamToken, *Error) {
	unavailable := func(why string) *Error {
		return refuse(http.StatusServiceUnavailable, "signin-iam-unreachable",
			"try again in a minute; if it persists, check v2vd's network path to IAM", why)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.IAMURL+"/identity/token", strings.NewReader(form.Encode()))
	if err != nil {
		return iamToken{}, unavailable("the request could not be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return iamToken{}, unavailable("the connection failed")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusOK:
		var t iamToken
		if json.Unmarshal(body, &t) != nil || t.Access == "" {
			return iamToken{}, unavailable("the answer was not a token")
		}
		return t, nil
	case resp.StatusCode >= 500:
		return iamToken{}, unavailable("IAM answered HTTP " + http.StatusText(resp.StatusCode))
	}
	return iamToken{}, refuse(http.StatusUnauthorized, "api-key-rejected",
		"check that you pasted your own API key whole, and that it has not been deleted or locked")
}

func randomString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system random source failing is not recoverable
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// SignIn exchanges the user's API key once for the user's own IAM tokens, checks that the user belongs
// to v2vd's account and access group, and starts a session. The key is used for that one call and
// then dropped: it is not stored, logged or returned.
func (s *Sessions) SignIn(ctx context.Context, apiKey string) (Session, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return Session{}, refuse(http.StatusBadRequest, "api-key-missing", "paste your IBM Cloud API key")
	}
	tok, e := s.exchange(ctx, url.Values{"grant_type": {grantAPIKey}, "apikey": {apiKey}})
	if e != nil {
		return Session{}, e
	}
	id, err := s.cfg.Verifier.Verify(ctx, tok.Access)
	if err != nil {
		return Session{}, err
	}
	if err := s.cfg.Groups.Check(ctx, id); err != nil {
		return Session{}, err
	}
	now := s.cfg.Now()
	// The token is used once, here, and dropped, so its expiry says nothing about the session. The access group is
	// checked again on every call (cached for 5 minutes), which is what ends a session for a user who has lost access.
	expires := now.Add(SessionLifetime)
	sess := Session{Cookie: randomString(), CSRF: randomString(), Identity: id, Expires: expires}
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, o := range s.byCookie {
		if !now.Before(o.Expires) {
			delete(s.byCookie, c)
		}
	}
	s.byCookie[cookieHash(sess.Cookie)] = sess
	s.save(false)
	return sess, nil
}

func (s *Sessions) forget(cookie string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := cookieHash(cookie)
	if _, ok := s.byCookie[h]; !ok {
		return
	}
	delete(s.byCookie, h)
	s.save(true)
}

// SignOut ends a session. An unknown cookie is ignored.
func (s *Sessions) SignOut(cookie string) { s.forget(cookie) }

// Count is the number of sessions held.
func (s *Sessions) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byCookie)
}

// Lookup returns the session a cookie names, after checking that it has not run out (8 hours) and that the user is still in the access group.
func (s *Sessions) Lookup(ctx context.Context, cookie string) (Session, error) {
	s.mu.Lock()
	sess, ok := s.byCookie[cookieHash(cookie)]
	s.mu.Unlock()
	sess.Cookie = cookie
	if !ok {
		return Session{}, refuse(http.StatusUnauthorized, "not-signed-in", "sign in with your IBM Cloud API key")
	}
	if !s.cfg.Now().Before(sess.Expires) {
		s.forget(cookie)
		return Session{}, refuse(http.StatusUnauthorized, "sign-in-expired", "sign in again")
	}
	if err := s.cfg.Groups.Check(ctx, sess.Identity); err != nil {
		return Session{}, err
	}
	return sess, nil
}
