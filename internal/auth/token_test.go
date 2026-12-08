// Copied from veeam-vpc-restore@14e0e58 internal/auth/token_test.go; changed: import path, messages say v2vd.

package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var enc = base64.RawURLEncoding

type keyServer struct {
	*httptest.Server
	mu    sync.Mutex
	keys  map[string]*rsa.PublicKey
	fetch int
}

func newKeyServer(t *testing.T, keys map[string]*rsa.PrivateKey) *keyServer {
	t.Helper()
	ks := &keyServer{keys: map[string]*rsa.PublicKey{}}
	for kid, k := range keys {
		ks.keys[kid] = &k.PublicKey
	}
	ks.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ks.mu.Lock()
		defer ks.mu.Unlock()
		ks.fetch++
		var out struct {
			Keys []map[string]string `json:"keys"`
		}
		for kid, pub := range ks.keys {
			out.Keys = append(out.Keys, map[string]string{"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
				"n": enc.EncodeToString(pub.N.Bytes()), "e": enc.EncodeToString(big.NewInt(int64(pub.E)).Bytes())})
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(ks.Close)
	return ks
}

func (ks *keyServer) fetches() int { ks.mu.Lock(); defer ks.mu.Unlock(); return ks.fetch }

func genKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type claims map[string]any

func sign(t *testing.T, k *rsa.PrivateKey, kid, alg string, c claims) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "kid": kid})
	b, _ := json.Marshal(c)
	in := enc.EncodeToString(h) + "." + enc.EncodeToString(b)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + enc.EncodeToString(sig)
}

var now = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)

func good() claims {
	return claims{"iam_id": "IBMid-1", "email": "neil@example.com", "account": map[string]string{"bss": "acct-1"}, "exp": now.Add(time.Hour).Unix()}
}

func setupVerifier(t *testing.T) (*Verifier, *rsa.PrivateKey, *keyServer) {
	k := genKey(t)
	ks := newKeyServer(t, map[string]*rsa.PrivateKey{"k1": k})
	v := NewVerifier(VerifierConfig{KeysURL: ks.URL, AccountID: "acct-1", Now: func() time.Time { return now }})
	return v, k, ks
}

func wantRefusal(t *testing.T, err error, status int, words string) {
	t.Helper()
	ae, ok := err.(*Error)
	if !ok {
		t.Fatalf("want *Error, got %T %v", err, err)
	}
	if ae.Status != status || !strings.Contains(ae.Message, words) || ae.Next == "" {
		t.Fatalf("got %+v, want status %d containing %q", ae, status, words)
	}
}

func TestGoodTokenIsAccepted(t *testing.T) {
	v, k, _ := setupVerifier(t)
	id, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good()))
	if err != nil {
		t.Fatal(err)
	}
	if id.IAMID != "IBMid-1" || id.Email != "neil@example.com" || id.AccountID != "acct-1" {
		t.Fatalf("identity %+v", id)
	}
}

func TestKeysAreCached(t *testing.T) {
	v, k, ks := setupVerifier(t)
	for i := 0; i < 3; i++ {
		if _, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good())); err != nil {
			t.Fatal(err)
		}
	}
	if ks.fetches() != 1 {
		t.Fatalf("fetched %d times", ks.fetches())
	}
}

func TestWrongSignatureIsRefused(t *testing.T) {
	v, _, _ := setupVerifier(t)
	_, err := v.Verify(context.Background(), sign(t, genKey(t), "k1", "RS256", good()))
	wantRefusal(t, err, 401, "signature")
}

func TestExpiredTokenIsRefused(t *testing.T) {
	v, k, _ := setupVerifier(t)
	c := good()
	c["exp"] = now.Add(-time.Minute).Unix()
	_, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", c))
	wantRefusal(t, err, 401, "expired")
}

func TestTokenWithoutExpiryIsRefused(t *testing.T) {
	v, k, _ := setupVerifier(t)
	c := good()
	delete(c, "exp")
	_, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", c))
	wantRefusal(t, err, 401, "expiry")
}

func TestWrongAccountIsRefused(t *testing.T) {
	v, k, _ := setupVerifier(t)
	c := good()
	c["account"] = map[string]string{"bss": "other"}
	_, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", c))
	wantRefusal(t, err, 403, "account")
}

func TestOtherAlgorithmsAreRefused(t *testing.T) {
	v, k, _ := setupVerifier(t)
	for _, alg := range []string{"none", "HS256", "RS512"} {
		_, err := v.Verify(context.Background(), sign(t, k, "k1", alg, good()))
		wantRefusal(t, err, 401, "RS256")
	}
}

func TestMalformedTokenIsRefused(t *testing.T) {
	v, _, _ := setupVerifier(t)
	for _, tok := range []string{"", "abc", "a.b", "a.b.c", "!!.!!.!!"} {
		_, err := v.Verify(context.Background(), tok)
		wantRefusal(t, err, 401, "token")
	}
}

func TestUnknownKeyIDRefetchesOnceThenRefuses(t *testing.T) {
	v, k, ks := setupVerifier(t)
	if _, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good())); err != nil {
		t.Fatal(err)
	}
	_, err := v.Verify(context.Background(), sign(t, k, "rotated", "RS256", good()))
	wantRefusal(t, err, 401, "key")
	if ks.fetches() != 2 {
		t.Fatalf("fetched %d times, want the first load plus one refetch", ks.fetches())
	}
}

func TestRotatedKeyIsFoundByRefetch(t *testing.T) {
	v, k, ks := setupVerifier(t)
	if _, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good())); err != nil {
		t.Fatal(err)
	}
	k2 := genKey(t)
	ks.mu.Lock()
	ks.keys["k2"] = &k2.PublicKey
	ks.mu.Unlock()
	if _, err := v.Verify(context.Background(), sign(t, k2, "k2", "RS256", good())); err != nil {
		t.Fatal(err)
	}
}

func TestKeyEndpointDownRefusesWithServiceError(t *testing.T) {
	k := genKey(t)
	ks := newKeyServer(t, map[string]*rsa.PrivateKey{"k1": k})
	ks.Close()
	v := NewVerifier(VerifierConfig{KeysURL: ks.URL, AccountID: "acct-1", Now: func() time.Time { return now }})
	_, err := v.Verify(context.Background(), sign(t, k, "k1", "RS256", good()))
	wantRefusal(t, err, 503, "IAM")
}

func TestAccountOfReadsTheClaimWithoutChecking(t *testing.T) {
	tok := sign(t, genKey(t), "k", "RS256", good())
	if got, err := AccountOf(tok); err != nil || got != "acct-1" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := AccountOf("nonsense"); err == nil {
		t.Fatal("want error")
	}
}
