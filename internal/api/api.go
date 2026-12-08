// Copied from veeam-vpc-restore@14e0e58 internal/api/api.go; changed: the module path; browser sign-in with a cookie session and a CSRF token (session.go) in place of the helper's, no web interface or guide; routes for plans, moves, the help table, the VBR listings (backups.go), the vSphere VM, VPC and settings lists (lists.go, settings.go); Deps hold the move actions and the runner; every error text passes the secret filter.

// Package api serves v2vd's REST API under /api/v1.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/auth"
	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
)

// Prefix is the path every call lives under.
const Prefix = "/api/v1"

// Authorizer checks the Authorization header of a call and says who is calling.
// Its refusals are *auth.Error.
type Authorizer interface {
	Authorize(ctx context.Context, header string) (auth.Identity, error)
}

// Sessions keeps browser sign-ins. SignIn takes the user's own API key, uses it once and keeps nothing of it. Its
// refusals are *auth.Error.
type Sessions interface {
	SignIn(ctx context.Context, apiKey string) (auth.Session, error)
	Lookup(ctx context.Context, cookie string) (auth.Session, error)
	SignOut(cookie string)
}

// Runner is what the API needs from the move runner.
type Runner interface {
	Start(mode string, p plan.Plan, startedBy string) (store.Record, error)
	StartWith(mode string, p plan.Plan, startedBy string, o runner.StartOptions) (store.Record, error)
	Resume(id string) (store.Record, error)
	Cancel(ctx context.Context, id string) (store.Record, error)
	Running(id string) bool
	Attention(id string) (help.Message, bool)
	Subscribe(id string) ([]string, <-chan runner.Event, func())
	StartBatch(checked []batch.Checked, startedBy string) (string, error)
	SwitchoverBatch(id string) error
	CancelBatch(ctx context.Context, id string) error
	Batch(id string) (runner.View, error)
	Batches() ([]runner.View, error)
}

// Deps are the outside systems the handlers use. Each is an interface or a struct of functions, so tests use fakes.
// The store is Moves.Store.
type Deps struct {
	Auth   Authorizer
	Moves  moves.Deps
	Runner Runner
	// VPC returns the read-only VPC calls for a region, for the lists the web interface shows.
	VPC func(region string) (VPCLister, error)
	// Settings are what GET /settings answers; v2vd builds them field by field, so none holds a secret.
	Settings Settings
	// Sessions serves the web interface's sign-in. Nil means only bearer tokens work.
	Sessions Sessions
	// UI is the built web interface (index.html and its assets). Nil serves no page.
	UI fs.FS
	// Sources holds the sources in force: GET /sources lists them and every answer's secret filter hides their logins.
	// Nil answers an empty list.
	Sources *sources.Holder
	// SourceCheck keeps each source's reachability for GET /sources. Nil shows no reachability.
	SourceCheck *sources.Checker
	// AgentFiles holds the per-move agent files that GET /moves/{id}/agent offers for the customer-run install. Nil offers none.
	AgentFiles AgentFiles
}

// Server is the API.
type Server struct {
	d       Deps
	mux     *http.ServeMux
	secrets []string
	limiter *signInLimiter
}

type route struct {
	method, path string
	public       bool
	handle       http.HandlerFunc
}

// errorBody is the shape of every error: plain words and a suggested next step.
type errorBody struct {
	Error string `json:"error"`
	Next  string `json:"next"`
	// Code is the stable code of the message and Help the path of its entry in the errors reference.
	Code string `json:"code,omitempty"`
	Help string `json:"help,omitempty"`
	// Refusals lists every reason a plan was refused, each with its code and help path, when the error is a refused plan.
	Refusals []help.Message `json:"refusals,omitempty"`
}

// writeJSON is the one way a JSON answer leaves the API: the answer passes the secret filter, so no route can skip it.
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	if err := json.NewEncoder(&b).Encode(v); err != nil {
		http.Error(w, "the answer could not be made", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(s.redact(redactPlans(b.String()))))
}

