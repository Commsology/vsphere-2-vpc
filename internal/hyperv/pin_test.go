package hyperv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/masterzen/winrm"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// cnOnlyCert makes a self-signed certificate like the one Windows makes for WinRM: a Common Name and no Subject
// Alternative Name.
func cnOnlyCert(t *testing.T, notBefore, notAfter time.Time) (tls.Certificate, string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "WIN-HOST"}, NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, hex.EncodeToString(sum[:]),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// winrmServer answers every request with HTTP 500, so a call that gets that far has passed the certificate check.
func winrmServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL + "/wsman"
}

// reachedTheServer is the WinRM client's error for the server's HTTP 500, which a call gets only after it has passed the
// certificate check. It is not just "500": the error names the server's address, and a port number such as 45007 holds
// "500".
const reachedTheServer = "http response error: 500"

func runOnce(t *testing.T, cfg Config) error {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		return err
	}
	_, err = c.run.Run(context.Background(), "1")
	return err
}

func baseConfig(u string) Config {
	return Config{URL: u, Username: "Administrator", Password: testPassword, Share: `\\hv\VMShare`}
}

func TestCNOnlyCertificateIsRefusedWithTheCAFile(t *testing.T) {
	cert, _, certPEM := cnOnlyCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cfg := baseConfig(winrmServer(t, cert))
	cfg.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(cfg.CAFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	err := runOnce(t, cfg)
	if err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("a certificate with no SAN must be refused as an x509 error: %v", err)
	}
}

func TestPinnedCertificateIsAcceptedWithoutASAN(t *testing.T) {
	cert, pin, _ := cnOnlyCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cfg := baseConfig(winrmServer(t, cert))
	cfg.CertSHA256 = strings.ToUpper(pin)
	err := runOnce(t, cfg)
	if err == nil || !strings.Contains(err.Error(), reachedTheServer) {
		t.Fatalf("the call must reach the server and get its HTTP 500: %v", err)
	}
}

func TestPinAcceptsColonsAndSpaces(t *testing.T) {
	cert, pin, _ := cnOnlyCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	var parts []string
	for i := 0; i < len(pin); i += 2 {
		parts = append(parts, pin[i:i+2])
	}
	cfg := baseConfig(winrmServer(t, cert))
	cfg.CertSHA256 = " " + strings.ToUpper(strings.Join(parts, ":")) + " "
	if err := runOnce(t, cfg); err == nil || !strings.Contains(err.Error(), reachedTheServer) {
		t.Fatalf("%v", err)
	}
}

func TestWrongPinIsRefused(t *testing.T) {
	cert, _, _ := cnOnlyCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cfg := baseConfig(winrmServer(t, cert))
	cfg.CertSHA256 = strings.Repeat("ab", 32)
	err := runOnce(t, cfg)
	if err == nil || !strings.Contains(err.Error(), "HYPERV_CERT_SHA256") || strings.Contains(err.Error(), reachedTheServer) {
		t.Fatalf("a certificate with another fingerprint must be refused, naming the setting: %v", err)
	}
}

func TestExpiredPinnedCertificateIsRefused(t *testing.T) {
	for name, nb := range map[string][2]time.Time{
		"expired": {time.Now().Add(-48 * time.Hour), time.Now().Add(-time.Hour)},
		"not yet": {time.Now().Add(time.Hour), time.Now().Add(48 * time.Hour)},
	} {
		cert, pin, _ := cnOnlyCert(t, nb[0], nb[1])
		cfg := baseConfig(winrmServer(t, cert))
		cfg.CertSHA256 = pin
		err := runOnce(t, cfg)
		if err == nil || strings.Contains(err.Error(), reachedTheServer) || !strings.Contains(err.Error(), "valid") {
			t.Errorf("%s: the pinned certificate is outside its dates and must be refused: %v", name, err)
		}
	}
}

func TestPinWithOtherCertificateSettingsIsRefused(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	for name, e := range map[string]map[string]string{
		"insecure": with(fullEnv, "HYPERV_CERT_SHA256", pin, "HYPERV_INSECURE_TLS", "true"),
		"ca file":  with(fullEnv, "HYPERV_CERT_SHA256", pin, "HYPERV_CA_FILE", "/x.pem"),
	} {
		_, set, err := ConfigFromEnv(env(e))
		if !set || help.CodeOf(err) != "hyperv-cert-pin-conflict" {
			t.Errorf("%s: set %v err %v", name, set, err)
		}
	}
	// the same refusal when a Config is built by hand
	cfg := baseConfig("https://hv:5986/wsman")
	cfg.CertSHA256, cfg.InsecureTLS = pin, true
	if _, err := New(cfg); help.CodeOf(err) != "hyperv-cert-pin-conflict" {
		t.Errorf("New with pin and insecure: %v", err)
	}
	cfg.InsecureTLS, cfg.CAPEM = false, "-----BEGIN CERTIFICATE-----"
	if _, err := New(cfg); help.CodeOf(err) != "hyperv-cert-pin-conflict" {
		t.Errorf("New with pin and inline CA: %v", err)
	}
}

func TestPinMustBeASHA256(t *testing.T) {
	for _, bad := range []string{"abc", strings.Repeat("zz", 32), strings.Repeat("ab", 20), strings.Repeat("ab", 33)} {
		_, _, err := ConfigFromEnv(env(with(fullEnv, "HYPERV_CERT_SHA256", bad)))
		if help.CodeOf(err) != "hyperv-cert-pin-invalid" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	cfg, set, err := ConfigFromEnv(env(with(fullEnv, "HYPERV_CERT_SHA256", strings.Repeat("AB", 32))))
	if err != nil || !set || cfg.CertSHA256 != strings.Repeat("ab", 32) {
		t.Errorf("cfg %+v set %v err %v", cfg, set, err)
	}
}

func TestPinAloneCountsAsAHyperVSetting(t *testing.T) {
	_, set, err := ConfigFromEnv(env(map[string]string{"HYPERV_CERT_SHA256": strings.Repeat("ab", 32)}))
	if !set || help.CodeOf(err) != "hyperv-settings-incomplete" {
		t.Fatalf("set %v err %v", set, err)
	}
}

func TestPinReachesTheKerberosTransport(t *testing.T) {
	cert, pin, _ := cnOnlyCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	u, _ := url.Parse(winrmServer(t, cert))
	tr := winrm.NewClientKerberos(&winrm.Settings{WinRMHost: u.Hostname(), WinRMProto: "https"})
	cfg, err := pinnedTLS(pin, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := (pinnedTransport{Transporter: tr, cfg: cfg}).Transport(winrm.NewEndpoint(u.Hostname(), 1, true, false, nil, nil, nil, time.Second)); err != nil {
		t.Fatal(err)
	}
	ht, err := httpTransportOf(tr)
	if err != nil || !ht.TLSClientConfig.InsecureSkipVerify || ht.TLSClientConfig.VerifyPeerCertificate == nil {
		t.Fatalf("the Kerberos transport must carry the pin check: %v", err)
	}
}
