package runner

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// The runner's filter (job logs, v2vd's own log, refusals) hides each named source's login, read from the sources in
// force at each call, so a set put in force after the runner started is covered too; and the legacy cluster token.
func TestRunnerFilterHidesEveryNamedSourcesLoginReadAtEachCall(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sources.yaml")
	body := "sources:\n  - {name: vc-b, kind: vcenter, url: 'https://vc-b.example/sdk', thumbprint: AA}\n" +
		"  - {name: vbr-b, kind: vbr, url: 'https://vbr-b.example:9419'}\n" +
		"  - {name: hv-b, kind: hyperv, url: 'https://hv-b.example:5986/wsman', share: '\\\\hv-b\\s'}\n" +
		"  - {name: oc-b, kind: ocpv, url: 'https://api.b.example:6443'}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"vc-b": "vc-b p/w&1", "vbr-b": "vbr-b p/w&2", "hv-b": "hv-b p/w&3", "oc-b": "oc-b tok/en&4"}
	e := map[string]string{"V2V_SOURCES_FILE": p}
	for name, v := range secrets {
		e[sources.LoginVar(name, sources.UsernamePart)] = "user-" + name
		e[sources.LoginVar(name, sources.PasswordPart)] = v
		e[sources.LoginVar(name, sources.TokenPart)] = v
	}
	set, err := sources.Load(func(k string) string { return e[k] }, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	held := sources.NewHolder(nil)
	r := New(context.Background(), Config{Moves: moves.Deps{Getenv: func(k string) string {
		if k == "OCPV_TOKEN" {
			return "legacy-cluster-token"
		}
		return ""
	}, Sources: held}})
	defer func() { r.Terminate(); r.Wait() }()
	if got := r.redact("token legacy-cluster-token"); strings.Contains(got, "legacy-cluster-token") {
		t.Errorf("the legacy cluster token survived: %q", got)
	}
	held.Swap(set)
	for name, v := range secrets {
		text := "error from " + name + ": " + v + " or " + url.QueryEscape(v)
		if got := r.redact(text); strings.Contains(got, v) || strings.Contains(got, url.QueryEscape(v)) {
			t.Errorf("%s: the login survived: %q", name, got)
		}
	}
}
