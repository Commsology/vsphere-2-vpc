// Copied from veeam-vpc-restore@14e0e58 internal/auth/group.go; changed: import path, messages and comments say v2vd and V2V_ACCESS_GROUP_ID, not v2vd and VVR_ACCESS_GROUP_ID.

package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// DefaultGroupsURL is the IAM Access Groups API.
const DefaultGroupsURL = "https://iam.cloud.ibm.com"

const groupCacheTime = 5 * time.Minute

// GroupConfig sets up a GroupChecker.
type GroupConfig struct {
	// BaseURL is the IAM Access Groups API; DefaultGroupsURL when empty.
	BaseURL string
	GroupID string
	// Token returns v2vd's own IAM access token, used to ask the API.
	Token func(ctx context.Context) (string, error)
	HTTP  *http.Client
	Now   func() time.Time
}

type cached struct {
	member  bool
	expires time.Time
}

// GroupChecker says whether a caller is in the access group that may use v2vd.
type GroupChecker struct {
	cfg   GroupConfig
	mu    sync.Mutex
	cache map[string]cached
}

// NewGroupChecker returns a GroupChecker.
func NewGroupChecker(cfg GroupConfig) *GroupChecker {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultGroupsURL
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &GroupChecker{cfg: cfg, cache: map[string]cached{}}
}

// Check returns nil for a member. Anything else is a refusal: 403 for a non-member, 503 when the
// membership could not be checked, so v2vd fails closed. Only answers from the API are cached.
func (g *GroupChecker) Check(ctx context.Context, id Identity) error {
	now := g.cfg.Now()
	g.mu.Lock()
	c, ok := g.cache[id.IAMID]
	g.mu.Unlock()
	if !ok || !now.Before(c.expires) {
		member, err := g.ask(ctx, id.IAMID)
		if err != nil {
			return err
		}
		c = cached{member: member, expires: now.Add(groupCacheTime)}
		g.mu.Lock()
		g.cache[id.IAMID] = c
		g.mu.Unlock()
	}
	if !c.member {
		return refuse(http.StatusForbidden, "not-in-access-group",
			"ask an account administrator to add you to that access group", g.cfg.GroupID)
	}
	return nil
}

func (g *GroupChecker) ask(ctx context.Context, iamID string) (bool, error) {
	failed := func(why string) error {
		return refuse(http.StatusServiceUnavailable, "access-group-check-failed",
			"try again in a minute; if it persists, check v2vd's API key and its path to IAM", why)
	}
	token, err := g.cfg.Token(ctx)
	if err != nil {
		return false, failed("v2vd could not get its own IAM token")
	}
	u := strings.TrimRight(g.cfg.BaseURL, "/") + "/v2/groups/" + url.PathEscape(g.cfg.GroupID) + "/members/" + url.PathEscape(iamID)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return false, failed(err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.cfg.HTTP.Do(req)
	if err != nil {
		return false, failed(err.Error())
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, failed(fmt.Sprintf("the Access Groups API answered HTTP %d", resp.StatusCode))
}

// CheckExists asks IAM whether the access group exists. v2vd calls it once at start: a missing group
// also makes every membership check answer "not a member", so a mistyped id would lock everyone out
// with a misleading message.
func (g *GroupChecker) CheckExists(ctx context.Context) error {
	token, err := g.cfg.Token(ctx)
	if err != nil {
		return help.Errorf("access-group-token-failed", g.cfg.GroupID, err)
	}
	u := strings.TrimRight(g.cfg.BaseURL, "/") + "/v2/groups/" + url.PathEscape(g.cfg.GroupID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.cfg.HTTP.Do(req)
	if err != nil {
		return help.Errorf("access-group-unreachable", g.cfg.GroupID, err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return help.Errorf("access-group-missing", g.cfg.GroupID)
	}
	return help.Errorf("access-group-check-http", g.cfg.GroupID, resp.StatusCode)
}

// Authorizer turns an Authorization header into a checked, permitted caller.
type Authorizer struct {
	Verifier *Verifier
	Groups   *GroupChecker
}

// Authorize checks the Bearer token, then the access group. Every refusal is an *Error.
func (a *Authorizer) Authorize(ctx context.Context, header string) (Identity, error) {
	if header == "" {
		return Identity{}, refuse(http.StatusUnauthorized, "auth-header-missing", signInAgain)
	}
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return Identity{}, refuse(http.StatusUnauthorized, "auth-header-malformed", signInAgain)
	}
	id, err := a.Verifier.Verify(ctx, strings.TrimSpace(token))
	if err != nil {
		return Identity{}, err
	}
	if err := a.Groups.Check(ctx, id); err != nil {
		return Identity{}, err
	}
	return id, nil
}
