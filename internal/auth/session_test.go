// Copied from veeam-vpc-restore@14e0e58 internal/auth/session_test.go; changed: test names for the brief (TestSignInExchangesTheKeyOnceAndKeepsNothingOfIt, TestSignInRefusesNonMember, TestSessionExpiresAfterEightHours), v2vd for vvrd.

package auth

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const secretKey = "sekret-api-key-DO-NOT-LEAK-9f3a"

// fakeIAM answers the token endpoint: the API-key grant and the refresh-token grant.
type fakeIAM struct {
	*httptest.Server
	mu         sync.Mutex
	t          *testing.T
	priv       *rsa.PrivateKey
	clock      *clock
	keys       map[string]string // api key -> iam id
	account    string
	tokenLife  time.Duration
	refreshBad bool
	grants     []string
	basic      string
	issued     int
}

func newFakeIAM(t *testing.T, priv *rsa.PrivateKey, c *clock) *fakeIAM {
	f := &fakeIAM{t: t, priv: priv, clock: c, keys: map[string]string{secretKey: "IBMid-1"}, account: "acct-1", tokenLife: time.Hour}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeIAM) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/identity/token" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = r.ParseForm()
	f.basic = r.Header.Get("Authorization")
	if f.basic != "" { // real IAM refuses the API-key grant when any client credentials are sent
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"errorCode":"BXNIM0309E","errorMessage":"The provided client credentials are incorrect."}`)
		return
	}
	grant := r.PostForm.Get("grant_type")
	f.grants = append(f.grants, grant)
	var iamID string
	switch grant {
	case "urn:ibm:params:oauth:grant-type:apikey":
		id, ok := f.keys[r.PostForm.Get("apikey")]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"errorCode":"BXNIM0415E","errorMessage":"Provided API key could not be found."}`)
			return
		}
		iamID = id
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.issued++
	exp := f.clock.now().Add(f.tokenLife)
	tok := sign(f.t, f.priv, "k1", "RS256", claims{"iam_id": iamID, "email": "neil@example.com",
		"account": map[string]string{"bss": f.account}, "exp": exp.Unix()})
	json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "refresh_token": fmt.Sprintf("refresh-%d", f.issued),
		"token_type": "Bearer", "expires_in": int(f.tokenLife.Seconds()), "expiration": exp.Unix()})
}

func newSessions(t *testing.T, members ...string) (*Sessions, *fakeIAM, *fakeGroups, *clock) {
	t.Helper()
	c := &clock{t: now}
	priv := genKey(t)
	ks := newKeyServer(t, map[string]*rsa.PrivateKey{"k1": priv})
	iam := newFakeIAM(t, priv, c)
	groups := newFakeGroups(t, members...)
	s := NewSessions(SessionConfig{
		IAMURL:   iam.URL,
		Verifier: NewVerifier(VerifierConfig{KeysURL: ks.URL, AccountID: "acct-1", Now: c.now}),
		Groups:   newChecker(groups, c),
		Now:      c.now,
	})
	return s, iam, groups, c
}

func TestGoodKeyGivesASession(t *testing.T) {
	s, iam, _, _ := newSessions(t, "IBMid-1")
	sess, err := s.SignIn(context.Background(), secretKey)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Identity.IAMID != "IBMid-1" || sess.Identity.Email != "neil@example.com" || sess.Cookie == "" || sess.CSRF == "" || sess.Cookie == sess.CSRF {
		t.Fatalf("session %+v", sess)
	}
	if want := now.Add(8 * time.Hour); !sess.Expires.Equal(want) {
		t.Fatalf("a session lasts 8 hours, not as long as the user's 1-hour token, got %v, want %v", sess.Expires, want)
	}
	if len(iam.grants) != 1 || iam.grants[0] != "urn:ibm:params:oauth:grant-type:apikey" {
		t.Fatalf("the key must be exchanged exactly once with the API-key grant, got %v", iam.grants)
	}
	got, err := s.Lookup(context.Background(), sess.Cookie)
	if err != nil || got.Identity.IAMID != "IBMid-1" || got.CSRF != sess.CSRF {
		t.Fatalf("lookup %+v %v", got, err)
	}
}

func TestBadKeyIsRefusedWithPlainWords(t *testing.T) {
	s, _, _, _ := newSessions(t, "IBMid-1")
	_, err := s.SignIn(context.Background(), "not-a-key")
	wantRefusal(t, err, 401, "did not accept that API key")
}

func TestEmptyKeyIsRefused(t *testing.T) {
	s, iam, _, _ := newSessions(t, "IBMid-1")
	_, err := s.SignIn(context.Background(), "  ")
	wantRefusal(t, err, 400, "API key")
	if len(iam.grants) != 0 {
		t.Fatal("IAM must not be asked about an empty key")
	}
}

