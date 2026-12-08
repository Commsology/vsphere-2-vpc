// Copied from veeam-vpc-restore@14e0e58 cmd/vvrd/config_test.go; changed: the V2V_ names and the vCenter variables for the VBR ones; the missing-variable test checks that no value appears; V2V_MAX_MOVES for VVR_MAX_RESTORES; no restore-page defaults.

package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func fullEnv() map[string]string {
	return map[string]string{
		"IC_API_KEY": "key", "GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": "pw", "GOVC_THUMBPRINT": "AA:BB",
		"V2V_ACCESS_GROUP_ID": "AccessGroupId-1", "V2V_DATA_DIR": "/var/lib/v2vd",
	}
}

func TestConfigDefaults(t *testing.T) {
	c, err := loadConfig(env(fullEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8443" || c.MaxMoves != 10 || c.IAMURL != "https://iam.cloud.ibm.com" || c.DataDir != "/var/lib/v2vd" || c.AccessGroupID != "AccessGroupId-1" {
		t.Fatalf("%+v", c)
	}
}

func TestConfigListsEveryMissingVariableByName(t *testing.T) {
	// One variable is set, to a value that must never appear in the error.
	_, err := loadConfig(env(map[string]string{"GOVC_PASSWORD": "hunter2-do-not-print"}))
	if err == nil {
		t.Fatal("want error")
	}
	for _, name := range []string{"IC_API_KEY", "GOVC_URL", "GOVC_USERNAME", "GOVC_THUMBPRINT", "V2V_ACCESS_GROUP_ID"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
	if strings.Contains(err.Error(), "hunter2-do-not-print") {
		t.Fatalf("the error shows a value: %v", err)
	}
	if strings.Contains(err.Error(), "GOVC_PASSWORD") {
		t.Errorf("the error names GOVC_PASSWORD, which is set: %v", err)
	}
}

func vbrEnv(e map[string]string) map[string]string {
	e["VBR_URL"], e["VBR_USERNAME"], e["VBR_PASSWORD"] = "https://vbr.example:9419", "svc", "vbr-pw-do-not-print"
	return e
}

func TestConfigStartsWithOnlyVBR(t *testing.T) {
	e := vbrEnv(fullEnv())
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	if _, err := loadConfig(env(e)); err != nil {
		t.Fatal(err)
	}
}

func TestConfigStartsWithOnlyVCenter(t *testing.T) {
	if _, err := loadConfig(env(fullEnv())); err != nil {
		t.Fatal(err)
	}
}

func TestConfigStartsWithBothSources(t *testing.T) {
	if _, err := loadConfig(env(vbrEnv(fullEnv()))); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRefusesNoSource(t *testing.T) {
	e := fullEnv()
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "GOVC_URL") || !strings.Contains(err.Error(), "VBR_URL") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "no source") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigNamesIncompleteGroup(t *testing.T) {
	e := fullEnv()
	e["VBR_URL"], e["VBR_PASSWORD"] = "https://vbr.example:9419", "vbr-pw-do-not-print"
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "VBR_USERNAME") || strings.Contains(err.Error(), "VBR_PASSWORD") {
		t.Fatalf("vbr group: %v", err)
	}
	e = vbrEnv(fullEnv())
	delete(e, "GOVC_THUMBPRINT")
	_, err = loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "GOVC_THUMBPRINT") || strings.Contains(err.Error(), "GOVC_URL") {
		t.Fatalf("vcenter group: %v", err)
	}
	for _, v := range []string{"pw", "vbr-pw-do-not-print", "https://vbr.example:9419", "admin"} {
		if strings.Contains(err.Error(), v) {
			t.Fatalf("the error shows a value %q: %v", v, err)
		}
	}
}

func TestConfigRefusesBothVBRTLSSettings(t *testing.T) {
	e := vbrEnv(fullEnv())
	e["VBR_CA_FILE"], e["VBR_INSECURE_TLS"] = "/ca.pem", "true"
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "VBR_CA_FILE") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigNeedsAccessGroup(t *testing.T) {
	e := fullEnv()
	delete(e, "V2V_ACCESS_GROUP_ID")
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "V2V_ACCESS_GROUP_ID") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigReadsOptionalSettings(t *testing.T) {
	e := fullEnv()
	e["V2V_LISTEN"] = "127.0.0.1:9000"
	e["V2V_MAX_MOVES"] = "3"
	e["V2V_IAM_URL"] = "https://private.iam.cloud.ibm.com/"
	e["V2V_TLS_CERT"], e["V2V_TLS_KEY"] = "/c.pem", "/k.pem"
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:9000" || c.MaxMoves != 3 || c.IAMURL != "https://private.iam.cloud.ibm.com" || c.TLSCert != "/c.pem" || c.TLSKey != "/k.pem" {
		t.Fatalf("%+v", c)
	}
}

