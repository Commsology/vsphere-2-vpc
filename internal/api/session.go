// Copied from veeam-vpc-restore@14e0e58 internal/api/session.go; changed: the cookie is v2v_session; answers go through the secret filter; sign-in attempts are limited per client address; a body that cannot be read is refused with a fixed text, so no part of what was sent is echoed.

package api

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
)

// SessionCookie is the name of the cookie that names a browser session.
const SessionCookie = "v2v_session"

type signInRequest struct {
	APIKey string `json:"apiKey"`
}

// SessionInfo is who is signed in. CSRF is set only for a browser session.
type SessionInfo struct {
	User    string `json:"user"`
	Email   string `json:"email,omitempty"`
	CSRF    string `json:"csrf,omitempty"`
	Expires string `json:"expires,omitempty"`
}

func sessionInfo(sess auth.Session) SessionInfo {
	return SessionInfo{User: sess.Identity.IAMID, Email: sess.Identity.Email, CSRF: sess.CSRF, Expires: sess.Expires.UTC().Format(time.RFC3339)}
}

// signInsPerMinute is how many sign-in attempts one client address may make in a minute. Each attempt that gets past the
// limit makes v2vd call IAM, so an unlimited client could get v2vd's address throttled by IAM.
const signInsPerMinute = 10

type signInWindow struct {
	start time.Time
	count int
}

// signInLimiter counts attempts per client address in fixed one-minute windows.
type signInLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	windows map[string]signInWindow
}

// allow counts an attempt from addr and says whether it is within the budget.
func (l *signInLimiter) allow(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for a, w := range l.windows {
		if now.Sub(w.start) >= time.Minute {
			delete(l.windows, a)
		}
	}
	w := l.windows[addr]
	if w.count == 0 {
		w.start = now
	}
	w.count++
	l.windows[addr] = w
	return w.count <= signInsPerMinute
}

// signIn takes the user's own API key, once. The key is read into a local value and handed to the session store,
// which drops it after one exchange with IAM. It is never logged, stored or returned, so nothing here may print the
// request body or the error of reading it: the error of a JSON decoder can quote part of the text it could not read.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	if s.d.Sessions == nil {
		s.writeError(w, http.StatusServiceUnavailable, "signin-not-set-up", "use an IAM token with the API or the v2v command instead")
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.limiter.allow(host) {
		w.Header().Set("Retry-After", strconv.Itoa(60))
		s.writeError(w, http.StatusTooManyRequests, "signin-rate-limited", "wait a minute and try again")
		return
	}
	var req signInRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil {
		s.writeError(w, http.StatusBadRequest, "request-body-invalid", "send {\"apiKey\": \"<your IBM Cloud API key>\"} as described in "+Prefix+"/openapi.yaml",
			"the body is not a JSON object with an apiKey")
		return
	}
	sess, err := s.d.Sessions.SignIn(r.Context(), req.APIKey)
	if err != nil {
		s.refused(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: sess.Cookie, Path: Prefix, MaxAge: int(auth.SessionLifetime.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	s.writeJSON(w, http.StatusOK, sessionInfo(sess))
}

// whoAmI says who is signed in. A page that was reloaded uses it to get the session's CSRF token back.
func (s *Server) whoAmI(w http.ResponseWriter, r *http.Request) {
	if sess, ok := r.Context().Value(sessionKey{}).(auth.Session); ok {
		s.writeJSON(w, http.StatusOK, sessionInfo(sess))
		return
	}
	id := caller(r)
	s.writeJSON(w, http.StatusOK, SessionInfo{User: id.IAMID, Email: id.Email})
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil && s.d.Sessions != nil {
		s.d.Sessions.SignOut(c.Value)
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// clearSessionCookie tells the browser to drop the session cookie, which the page cannot do itself because it is HTTP-only.
func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: Prefix, MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

// streamRecheck is how often a live stream that a cookie session authorised checks that the session is still good.
var streamRecheck = 30 * time.Second

// sessionEnded says whether the cookie session behind r has ended: it expired, was signed out, or its user left the
// access group. A call with a bearer token has no session and never ends this way.
func (s *Server) sessionEnded(r *http.Request) bool {
	sess, ok := r.Context().Value(sessionKey{}).(auth.Session)
	if !ok || s.d.Sessions == nil {
		return false
	}
	_, err := s.d.Sessions.Lookup(r.Context(), sess.Cookie)
	return err != nil
}
