package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sourcesYAML has every shape a sources file can take: block entries with the name first or not, one-line entries, a
// certificate block whose lines look like keys, and comments.
const sourcesYAML = `# v2vd sources
sources:
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example/sdk
    thumbprint: AB:CD
  - kind: "vcenter"
    name: "paris-vc"
    url: https://vc-paris.example/sdk
    thumbprint: 12:34
  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419', insecureTls: true}
  - name: hv2
    kind: hyperv
    url: https://hv2.example:5986/wsman
    share: '\\hv2\VMs'
  - name: oc-a
    kind: ocpv
    url: https://api.a.example:6443
    caPem: |
      -----BEGIN CERTIFICATE-----
      name: not-a-source
      kind: vcenter
      -----END CERTIFICATE-----
`

func writeSources(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "v2vd-sources.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A replacement of the control VSI keeps every named source's login, as it keeps the legacy ones.
func TestWriteEnvKeepsEveryNamedSourcesLogin(t *testing.T) {
	dir := realTempDir(t)
	data := filepath.Join(dir, "data", "etc", "v2vd.env")
	os.MkdirAll(filepath.Dir(data), 0o750)
	old := "VBR_URL=https://old:9419\nIC_API_KEY=\"k\"\nV2V_SRC_PARIS_VC_USERNAME=\"par\"\nV2V_SRC_PARIS_VC_PASSWORD=\"p w\\\"x\"\n" +
		"V2V_SRC_HV2_USERNAME=\"Administrator\"\nV2V_SRC_HV2_PASSWORD=\"hp\"\nV2V_SRC_OC_A_TOKEN=\"tok\"\nV2V_SOURCES_FILE=/old/sources.yaml\n"
	os.WriteFile(data, []byte(old), 0o600)
	runWriteEnv(t, dir)
	got, _ := os.ReadFile(data)
	for _, want := range []string{"VBR_URL=https://10.0.0.1:9419", `IC_API_KEY="k"`, `V2V_SRC_PARIS_VC_USERNAME="par"`, `V2V_SRC_PARIS_VC_PASSWORD="p w\"x"`,
		`V2V_SRC_HV2_USERNAME="Administrator"`, `V2V_SRC_HV2_PASSWORD="hp"`, `V2V_SRC_OC_A_TOKEN="tok"`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	// the sources file's name is a setting: it comes from the new settings, never from the old file
	if strings.Contains(string(got), "/old/sources.yaml") {
		t.Errorf("an old setting survived:\n%s", got)
	}
}

// v2vd refuses to start while a named source has no login, so v2v-ready.sh fails until each one is set, and names the
// variables, never a value.
func TestReadyNeedsTheLoginOfEveryNamedSource(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, sourcesYAML)
	base := "IC_API_KEY=\"sekret-key\"\nV2V_SOURCES_FILE=\"" + p + "\"\n"
	all := "V2V_SRC_LONDON_VC_USERNAME=lon\nV2V_SRC_LONDON_VC_PASSWORD=\"sekret-1\"\nV2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=\"sekret-2\"\n" +
		"V2V_SRC_LAB_VBR_USERNAME=svc\nV2V_SRC_LAB_VBR_PASSWORD=\"sekret-3\"\nV2V_SRC_HV2_USERNAME=adm\nV2V_SRC_HV2_PASSWORD=\"sekret-4\"\nV2V_SRC_OC_A_TOKEN=\"sekret-5\"\n"
	out, err := runReady(t, base)
	if err == nil {
		t.Fatalf("ready with no named source's login:\n%s", out)
	}
	for _, want := range []string{"V2V_SRC_LONDON_VC_USERNAME", "V2V_SRC_LONDON_VC_PASSWORD", "V2V_SRC_PARIS_VC_USERNAME", "V2V_SRC_PARIS_VC_PASSWORD",
		"V2V_SRC_LAB_VBR_USERNAME", "V2V_SRC_LAB_VBR_PASSWORD", "V2V_SRC_HV2_USERNAME", "V2V_SRC_HV2_PASSWORD", "V2V_SRC_OC_A_TOKEN"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not name %s:\n%s", want, out)
		}
	}
	for _, notWanted := range []string{"V2V_SRC_OC_A_PASSWORD", "V2V_SRC_LAB_VBR_TOKEN", "NOT_A_SOURCE"} {
		if strings.Contains(out, notWanted) {
			t.Errorf("output names %s:\n%s", notWanted, out)
		}
	}
	partial := strings.Replace(all, "V2V_SRC_HV2_PASSWORD=\"sekret-4\"\n", "", 1)
	if out, err := runReady(t, base+partial); err == nil || !strings.Contains(out, "V2V_SRC_HV2_PASSWORD") || strings.Contains(out, "V2V_SRC_HV2_USERNAME") {
		t.Errorf("one password missing: %v\n%s", err, out)
	}
	out, err = runReady(t, base+all)
	if err != nil {
		t.Errorf("not ready with every login set: %v\n%s", err, out)
	}
	if strings.Contains(out, "sekret") {
		t.Errorf("a value was printed:\n%s", out)
	}
	// a sources file named but not there stops v2vd, so it is not ready either
	if out, err := runReady(t, "IC_API_KEY=\"k\"\nV2V_SOURCES_FILE="+filepath.Join(dir, "missing.yaml")+"\n"); err == nil || !strings.Contains(out, "missing.yaml") {
		t.Errorf("a missing sources file: %v\n%s", err, out)
	}
}

