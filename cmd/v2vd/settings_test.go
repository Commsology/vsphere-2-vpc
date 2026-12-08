package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
)

func TestSettingsNameEachSource(t *testing.T) {
	both := vbrEnv(fullEnv())
	both["GOVC_URL"] = "https://admin:s3cret@vc.example:8443/sdk"
	both["VBR_URL"] = "https://vbr.example:9419"
	cases := []struct {
		name       string
		env        map[string]string
		vcenter    string
		vbr        string
		wantPriv   bool
		wantMax    int
		wantAccess string
	}{
		{"vCenter only", fullEnv(), "vc.example", "", false, 10, "AccessGroupId-1"},
		{"both sources, with a login in the address", both, "vc.example:8443", "vbr.example:9419", false, 10, "AccessGroupId-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := loadConfig(env(c.env))
			if err != nil {
				t.Fatal(err)
			}
			s := settingsOf(cfg)
			if s.VCenter != c.vcenter || s.VBR != c.vbr || s.PrivateEndpoints != c.wantPriv || s.MaxMoves != c.wantMax || s.AccessGroup != c.wantAccess {
				t.Fatalf("%+v", s)
			}
			if s.DefaultRegion != moves.DefaultRegion || s.DefaultWorkerProfile != moves.DefaultWorkerProfile || s.DefaultWorkerBootGB != moves.DefaultWorkerBootGB {
				t.Fatalf("defaults %+v", s)
			}
			if s.MaxVeeamMoves != 2 || s.Version != version.Version {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestSettingsOnlyShowTheVBRSourceThatIsSet(t *testing.T) {
	e := vbrEnv(fullEnv())
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	cfg, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if s := settingsOf(cfg); s.VCenter != "" || s.VBR == "" {
		t.Fatalf("%+v", s)
	}
}

func TestSettingsShowTheHyperVHostOnlyWhenItIsSet(t *testing.T) {
	e := fullEnv()
	cfg, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if s := settingsOf(cfg); s.HyperV != "" {
		t.Fatalf("not set, shown as %q", s.HyperV)
	}
	e["HYPERV_URL"], e["HYPERV_USERNAME"], e["HYPERV_PASSWORD"], e["HYPERV_SHARE"] = "https://hv.example:5986/wsman", "Administrator", "hv-pw-do-not-print", `\\hv.example\VMShare`
	cfg, err = loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	s := settingsOf(cfg)
	b, _ := json.Marshal(s)
	if s.HyperV != "hv.example:5986" || strings.Contains(string(b), "hv-pw-do-not-print") {
		t.Fatalf("%q %s", s.HyperV, b)
	}
}

func TestSettingsHoldNoSecret(t *testing.T) {
	e := vbrEnv(fullEnv())
	cfg, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(settingsOf(cfg))
	for _, name := range []string{"GOVC_PASSWORD", "VBR_PASSWORD", "IC_API_KEY"} {
		if v := e[name]; v != "" && strings.Contains(string(b), v) {
			t.Errorf("%s is in the settings: %s", name, b)
		}
	}
}

func TestEachRegionGetsAVPCListerWithTheConfiguredEndpoints(t *testing.T) {
	d := realDepsWith(config{APIKey: "k", PrivateEndpoints: true}, nil)
	l, err := d.Lister("eu-de")
	if err != nil || l == nil {
		t.Fatalf("%v %v", l, err)
	}
}

func TestSettingsUseTheRunnersVeeamLimit(t *testing.T) {
	cfg, _ := loadConfig(env(fullEnv()))
	if got := settingsOf(cfg).MaxVeeamMoves; got != runner.VeeamMoveLimit {
		t.Fatalf("%d, want %d", got, runner.VeeamMoveLimit)
	}
}

func TestHostOfNeverShowsAnyPartOfAPassword(t *testing.T) {
	for raw, want := range map[string]string{
		"https://admin:pa/ss1234@vc.example/sdk":  "vc.example",
		"https://admin:pa#ss1234@vc.example:8443": "vc.example:8443",
		"admin:pa/ss#12@34@vc.example":            "vc.example",
		"https://vc.example/sdk":                  "vc.example",
		"vc.example":                              "vc.example",
	} {
		if got := hostOf(raw); got != want {
			t.Errorf("hostOf(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSettingsShowTheClusterHostOnlyWhenOpenShiftIsSet(t *testing.T) {
	e := fullEnv()
	cfg, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if s := settingsOf(cfg); s.OCPV != "" {
		t.Fatalf("not set, shown as %q", s.OCPV)
	}
	e["OCPV_API_URL"], e["OCPV_TOKEN"] = "https://api.sno.example:6443", "oc-token-do-not-print"
	cfg, err = loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	s := settingsOf(cfg)
	b, _ := json.Marshal(s)
	if s.OCPV != "api.sno.example:6443" || strings.Contains(string(b), "oc-token-do-not-print") {
		t.Fatalf("%q %s", s.OCPV, b)
	}
}

func TestSettingsShowTheClassicHostOnlyWhenAClassicAccountIsSet(t *testing.T) {
	e := fullEnv()
	cfg, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if s := settingsOf(cfg); s.Classic != "" {
		t.Fatalf("not set, shown as %q", s.Classic)
	}
	e["CLASSIC_API_KEY"] = "classic-key-do-not-print"
	cfg, err = loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	s := settingsOf(cfg)
	b, _ := json.Marshal(s)
	if s.Classic != "api.softlayer.com" || strings.Contains(string(b), "classic-key-do-not-print") {
		t.Fatalf("%q %s", s.Classic, b)
	}
}
