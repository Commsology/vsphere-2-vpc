package main

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

type legacyCase struct {
	name string
	env  map[string]string
}

func without(e map[string]string, names ...string) map[string]string {
	for _, n := range names {
		delete(e, n)
	}
	return e
}

func with(e map[string]string, kv ...string) map[string]string {
	for i := 0; i+1 < len(kv); i += 2 {
		e[kv[i]] = kv[i+1]
	}
	return e
}

var govcNames = []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"}

// legacyCases are the environments of the existing settings tests, and some faults together, with only the legacy
// variables and no sources file.
func legacyCases() []legacyCase {
	return []legacyCase{
		{"full", fullEnv()},
		{"only one password set", map[string]string{"GOVC_PASSWORD": "hunter2-do-not-print"}},
		{"nothing set", map[string]string{}},
		{"only vbr", without(vbrEnv(fullEnv()), govcNames...)},
		{"vcenter and vbr", vbrEnv(fullEnv())},
		{"no source", without(fullEnv(), govcNames...)},
		{"partial vbr", with(fullEnv(), "VBR_URL", "https://vbr.example:9419", "VBR_PASSWORD", "vbr-pw-do-not-print")},
		{"partial vcenter with vbr", without(vbrEnv(fullEnv()), "GOVC_THUMBPRINT")},
		{"both vbr tls", with(vbrEnv(fullEnv()), "VBR_CA_FILE", "/ca.pem", "VBR_INSECURE_TLS", "true")},
		{"no access group", without(fullEnv(), "V2V_ACCESS_GROUP_ID")},
		{"bad max moves", with(fullEnv(), "V2V_MAX_MOVES", "two")},
		{"bad vbr insecure", with(vbrEnv(fullEnv()), "VBR_INSECURE_TLS", "yes")},
		{"bad private endpoints", with(fullEnv(), "V2V_PRIVATE_ENDPOINTS", "on")},
		{"only hyperv", without(hypervEnv(fullEnv()), govcNames...)},
		{"partial hyperv", with(fullEnv(), "HYPERV_URL", "https://hv.example:5986/wsman", "HYPERV_PASSWORD", "hv-pw-do-not-print")},
		{"both hyperv tls", with(hypervEnv(fullEnv()), "HYPERV_CA_FILE", "/ca.pem", "HYPERV_INSECURE_TLS", "true")},
		{"bad hyperv share", with(hypervEnv(fullEnv()), "HYPERV_SHARE", "share")},
		{"bad hyperv url", with(hypervEnv(fullEnv()), "HYPERV_URL", "http://hv.example")},
		{"bad hyperv smb", with(hypervEnv(fullEnv()), "HYPERV_SMB_NO_ENCRYPTION", "maybe")},
		{"only ocpv", without(ocpvEnv(fullEnv()), govcNames...)},
		{"partial ocpv", with(fullEnv(), "OCPV_TOKEN", "ocpv-token-do-not-print")},
		{"both ocpv tls", with(ocpvEnv(fullEnv()), "OCPV_CA_FILE", "/ca.pem", "OCPV_INSECURE_TLS", "true")},
		{"bad ocpv url", with(ocpvEnv(fullEnv()), "OCPV_API_URL", "https://api.example:6443/path")},
		{"every fault at once", map[string]string{"V2V_PRIVATE_ENDPOINTS": "on", "V2V_MAX_MOVES": "0", "GOVC_URL": "vc.example",
			"VBR_URL": "https://vbr.example", "VBR_INSECURE_TLS": "yes", "HYPERV_SHARE": "x", "OCPV_TOKEN": "tok-do-not-print"}},
		{"sources file variable empty", with(fullEnv(), "V2V_SOURCES_FILE", "")},
	}
}

// With only the legacy variables and no sources file, loadConfig gives byte for byte the errors, and the codes, it
// gave before sources were named (acceptance 1). The texts were taken from main at 8b7dad4f.
func TestLegacyOnlyErrorsAreByteIdentical(t *testing.T) {
	golden := map[string][2]string{}
	for _, g := range legacyGolden {
		golden[g[0]] = [2]string{g[1], g[2]}
	}
	for _, c := range legacyCases() {
		want, ok := golden[c.name]
		if !ok {
			t.Errorf("%s: no golden text", c.name)
			continue
		}
		_, err := loadConfig(env(c.env))
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want[0] || help.CodeOf(err) != want[1] {
			t.Errorf("%s:\n got %q (%s)\nwant %q (%s)", c.name, got, help.CodeOf(err), want[0], want[1])
		}
	}
}