func (r *credsRig) runArgs(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	ready, err := filepath.Abs(scripts + "v2v-ready.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{scripts + "v2v-set-credentials.sh"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(),
		"PATH="+r.bin+":"+os.Getenv("PATH"),
		"V2V_ENV="+filepath.Join(r.dir, "env"),
		"V2V_BIN="+filepath.Join(r.dir, "v2vd"),
		"V2V_READY="+ready,
		"V2V_START_WAIT=0", "V2V_RESTART_WAIT=0")
	cmd.Env = append(cmd.Env, rootEnv(t)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// With several sources of a kind and no --source, v2v-set-credentials stops, lists their names and changes nothing.
func TestSetCredentialsWithSeveralSourcesOfAKindAndNoSourceStopsAndListsThem(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, sourcesYAML)
	envText := "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nV2V_SOURCES_FILE=" + p + "\n"
	r := newCredsRig(t, envText, "", true, 0)
	out, err := r.runArgs(t, "u\nsekret-p\n", "vcenter")
	if err == nil {
		t.Fatalf("it went on:\n%s", out)
	}
	for _, want := range []string{"vcenter", "london-vc", "paris-vc", "--source"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not name %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "lab-vbr") || strings.Contains(out, "not-a-source") {
		t.Errorf("output names a source of another kind:\n%s", out)
	}
	if r.env() != envText || r.calls() != "" {
		t.Errorf("something changed: env %q, calls %q", r.env(), r.calls())
	}
}

// --source writes the named source's own variables, leaves the legacy ones alone, and starts v2vd when every login is set.
func TestSetCredentialsWithSourceWritesItsOwnVariables(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, "sources:\n  - {name: london-vc, kind: vcenter, url: 'https://vc-london.example/sdk', thumbprint: AB}\n  - {name: oc-a, kind: ocpv, url: 'https://api.a.example:6443'}\n")
	envText := "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"gp\"\nV2V_SOURCES_FILE=" + p + "\nV2V_SRC_OC_A_TOKEN=\"t\"\n"
	r := newCredsRig(t, envText, "", true, 0)
	out, err := r.runArgs(t, "lon-user\np\"w\\d $x\n", "vcenter", "--source", "london-vc")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, want := range []string{`V2V_SRC_LONDON_VC_USERNAME="lon-user"`, `V2V_SRC_LONDON_VC_PASSWORD="p\"w\\d $x"`, `GOVC_USERNAME="gu"`, `GOVC_PASSWORD="gp"`} {
		if !strings.Contains(got, want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(out, "lon-user") || strings.Contains(out, "p\"w") {
		t.Errorf("a value was printed:\n%s", out)
	}
	if !strings.Contains(r.calls(), "restart v2vd.service") {
		t.Errorf("v2vd was not started once every login was set:\n%s", r.calls())
	}
	// a cluster's login is its token
	out, err = r.runArgs(t, "new-token\n", "ocpv", "--source", "oc-a")
	if err != nil || !strings.Contains(r.env(), `V2V_SRC_OC_A_TOKEN="new-token"`) || strings.Count(r.env(), "V2V_SRC_OC_A_TOKEN=") != 1 {
		t.Errorf("%v\n%s\n%s", err, out, r.env())
	}
	// the legacy source by its name writes the legacy variables
	if out, err := r.runArgs(t, "gu2\ngp2\n", "vcenter", "--source", "vcenter"); err != nil || !strings.Contains(r.env(), `GOVC_USERNAME="gu2"`) {
		t.Errorf("%v\n%s\n%s", err, out, r.env())
	}
}

// One source of the kind and no --source: the legacy variables when it is the legacy source (or there is none, as
// today), and its own variables when it is a named one, since v2vd reads no legacy login for it.
func TestSetCredentialsWithOneSourceOfTheKindNeedsNoSource(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, "sources:\n  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419', insecureTls: true}\n")
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nV2V_SOURCES_FILE=\""+p+"\"\n", "", true, 0)
	if out, err := r.runArgs(t, "u\np\n", "vcenter"); err != nil || !strings.Contains(r.env(), `GOVC_USERNAME="u"`) {
		t.Errorf("the legacy vCenter: %v\n%s\n%s", err, out, r.env())
	}
	if out, err := r.runArgs(t, "svc\nvp\n", "vbr"); err != nil || !strings.Contains(r.env(), `V2V_SRC_LAB_VBR_USERNAME="svc"`) || !strings.Contains(r.env(), `V2V_SRC_LAB_VBR_PASSWORD="vp"`) {
		t.Errorf("the one named VBR: %v\n%s\n%s", err, out, r.env())
	}
	if strings.Contains(r.env(), "\nVBR_USERNAME=") {
		t.Errorf("a legacy VBR login was written for a named source:\n%s", r.env())
	}
	if out, err := r.runArgs(t, "hu\nhp\n", "hyperv"); err != nil || !strings.Contains(r.env(), `HYPERV_USERNAME="hu"`) {
		t.Errorf("no Hyper-V source: today's names: %v\n%s\n%s", err, out, r.env())
	}
}