// redactPlans is the JSON with every OVA address cleared of its secret parts. A pre-signed address carries its signature
// in the query, so no answer may show it: every plan, record, move view, batch and event the API sends passes through
// here, whatever route it takes. The address is decoded and cleared by ova.SafeURL, the one function that names an
// OVA address for display, so no spelling of the address (escapes, a user name, a fragment) gets past a pattern.
func redactPlans(text string) string {
	if !strings.Contains(text, `"ova"`) {
		return text
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return text
	}
	if !clearOVAURLs(v) {
		return text
	}
	var b bytes.Buffer
	if err := json.NewEncoder(&b).Encode(v); err != nil {
		return text
	}
	if !strings.HasSuffix(text, "\n") {
		return strings.TrimSuffix(b.String(), "\n")
	}
	return b.String()
}

// clearOVAURLs replaces the url of every "ova" object in the decoded JSON and says whether it changed anything.
func clearOVAURLs(v any) bool {
	changed := false
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if o, ok := e.(map[string]any); ok && k == "ova" {
				if u, ok := o["url"].(string); ok {
					o["url"] = ova.SafeURL(u)
					changed = true
				}
			}
			if clearOVAURLs(e) {
				changed = true
			}
		}
	case []any:
		for _, e := range t {
			if clearOVAURLs(e) {
				changed = true
			}
		}
	}
	return changed
}

// redact removes every source secret and the IBM Cloud API key from text, in the forms they take in a URL or a quoted
// error. An error text from a source or IBM Cloud can quote any of them; no answer may carry one. The secrets of the
// sources in force are read at each call, so a login a reload brings in is hidden at once.
func (s *Server) redact(text string) string {
	secrets := append(s.secrets[:len(s.secrets):len(s.secrets)], moves.SetSecretValues(s.d.Sources.Current())...)
	if len(secrets) == 0 {
		return text
	}
	var b strings.Builder
	_, _ = moves.NewRedactWriter(&b, secrets...).Write([]byte(text))
	return b.String()
}

// writeError answers with the message of a code from the help table, its values filled in, and a suggested next step.
func (s *Server) writeError(w http.ResponseWriter, status int, code, next string, args ...any) {
	s.writeText(w, status, code, help.Text(code, args...), next)
}

// writeText answers with a message that has already been made, such as an error with its own text.
func (s *Server) writeText(w http.ResponseWriter, status int, code, text, next string) {
	s.writeJSON(w, status, errorBody{Error: s.redact(text), Next: next, Code: code, Help: help.Link(code)})
}

// writeRefused answers a plan that would be refused: the text joins every reason, the code is the first one's, and
// Refusals lists each one.
func (s *Server) writeRefused(w http.ResponseWriter, refusals help.Refusals) {
	clean := make(help.Refusals, len(refusals))
	for i, m := range refusals {
		m.Message = s.redact(m.Message)
		clean[i] = m
	}
	s.writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: "the plan would be refused: " + clean.Error(),
		Next: "fix every reason listed and try again: POST " + Prefix + "/plans/check shows what is wrong with a plan without starting a move, and POST " + Prefix + "/plans proposes a new one",
		Code: clean.HelpCode(), Help: help.Link(clean.HelpCode()), Refusals: clean})
}

// writeCoded answers with the text and code of an error that has one.
func (s *Server) writeCoded(w http.ResponseWriter, status int, err error, next string) {
	s.writeText(w, status, help.CodeOf(err), err.Error(), next)
}

