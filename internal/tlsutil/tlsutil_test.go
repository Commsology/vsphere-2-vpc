// Copied from veeam-vpc-restore@14e0e58 internal/tlsutil/tlsutil_test.go; changed: none.

package tlsutil

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSelfSignedCertIsMadeOnceAndReused(t *testing.T) {
	dir := t.TempDir()
	c1, fp1, err := LoadOrCreate(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(c1.Certificate) == 0 {
		t.Fatal("no certificate")
	}
	if !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(fp1) {
		t.Fatalf("fingerprint %q is not colon-separated SHA-256", fp1)
	}
	_, fp2, err := LoadOrCreate(dir, "", "")
	if err != nil || fp2 != fp1 {
		t.Fatalf("second start changed the certificate: %q vs %q (%v)", fp2, fp1, err)
	}
	st, err := os.Stat(filepath.Join(dir, KeyFileName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the key must be readable by its owner only: %v %v", st, err)
	}
}

func TestGivenCertAndKeyAreUsedAndNothingIsWritten(t *testing.T) {
	src := t.TempDir()
	_, want, err := LoadOrCreate(src, "", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	_, got, err := LoadOrCreate(dir, filepath.Join(src, CertFileName), filepath.Join(src, KeyFileName))
	if err != nil || got != want {
		t.Fatalf("%q %q %v", got, want, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("a given certificate must not make files: %v", ents)
	}
}

func TestOnlyOneOfCertAndKeyIsAnError(t *testing.T) {
	if _, _, err := LoadOrCreate(t.TempDir(), "/x/cert.pem", ""); err == nil || !strings.Contains(err.Error(), "V2V_TLS_KEY") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := LoadOrCreate(t.TempDir(), "", "/x/key.pem"); err == nil || !strings.Contains(err.Error(), "V2V_TLS_CERT") {
		t.Fatalf("err = %v", err)
	}
}

func startServer(t *testing.T) (url, fingerprint, certPEM string) {
	t.Helper()
	dir := t.TempDir()
	cert, fp, err := LoadOrCreate(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hello")) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL, fp, filepath.Join(dir, CertFileName)
}

func fetch(t *testing.T, url string, cfg *tls.Config) error {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := c.Get(url)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func TestPinnedFingerprintIsAccepted(t *testing.T) {
	url, fp, _ := startServer(t)
	cfg, err := ClientConfig("", fp)
	if err != nil {
		t.Fatal(err)
	}
	if err := fetch(t, url, cfg); err != nil {
		t.Fatal(err)
	}
	// the usual ways to write the same fingerprint
	for _, form := range []string{strings.ToLower(fp), strings.ReplaceAll(fp, ":", ""), "  " + fp + "\n"} {
		cfg, err := ClientConfig("", form)
		if err != nil {
			t.Fatalf("%q: %v", form, err)
		}
		if err := fetch(t, url, cfg); err != nil {
			t.Fatalf("%q: %v", form, err)
		}
	}
}

func TestWrongFingerprintIsRefused(t *testing.T) {
	url, _, _ := startServer(t)
	cfg, err := ClientConfig("", strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	err = fetch(t, url, cfg)
	if err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("err = %v", err)
	}
}

func TestCAFileIsTrusted(t *testing.T) {
	url, _, certFile := startServer(t)
	cfg, err := ClientConfig(certFile, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := fetch(t, url, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestWithNeitherCAFileNorFingerprintASelfSignedServerIsRefused(t *testing.T) {
	url, _, _ := startServer(t)
	cfg, err := ClientConfig("", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := fetch(t, url, cfg); err == nil {
		t.Fatal("an unknown certificate must be refused")
	}
}

func TestBadClientSettingsAreRefused(t *testing.T) {
	if _, err := ClientConfig("/some/ca.pem", strings.Repeat("00", 32)); err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("both set: %v", err)
	}
	if _, err := ClientConfig("", "not-a-fingerprint"); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("bad fingerprint: %v", err)
	}
	if _, err := ClientConfig(filepath.Join(t.TempDir(), "missing.pem"), ""); err == nil {
		t.Fatal("missing CA file")
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(bad, []byte("not pem"), 0o600)
	if _, err := ClientConfig(bad, ""); err == nil {
		t.Fatal("CA file without a certificate")
	}
}