// A --source that is not a source of the kind stops and lists the names of the kind; ibm takes no --source.
func TestSetCredentialsRefusesASourceThatIsNotOfTheKind(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, sourcesYAML)
	envText := "IC_API_KEY=\"k\"\nV2V_SOURCES_FILE=" + p + "\n"
	r := newCredsRig(t, envText, "", true, 0)
	for _, args := range [][]string{{"vcenter", "--source", "lab-vbr"}, {"vcenter", "--source", "nope"}, {"vcenter", "--source", "vcenter"}, {"vcenter", "--source"}} {
		out, err := r.runArgs(t, "u\np\n", args...)
		if err == nil || !strings.Contains(out, "london-vc") || !strings.Contains(out, "paris-vc") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := r.runArgs(t, "k\n", "ibm", "--source", "london-vc"); err == nil || !strings.Contains(out, "usage") {
		t.Errorf("ibm --source: %v\n%s", err, out)
	}
	if r.env() != envText {
		t.Errorf("the env file changed:\n%s", r.env())
	}
}

// A source that has left the sources file leaves its login in the env file. v2vd cannot write that file, so root's
// v2v-set-credentials forget removes it, through the safe writer, and nothing else.
func forgetRig(t *testing.T) (*credsRig, string) {
	t.Helper()
	dir := realTempDir(t)
	src := writeSources(t, dir, "sources:\n  - {name: london-vc, kind: vcenter, url: 'https://l.example/sdk', thumbprint: AB}\n  - {name: paris, kind: vcenter, url: 'https://p.example/sdk', thumbprint: CD}\n")
	envText := fullEnv + "V2V_SOURCES_FILE=\"" + src + "\"\n" +
		"V2V_SRC_LONDON_VC_USERNAME=\"lon\"\nV2V_SRC_LONDON_VC_PASSWORD=\"sekret-l\"\n" +
		"V2V_SRC_PARIS_USERNAME=\"par\"\nV2V_SRC_PARIS_PASSWORD=\"sekret-p\"\n" +
		"V2V_SRC_PARIS_VC_USERNAME=\"old\"\nV2V_SRC_PARIS_VC_PASSWORD=\"sekret-old\"\nV2V_SRC_OLD_OC_TOKEN=\"sekret-t\"\n"
	return newCredsRig(t, envText, "", true, 0), src
}

func TestForgetRemovesTheLoginOfASourceThatLeftTheFile(t *testing.T) {
	r, _ := forgetRig(t)
	out, err := r.runArgs(t, "", "forget", "paris-vc", "old-oc")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, gone := range []string{"V2V_SRC_PARIS_VC_", "V2V_SRC_OLD_OC_"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s survived:\n%s", gone, got)
		}
	}
	// the sources still in the file, and the legacy logins, are untouched; PARIS is not a prefix match of PARIS_VC
	for _, keep := range []string{"V2V_SRC_LONDON_VC_USERNAME", "V2V_SRC_LONDON_VC_PASSWORD", "V2V_SRC_PARIS_USERNAME", "V2V_SRC_PARIS_PASSWORD", "GOVC_PASSWORD", "IC_API_KEY", "VBR_PASSWORD", "V2V_SOURCES_FILE"} {
		if !strings.Contains(got, keep) {
			t.Errorf("%s was removed:\n%s", keep, got)
		}
	}
	if strings.Contains(out, "sekret") {
		t.Errorf("a value was printed:\n%s", out)
	}
	checkEnvFileMode(t, filepath.Join(r.dir, "env"))
	if strings.Contains(r.calls(), "restart") {
		t.Errorf("forget restarted v2vd:\n%s", r.calls())
	}
}