// New returns the API as an http.Handler.
func New(d Deps) http.Handler {
	s := &Server{d: d, mux: http.NewServeMux(), secrets: moves.SecretValues(d.Moves.Getenv),
		limiter: &signInLimiter{now: time.Now, windows: map[string]signInWindow{}}}
	for _, rt := range s.routes() {
		h := rt.handle
		if !rt.public {
			h = s.requireLogin(h)
		}
		s.mux.HandleFunc(rt.method+" "+Prefix+rt.path, h)
	}
	s.mux.HandleFunc(docsPrefix, s.docs)
	s.mux.HandleFunc(docsPrefix+"/", s.docs)
	s.mux.HandleFunc("/", s.fallback)
	return s.mux
}

func (s *Server) routes() []route {
	return []route{
		{method: "GET", path: "/healthz", public: true, handle: s.healthz},
		{method: "GET", path: "/openapi.yaml", handle: s.openAPI},
		{method: "GET", path: "/help", public: true, handle: s.helpList},
		{method: "GET", path: "/help/{code}", public: true, handle: s.helpOne},
		{method: "GET", path: "/hooks", handle: s.listHooks},
		{method: "GET", path: "/mappings", handle: s.listMappings},
		{method: "GET", path: "/mappings/{name}", handle: s.getMapping},
		{method: "PUT", path: "/mappings/{name}", handle: s.putMapping},
		{method: "DELETE", path: "/mappings/{name}", handle: s.deleteMapping},
		{method: "GET", path: "/vbr/vms", handle: s.vbrVMs},
		{method: "GET", path: "/vbr/vms/{name}/restore-points", handle: s.vbrRestorePoints},
		{method: "POST", path: "/plans", handle: s.proposePlan},
		{method: "POST", path: "/plans/check", handle: s.checkPlan},
		{method: "GET", path: "/plans", handle: s.listPlans},
		{method: "GET", path: "/plans/{id}", handle: s.getPlan},
		{method: "POST", path: "/moves", handle: s.startMove},
		{method: "GET", path: "/moves", handle: s.listMoves},
		{method: "GET", path: "/moves/export", handle: s.exportMoves},
		{method: "GET", path: "/moves/{id}", handle: s.getMove},
		{method: "POST", path: "/moves/{id}/switchover", handle: s.switchoverMove},
		{method: "POST", path: "/moves/{id}/cancel", handle: s.cancelMove},
		{method: "POST", path: "/moves/{id}/resume", handle: s.resumeMove},
		{method: "POST", path: "/moves/{id}/release", handle: s.releaseMove},
		{method: "POST", path: "/moves/{id}/keep", handle: s.keepMove},
		{method: "POST", path: "/moves/{id}/publish-withdrawn", handle: s.closePublish},
		{method: "GET", path: "/moves/{id}/log", handle: s.moveLog},
		{method: "GET", path: "/moves/{id}/events", handle: s.moveEvents},
		{method: "GET", path: "/moves/{id}/agent", handle: s.agentFile},
		{method: "GET", path: "/moves/{id}/console", handle: s.moveConsole},
		{method: "POST", path: "/moves/{id}/console/wake", handle: s.wakeConsole},
		{method: "POST", path: "/batches/check", handle: s.checkBatchCall},
		{method: "POST", path: "/batches", handle: s.startBatch},
		{method: "GET", path: "/batches", handle: s.listBatches},
		{method: "GET", path: "/batches/{id}", handle: s.getBatch},
		{method: "POST", path: "/batches/{id}/switchover", handle: s.switchoverBatch},
		{method: "POST", path: "/batches/{id}/cancel", handle: s.cancelBatch},
		{method: "GET", path: "/vsphere/vms", handle: s.vsphereVMs},
		{method: "GET", path: "/hyperv/vms", handle: s.hypervVMs},
		{method: "GET", path: "/ocpv/vms", handle: s.ocpvVMs},
		{method: "GET", path: "/classic/virtual-servers", handle: s.classicServer(classic.VirtualServer)},
		{method: "GET", path: "/classic/bare-metal-servers", handle: s.classicServer(classic.BareMetal)},
		{method: "GET", path: "/vpc/zones", handle: s.vpcZones},
		{method: "GET", path: "/vpc/subnets", handle: s.vpcSubnets},
		{method: "GET", path: "/vpc/security-groups", handle: s.vpcSecurityGroups},
		{method: "GET", path: "/vpc/profiles", handle: s.vpcProfiles},
		{method: "GET", path: "/vpc/bare-metal-profiles", handle: s.vpcBareMetalProfiles},
		{method: "GET", path: "/vpc/keys", handle: s.vpcKeys},
		{method: "GET", path: "/vpc/images", handle: s.vpcImages},
		{method: "GET", path: "/settings", handle: s.settings},
		{method: "GET", path: "/sources", handle: s.listSources},
		{method: "POST", path: "/session", public: true, handle: s.signIn},
		{method: "GET", path: "/session", handle: s.whoAmI},
		{method: "DELETE", path: "/session", handle: s.signOut},
	}
}

