package cli

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const namedSources = "sources:\n  - {name: vc-b, kind: vcenter, url: 'https://vc-b.example/sdk', thumbprint: AA}\n" +
	"  - {name: vbr-b, kind: vbr, url: 'https://vbr-b.example:9419'}\n" +
	"  - {name: hv-b, kind: hyperv, url: 'https://hv-b.example:5986/wsman', share: '\\\\hv-b\\s'}\n" +
	"  - {name: oc-b, kind: ocpv, url: 'https://api.b.example:6443'}\n"

var namedSecrets = map[string]string{"vc-b": "vc-b p/w&1", "vbr-b": "vbr-b p/w&2", "hv-b": "hv-b p/w&3", "oc-b": "oc-b tok/en&4"}

// loginVarOf is the variable that holds the secret of a named source: the token of the cluster, the password of the rest.
func loginVarOf(name string) string {
	if name == "oc-b" {
		return sources.LoginVar(name, sources.TokenPart)
	}
	return sources.LoginVar(name, sources.PasswordPart)
}

// A named source's login quoted in an error never reaches the terminal: the command line's filter learns it from the
// sources file and the variables, for each kind.
func TestNoNamedSourcesLoginInOutput(t *testing.T) {
	for name, v := range namedSecrets {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := filepath.Join(h.dir, "sources.yaml")
			if err := os.WriteFile(p, []byte(namedSources), 0o600); err != nil {
				t.Fatal(err)
			}
			h.env = map[string]string{"V2V_SOURCES_FILE": p, loginVarOf(name): v}
			quoted := "login to " + name + " with " + v + " (" + url.QueryEscape(v) + ") refused"
			saveRecord(t, h.dir, store.Record{ID: "m6", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}},
				Outcome: store.Outcome{Status: store.StatusFailed, Error: quoted}})
			_, out := h.run("move", "status", "m6")
			if !strings.Contains(out, "login to "+name) {
				t.Fatalf("the error is not shown:\n%s", out)
			}
			if strings.Contains(out, v) || strings.Contains(out, url.QueryEscape(v)) {
				t.Errorf("the login was printed:\n%s", out)
			}
		})
	}
}

// A local export takes each named source's login from v2vd's settings file, even with no sources file to read, and an
// install whose only secrets are named sources' logins can export.
func TestMoveExportLocalHidesEveryNamedSourcesLogin(t *testing.T) {
	for name, v := range namedSecrets {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.env = map[string]string{"IC_API_KEY": "", "GOVC_PASSWORD": "", "VBR_PASSWORD": "", "GOVC_URL": ""}
			quoted := "login to " + name + " with " + v + " refused"
			if err := store.NewFileStore(h.dir).SaveRecord(store.Record{ID: "m1", Warnings: []string{quoted},
				Outcome: store.Outcome{Status: store.StatusFailed, Error: quoted}}); err != nil {
				t.Fatal(err)
			}
			envFile := filepath.Join(t.TempDir(), "v2vd.env")
			content := "V2V_SOURCES_FILE=/nowhere/v2vd-sources.yaml\n" + sources.LoginVar(name, sources.UsernamePart) + "=\"user\"\n" + loginVarOf(name) + "=\"" + v + "\"\n"
			if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "x.tar.gz")
			if code, text := h.run("move", "export", "--output", out, "--env-file", envFile); code != 0 {
				t.Fatalf("exit %d: %s", code, text)
			}
			files := untarFile(t, out)
			j, _ := json.Marshal(v)
			for _, f := range []string{"m1/record.json", "m1/summary.txt"} {
				if files[f] == "" || strings.Contains(files[f], v) || strings.Contains(files[f], strings.Trim(string(j), `"`)) || !strings.Contains(files[f], "****") {
					t.Errorf("%s:\n%s", f, files[f])
				}
			}
		})
	}
}
