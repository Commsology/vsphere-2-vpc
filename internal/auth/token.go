// Copied from veeam-vpc-restore@14e0e58 internal/auth/token.go; changed: import path, messages and comments say v2vd and V2V_ACCESS_GROUP_ID, not v2vd and VVR_ACCESS_GROUP_ID.

// Package auth checks who is calling the API: an IBM Cloud IAM access token, then
// membership of the access group that may use v2vd.
package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// DefaultKeysURL is where IAM publishes the keys its tokens are signed with.
const DefaultKeysURL = "https://iam.cloud.ibm.com/identity/keys"

// Identity is the caller, taken from a checked token.
type Identity struct {
	IAMID     string
	Email     string
	AccountID string
}

// Error is a refusal in plain words, with the HTTP status it should be sent with.
type Error struct {
	Status  int
	Message string
	Next    string
	// Code is the code of the message and Help the path of its entry in the errors reference.
	Code string
	Help string
}

func (e *Error) Error() string { return e.Message }

// HelpCode is the code of the refusal, so help.CodeOf finds it.
func (e *Error) HelpCode() string { return e.Code }

func refuse(status int, code, next string, args ...any) *Error {
	return &Error{Status: status, Message: help.Text(code, args...), Next: next, Code: code, Help: help.Link(code)}
}

const signInAgain = "sign in again to get a new IAM token, for example with \"ibmcloud iam oauth-tokens\""

// VerifierConfig sets up a Verifier.
type VerifierConfig struct {
	// KeysURL is the IAM key endpoint; DefaultKeysURL when empty.
	KeysURL string
	// AccountID is the only account whose tokens are accepted.
	AccountID string
	HTTP      *http.Client
	Now       func() time.Time
}

// Verifier checks IAM access tokens (RS256 only) against IAM's published keys.
type Verifier struct {
	cfg  VerifierConfig
	mu   sync.Mutex
	keys map[string]*rsa.PublicKey
}

// NewVerifier returns a Verifier.
func NewVerifier(cfg VerifierConfig) *Verifier {
	if cfg.KeysURL == "" {
		cfg.KeysURL = DefaultKeysURL
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Verifier{cfg: cfg}
}

type header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type tokenClaims struct {
	IAMID   string  `json:"iam_id"`
	Email   string  `json:"email"`
	Exp     float64 `json:"exp"`
	Account struct {
		BSS string `json:"bss"`
	} `json:"account"`
}

var b64 = base64.RawURLEncoding

func decodePart(part string, v any) error {
	raw, err := b64.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func splitToken(token string) ([]string, *Error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, refuse(http.StatusUnauthorized, "token-not-iam", signInAgain)
	}
	return parts, nil
}

// AccountOf reads the account id from a token's claims without checking the signature.
// v2vd uses it only on the token it just got for itself, to learn its own account.
func AccountOf(token string) (string, error) {
	parts, e := splitToken(token)
	if e != nil {
		return "", e
	}
	var c tokenClaims
	if err := decodePart(parts[1], &c); err != nil || c.Account.BSS == "" {
		return "", help.Errorf("token-no-account")
	}
	return c.Account.BSS, nil
}

// Verify checks the token's signature, expiry and account and returns who it belongs to.
func (v *Verifier) Verify(ctx context.Context, token string) (Identity, error) {
	parts, e := splitToken(token)
	if e != nil {
		return Identity{}, e
	}
	var h header
	if err := decodePart(parts[0], &h); err != nil {
		return Identity{}, refuse(http.StatusUnauthorized, "token-not-iam", signInAgain)
	}
	if h.Alg != "RS256" {
		return Identity{}, refuse(http.StatusUnauthorized, "token-not-rs256", signInAgain)
	}
	key, err := v.key(ctx, h.Kid)
	if err != nil {
		return Identity{}, err
	}
	sig, err := b64.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return Identity{}, refuse(http.StatusUnauthorized, "token-signature-invalid", signInAgain)
	}
	var c tokenClaims
	if err := decodePart(parts[1], &c); err != nil {
		return Identity{}, refuse(http.StatusUnauthorized, "token-not-iam", signInAgain)
	}
	if c.Exp == 0 {
		return Identity{}, refuse(http.StatusUnauthorized, "token-no-expiry", signInAgain)
	}
	if !v.cfg.Now().Before(time.Unix(int64(c.Exp), 0)) {
		return Identity{}, refuse(http.StatusUnauthorized, "token-expired", signInAgain)
	}
	if c.Account.BSS != v.cfg.AccountID {
		return Identity{}, refuse(http.StatusForbidden, "token-wrong-account",
			"sign in to the account v2vd runs in")
	}
	return Identity{IAMID: c.IAMID, Email: c.Email, AccountID: c.Account.BSS}, nil
}

// key returns the public key for a key id. An unknown id makes one refetch, in case IAM rotated its keys.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keys != nil {
		if k, ok := v.keys[kid]; ok {
			return k, nil
		}
	}
	if err := v.fetch(ctx); err != nil {
		return nil, err
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	return nil, refuse(http.StatusUnauthorized, "token-key-unknown", signInAgain)
}

func (v *Verifier) fetch(ctx context.Context) error {
	unreachable := func(why string) error {
		return refuse(http.StatusServiceUnavailable, "iam-keys-unreachable",
			"try again in a minute; if it persists, check v2vd's network path to IAM", why)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.KeysURL, nil)
	if err != nil {
		return unreachable(err.Error())
	}
	resp, err := v.cfg.HTTP.Do(req)
	if err != nil {
		return unreachable(err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return unreachable(fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	var set struct {
		Keys []struct{ Kty, Kid, N, E string } `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return unreachable("the answer was not a key set")
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	v.keys = keys
	return nil
}