type (
	identityKey struct{}
	sessionKey  struct{}
)

// caller returns who made the call. Only handlers behind requireLogin may use it.
func caller(r *http.Request) auth.Identity {
	id, _ := r.Context().Value(identityKey{}).(auth.Identity)
	return id
}

// requireLogin lets a call through when it carries a valid IAM bearer token from a member of the access group, or,
// with no Authorization header, the cookie of a browser session. A call that changes something (any method but GET,
// HEAD and OPTIONS) with only the cookie must also send the session's CSRF token in X-CSRF-Token: a page of another
// site can make the browser send the cookie but cannot read the token. A bearer token is not sent by the browser on
// its own, so a call with one needs no CSRF token.
func (s *Server) requireLogin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && s.d.Sessions != nil {
			if c, err := r.Cookie(SessionCookie); err == nil {
				sess, err := s.d.Sessions.Lookup(r.Context(), c.Value)
				if err != nil {
					if r.Method == http.MethodDelete && r.URL.Path == Prefix+"/session" {
						clearSessionCookie(w) // a dead cookie is cleared by signing out, so the page stops sending it
					}
					s.refused(w, err)
					return
				}
				if !safeMethod(r.Method) && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.CSRF)) != 1 {
					s.writeError(w, http.StatusForbidden, "csrf-token-missing", "reload the page and try again")
					return
				}
				ctx := context.WithValue(r.Context(), identityKey{}, sess.Identity)
				next(w, r.WithContext(context.WithValue(ctx, sessionKey{}, sess)))
				return
			}
		}
		if s.d.Auth == nil {
			s.writeError(w, http.StatusServiceUnavailable, "login-check-missing", "tell v2vd's administrator")
			return
		}
		id, err := s.d.Auth.Authorize(r.Context(), r.Header.Get("Authorization"))
		if err != nil {
			s.refused(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, id)))
	}
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// refused answers with a login refusal in the error shape.
func (s *Server) refused(w http.ResponseWriter, err error) {
	var ae *auth.Error
	if errors.As(err, &ae) {
		s.writeJSON(w, ae.Status, errorBody{Error: s.redact(ae.Message), Next: ae.Next, Code: ae.Code, Help: ae.Help})
		return
	}
	s.writeError(w, http.StatusInternalServerError, "login-check-failed", "try again; if it persists, tell v2vd's administrator", err.Error())
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
}

// fallback answers a path or method no route serves, in the error shape.
func (s *Server) fallback(w http.ResponseWriter, r *http.Request) {
	if s.servePage(w, r) {
		return
	}
	var allowed []string
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != "/" {
			allowed = append(allowed, m)
		}
	}
	if len(allowed) > 0 {
		sort.Strings(allowed)
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		s.writeError(w, http.StatusMethodNotAllowed, "method-not-allowed", "use one of: "+strings.Join(allowed, ", "), r.URL.Path)
		return
	}
	s.writeError(w, http.StatusNotFound, "no-such-call", "see "+Prefix+"/openapi.yaml for the calls that exist", r.URL.Path)
}

func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}
