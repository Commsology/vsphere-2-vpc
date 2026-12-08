// Copied from veeam-vpc-restore@14e0e58 deploy/deploy_test.go; changed: the forbidden words, a test that make test does
// not need Terraform.
package deploy

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The IBM Cloud key and the source logins must never be Terraform variables: a variable value reaches the state file
// and the plan, in plain text. They are given to the control VSI after apply with v2v-set-credentials.
func TestNoVariableCanCarryACredential(t *testing.T) {
	raw, err := os.ReadFile("terraform/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(?m)^variable "([^"]+)"`).FindAllStringSubmatch(string(raw), -1) {
		name := m[1]
		if name == "ssh_key_name" {
			continue // the name of an existing public key, not a secret
		}
		if regexp.MustCompile(`key|password|secret|token|username|login|credential`).MatchString(name) {
			t.Errorf("variable %q looks like a credential; it must be given to the control VSI after apply instead", name)
		}
	}
	if strings.Contains(string(raw), "sensitive") {
		t.Error("a sensitive variable still lands in state; there should be none")
	}
}

func TestStateAndValuesAreIgnoredByGit(t *testing.T) {
	raw, err := os.ReadFile("../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"*.tfstate", "*.tfstate.*", ".terraform/", ".terraform.lock.hcl", "*.tfvars", "!*.tfvars.example"} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want) + `$`).Match(raw) {
			t.Errorf(".gitignore does not list %s", want)
		}
	}
}

// go test ./... must pass on a machine without Terraform, so the test target must not run it.
func TestMakeTestDoesNotNeedTerraform(t *testing.T) {
	raw, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]string{}
	var cur string
	for _, l := range strings.Split(string(raw), "\n") {
		if m := regexp.MustCompile(`^([a-z0-9-]+):(.*)$`).FindStringSubmatch(l); m != nil {
			cur = m[1]
			rules[cur] = m[2] + "\n"
		} else if cur != "" && strings.HasPrefix(l, "\t") {
			rules[cur] += l + "\n"
		}
	}
	if strings.Contains(rules["test"], "terraform") || strings.Contains(rules["test"], "tf-test") {
		t.Errorf("the test target must not name terraform or tf-test:\n%s", rules["test"])
	}
	tf, ok := rules["tf-test"]
	if !ok {
		t.Fatal("the Makefile has no tf-test target")
	}
	for _, want := range []string{"cd deploy/terraform", "terraform init -backend=false", "terraform validate", "terraform test"} {
		if !strings.Contains(tf, want) {
			t.Errorf("tf-test lacks %q:\n%s", want, tf)
		}
	}
}

// A secret must not be written by the module itself anywhere but into a variable-free place: the module has no
// resource or local that names a credential setting.
func TestModuleNeverNamesACredentialSetting(t *testing.T) {
	for _, f := range []string{"main.tf", "variables.tf", "outputs.tf", "templates/control.yaml.tftpl"} {
		raw, err := os.ReadFile("terraform/" + f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(raw), "\n") {
			if regexp.MustCompile(`(IC_API_KEY|GOVC_PASSWORD|VBR_PASSWORD|GOVC_USERNAME|VBR_USERNAME|HYPERV_USERNAME|HYPERV_PASSWORD|OCPV_TOKEN|CLASSIC_API_KEY)=`).MatchString(l) && !strings.Contains(l, "v2v-set-credentials") {
				t.Errorf("%s:%d names a credential setting: %s", f, i+1, l)
			}
		}
	}
}

// cloud-init uses user data as cloud-config only when its first line is #cloud-config, so the copy line goes second.
func TestUserDataTemplatesStartWithCloudConfig(t *testing.T) {
	for _, f := range []string{"terraform/templates/control.yaml.tftpl", "worker-image/build.yaml.tftpl"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(raw), "#cloud-config\n") {
			t.Errorf("%s must start with #cloud-config", f)
		}
	}
}

// Every Hyper-V and OpenShift Virtualization setting that is not a login has a variable and a line in the settings
// file; the logins (HYPERV_USERNAME, HYPERV_PASSWORD, OCPV_TOKEN) have neither, because a variable reaches the state.
func TestHyperVAndOCPVSettingsHaveVariablesAndLinesButTheLoginsDoNot(t *testing.T) {
	tmpl, err := os.ReadFile("terraform/templates/control.yaml.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	vars, err := os.ReadFile("terraform/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	for setting, variable := range map[string]string{
		"HYPERV_URL": "hyperv_url", "HYPERV_SHARE": "hyperv_share", "HYPERV_CA_FILE": "hyperv_ca_pem",
		"HYPERV_INSECURE_TLS": "hyperv_insecure_tls", "HYPERV_SMB_NO_ENCRYPTION": "hyperv_smb_no_encryption",
		"OCPV_API_URL": "ocpv_api_url", "OCPV_CA_FILE": "ocpv_ca_pem", "OCPV_INSECURE_TLS": "ocpv_insecure_tls",
	} {
		if !strings.Contains(string(tmpl), "      "+setting+"=") {
			t.Errorf("the settings file template does not write %s", setting)
		}
		if !strings.Contains(string(vars), `variable "`+variable+`"`) {
			t.Errorf("variables.tf has no %s for %s", variable, setting)
		}
	}
	for _, login := range []string{"HYPERV_USERNAME", "HYPERV_PASSWORD", "OCPV_TOKEN"} {
		if strings.Contains(string(tmpl), login) || strings.Contains(string(vars), login) {
			t.Errorf("%s must not be set through Terraform", login)
		}
	}
}

// The Classic source's one setting that is not a login has a variable and a line in the settings file; its API key has
// neither, because a variable reaches the state.
func TestClassicSourceHasItsSettingButNotItsKeyInTerraform(t *testing.T) {
	tmpl, err := os.ReadFile("terraform/templates/control.yaml.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	vars, err := os.ReadFile("terraform/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tmpl), "      CLASSIC_ALLOW_RESCUE=") {
		t.Error("the settings file template does not write CLASSIC_ALLOW_RESCUE")
	}
	for _, v := range []string{"classic_source", "classic_allow_rescue"} {
		if !strings.Contains(string(vars), `variable "`+v+`"`) {
			t.Errorf("variables.tf has no %s", v)
		}
	}
	if strings.Contains(string(tmpl), "CLASSIC_API_KEY") || strings.Contains(string(vars), "CLASSIC_API_KEY") {
		t.Error("CLASSIC_API_KEY must not be set through Terraform")
	}
}
