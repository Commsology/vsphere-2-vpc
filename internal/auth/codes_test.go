// Copied from veeam-vpc-restore@14e0e58 internal/auth/codes_test.go; changed: import path.

package auth

import (
	"context"
	"crypto/rsa"
	"net/http"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := err.(*Error)
	if !ok {
		t.Fatalf("want *Error, got %T %v", err, err)
	}
	if ae.Code != code || ae.Help != help.Link(code) {
		t.Fatalf("code %q help %q, want %s (%s)", ae.Code, ae.Help, code, ae.Message)
	}
	if help.CodeOf(err) != code {
		t.Fatalf("CodeOf = %q", help.CodeOf(err))
	}
}

func TestTokenRefusalsCarryTheirCodes(t *testing.T) {
	v, k, _ := setupVerifier(t)
	ctx := context.Background()

	_, err := v.Verify(ctx, sign(t, genKey(t), "k1", "RS256", good()))
	wantCode(t, err, "token-signature-invalid")

	c := good()
	c["exp"] = now.Add(-time.Minute).Unix()
	_, err = v.Verify(ctx, sign(t, k, "k1", "RS256", c))
	wantCode(t, err, "token-expired")

	c = good()
	delete(c, "exp")
	_, err = v.Verify(ctx, sign(t, k, "k1", "RS256", c))
	wantCode(t, err, "token-no-expiry")

	c = good()
	c["account"] = map[string]string{"bss": "other"}
	_, err = v.Verify(ctx, sign(t, k, "k1", "RS256", c))
	wantCode(t, err, "token-wrong-account")

	_, err = v.Verify(ctx, sign(t, k, "k1", "HS256", good()))
	wantCode(t, err, "token-not-rs256")

	_, err = v.Verify(ctx, "abc")
	wantCode(t, err, "token-not-iam")

	_, err = v.Verify(ctx, sign(t, k, "rotated", "RS256", good()))
	wantCode(t, err, "token-key-unknown")
}

func TestKeyEndpointDownCarriesItsCode(t *testing.T) {
	k := genKey(t)
	ks := newKeyServer(t, map[string]*rsa.PrivateKey{"k1": k})
	ks.Close()
	v := NewVerifier(VerifierConfig{KeysURL: ks.URL, AccountID: "acct-1", Now: func() time.Time { return now }})
	_, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good()))
	wantCode(t, err, "iam-keys-unreachable")
}

func TestHeaderRefusalsCarryTheirCodes(t *testing.T) {
	a := &Authorizer{}
	_, err := a.Authorize(context.Background(), "")
	wantCode(t, err, "auth-header-missing")
	_, err = a.Authorize(context.Background(), "Basic abc")
	wantCode(t, err, "auth-header-malformed")
}

func TestGroupRefusalsCarryTheirCodes(t *testing.T) {
	f := newFakeGroups(t, "IBMid-1")
	g := newChecker(f, &clock{t: now})
	wantCode(t, g.Check(context.Background(), Identity{IAMID: "IBMid-2"}), "not-in-access-group")

	f.status = http.StatusInternalServerError
	wantCode(t, newChecker(f, &clock{t: now}).Check(context.Background(), Identity{IAMID: "IBMid-1"}), "access-group-check-failed")
}

func TestStartupGroupChecksCarryTheirCodes(t *testing.T) {
	f := newFakeGroups(t)
	f.noGroup = true
	if c := help.CodeOf(newChecker(f, &clock{t: now}).CheckExists(context.Background())); c != "access-group-missing" {
		t.Errorf("code = %q", c)
	}
	f = newFakeGroups(t)
	f.status = http.StatusInternalServerError
	if c := help.CodeOf(newChecker(f, &clock{t: now}).CheckExists(context.Background())); c != "access-group-check-http" {
		t.Errorf("code = %q", c)
	}
	g := NewGroupChecker(GroupConfig{BaseURL: f.URL, GroupID: "ag-1", Now: (&clock{t: now}).now,
		Token: func(context.Context) (string, error) { return "", context.DeadlineExceeded }})
	if c := help.CodeOf(g.CheckExists(context.Background())); c != "access-group-token-failed" {
		t.Errorf("code = %q", c)
	}
}

func TestSignInRefusalsCarryTheirCodes(t *testing.T) {
	s, _, _, c := newSessions(t, "IBMid-1")
	ctx := context.Background()
	_, err := s.SignIn(ctx, "not-a-key")
	wantCode(t, err, "api-key-rejected")
	_, err = s.SignIn(ctx, "  ")
	wantCode(t, err, "api-key-missing")
	_, err = s.Lookup(ctx, "nope")
	wantCode(t, err, "not-signed-in")

	s.cfg.Now = c.now
	sess, _ := s.SignIn(ctx, secretKey)
	c.add(9 * time.Hour)
	_, err = s.Lookup(ctx, sess.Cookie)
	wantCode(t, err, "sign-in-expired")
}

func TestAccountOfWithoutAnAccountCarriesItsCode(t *testing.T) {
	if c := help.CodeOf(accountOfErr(t)); c != "token-no-account" {
		t.Fatalf("code = %q", c)
	}
}

func accountOfErr(t *testing.T) error {
	t.Helper()
	k := genKey(t)
	_, err := AccountOf(sign(t, k, "k1", "RS256", claims{"exp": now.Unix()}))
	return err
}
