package hyperv

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var fullEnv = map[string]string{"HYPERV_URL": "https://hv.example:5986/wsman", "HYPERV_USERNAME": "Administrator", "HYPERV_PASSWORD": testPassword,
	"HYPERV_SHARE": `\\hv.example\VMShare`}

func with(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestConfigFromEnvNoneSetMeansNoHyperV(t *testing.T) {
	_, set, err := ConfigFromEnv(env(nil))
	if set || err != nil {
		t.Fatalf("set %v err %v", set, err)
	}
}

func TestConfigFromEnvReadsTheGroup(t *testing.T) {
	cfg, set, err := ConfigFromEnv(env(fullEnv))
	if !set || err != nil {
		t.Fatalf("%v %v", set, err)
	}
	if cfg.URL != "https://hv.example:5986/wsman" || cfg.Username != "Administrator" || cfg.Password != testPassword || cfg.Share != `\\hv.example\VMShare` || cfg.InsecureTLS {
		t.Fatalf("%+v", cfg)
	}
	if cfg.Host() != "hv.example" {
		t.Fatalf("host %q", cfg.Host())
	}
}

func TestConfigFromEnvReadsTheSMBEncryptionSetting(t *testing.T) {
	cfg, _, err := ConfigFromEnv(env(fullEnv))
	if err != nil || cfg.NoSMBEncryption {
		t.Fatalf("SMB encryption is on unless the setting turns it off: %+v %v", cfg, err)
	}
	cfg, _, err = ConfigFromEnv(env(with(fullEnv, "HYPERV_SMB_NO_ENCRYPTION", "true")))
	if err != nil || !cfg.NoSMBEncryption {
		t.Fatalf("%+v %v", cfg, err)
	}
	if _, _, err := ConfigFromEnv(env(with(fullEnv, "HYPERV_SMB_NO_ENCRYPTION", "maybe"))); err == nil || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("a value that is not a boolean must be refused: %v", err)
	}
}

func TestConfigFromEnvRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		code string
	}{
		"partial":          {map[string]string{"HYPERV_URL": "https://hv:5986/wsman", "HYPERV_PASSWORD": testPassword}, "hyperv-settings-incomplete"},
		"no share":         {with(fullEnv, "HYPERV_SHARE", ""), "hyperv-settings-incomplete"},
		"both tls":         {with(fullEnv, "HYPERV_CA_FILE", "/x.pem", "HYPERV_INSECURE_TLS", "true"), "hyperv-tls-both-settings"},
		"bad bool":         {with(fullEnv, "HYPERV_INSECURE_TLS", "maybe"), ""},
		"http":             {with(fullEnv, "HYPERV_URL", "http://hv:5985/wsman"), "hyperv-url-invalid"},
		"other path":       {with(fullEnv, "HYPERV_URL", "https://hv:5986/other"), "hyperv-url-invalid"},
		"credentials":      {with(fullEnv, "HYPERV_URL", "https://user:"+testPassword+"@hv:5986/wsman"), "hyperv-url-invalid"},
		"no host":          {with(fullEnv, "HYPERV_URL", "https:///wsman"), "hyperv-url-invalid"},
		"share local path": {with(fullEnv, "HYPERV_SHARE", `C:\Hyper-V`), "hyperv-share-invalid"},
		"share no name":    {with(fullEnv, "HYPERV_SHARE", `\\hv.example`), "hyperv-share-invalid"},
		"unparseable":      {with(fullEnv, "HYPERV_URL", "https://hv:99999999/wsman"), "hyperv-url-invalid"},
		"url with pass":    {with(fullEnv, "HYPERV_URL", "https://hv:5986/wsman?p="+testPassword), "hyperv-url-invalid"},
	} {
		_, set, err := ConfigFromEnv(env(tc.env))
		if !set || err == nil || (tc.code != "" && help.CodeOf(err) != tc.code) {
			t.Errorf("%s: set %v err %v", name, set, err)
			continue
		}
		if strings.Contains(err.Error(), testPassword) {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}

func TestConfigFromEnvDefaultsTheEndpointPath(t *testing.T) {
	cfg, _, err := ConfigFromEnv(env(with(fullEnv, "HYPERV_URL", "https://hv.example:5986")))
	if err != nil || cfg.Host() != "hv.example" {
		t.Fatalf("%v %+v", err, cfg)
	}
}

// A WinRM endpoint that answers 401. The client's Basic login goes over TLS, so the password must be safe in the errors.
func authServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("denied " + r.Header.Get("Authorization")))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestTheWinRMClientVerifiesTheCertificateUnlessToldNot(t *testing.T) {
	s := authServer(t)
	cfg := Config{URL: s.URL + "/wsman", Username: "u", Password: testPassword, Share: "x"}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.DescribeVM(context.Background(), "web01")
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Fatalf("an untrusted certificate was not refused: %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatalf("the error shows the password: %v", err)
	}
}

func TestTheWinRMClientTrustsTheCAFileAndHidesThePasswordOnLoginFailure(t *testing.T) {
	s := authServer(t)
	pemFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(pemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{URL: s.URL + "/wsman", Username: "u", Password: testPassword, CAFile: pemFile, Share: "x"}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.DescribeVM(context.Background(), "web01")
	if err == nil || help.CodeOf(err) != "hyperv-request-failed" {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatalf("the error shows the password: %v", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Fatalf("the CA file was not trusted: %v", err)
	}
}

func TestTheWinRMClientAcceptsAnyCertificateWhenInsecure(t *testing.T) {
	s := authServer(t)
	c, err := New(Config{URL: s.URL + "/wsman", Username: "u", Password: testPassword, InsecureTLS: true, Share: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.DescribeVM(context.Background(), "web01")
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "certificate") || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("%v", err)
	}
}

func TestNewRefusesAnUnusableCAFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(bad, []byte("not pem"), 0o600)
	for _, f := range []string{bad, filepath.Join(t.TempDir(), "missing.pem")} {
		_, err := New(Config{URL: "https://hv:5986/wsman", Username: "u", Password: testPassword, CAFile: f})
		if help.CodeOf(err) != "hyperv-ca-file-unusable" {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestShareParts(t *testing.T) {
	for _, tc := range []struct{ share, host, name, sub string }{
		{`\\hv.example\VMShare`, "hv.example", "VMShare", ""},
		{`\\hv.example\VMShare\`, "hv.example", "VMShare", ""},
		{`\\hv\VMShare\vms\prod`, "hv", "VMShare", `vms\prod`},
		{"//hv/VMShare/vms", "hv", "VMShare", "vms"},
	} {
		host, name, sub, err := Config{Share: tc.share}.ShareParts()
		if err != nil || host != tc.host || name != tc.name || sub != tc.sub {
			t.Errorf("%q: %q %q %q %v", tc.share, host, name, sub, err)
		}
	}
	for _, bad := range []string{"", `C:\x`, `\\hv`, `\\\VMShare`, `\\hv\VM..Share\..\x`, `\\hv\VMShare\..\x`} {
		if _, _, _, err := (Config{Share: bad}).ShareParts(); help.CodeOf(err) != "hyperv-share-invalid" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