func TestConfigRefusesBadMaxMoves(t *testing.T) {
	for _, v := range []string{"0", "-1", "two"} {
		e := fullEnv()
		e["V2V_MAX_MOVES"] = v
		if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "V2V_MAX_MOVES") {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestConfigPrivateEndpointsSwitchIAM(t *testing.T) {
	e := fullEnv()
	e["V2V_PRIVATE_ENDPOINTS"] = "true"
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if !c.PrivateEndpoints || c.IAMURL != "https://private.iam.cloud.ibm.com" {
		t.Fatalf("%+v", c)
	}
}

func TestConfigDataDirDefaultsToTheHomeFolderTheCLIUses(t *testing.T) {
	t.Setenv("HOME", "/home/someone")
	e := fullEnv()
	delete(e, "V2V_DATA_DIR")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != "/home/someone/.v2v" {
		t.Fatalf("DataDir = %q", c.DataDir)
	}
}

// A VBR_INSECURE_TLS that is not true or false is refused at start, so a typo cannot leave certificate checks on while
// the operator believes they are off (#122).
func TestConfigRefusesAnInsecureTLSValueThatIsNotABoolean(t *testing.T) {
	e := vbrEnv(fullEnv())
	e["VBR_INSECURE_TLS"] = "yes"
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "VBR_INSECURE_TLS") || strings.Contains(err.Error(), "vbr-pw-do-not-print") {
		t.Fatalf("err %v", err)
	}
	e["VBR_INSECURE_TLS"] = "1"
	if _, err := loadConfig(env(e)); err != nil {
		t.Fatalf("1 is true: %v", err)
	}
}

// V2V_PRIVATE_ENDPOINTS follows the same rule as VBR_INSECURE_TLS: Go's boolean words work, anything else is refused
// at start, so a typo cannot leave API calls on the public addresses while the operator believes they are private (#129).
func TestConfigPrivateEndpointsUsesTheSameBooleanRuleAsInsecureTLS(t *testing.T) {
	for v, want := range map[string]bool{"true": true, "TRUE": true, "1": true, "false": false, "0": false} {
		e := fullEnv()
		e["V2V_PRIVATE_ENDPOINTS"] = v
		c, err := loadConfig(env(e))
		if err != nil || c.PrivateEndpoints != want {
			t.Errorf("%q: %+v %v", v, c, err)
		}
	}
	for _, v := range []string{"yes", "on", "ture"} {
		e := fullEnv()
		e["V2V_PRIVATE_ENDPOINTS"] = v
		if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "V2V_PRIVATE_ENDPOINTS must be true or false") {
			t.Errorf("%q: %v", v, err)
		}
	}
}

// Review minor 10: a web move with a blank Tags field made untagged resources; v2vd now offers default tags.
func TestConfigReadsDefaultTags(t *testing.T) {
	e := fullEnv()
	e["V2V_DEFAULT_TAGS"] = " project:vsphere-2-vpc, owner:ops ,"
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.DefaultTags, "|") != "project:vsphere-2-vpc|owner:ops" {
		t.Fatalf("%q", c.DefaultTags)
	}
	if got := settingsOf(c).DefaultTags; strings.Join(got, "|") != "project:vsphere-2-vpc|owner:ops" {
		t.Fatalf("settings answer %q", got)
	}
	c, _ = loadConfig(env(fullEnv()))
	if len(c.DefaultTags) != 0 || len(settingsOf(c).DefaultTags) != 0 {
		t.Fatal("no setting means no default tags")
	}
}

func hypervEnv(e map[string]string) map[string]string {
	e["HYPERV_URL"], e["HYPERV_USERNAME"], e["HYPERV_PASSWORD"], e["HYPERV_SHARE"] = "https://hv.example:5986/wsman", "Administrator", "hv-pw-do-not-print", `\\hv.example\VMShare`
	return e
}

func TestConfigStartsWithOnlyHyperV(t *testing.T) {
	e := hypervEnv(fullEnv())
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	c, err := loadConfig(env(e))
	if err != nil || !c.HyperVSet {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestConfigNamesWhatAPartialHyperVGroupLacksAndNeverItsValues(t *testing.T) {
	e := fullEnv()
	e["HYPERV_URL"], e["HYPERV_PASSWORD"] = "https://hv.example:5986/wsman", "hv-pw-do-not-print"
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "HYPERV_USERNAME") || !strings.Contains(err.Error(), "HYPERV_SHARE") || strings.Contains(err.Error(), "hv-pw-do-not-print") {
		t.Fatalf("%v", err)
	}
	e = hypervEnv(fullEnv())
	e["HYPERV_CA_FILE"], e["HYPERV_INSECURE_TLS"] = "/ca.pem", "true"
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "HYPERV_CA_FILE") {
		t.Fatalf("%v", err)
	}
}

func TestConfigNoSourceMessageNamesTheHyperVSettings(t *testing.T) {
	e := fullEnv()
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "HYPERV_URL") {
		t.Fatalf("%v", err)
	}
}

func ocpvEnv(e map[string]string) map[string]string {
	e["OCPV_API_URL"], e["OCPV_TOKEN"] = "https://api.sno.example:6443", "ocpv-token-do-not-print"
	return e
}

func TestConfigStartsWithOnlyOCPV(t *testing.T) {
	e := ocpvEnv(fullEnv())
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	c, err := loadConfig(env(e))
	if err != nil || !c.OCPVSet {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestConfigNamesWhatAPartialOCPVGroupLacksAndNeverItsValues(t *testing.T) {
	e := fullEnv()
	e["OCPV_TOKEN"] = "ocpv-token-do-not-print"
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "OCPV_API_URL") || strings.Contains(err.Error(), "ocpv-token-do-not-print") {
		t.Fatalf("%v", err)
	}
	e = ocpvEnv(fullEnv())
	e["OCPV_CA_FILE"], e["OCPV_INSECURE_TLS"] = "/ca.pem", "true"
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "OCPV_CA_FILE") {
		t.Fatalf("%v", err)
	}
}

func TestConfigNoSourceMessageNamesTheOCPVSettings(t *testing.T) {
	e := fullEnv()
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	if _, err := loadConfig(env(e)); err == nil || !strings.Contains(err.Error(), "OCPV_API_URL") {
		t.Fatalf("%v", err)
	}
}
