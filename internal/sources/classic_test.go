package sources

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

const classicKey = "fake-classic-key-do-not-print-9913"

func TestLegacyClassicVariablesMakeTheSourceNamedClassic(t *testing.T) {
	s, err := Load(env(map[string]string{"CLASSIC_API_KEY": classicKey}), noFile)
	if err != nil {
		t.Fatal(err)
	}
	src, ok := s.Get("classic")
	if !ok || src.Kind != Classic || !src.Legacy || !src.Default || !src.AllowRescue || src.URL != classic.DefaultURL || src.Address != "https://api.softlayer.com" {
		t.Fatalf("%+v", src)
	}
	if !contains(s.Secrets(), classicKey) {
		t.Fatal("the key is not among the secrets the filters hide")
	}
}

func TestLegacyClassicAloneIsASourceAndAPartialGroupIsRefused(t *testing.T) {
	_, err := Load(env(map[string]string{"CLASSIC_ALLOW_RESCUE": "true"}), noFile)
	if help.CodeOf(err) != "classic-settings-incomplete" && !strings.Contains(err.Error(), "CLASSIC_API_KEY") {
		t.Fatalf("%v", err)
	}
	s, err := Load(env(map[string]string{"CLASSIC_API_KEY": classicKey, "CLASSIC_ALLOW_RESCUE": "false"}), noFile)
	if err != nil {
		t.Fatal(err)
	}
	if src, _ := s.Get("classic"); src.AllowRescue {
		t.Fatal("CLASSIC_ALLOW_RESCUE=false was not read")
	}
}

const classicFile = `sources:
  - name: acct-a
    kind: classic
  - name: acct-b
    kind: classic
    url: https://api.service.softlayer.com/rest/v3.1
    allowRescue: false
`

func TestAClassicSourceOfTheFileNeedsNoURLAndLogsInWithAKey(t *testing.T) {
	e := withFile(map[string]string{"V2V_SRC_ACCT_A_TOKEN": classicKey, "V2V_SRC_ACCT_B_TOKEN": "fake-other-key",
		"CLASSIC_API_KEY": "legacy-key", "CLASSIC_ALLOW_RESCUE": "false"})
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", classicFile))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Get("acct-a")
	b, _ := s.Get("acct-b")
	if a.Kind != Classic || a.URL != classic.DefaultURL || !a.AllowRescue || b.URL != "https://api.service.softlayer.com/rest/v3.1" || b.AllowRescue {
		t.Fatalf("%+v %+v", a, b)
	}
	va := s.Env("acct-a", env(e))
	for name, want := range map[string]string{"CLASSIC_API_KEY": classicKey, "CLASSIC_ALLOW_RESCUE": "true"} {
		if got := va(name); got != want {
			t.Errorf("acct-a %s = %q, want %q", name, got, want)
		}
	}
	if got := s.Env("acct-b", env(e))("CLASSIC_ALLOW_RESCUE"); got != "false" {
		t.Errorf("acct-b CLASSIC_ALLOW_RESCUE = %q", got)
	}
	for _, k := range []string{classicKey, "fake-other-key"} {
		if !contains(s.Secrets(), k) {
			t.Errorf("%s is not a secret the filters hide", k)
		}
	}
}

func TestAClassicSourceWithNoKeyNamesTheVariableAndShowsNoValue(t *testing.T) {
	_, err := Load(env(withFile(map[string]string{"V2V_SRC_ACCT_B_TOKEN": classicKey})), file("/etc/v2vd-sources.yaml", classicFile))
	if err == nil || !strings.Contains(err.Error(), "V2V_SRC_ACCT_A_TOKEN") || strings.Contains(err.Error(), classicKey) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "USERNAME") || strings.Contains(err.Error(), "PASSWORD") {
		t.Fatalf("a Classic source has no user name or password: %v", err)
	}
}

func TestAClassicSourceMustBeHTTPS(t *testing.T) {
	body := "sources:\n  - {name: acct-a, kind: classic, url: 'http://api.softlayer.com/rest/v3.1'}\n"
	_, err := Load(env(withFile(map[string]string{"V2V_SRC_ACCT_A_TOKEN": classicKey})), file("/etc/v2vd-sources.yaml", body))
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("%v", err)
	}
}

func TestClassicKindsOfPlanAndTheReaderOfItsConfig(t *testing.T) {
	for _, ps := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		if k, ok := KindOfPlan(ps); !ok || k != Classic {
			t.Errorf("%s: %v %v", ps, k, ok)
		}
	}
	cfg, set, err := ClassicConfig(env(map[string]string{"CLASSIC_API_KEY": classicKey}), Source{URL: "https://api.service.softlayer.com/rest/v3.1", CAPEM: "pem"})
	if err != nil || !set || cfg.APIKey != classicKey || cfg.URL != "https://api.service.softlayer.com/rest/v3.1" || cfg.CAPEM != "pem" {
		t.Fatalf("%+v %v %v", cfg, set, err)
	}
	if cfg, _, _ := ClassicConfig(env(map[string]string{"CLASSIC_API_KEY": classicKey}), Source{}); cfg.URL != classic.DefaultURL {
		t.Fatalf("%q", cfg.URL)
	}
}

func TestSecretsOfFindsTheLegacyClassicKey(t *testing.T) {
	if got := SecretsOf(env(map[string]string{"CLASSIC_API_KEY": classicKey}), nil); !contains(got, classicKey) {
		t.Fatalf("%v", got)
	}
}
