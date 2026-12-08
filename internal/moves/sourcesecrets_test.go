package moves

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// oneOfEachKind is a sources file with a named source of every kind.
const oneOfEachKind = `sources:
  - {name: vc-b, kind: vcenter, url: 'https://vc-b.example/sdk', thumbprint: AA}
  - {name: vbr-b, kind: vbr, url: 'https://vbr-b.example:9419'}
  - {name: hv-b, kind: hyperv, url: 'https://hv-b.example:5986/wsman', share: '\\hv-b\s'}
  - {name: oc-b, kind: ocpv, url: 'https://api.b.example:6443'}
`

// secretOfKind is the login value each named source's test quotes: a password, or the cluster's token.
var secretOfKind = map[string]string{"vc-b": "vc-b p/w&1", "vbr-b": "vbr-b p/w&2", "hv-b": "hv-b p/w&3", "oc-b": "oc-b tok/en&4"}

// sourceEnv is a getenv with the sources file and every named source's login, and no legacy source.
func sourceEnv(t *testing.T, secrets map[string]string) map[string]string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sources.yaml")
	if err := os.WriteFile(p, []byte(oneOfEachKind), 0o600); err != nil {
		t.Fatal(err)
	}
	e := map[string]string{"V2V_SOURCES_FILE": p, "IC_API_KEY": "ic-key"}
	for name, v := range secrets {
		e[sources.LoginVar(name, sources.UsernamePart)] = "user-" + name
		if name == "oc-b" {
			e[sources.LoginVar(name, sources.TokenPart)] = v
		} else {
			e[sources.LoginVar(name, sources.PasswordPart)] = v
		}
	}
	return e
}

func loadSet(t *testing.T, e map[string]string) *sources.Set {
	t.Helper()
	s, err := sources.Load(func(k string) string { return e[k] }, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Every filter built from a getenv alone (the command line's, a local export's, the base of v2vd's) hides each named
// source's login, in every form it can take in a URL or a quoted error.
func TestSecretValuesHideTheLoginOfEveryNamedSource(t *testing.T) {
	e := sourceEnv(t, secretOfKind)
	redact := Redactor(func(k string) string { return e[k] })
	for name, v := range secretOfKind {
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v), url.User(v).String()} {
			text := "error from " + name + ": login " + form + " refused"
			if got := redact(text); strings.Contains(got, form) || !strings.Contains(got, "****") {
				t.Errorf("%s: form %q survived: %q", name, form, got)
			}
		}
	}
}

// The filter of a move's logs reads the sources in force at each call, so a login a reload brings in is hidden at once.
func TestSecretFilterReadsTheSourcesInForceAtEachCall(t *testing.T) {
	h := sources.NewHolder(nil)
	filter := SecretFilter(func(string) string { return "" }, h)
	if got := filter("nothing to hide"); got != "nothing to hide" {
		t.Fatalf("%q", got)
	}
	for name, v := range secretOfKind {
		e := sourceEnv(t, map[string]string{name: v})
		for other := range secretOfKind {
			if other != name {
				e[sources.LoginVar(other, sources.UsernamePart)] = "u"
				e[sources.LoginVar(other, sources.PasswordPart)] = "other-pw"
				e[sources.LoginVar(other, sources.TokenPart)] = "other-token"
			}
		}
		h.Swap(loadSet(t, e))
		text := "error from " + name + ": " + v + " and " + url.QueryEscape(v)
		if got := filter(text); strings.Contains(got, v) || strings.Contains(got, url.QueryEscape(v)) {
			t.Errorf("%s: the login survived: %q", name, got)
		}
	}
}

// The real systems carry one holder of the sources in force, shared by every engine they build, for v2vd to fill.
func TestDefaultDepsCarryAHolderOfTheSourcesInForce(t *testing.T) {
	if DefaultDeps(t.TempDir()).Sources == nil {
		t.Fatal("no holder")
	}
}
