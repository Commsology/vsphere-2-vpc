// Copied from veeam-vpc-restore@14e0e58 deploy/envscript_test.go; changed: v2v names, the v2vd credential names, tests for
// v2v-ready.sh, the vcenter case, v2v-pin-hosts and the checksum check.
package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const settings = "V2V_DATA_DIR=/var/lib/v2vd\nVBR_URL=https://10.0.0.1:9419\nV2V_TAGS=a,b\n"

const scripts = "terraform/scripts/"

func runWriteEnv(t *testing.T, dir string) (string, string) {
	t.Helper()
	data := filepath.Join(dir, "data", "etc", "v2vd.env")
	link := filepath.Join(dir, "etc-v2vd.env")
	if err := os.MkdirAll(filepath.Dir(data), 0o750); err != nil {
		t.Fatal(err)
	}
	set := filepath.Join(dir, "settings.env")
	if err := os.WriteFile(set, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scripts+"v2v-write-env.sh", set, data, link, filepath.Join(dir, "data", "v2vd.env"))
	cmd.Env = append(os.Environ(), rootEnv(t)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("v2v-write-env: %v\n%s", err, out)
	}
	if len(out) != 0 {
		t.Errorf("v2v-write-env printed %q, want nothing", out)
	}
	return data, link
}

// A first install has no env file on the data volume: it gets the settings and no credential.
func TestWriteEnvFirstInstall(t *testing.T) {
	data, link := runWriteEnv(t, realTempDir(t))
	got, _ := os.ReadFile(data)
	if string(got) != settings {
		t.Errorf("env file = %q, want the settings only", got)
	}
	if dest, err := os.Readlink(link); err != nil || dest != data {
		t.Errorf("link = %q, %v; want a link to %s", dest, err, data)
	}
	checkEnvFileMode(t, data)
}