func TestForgetRefusesASourceStillInTheFileAndALegacyName(t *testing.T) {
	r, _ := forgetRig(t)
	before := r.env()
	for _, name := range []string{"london-vc", "vcenter", "vbr", "paris-vc old-oc london-vc"} {
		out, err := r.runArgs(t, "", append([]string{"forget"}, strings.Fields(name)...)...)
		if err == nil || !strings.Contains(out, "nothing changed") {
			t.Errorf("%q: %v\n%s", name, err, out)
		}
		if r.env() != before {
			t.Fatalf("%q changed the env file:\n%s", name, r.env())
		}
	}
	if out, err := r.runArgs(t, "", "forget"); err == nil || !strings.Contains(out, "nothing changed") {
		t.Errorf("no name: %v\n%s", err, out)
	}
}

func TestSafeWritePruneKeepsEveryOtherLine(t *testing.T) {
	dir := realTempDir(t)
	f := filepath.Join(dir, "env")
	os.WriteFile(f, []byte("A=1\nV2V_SRC_X_USERNAME=\"u\"\nV2V_SRC_X_PASSWORD=\"p\"\nV2V_SRC_X_Y_TOKEN=\"t\"\nV2V_SRC_XY_TOKEN=\"t\"\nB=2\n"), 0o600)
	cmd := exec.Command("python3", scripts+"v2v-safe-write.py", "prune", f, ownGroup(t), "X")
	cmd.Env = append(os.Environ(), "V2V_ROOT_UID="+strconv.Itoa(os.Getuid()))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _ := os.ReadFile(f)
	if string(got) != "A=1\nV2V_SRC_X_Y_TOKEN=\"t\"\nV2V_SRC_XY_TOKEN=\"t\"\nB=2\n" {
		t.Errorf("%s", got)
	}
	checkEnvFileMode(t, f)
}

// A named Classic source has its API key as the login, in V2V_SRC_<NAME>_TOKEN, like an OpenShift source.
func TestClassicSourceNeedsItsKeyAndTakesItWithSource(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, "sources:\n  - {name: acct-a, kind: classic, allowRescue: false}\n  - {name: acct-b, kind: classic}\n")
	envText := "IC_API_KEY=\"k\"\nV2V_SOURCES_FILE=\"" + p + "\"\n"
	out, err := runReady(t, envText)
	if err == nil || !strings.Contains(out, "V2V_SRC_ACCT_A_TOKEN") || !strings.Contains(out, "V2V_SRC_ACCT_B_TOKEN") || strings.Contains(out, "PASSWORD") {
		t.Fatalf("a Classic source with no key: %v\n%s", err, out)
	}
	r := newCredsRig(t, envText, "", true, 0)
	if out, err := r.runArgs(t, "sekret-key\n", "classic"); err == nil || !strings.Contains(out, "acct-a, acct-b") {
		t.Fatalf("two Classic sources and no --source: %v\n%s", err, out)
	}
	out, err = r.runArgs(t, "sekret-key\n", "classic", "--source", "acct-a")
	if err != nil || !strings.Contains(r.env(), `V2V_SRC_ACCT_A_TOKEN="sekret-key"`) || strings.Contains(out, "sekret") {
		t.Fatalf("%v\n%s\n%s", err, out, r.env())
	}
}

// classic is a legacy name, like vcenter: its variables are set by Terraform or install.sh, so forget refuses it.
func TestForgetRefusesTheLegacyClassicName(t *testing.T) {
	p := writeSources(t, t.TempDir(), "sources:\n  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419'}\n")
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nCLASSIC_API_KEY=\"c\"\nV2V_SOURCES_FILE="+p+"\n", "", true, 0)
	if out, err := r.runArgs(t, "", "forget", "classic"); err == nil || !strings.Contains(out, "legacy") || !strings.Contains(r.env(), "CLASSIC_API_KEY") {
		t.Fatalf("%v\n%s\n%s", err, out, r.env())
	}
}
