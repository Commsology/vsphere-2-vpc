package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// namedSourceSet is a set with a named source of every kind, each with its login, besides the legacy vCenter.
func namedSourceSet(t *testing.T, secrets map[string]string) *sources.Set {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sources.yaml")
	body := "sources:\n  - {name: vc-b, kind: vcenter, url: 'https://vc-b.example/sdk', thumbprint: AA}\n" +
		"  - {name: vbr-b, kind: vbr, url: 'https://vbr-b.example:9419'}\n" +
		"  - {name: hv-b, kind: hyperv, url: 'https://hv-b.example:5986/wsman', share: '\\\\hv-b\\s'}\n" +
		"  - {name: oc-b, kind: ocpv, url: 'https://api.b.example:6443'}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	e := map[string]string{"V2V_SOURCES_FILE": p}
	for name, v := range secrets {
		e[sources.LoginVar(name, sources.UsernamePart)] = "user-" + name
		e[sources.LoginVar(name, sources.PasswordPart)] = v
		e[sources.LoginVar(name, sources.TokenPart)] = v
	}
	s, err := sources.Load(func(k string) string { return e[k] }, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// One test for each kind: a login value of a named source, quoted in an error from that source, is hidden in the API's
// error answer, in the move record the API answers, and in the record and the summary of the export. The sources are
// put in force after the API is made, as a reload does, so the filter reads them at each call.
func TestANamedSourcesLoginQuotedInAnErrorNeverLeavesTheAPI(t *testing.T) {
	secrets := map[string]string{"vc-b": "vc-b p/w&1", "vbr-b": "vbr-b p/w&2", "hv-b": "hv-b p/w&3", "oc-b": "oc-b tok/en&4"}
	kinds := map[string]plan.Plan{
		"vc-b":  {Version: 1, VM: plan.Source{VCenter: "https://vc-b.example/sdk", MoRef: "vm-12", Name: "web01"}},
		"vbr-b": {Version: 1, Kind: plan.SourceVeeam, Backup: &plan.Backup{Machine: "web01"}},
		"hv-b":  {Version: 1, Kind: plan.SourceHyperV, HyperV: &plan.HyperV{VM: "web01"}},
		"oc-b":  {Version: 1, Kind: plan.SourceOCPV, OCPV: &plan.OCPV{Namespace: "apps", VM: "web01"}},
	}
	for name, p := range kinds {
		t.Run(name, func(t *testing.T) {
			v := secrets[name]
			// a JSON answer writes & as \u0026, so the JSON form is searched for as well as the text forms
			j, _ := json.Marshal(v)
			forms := []string{v, url.QueryEscape(v), url.PathEscape(v), strings.Trim(string(j), `"`)}
			quoted := "login to " + name + " as user-" + name + " with " + v + " (" + url.QueryEscape(v) + ", " + url.PathEscape(v) + ") refused"
			e := newEnv(t, 0)
			held := sources.NewHolder(nil)
			e.deps.Sources = held
			e.deps.Moves.ListVMs = func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
				return nil, errors.New(quoted)
			}
			e.h = New(e.deps)
			held.Swap(namedSourceSet(t, secrets))
			p.Target = plan.Target{Region: "eu-de"}
			rec := store.Record{ID: "m1", Plan: p, Warnings: []string{quoted}}
			rec.Outcome = store.Outcome{Status: store.StatusFailed, FailedStep: "connect", Error: quoted}
			if err := e.st.SaveRecord(rec); err != nil {
				t.Fatal(err)
			}
			answers := map[string]string{"error answer": get(e.h, "/vsphere/vms").Body.String(), "move record": get(e.h, "/moves/m1").Body.String()}
			files := untar(t, get(e.h, "/moves/export"))
			answers["export record"], answers["export summary"] = files["m1/record.json"], files["m1/summary.txt"]
			for what, text := range answers {
				if text == "" {
					t.Errorf("no %s", what)
					continue
				}
				for _, f := range forms {
					if strings.Contains(text, f) {
						t.Errorf("the %s holds %q:\n%s", what, f, text)
					}
				}
				if !strings.Contains(text, "****") {
					t.Errorf("the %s is not the filtered text:\n%s", what, text)
				}
			}
		})
	}
}
