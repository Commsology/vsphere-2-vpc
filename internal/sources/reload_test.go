package sources

import (
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestParseEnvFileReadsWhatSystemdReads(t *testing.T) {
	text := "# a comment\n; another\n\nIC_API_KEY=k\nGOVC_PASSWORD=\"p\\\"w\\\\x\"\nV2V_SRC_A_TOKEN='single'\n  V2V_LISTEN = :8443  \nexport_LIKE=a=b\n"
	got, err := ParseEnvFile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"IC_API_KEY": "k", "GOVC_PASSWORD": `p"w\x`, "V2V_SRC_A_TOKEN": "single", "V2V_LISTEN": ":8443", "export_LIKE": "a=b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

// systemd ignores a line with no "=", keeps a backslash in double quotes before any character other than " \ ` and $,
// and reads a backslash outside quotes as keeping the character after it (systemd.exec(5), EnvironmentFile=).
func TestParseEnvFileReadsBackslashesAndStrayLinesAsSystemdDoes(t *testing.T) {
	text := "a stray line\nHYPERV_USERNAME=\"CORP\\Administrator\"\nQ2=\"CORP\\\\Admin \\$x\"\nU1=CORP\\\\Admin\nU2=CORP\\Admin\n"
	got, err := ParseEnvFile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"HYPERV_USERNAME": `CORP\Administrator`, "Q2": `CORP\Admin $x`, "U1": `CORP\Admin`, "U2": `CORPAdmin`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestParseEnvFileNamesTheLineOfAFaultAndNeverItsText(t *testing.T) {
	_, err := ParseEnvFile([]byte("GOVC_PASSWORD=\"never-closed-secret\n"))
	if help.CodeOf(err) != "env-file-invalid" || strings.Contains(err.Error(), "secret") {
		t.Fatalf("%v", err)
	}
}

func TestIsSourceVarTakesTheSourceVariablesAndTheSourcesFileOnly(t *testing.T) {
	for _, n := range []string{"GOVC_URL", "VBR_PASSWORD", "HYPERV_SHARE", "OCPV_TOKEN", "V2V_SRC_A_TOKEN", FileVar} {
		if !IsSourceVar(n) {
			t.Errorf("%s is a source variable", n)
		}
	}
	for _, n := range []string{"IC_API_KEY", "V2V_LISTEN", "V2V_MAX_MOVES", "V2V_ACCESS_GROUP_ID", "V2V_TLS_CERT", EnvFileVar, "V2V_DATA_DIR"} {
		if IsSourceVar(n) {
			t.Errorf("%s needs a restart", n)
		}
	}
}

func TestReloadEnvTakesSourceVariablesFromTheFileOnly(t *testing.T) {
	base := env(map[string]string{"GOVC_PASSWORD": "old", "GOVC_URL": "vc-old", "V2V_LISTEN": ":1", "IC_API_KEY": "start-key"})
	get := ReloadEnv(map[string]string{"GOVC_PASSWORD": "new", "IC_API_KEY": "file-key"}, base)
	if get("GOVC_PASSWORD") != "new" || get("GOVC_URL") != "" {
		t.Fatalf("source variables: %q %q", get("GOVC_PASSWORD"), get("GOVC_URL"))
	}
	if get("V2V_LISTEN") != ":1" || get("IC_API_KEY") != "start-key" {
		t.Fatal("other settings come from the process until a restart")
	}
}

func TestNeedsRestartNamesEachChangedSettingOnce(t *testing.T) {
	start := map[string]string{"V2V_MAX_MOVES": "10", "IC_API_KEY": "a", "V2V_LISTEN": ":1", "GOVC_PASSWORD": "x"}
	now := map[string]string{"V2V_MAX_MOVES": "12", "IC_API_KEY": "a", "V2V_TLS_CERT": "/c", "GOVC_PASSWORD": "y"}
	got := NeedsRestart(start, now)
	if !reflect.DeepEqual(got, []string{"V2V_LISTEN", "V2V_MAX_MOVES", "V2V_TLS_CERT"}) {
		t.Fatal(got)
	}
}

const reloadFile = "/etc/v2vd-sources.yaml"

func loadBody(t *testing.T, e map[string]string, body string) *Set {
	t.Helper()
	e = withFile(e)
	s, err := Load(env(e), file(reloadFile, body))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const lonParis = `sources:
  - {name: london-vc, kind: vcenter, url: https://vc-london.example.com/sdk, thumbprint: AB, default: true}
  - {name: paris-vc, kind: vcenter, url: https://vc-paris.example.com/sdk, thumbprint: CD}
`
const lonOnly = `sources:
  - {name: london-vc, kind: vcenter, url: https://vc-london.example.com/sdk, thumbprint: AB, default: true}
`

func TestCarryKeepsARemovedSourceWithRunningMovesAsRemoving(t *testing.T) {
	old := loadBody(t, withLogins(map[string]string{}, "london-vc", "paris-vc"), lonParis)
	next := loadBody(t, withLogins(map[string]string{}, "london-vc"), lonOnly)
	got := Carry(old, next, func(name string) bool { return name == "paris-vc" })
	p, ok := got.Get("paris-vc")
	if !ok || p.State != Removing || p.Default {
		t.Fatalf("%+v %v", p, ok)
	}
	if _, err := got.Resolve(VCenter, "paris-vc", ""); help.CodeOf(err) != "source-removing" {
		t.Fatalf("new work: %v", err)
	}
	if _, err := got.ResolveRecord("paris-vc", VCenter, "https://vc-paris.example.com/sdk"); err != nil {
		t.Fatalf("its running moves: %v", err)
	}
	if view := got.Env("paris-vc", env(nil)); view("GOVC_PASSWORD") != "login-of-paris-vc" {
		t.Fatalf("the carried source keeps its login: %q", view("GOVC_PASSWORD"))
	}
	if !contains(got.Secrets(), "login-of-paris-vc") {
		t.Fatal("the filters still hide the carried login")
	}
	if def, _ := got.Default(VCenter); def.Name != "london-vc" {
		t.Fatalf("default %s", def.Name)
	}
	none := Carry(old, next, func(string) bool { return false })
	if _, ok := none.Get("paris-vc"); ok || none != next {
		t.Fatal("a removed source with no running move goes at once")
	}
}

func TestCarryKeepsALegacySourcesOwnVariables(t *testing.T) {
	old, err := Load(env(legacyVCenter()), noFile)
	if err != nil {
		t.Fatal(err)
	}
	next := loadBody(t, withLogins(map[string]string{}, "london-vc"), lonOnly)
	got := Carry(old, next, func(string) bool { return true })
	view := got.Env("vcenter", env(map[string]string{"GOVC_PASSWORD": "from-process"}))
	if view("GOVC_PASSWORD") != secretPW {
		t.Fatalf("%q", view("GOVC_PASSWORD"))
	}
}

func TestALegacySourcesViewAnswersFromTheVariablesItWasLoadedFrom(t *testing.T) {
	s, err := Load(env(legacyVCenter()), noFile)
	if err != nil {
		t.Fatal(err)
	}
	view := s.Env("vcenter", env(map[string]string{"GOVC_PASSWORD": "stale-start-value", "IC_API_KEY": "k"}))
	if view("GOVC_PASSWORD") != secretPW || view("IC_API_KEY") != "k" {
		t.Fatalf("%q %q", view("GOVC_PASSWORD"), view("IC_API_KEY"))
	}
}

func TestResolveByAddressPrefersAnActiveSourceToOneBeingRemoved(t *testing.T) {
	old := loadBody(t, withLogins(map[string]string{}, "london-vc", "paris-vc"), lonParis)
	next := loadBody(t, withLogins(map[string]string{}, "london-vc", "paris-b"), lonOnly+
		"  - {name: paris-b, kind: vcenter, url: https://vc-paris.example.com/sdk, thumbprint: CD}\n")
	got := Carry(old, next, func(string) bool { return true })
	src, err := got.Resolve(VCenter, "", "https://vc-paris.example.com/sdk")
	if err != nil || src.Name != "paris-b" {
		t.Fatalf("%+v %v", src, err)
	}
}

func TestSweepDropsARemovingSourceWhenItsLastMoveEnds(t *testing.T) {
	old := loadBody(t, withLogins(map[string]string{}, "london-vc", "paris-vc"), lonParis)
	next := loadBody(t, withLogins(map[string]string{}, "london-vc"), lonOnly)
	carried := Carry(old, next, func(string) bool { return true })
	same, dropped := carried.Sweep(func(string) bool { return true })
	if same != carried || dropped != nil {
		t.Fatal("a source with a running move stays")
	}
	swept, dropped := carried.Sweep(func(string) bool { return false })
	if _, ok := swept.Get("paris-vc"); ok || !reflect.DeepEqual(dropped, []string{"paris-vc"}) {
		t.Fatalf("%v", dropped)
	}
	if _, ok := swept.Get("london-vc"); !ok {
		t.Fatal("an active source is never swept")
	}
	if contains(swept.Secrets(), "login-of-paris-vc") {
		t.Fatal("the dropped login stays in the filters")
	}
}

func TestChangesNamesAddedChangedAndRemovedSources(t *testing.T) {
	old := loadBody(t, withLogins(map[string]string{}, "london-vc", "paris-vc"), lonParis)
	e := withLogins(map[string]string{}, "london-vc", "berlin-vc")
	e[LoginVar("london-vc", PasswordPart)] = "a-new-password"
	next := loadBody(t, e, lonOnly+"  - {name: berlin-vc, kind: vcenter, url: https://vc-berlin.example.com/sdk, thumbprint: EF}\n")
	added, changed, removed := Changes(old, next)
	if !reflect.DeepEqual(added, []string{"berlin-vc"}) || !reflect.DeepEqual(changed, []string{"london-vc"}) || !reflect.DeepEqual(removed, []string{"paris-vc"}) {
		t.Fatalf("%v %v %v", added, changed, removed)
	}
	carried := Carry(old, next, func(string) bool { return true })
	added, changed, removed = Changes(carried, next)
	if added != nil || changed != nil || removed != nil {
		t.Fatalf("a source already being removed is not removed again: %v %v %v", added, changed, removed)
	}
}

func TestChangesSeesAChangedLegacyLogin(t *testing.T) {
	old, _ := Load(env(legacyVCenter()), noFile)
	e := legacyVCenter()
	e["GOVC_PASSWORD"] = "another"
	next, _ := Load(env(e), noFile)
	if _, changed, _ := Changes(old, next); !reflect.DeepEqual(changed, []string{"vcenter"}) {
		t.Fatal(changed)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// A running move keeps the login it started with, so the filters go on hiding a login a reload replaced.
func TestKeepSecretsHidesTheLoginsAReloadReplaced(t *testing.T) {
	old, _ := Load(env(legacyVCenter()), noFile)
	e := legacyVCenter()
	e["GOVC_PASSWORD"] = "another-do-not-print"
	next, _ := Load(env(e), noFile)
	got := next.KeepSecrets(old)
	if !contains(got.Secrets(), secretPW) || !contains(got.Secrets(), "another-do-not-print") {
		t.Fatal(got.Secrets())
	}
	if contains(next.Secrets(), secretPW) {
		t.Fatal("KeepSecrets changed the set it was called on")
	}
	if v := got.Env("vcenter", env(nil))("GOVC_PASSWORD"); v != "another-do-not-print" {
		t.Fatalf("a kept secret is for the filters only: %q", v)
	}
}

// The secrets of a set are everything the start-time filter hides (SecretsOf), read from the variables the set was loaded
// from: a reload that puts a login into GOVC_URL is hidden at once, though the process started without it.
func TestASetsSecretsHoldTheLoginOfALegacyURL(t *testing.T) {
	e := legacyVCenter()
	e["GOVC_URL"] = "https://admin:url-pw-do-not-print@vc.example/sdk"
	s, err := Load(env(e), noFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range SecretsOf(env(e), noFile) {
		if !contains(s.Secrets(), want) {
			t.Errorf("the set lacks %q, which the start-time filter hides", want)
		}
	}
	if !contains(s.Secrets(), "url-pw-do-not-print") {
		t.Fatal(s.Secrets())
	}
}
