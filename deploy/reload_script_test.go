package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func (r *credsRig) markRunning(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, "running"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A login given to a running v2vd is applied by a reload, not a restart, so the moves in flight go on and the v2vd
// process is the same one (spec 3.4a, acceptance 22).
func TestSetCredentialsReloadsARunningV2vd(t *testing.T) {
	dir := t.TempDir()
	p := writeSources(t, dir, "sources:\n  - {name: london-vc, kind: vcenter, url: 'https://vc-london.example/sdk', thumbprint: AB}\n")
	envText := "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\nGOVC_USERNAME=\"gu\"\nGOVC_PASSWORD=\"gp\"\nV2V_SOURCES_FILE=" + p +
		"\nV2V_SRC_LONDON_VC_USERNAME=\"lu\"\nV2V_SRC_LONDON_VC_PASSWORD=\"lp\"\n"
	for _, args := range [][]string{{"vcenter", "--source", "london-vc"}, {"vcenter", "--source", "vcenter"}} {
		r := newCredsRig(t, envText, "", true, 0)
		r.markRunning(t)
		out, err := r.runArgs(t, "user\npass\n", args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		calls := r.calls()
		if !strings.Contains(calls, "reload v2vd.service") || strings.Contains(calls, "restart") {
			t.Errorf("%v: want a reload and no restart:\n%s", args, calls)
		}
		if !strings.Contains(out, "journalctl -u v2vd") {
			t.Errorf("%v: the reload's result is in the journal; say where:\n%s", args, out)
		}
	}
}

// v2vd that is not running is started as before: a reload of it is skipped and the start reads everything.
func TestSetCredentialsStartsAV2vdThatIsNotRunning(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	out, err := r.runWith(t, "vcenter", "u\np\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if calls := r.calls(); strings.Contains(calls, "reload") || !strings.Contains(calls, "restart v2vd.service") {
		t.Errorf("%s", calls)
	}
}

// The API key is not a source setting: it needs a restart even while v2vd runs.
func TestSetCredentialsRestartsForTheAPIKey(t *testing.T) {
	r := newCredsRig(t, fullEnv, "", true, 0)
	r.markRunning(t)
	out, err := r.run(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if calls := r.calls(); strings.Contains(calls, "reload") || !strings.Contains(calls, "restart v2vd.service") {
		t.Errorf("%s", calls)
	}
}

// A new login keeps the env file readable by the v2vd group, so the next reload can read it.
func TestSetCredentialsKeepsTheEnvFilesModeAndGroup(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	if err := os.Chmod(filepath.Join(r.dir, "env"), 0o640); err != nil {
		t.Fatal(err)
	}
	if out, err := r.runWith(t, "vcenter", "u\np\n"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkEnvFileMode(t, filepath.Join(r.dir, "env"))
}

// onlySources runs install.sh's only_sources_changed function on old and new files the test writes.
func onlySources(t *testing.T, oldBin, newBin, oldUnit, newUnit, oldEnv, newEnv string) bool {
	t.Helper()
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "only_sources_changed() {")
	if i < 0 {
		t.Fatal("install.sh has no only_sources_changed function")
	}
	j := strings.Index(s[i:], "\n}\n")
	fn := s[i : i+j+3]
	dir := t.TempDir()
	var paths []string
	for i, text := range []string{newBin, newUnit, newEnv, oldBin, oldUnit, oldEnv} {
		p := filepath.Join(dir, string(rune('a'+i)))
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	script := "set -euo pipefail\n" + fn + "\nonly_sources_changed \"$@\"\n"
	err = exec.Command("bash", append([]string{"-c", script, "x"}, paths...)...).Run()
	return err == nil
}

func TestInstallReloadsOnlyWhenOnlySourcesOrLoginsChanged(t *testing.T) {
	const unit, bin = "[Service]\nExecReload=/bin/kill -HUP $MAINPID\n", "ELF-1"
	env := "IC_API_KEY=\"k\"\nV2V_ACCESS_GROUP_ID=ag\nGOVC_PASSWORD=\"a\"\nV2V_SOURCES_FILE=/etc/v2vd-sources.yaml\n"
	logins := "IC_API_KEY=\"k\"\nV2V_ACCESS_GROUP_ID=ag\nGOVC_PASSWORD=\"b\"\nV2V_SRC_LON_PASSWORD=\"c\"\n"
	if !onlySources(t, bin, bin, unit, unit, env, logins) {
		t.Error("only logins and the sources file changed: a reload is enough")
	}
	classic := strings.Replace(logins, "V2V_SRC_LON_PASSWORD=\"c\"\n", "CLASSIC_ALLOW_RESCUE=false\nCLASSIC_API_KEY=\"c\"\n", 1)
	if !onlySources(t, bin, bin, unit, unit, env, classic) {
		t.Error("only the Classic key and its rescue setting changed: a reload is enough")
	}
	if onlySources(t, bin, "ELF-2", unit, unit, env, env) {
		t.Error("a new binary needs a restart")
	}
	if onlySources(t, bin, bin, "[Service]\n", unit, env, env) {
		t.Error("a new unit needs a restart (an old unit has no reload)")
	}
	if onlySources(t, bin, bin, unit, unit, env, strings.Replace(env, "ag", "ag2", 1)) {
		t.Error("a changed access group needs a restart")
	}
}

func TestInstallScriptReloadsWhenItCan(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"systemctl reload v2vd", "systemctl restart v2vd", "only_sources_changed", "-m 0640", "V2V_ENV_GROUP"} {
		if !strings.Contains(s, want) {
			t.Errorf("install.sh does not contain %q", want)
		}
	}
}