// A replacement finds the old file on the data volume: new settings win, the five credentials stay.
func TestWriteEnvKeepsCredentialsAndTakesNewSettings(t *testing.T) {
	dir := realTempDir(t)
	data := filepath.Join(dir, "data", "etc", "v2vd.env")
	os.MkdirAll(filepath.Dir(data), 0o750)
	old := "VBR_URL=https://old:9419\nIC_API_KEY=\"k$1 \\\"x\"\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"gp\"\nVBR_USERNAME=\"u\"\nVBR_PASSWORD=\"p w\"\nHYPERV_USERNAME=\"hu\"\nHYPERV_PASSWORD=\"hp\"\nOCPV_TOKEN=\"tok\"\nCLASSIC_API_KEY=\"ck\"\n"
	os.WriteFile(data, []byte(old), 0o600)
	runWriteEnv(t, dir)
	got, _ := os.ReadFile(data)
	for _, want := range []string{"CLASSIC_API_KEY=\"ck\"", "VBR_URL=https://10.0.0.1:9419", "IC_API_KEY=\"k$1 \\\"x\"", "GOVC_USERNAME=\"gu\"", "GOVC_PASSWORD=\"gp\"", "VBR_USERNAME=\"u\"", "VBR_PASSWORD=\"p w\"", "HYPERV_USERNAME=\"hu\"", "HYPERV_PASSWORD=\"hp\"", "OCPV_TOKEN=\"tok\""} {
		if !strings.Contains(string(got), want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "old:9419") {
		t.Errorf("old setting survived:\n%s", got)
	}
	checkEnvFileMode(t, data)
}

// realTempDir is a temporary folder named with no link on the way (on macOS /var is a link), as the safe writer needs.
func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// rootEnv makes the test user stand for root and its group for v2vd, and names the safe writer, for the scripts that
// write the env file.
func rootEnv(t *testing.T) []string {
	t.Helper()
	w, err := filepath.Abs(scripts + "v2v-safe-write.py")
	if err != nil {
		t.Fatal(err)
	}
	return []string{"V2V_ROOT_UID=" + strconv.Itoa(os.Getuid()), "V2V_ENV_GROUP=" + ownGroup(t), "V2V_SAFE_WRITE=" + w}
}

// ownGroup is the test user's group, which stands for the v2vd group: a test cannot give a file to a group it is not in.
func ownGroup(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("id", "-gn").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// checkEnvFileMode: v2vd reads its env file again at a reload, as the v2vd user, so the file is mode 0640 and of the v2vd
// group (spec 3.4a). The values in it are already in v2vd's own environment, so the v2vd user can read nothing new.
func checkEnvFileMode(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", fi.Mode().Perm())
	}
	gid := strconv.Itoa(int(fi.Sys().(*syscall.Stat_t).Gid))
	if out, err := exec.Command("id", "-g").Output(); err != nil || strings.TrimSpace(string(out)) != gid {
		t.Errorf("group id %s, want the v2vd group (here the test's own) %s", gid, out)
	}
}

func TestSetCredentialsWritesThroughTheLink(t *testing.T) {
	raw, err := os.ReadFile(scripts + "v2v-set-credentials.sh")
	if err != nil {
		t.Fatal(err)
	}
	// one level only: the safe writer then refuses any link on the way to the file
	if !strings.Contains(string(raw), `readlink /etc/v2vd.env`) {
		t.Error("v2v-set-credentials must write to the file /etc/v2vd.env points at, or it replaces the link and the credentials stay off the data volume")
	}
}

func runReady(t *testing.T, envText string) (string, error) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(f, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", scripts+"v2v-ready.sh", f).CombinedOutput()
	return string(out), err
}

// v2vd refuses to start with a source URL and no login for it, and systemd restarts it every 5 minutes: so it must not
// be started until every configured source has its login.
func TestReadyNeedsTheLoginOfEverySourceSet(t *testing.T) {
	const key = `IC_API_KEY="sekret-key"` + "\n"
	cases := []struct {
		name    string
		env     string
		ready   bool
		missing []string
	}{
		{"no sources, key set", key, true, nil},
		{"no key", "GOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"sekret-gp\"\n", false, []string{"IC_API_KEY"}},
		{"vcenter url only", key + "GOVC_URL=https://vc\n", false, []string{"GOVC_USERNAME", "GOVC_PASSWORD"}},
		{"vcenter url with login", key + "GOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"sekret-gp\"\n", true, nil},
		{"vcenter url, password only", key + "GOVC_URL=https://vc\nGOVC_PASSWORD=\"sekret-gp\"\n", false, []string{"GOVC_USERNAME"}},
		{"vbr url only", key + "VBR_URL=https://vbr:9419\n", false, []string{"VBR_USERNAME", "VBR_PASSWORD"}},
		{"vbr url with login", key + "VBR_URL=https://vbr:9419\nVBR_USERNAME=\"u\"\nVBR_PASSWORD=\"sekret-p\"\n", true, nil},
		{"both urls, vbr login missing", key + "GOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"sekret-gp\"\nVBR_URL=https://vbr:9419\n", false, []string{"VBR_USERNAME", "VBR_PASSWORD"}},
		{"both urls, both logins", key + "GOVC_URL=https://vc\nGOVC_USERNAME=gu\nGOVC_PASSWORD=\"sekret-gp\"\nVBR_URL=https://vbr:9419\nVBR_USERNAME=\"u\"\nVBR_PASSWORD=\"sekret-p\"\n", true, nil},
		{"hyperv url only", key + "HYPERV_URL=https://hv:5986/wsman\n", false, []string{"HYPERV_USERNAME", "HYPERV_PASSWORD"}},
		{"hyperv url with login", key + "HYPERV_URL=https://hv:5986/wsman\nHYPERV_USERNAME=\"hu\"\nHYPERV_PASSWORD=\"sekret-hp\"\n", true, nil},
		{"ocpv url only", key + "OCPV_API_URL=https://api:6443\n", false, []string{"OCPV_TOKEN"}},
		{"ocpv url with token", key + "OCPV_API_URL=https://api:6443\nOCPV_TOKEN=\"sekret-tok\"\n", true, nil},
		{"classic setting only", key + "CLASSIC_ALLOW_RESCUE=false\n", false, []string{"CLASSIC_API_KEY"}},
		{"classic setting with key", key + "CLASSIC_ALLOW_RESCUE=true\nCLASSIC_API_KEY=\"sekret-ck\"\n", true, nil},
		{"classic key alone", key + "CLASSIC_API_KEY=\"sekret-ck\"\n", true, nil},
		{"empty quoted value is not set", `IC_API_KEY=""` + "\n", false, []string{"IC_API_KEY"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := runReady(t, c.env)
			if c.ready != (err == nil) {
				t.Fatalf("ready = %v, want %v\n%s", err == nil, c.ready, out)
			}
			for _, m := range c.missing {
				if !strings.Contains(out, m) {
					t.Errorf("output does not name %s:\n%s", m, out)
				}
			}
			if strings.Contains(out, "sekret") {
				t.Errorf("a value was printed:\n%s", out)
			}
		})
	}
}

// credsRig builds a sandbox for v2v-set-credentials: a fake id (root), cloud-init and systemctl on PATH, an env file, a
// v2vd binary that exists or not, and a v2v-ready.sh stand-in that is the real one.
type credsRig struct {
	dir, bin string
	path     string // PATH for the script, when it must not be bin plus the machine's own
}

// pathWithout makes a folder of links to every tool on PATH except name, and returns it. A CI runner can have the real
// tool installed (ubuntu-latest has cloud-init), and a test of a machine without it must not find it.
func pathWithout(t *testing.T, bin, name string) string {
	t.Helper()
	tools := filepath.Join(filepath.Dir(bin), "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range append([]string{bin}, filepath.SplitList(os.Getenv("PATH"))...) {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if e.Name() == name {
				continue
			}
			_ = os.Symlink(filepath.Join(d, e.Name()), filepath.Join(tools, e.Name())) // the first on PATH wins
		}
	}
	return tools
}

