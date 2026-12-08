// Copied from veeam-vpc-restore@14e0e58 internal/auth/group_test.go; changed: import path, messages say v2vd, V2V_ACCESS_GROUP_ID.

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeGroups struct {
	*httptest.Server
	mu      sync.Mutex
	members map[string]bool
	status  int // when non-zero, every answer
	calls   int
	auth    string
	noGroup bool // the group itself does not exist
}

func newFakeGroups(t *testing.T, members ...string) *fakeGroups {
	f := &fakeGroups{members: map[string]bool{}}
	for _, m := range members {
		f.members[m] = true
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls++
		f.auth = r.Header.Get("Authorization")
		if f.status != 0 {
			w.WriteHeader(f.status)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v2/groups/ag-1" {
			if f.noGroup {
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		if r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		prefix := "/v2/groups/ag-1/members/"
		if len(r.URL.Path) <= len(prefix) || r.URL.Path[:len(prefix)] != prefix {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.members[r.URL.Path[len(prefix):]] {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.Close)
	return f
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

func newChecker(f *fakeGroups, c *clock) *GroupChecker {
	return NewGroupChecker(GroupConfig{BaseURL: f.URL, GroupID: "ag-1", Now: c.now,
		Token: func(context.Context) (string, error) { return "server-token", nil }})
}

func TestMemberIsAllowed(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	g := newChecker(f, &clock{t: now})
	if err := g.Check(context.Background(), Identity{IAMID: "IBMid-1"}); err != nil {
		t.Fatal(err)
	}
	if f.auth != "Bearer server-token" {
		t.Fatalf("v2vd must ask with its own token, sent %q", f.auth)
	}
}

func TestNonMemberIs403AndNamesTheGroup(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	g := newChecker(f, &clock{t: now})
	err := g.Check(context.Background(), Identity{IAMID: "IBMid-2"})
	wantRefusal(t, err, 403, "ag-1")
}

func TestAnswerIsCachedForFiveMinutes(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	c := &clock{t: now}
	g := newChecker(f, c)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := g.Check(ctx, Identity{IAMID: "IBMid-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if f.calls != 1 {
		t.Fatalf("%d calls within the cache time", f.calls)
	}
	c.add(4*time.Minute + 59*time.Second)
	g.Check(ctx, Identity{IAMID: "IBMid-1"})
	if f.calls != 1 {
		t.Fatalf("%d calls before five minutes", f.calls)
	}
	c.add(2 * time.Second)
	g.Check(ctx, Identity{IAMID: "IBMid-1"})
	if f.calls != 2 {
		t.Fatalf("%d calls after five minutes", f.calls)
	}
}

func TestRemovedMemberIsRefusedAfterCacheExpires(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	c := &clock{t: now}
	g := newChecker(f, c)
	ctx := context.Background()
	if err := g.Check(ctx, Identity{IAMID: "IBMid-1"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.members, "IBMid-1")
	f.mu.Unlock()
	c.add(6 * time.Minute)
	wantRefusal(t, g.Check(ctx, Identity{IAMID: "IBMid-1"}), 403, "ag-1")
}

func TestAPIErrorFailsClosedAndIsNotCached(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	f.status = http.StatusInternalServerError
	g := newChecker(f, &clock{t: now})
	ctx := context.Background()
	wantRefusal(t, g.Check(ctx, Identity{IAMID: "IBMid-1"}), 503, "access group")
	f.mu.Lock()
	f.status = 0
	f.mu.Unlock()
	if err := g.Check(ctx, Identity{IAMID: "IBMid-1"}); err != nil {
		t.Fatalf("a failed check must not be remembered: %v", err)
	}
}

func TestTokenFailureFailsClosed(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	g := NewGroupChecker(GroupConfig{BaseURL: f.URL, GroupID: "ag-1", Now: (&clock{t: now}).now,
		Token: func(context.Context) (string, error) { return "", context.DeadlineExceeded }})
	wantRefusal(t, g.Check(context.Background(), Identity{IAMID: "IBMid-1"}), 503, "access group")
}

func TestAuthorizerChecksTokenThenGroup(t *testing.T) {
	v, k, _ := setupVerifier(t)
	f := newFakeGroups(t, "IBMid-1")
	a := &Authorizer{Verifier: v, Groups: newChecker(f, &clock{t: now})}
	tok := sign(t, k, "k1", "RS256", good())
	id, err := a.Authorize(context.Background(), "Bearer "+tok)
	if err != nil || id.IAMID != "IBMid-1" {
		t.Fatalf("%+v %v", id, err)
	}
	_, err = a.Authorize(context.Background(), "")
	wantRefusal(t, err, 401, "Authorization")
	_, err = a.Authorize(context.Background(), "Basic abc")
	wantRefusal(t, err, 401, "Bearer")
	c := good()
	c["iam_id"] = "IBMid-9"
	_, err = a.Authorize(context.Background(), "Bearer "+sign(t, k, "k1", "RS256", c))
	wantRefusal(t, err, 403, "ag-1")
}

func TestCheckExistsAcceptsAnExistingGroup(t *testing.T) {
	f := newFakeGroups(t)
	if err := newChecker(f, &clock{t: now}).CheckExists(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.auth != "Bearer server-token" {
		t.Fatalf("sent %q", f.auth)
	}
}

func TestCheckExistsRefusesAMissingGroupInPlainWords(t *testing.T) {
	f := newFakeGroups(t)
	f.noGroup = true
	err := newChecker(f, &clock{t: now}).CheckExists(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ag-1") || !strings.Contains(err.Error(), "V2V_ACCESS_GROUP_ID") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckExistsReportsAnAPIErrorAsNotChecked(t *testing.T) {
	f := newFakeGroups(t)
	f.status = http.StatusInternalServerError
	err := newChecker(f, &clock{t: now}).CheckExists(context.Background())
	if err == nil || !strings.Contains(err.Error(), "could not check") {
		t.Fatalf("err = %v", err)
	}
}
