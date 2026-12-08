package ocpv

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigNotSet(t *testing.T) {
	if _, set, err := ConfigFromEnv(env(nil)); set || err != nil {
		t.Fatal(set, err)
	}
}

func TestConfigComplete(t *testing.T) {
	cfg, set, err := ConfigFromEnv(env(map[string]string{"OCPV_API_URL": " https://api.sno:6443/ ", "OCPV_TOKEN": testToken, "OCPV_INSECURE_TLS": "true"}))
	if err != nil || !set || cfg.URL != "https://api.sno:6443" || cfg.Token != testToken || !cfg.InsecureTLS {
		t.Fatalf("%+v %v %v", cfg, set, err)
	}
}

func TestConfigPartialNamesWhatIsMissingAndShowsNoValue(t *testing.T) {
	_, set, err := ConfigFromEnv(env(map[string]string{"OCPV_TOKEN": testToken}))
	if !set || help.CodeOf(err) != "ocpv-settings-incomplete" || !strings.Contains(err.Error(), "OCPV_API_URL") || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "OCPV_TOKEN") {
		t.Fatalf("%v", err)
	}
	_, _, err = ConfigFromEnv(env(map[string]string{"OCPV_API_URL": "https://x"}))
	if !strings.Contains(err.Error(), "OCPV_TOKEN") {
		t.Fatalf("%v", err)
	}
}

func TestConfigRefusals(t *testing.T) {
	base := map[string]string{"OCPV_API_URL": "https://api:6443", "OCPV_TOKEN": testToken}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range base {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for name, tc := range map[string]struct {
		env  map[string]string
		code string
	}{
		"both tls":   {with("OCPV_CA_FILE", "/x"), "ocpv-tls-both-settings"},
		"not a bool": {with("OCPV_INSECURE_TLS", "maybe"), ""},
		"http":       {with("OCPV_API_URL", "http://api:6443"), "ocpv-url-invalid"},
		"user":       {with("OCPV_API_URL", "https://u:p@api:6443"), "ocpv-url-invalid"},
		"query":      {with("OCPV_API_URL", "https://api:6443/?a=b"), "ocpv-url-invalid"},
		"path":       {with("OCPV_API_URL", "https://api:6443/proxy"), "ocpv-url-invalid"},
		"no host":    {with("OCPV_API_URL", "https://"), "ocpv-url-invalid"},
		"bad port":   {with("OCPV_API_URL", "https://api:99999"), "ocpv-url-invalid"},
	} {
		e := tc.env
		if name == "both tls" {
			e = with("OCPV_INSECURE_TLS", "true")
			e["OCPV_CA_FILE"] = "/x"
		}
		_, _, err := ConfigFromEnv(env(e))
		if err == nil || (tc.code != "" && help.CodeOf(err) != tc.code) || strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHost(t *testing.T) {
	if h := (Config{URL: "https://api.sno.example:6443"}).Host(); h != "api.sno.example" {
		t.Fatal(h)
	}
}