func TestSignInRefusesNonMember(t *testing.T) {
	s, _, _, _ := newSessions(t, "IBMid-2")
	_, err := s.SignIn(context.Background(), secretKey)
	wantRefusal(t, err, 403, "ag-1")
	if s.Count() != 0 {
		t.Fatal("a refused sign-in must leave no session")
	}
}

func TestKeyOfAnotherAccountIsRefused(t *testing.T) {
	s, iam, _, _ := newSessions(t, "IBMid-1")
	iam.account = "acct-other"
	_, err := s.SignIn(context.Background(), secretKey)
	wantRefusal(t, err, 403, "different IBM Cloud account")
}

func TestSignInExchangesTheKeyOnceAndKeepsNothingOfIt(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	s, iam, _, _ := newSessions(t, "IBMid-1")
	sess, err := s.SignIn(context.Background(), secretKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(iam.grants) != 1 {
		t.Fatalf("the key must be exchanged exactly once, got %v", iam.grants)
	}
	_, badErr := s.SignIn(context.Background(), secretKey+"x")
	_, noMember := (func() (Session, error) {
		s2, _, _, _ := newSessions(t, "IBMid-2")
		return s2.SignIn(context.Background(), secretKey)
	})()
	everything := logs.String() + fmt.Sprintf("%+v|%v|%v", sess, badErr, noMember) + s.dump()
	if strings.Contains(everything, secretKey) {
		t.Fatalf("the API key leaked: %s", everything)
	}
}

func TestSessionExpiresAfterEightHours(t *testing.T) {
	s, iam, _, c := newSessions(t, "IBMid-1")
	iam.tokenLife = 24 * time.Hour // so only the session lifetime can end it
	sess, _ := s.SignIn(context.Background(), secretKey)
	c.add(8*time.Hour - time.Second)
	if _, err := s.Lookup(context.Background(), sess.Cookie); err != nil {
		t.Fatalf("still valid just before 8 hours: %v", err)
	}
	c.add(2 * time.Second)
	_, err := s.Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "sign-in has expired")
	if s.Count() != 0 {
		t.Fatal("an ended session must be forgotten")
	}
}

func TestSignOutEndsTheSession(t *testing.T) {
	s, _, _, _ := newSessions(t, "IBMid-1")
	sess, _ := s.SignIn(context.Background(), secretKey)
	s.SignOut(sess.Cookie)
	_, err := s.Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "not signed in")
}

func TestUnknownCookieIsRefused(t *testing.T) {
	s, _, _, _ := newSessions(t, "IBMid-1")
	_, err := s.Lookup(context.Background(), "nope")
	wantRefusal(t, err, 401, "not signed in")
}

func TestSessionOutlastsTheUsersTokenAndEndsAtEightHours(t *testing.T) {
	s, iam, _, c := newSessions(t, "IBMid-1")
	sess, _ := s.SignIn(context.Background(), secretKey)
	c.add(time.Hour + time.Minute) // past the 1-hour token IAM gave, which v2vd never uses again
	if _, err := s.Lookup(context.Background(), sess.Cookie); err != nil {
		t.Fatalf("the session must outlast the user's token: %v", err)
	}
	c.add(7 * time.Hour)
	_, err := s.Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "Your sign-in has expired; sign in again. Moves that are running carry on.")
	if s.Count() != 0 {
		t.Fatal("an ended session must be forgotten")
	}
	if len(iam.grants) != 1 {
		t.Fatalf("IAM must be asked once, at sign-in; no refresh: %v", iam.grants)
	}
}

func TestSessionNeverOutlastsEightHoursEvenForALongToken(t *testing.T) {
	s, iam, _, _ := newSessions(t, "IBMid-1")
	iam.tokenLife = 24 * time.Hour
	sess, _ := s.SignIn(context.Background(), secretKey)
	if want := now.Add(8 * time.Hour); !sess.Expires.Equal(want) {
		t.Fatalf("got %v, want %v", sess.Expires, want)
	}
}

func TestNoClientCredentialsAreSentToIAM(t *testing.T) {
	s, iam, _, _ := newSessions(t, "IBMid-1")
	if _, err := s.SignIn(context.Background(), secretKey); err != nil {
		t.Fatalf("the exchange must send no Authorization header: %v", err)
	}
	if iam.basic != "" {
		t.Fatalf("sent %q", iam.basic)
	}
}

func TestRemovalFromTheGroupTakesEffectWithinFiveMinutes(t *testing.T) {
	s, _, groups, c := newSessions(t, "IBMid-1")
	sess, _ := s.SignIn(context.Background(), secretKey)
	groups.mu.Lock()
	delete(groups.members, "IBMid-1")
	groups.mu.Unlock()
	c.add(6 * time.Minute)
	_, err := s.Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 403, "ag-1")
}

// dump is everything the session store holds, as text, so a test can look for a secret in it.
func (s *Sessions) dump() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("%+v", s.byCookie)
}
