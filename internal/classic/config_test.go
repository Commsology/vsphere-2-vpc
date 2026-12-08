package classic

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// testKey is an obvious fake; no test uses a real key.
const testKey = "fake-classic-key-do-not-print"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigNotSet(t *testing.T) {
	if _, set, err := ConfigFromEnv(env(nil)); set || err != nil {
		t.Fatal(set, err)
	}
}

func TestConfigKeyAloneAllowsRescueAndUsesThePublicEndpoint(t *testing.T) {
	cfg, set, err := ConfigFromEnv(env(map[string]string{"CLASSIC_API_KEY": " " + testKey + " "}))
	if err != nil || !set || cfg.APIKey != testKey || !cfg.AllowRescue || cfg.URL != DefaultURL {
		t.Fatalf("%+v %v %v", cfg, set, err)
	}
}

func TestConfigAllowRescueCanBeTurnedOff(t *testing.T) {
	cfg, _, err := ConfigFromEnv(env(map[string]string{"CLASSIC_API_KEY": testKey, "CLASSIC_ALLOW_RESCUE": "FALSE"}))
	if err != nil || cfg.AllowRescue {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func TestConfigRescueSettingWithoutAKeyIsIncomplete(t *testing.T) {
	_, set, err := ConfigFromEnv(env(map[string]string{"CLASSIC_ALLOW_RESCUE": "true"}))
	if !set || help.CodeOf(err) != "classic-settings-incomplete" || !strings.Contains(err.Error(), "CLASSIC_API_KEY") {
		t.Fatalf("%v", err)
	}
}

func TestConfigRefusesABadFlagAndNeverShowsTheKey(t *testing.T) {
	_, _, err := ConfigFromEnv(env(map[string]string{"CLASSIC_API_KEY": testKey, "CLASSIC_ALLOW_RESCUE": "maybe"}))
	if help.CodeOf(err) != "v2vd-setting-invalid" || strings.Contains(err.Error(), testKey) {
		t.Fatalf("%v", err)
	}
}

func TestNewRefusesAnAddressThatIsNotHTTPS(t *testing.T) {
	for _, u := range []string{"http://api.softlayer.com/rest/v3.1", "https://user:pw@api.softlayer.com/rest/v3.1", "https:///rest", "api"} {
		if _, err := New(Config{URL: u, APIKey: testKey}); help.CodeOf(err) != "classic-url-invalid" {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestConfigObjectStorageSettingsAreBothOrNeitherAndNeverShown(t *testing.T) {
	cfg, set, err := ConfigFromEnv(env(map[string]string{"CLASSIC_API_KEY": testKey, "CLASSIC_COS_INSTANCE": " guid-1 ", "CLASSIC_COS_API_KEY": " cos-key "}))
	if err != nil || !set || cfg.COSInstance != "guid-1" || cfg.COSAPIKey != "cos-key" || !cfg.HasObjectStorage() {
		t.Fatalf("%+v %v %v", cfg, set, err)
	}
	cfg, _, err = ConfigFromEnv(env(map[string]string{"CLASSIC_API_KEY": testKey}))
	if err != nil || cfg.HasObjectStorage() {
		t.Fatalf("%+v %v", cfg, err)
	}
	for name, e := range map[string]map[string]string{
		"instance only": {"CLASSIC_API_KEY": testKey, "CLASSIC_COS_INSTANCE": "guid-1"},
		"key only":      {"CLASSIC_API_KEY": testKey, "CLASSIC_COS_API_KEY": "cos-key"},
		"no classic":    {"CLASSIC_COS_INSTANCE": "guid-1", "CLASSIC_COS_API_KEY": "cos-key"},
	} {
		_, _, err := ConfigFromEnv(env(e))
		if help.CodeOf(err) != "classic-settings-incomplete" || strings.Contains(err.Error(), "cos-key") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