func newCredsRig(t *testing.T, envText, cloudInit string, withV2vd bool, activeAfterCalls int) *credsRig {
	t.Helper()
	dir := realTempDir(t)
	bin := filepath.Join(dir, "path")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("env", envText, 0o600)
	if withV2vd {
		write("v2vd", "#!/bin/sh\n", 0o755)
	}
	fake("id", "echo 0\n")
	if cloudInit != "" {
		fake("cloud-init", cloudInit)
	}
	// is-active answers "inactive" until it has been asked activeAfterCalls times, like a service that fails once
	// and is restarted by systemd.
	fake("systemctl", `echo "$*" >> "`+dir+`/calls"
if [ "$1" = show ]; then
  if [ -f "`+dir+`/running" ]; then echo active; else echo inactive; fi
  exit 0
fi
if [ "$1" = is-active ]; then
  n=$(cat "`+dir+`/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+dir+`/n"
  [ $n -gt `+strconv.Itoa(activeAfterCalls)+` ]; exit
fi
`)
	r := &credsRig{dir: dir, bin: bin}
	if cloudInit == "" {
		r.path = pathWithout(t, bin, "cloud-init")
	}
	return r
}

const fullEnv = "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"gp\"\nVBR_URL=https://vbr\nVBR_USERNAME=\"u\"\nVBR_PASSWORD=\"p\"\n"

func (r *credsRig) runWith(t *testing.T, kind, stdin string, extra ...string) (string, error) {
	t.Helper()
	ready, err := filepath.Abs(scripts + "v2v-ready.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scripts+"v2v-set-credentials.sh", kind)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(),
		"PATH="+r.scriptPath(),
		"V2V_ENV="+filepath.Join(r.dir, "env"),
		"V2V_BIN="+filepath.Join(r.dir, "v2vd"),
		"V2V_READY="+ready,
		"V2V_START_WAIT=0", "V2V_RESTART_WAIT=0")
	cmd.Env = append(cmd.Env, rootEnv(t)...)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *credsRig) scriptPath() string {
	if r.path != "" {
		return r.path
	}
	return r.bin + ":" + os.Getenv("PATH")
}

func (r *credsRig) run(t *testing.T, extra ...string) (string, error) {
	return r.runWith(t, "ibm", "newkey\n", extra...)
}

func (r *credsRig) calls() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "calls"))
	return string(b)
}

func (r *credsRig) env() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "env"))
	return string(b)
}

func TestSetCredentialsVCenterWritesTwoValuesQuoted(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	out, err := r.runWith(t, "vcenter", "administrator@vsphere.local\np\"w\\d $x\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, want := range []string{`GOVC_USERNAME="administrator@vsphere.local"`, `GOVC_PASSWORD="p\"w\\d $x"`, "GOVC_URL=https://vc", `IC_API_KEY="k"`} {
		if !strings.Contains(got, want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	checkEnvFileMode(t, filepath.Join(r.dir, "env"))
	if !strings.Contains(r.calls(), "restart v2vd.service") {
		t.Errorf("v2vd was not started once the login was complete:\n%s", r.calls())
	}
}

func TestSetCredentialsHyperVWritesTwoValuesQuoted(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nHYPERV_URL=https://hv:5986/wsman\n", "", true, 0)
	out, err := r.runWith(t, "hyperv", "Administrator\np\"w\\d $x\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, want := range []string{`HYPERV_USERNAME="Administrator"`, `HYPERV_PASSWORD="p\"w\\d $x"`, "HYPERV_URL=https://hv:5986/wsman"} {
		if !strings.Contains(got, want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	if !strings.Contains(r.calls(), "restart v2vd.service") {
		t.Errorf("v2vd was not started once the login was complete:\n%s", r.calls())
	}
}

func TestSetCredentialsOCPVWritesTheTokenQuoted(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nOCPV_API_URL=https://api:6443\n", "", true, 0)
	out, err := r.runWith(t, "ocpv", "eyJ.tok\"en\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, want := range []string{`OCPV_TOKEN="eyJ.tok\"en"`, "OCPV_API_URL=https://api:6443"} {
		if !strings.Contains(got, want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(out, "eyJ") {
		t.Errorf("the token was printed:\n%s", out)
	}
}

func TestSetCredentialsClassicWritesTheKeyQuotedAndNeverPrintsIt(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nCLASSIC_ALLOW_RESCUE=false\n", "", true, 0)
	out, err := r.runWith(t, "classic", "sekret-c\"k\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := r.env()
	for _, want := range []string{`CLASSIC_API_KEY="sekret-c\"k"`, "CLASSIC_ALLOW_RESCUE=false"} {
		if !strings.Contains(got, want) {
			t.Errorf("env file lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(out, "sekret") {
		t.Errorf("the key was printed:\n%s", out)
	}
	if !strings.Contains(r.calls(), "restart v2vd.service") {
		t.Errorf("v2vd was not started once the key was set:\n%s", r.calls())
	}
}

func TestSetCredentialsNeverPrintsAValue(t *testing.T) {
	for _, kind := range []string{"ibm", "vcenter", "vbr", "classic"} {
		t.Run(kind, func(t *testing.T) {
			// A source URL with no login yet, so the run ends with the "still to set" message; and a complete env, so it
			// ends with the start message. Neither may carry a value.
			for _, envText := range []string{"IC_API_KEY=\"oldsekret\"\nGOVC_URL=https://vc\nVBR_URL=https://vbr\n", fullEnv} {
				r := newCredsRig(t, envText, "exit 0\n", true, 0)
				out, _ := r.runWith(t, kind, "sekret-one\nsekret-two\n")
				if strings.Contains(out, "sekret") {
					t.Errorf("a value was printed:\n%s", out)
				}
			}
		})
	}
}

func TestSetCredentialsSavesAndWaitsWhileASourceHasNoLogin(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nVBR_URL=https://vbr\n", "exit 0\n", true, 0)
	out, err := r.runWith(t, "vbr", "u\np\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "GOVC_USERNAME") || !strings.Contains(out, "GOVC_PASSWORD") {
		t.Errorf("the missing vCenter login is not named:\n%s", out)
	}
	if strings.Contains(r.calls(), "restart") {
		t.Errorf("v2vd must not start while a source has no login:\n%s", r.calls())
	}
}

func TestSetCredentialsWaitsForFirstBootBeforeStarting(t *testing.T) {
	r := newCredsRig(t, fullEnv, "echo \"$*\" > \""+"$0.args\"\n", true, 0)
	out, err := r.run(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	args, _ := os.ReadFile(filepath.Join(r.bin, "cloud-init.args"))
	if !strings.Contains(string(args), "status --wait") {
		t.Errorf("cloud-init was not run with status --wait: %q", args)
	}
	if !strings.Contains(out, "waiting for first boot") {
		t.Errorf("no line saying what it waits for:\n%s", out)
	}
	if !strings.Contains(r.calls(), "restart v2vd.service") {
		t.Errorf("v2vd was not started:\n%s", r.calls())
	}
}

func TestSetCredentialsTimesOutWaitingForFirstBoot(t *testing.T) {
	r := newCredsRig(t, fullEnv, "sleep 30\n", true, 0)
	out, err := r.run(t, "V2V_BOOT_WAIT=1")
	if err == nil {
		t.Fatalf("expected failure on timeout:\n%s", out)
	}
	if !strings.Contains(out, "first boot did not finish within 1s") || !strings.Contains(out, "credentials are saved") {
		t.Errorf("unclear timeout message:\n%s", out)
	}
	if strings.Contains(r.calls(), "restart") {
		t.Errorf("v2vd must not start after a timeout:\n%s", r.calls())
	}
	if !strings.Contains(r.env(), `IC_API_KEY="newkey"`) {
		t.Errorf("credentials were not saved")
	}
}

func TestSetCredentialsRefusesToStartWithoutV2vd(t *testing.T) {
	r := newCredsRig(t, fullEnv, "exit 0\n", false, 0)
	out, err := r.run(t)
	if err == nil || !strings.Contains(out, "not executable") || !strings.Contains(out, "credentials are saved") {
		t.Fatalf("want a clear missing-binary failure, got err=%v\n%s", err, out)
	}
	if strings.Contains(r.calls(), "restart") {
		t.Errorf("v2vd must not start without its binary:\n%s", r.calls())
	}
}

func TestSetCredentialsSkipsWaitWithoutCloudInit(t *testing.T) {
	r := newCredsRig(t, fullEnv, "", true, 0)
	out, err := r.run(t)
	if err != nil || strings.Contains(out, "waiting for first boot") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

// systemd restarts a failed start after RestartSec; a service that is up after that restart is a success.
func TestSetCredentialsAllowsForSystemdRestart(t *testing.T) {
	r := newCredsRig(t, fullEnv, "exit 0\n", true, 1)
	out, err := r.run(t)
	if err != nil || !strings.Contains(out, "v2vd.service is running.") {
		t.Fatalf("a service systemd recovered was reported as failed: err=%v\n%s", err, out)
	}
}

func TestSetCredentialsReportsAServiceThatStaysDown(t *testing.T) {
	r := newCredsRig(t, fullEnv, "exit 0\n", true, 99)
	out, err := r.run(t)
	if err == nil || !strings.Contains(out, "did not stay up") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

type pinRig struct{ dir, hosts, pins, bin string }

func newPinRig(t *testing.T, hosts, pins, getent string) *pinRig {
	t.Helper()
	dir := t.TempDir()
	r := &pinRig{dir: dir, hosts: filepath.Join(dir, "hosts"), pins: filepath.Join(dir, "pins"), bin: filepath.Join(dir, "path")}
	os.MkdirAll(r.bin, 0o755)
	os.WriteFile(r.hosts, []byte(hosts), 0o644)
	os.WriteFile(r.pins, []byte(pins), 0o644)
	os.WriteFile(filepath.Join(r.bin, "getent"), []byte("#!/bin/bash\n"+getent), 0o755)
	return r
}

func (r *pinRig) run(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("bash", scripts+"v2v-pin-hosts.sh")
	cmd.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "V2V_HOSTS_FILE="+r.hosts, "V2V_PINS_FILE="+r.pins)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("v2v-pin-hosts: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(r.hosts)
	return string(b)
}

// The vCenter name is pinned to an address that needs no lookup; getent is not asked.
func TestPinHostsTakesAnAddressAsIs(t *testing.T) {
	r := newPinRig(t, "127.0.0.1 localhost\n", "vcsa.lab.example 10.20.30.40\n", "echo getent must not be called >&2; exit 9\n")
	got := r.run(t)
	if !strings.Contains(got, "10.20.30.40 vcsa.lab.example\n") {
		t.Errorf("address not pinned as given:\n%s", got)
	}
	if !strings.Contains(got, "127.0.0.1 localhost\n") {
		t.Errorf("existing line lost:\n%s", got)
	}
}

// A second run replaces the first run's block and nothing else; a name that cannot be looked up keeps its old pin.
func TestPinHostsReplacesItsOwnBlockOnly(t *testing.T) {
	hosts := "127.0.0.1 localhost\n10.9.9.9 mine\n# v2v-pins begin\n1.1.1.1 stale.example\n2.2.2.2 keep.example\n# v2v-pins end\n::1 ip6\n"
	pins := "stale.example canon.example\nkeep.example gone.example\nvc.example 10.0.0.5\n"
	getent := `case "$2" in canon.example) echo "3.3.3.3 STREAM canon.example";; *) exit 2;; esac` + "\n"
	r := newPinRig(t, hosts, pins, getent)
	got := r.run(t)
	for _, want := range []string{"127.0.0.1 localhost\n", "10.9.9.9 mine\n", "::1 ip6\n", "3.3.3.3 stale.example\n", "2.2.2.2 keep.example\n", "10.0.0.5 vc.example\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("hosts lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "1.1.1.1") {
		t.Errorf("stale pin survived:\n%s", got)
	}
	if strings.Count(got, "# v2v-pins begin") != 1 || strings.Count(got, "# v2v-pins end") != 1 {
		t.Errorf("want exactly one block:\n%s", got)
	}
}

func TestScriptsParse(t *testing.T) {
	files, err := filepath.Glob(scripts + "*.sh")
	if err != nil || len(files) != 5 {
		t.Fatalf("want the five scripts, got %v, %v", files, err)
	}
	for _, f := range files {
		if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
			t.Errorf("bash -n %s: %v\n%s", f, err, out)
		}
	}
}

// Every program first-boot fetches is checked before it is installed, and both programs go through that one path.
func TestFirstBootChecksEveryProgramChecksum(t *testing.T) {
	raw, err := os.ReadFile(scripts + "v2v-first-boot.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	check := strings.Index(s, `sha256sum -c`)
	inst := strings.Index(s, `install -m 0755`)
	if check < 0 || inst < 0 || check > inst {
		t.Fatalf("sha256sum -c must come before install (check at %d, install at %d)", check, inst)
	}
	if strings.Count(s, "install -m 0755") != 1 {
		t.Error("every program must be installed by the one function that checks it first")
	}
	if !strings.Contains(s, `echo "$sha  $file" | sha256sum -c --status || {`) {
		t.Error("a failed check must stop first boot")
	}
	for _, call := range []string{`fetch_and_install v2vd "$V2VD_KEY" "$V2VD_SHA256"`, `fetch_and_install v2v "$V2V_KEY" "$V2V_SHA256"`} {
		if !strings.Contains(s, call) {
			t.Errorf("first boot lacks %s", call)
		}
	}
	if !strings.Contains(s, `if [ -n "${V2V_KEY:-}" ]`) {
		t.Error("v2v must be optional")
	}
	if !strings.Contains(s, "v2v-ready.sh") {
		t.Error("v2vd must start only when v2v-ready.sh passes")
	}
}

// Nothing in the scripts writes a secret anywhere but the env file on the data volume: no echo of a credential name's value.
func TestScriptsNeverPrintACredentialVariable(t *testing.T) {
	files, _ := filepath.Glob(scripts + "*.sh")
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		for i, l := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			if (strings.Contains(l, "echo") || strings.Contains(l, "log ") || strings.Contains(l, "printf")) &&
				(strings.Contains(l, "$IC_API_KEY") || strings.Contains(l, "$GOVC_PASSWORD") || strings.Contains(l, "$VBR_PASSWORD") || strings.Contains(l, "$k\"") || strings.Contains(l, "$p\"")) {
				t.Errorf("%s:%d may print a credential: %s", f, i+1, l)
			}
		}
	}
}
