package deploy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
)

func unitLines(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("v2vd.service")
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		lines[strings.TrimSpace(l)] = true
	}
	return lines
}

func TestUnitIsHardened(t *testing.T) {
	lines := unitLines(t)
	for _, want := range []string{
		"User=v2vd", "EnvironmentFile=/etc/v2vd.env", "ExecStart=/usr/local/bin/v2vd", "Environment=V2V_DATA_DIR=/var/lib/v2vd",
		"Restart=on-failure", "RestartSec=5", "KillSignal=SIGTERM", "TimeoutStopSec=210min", "NoNewPrivileges=true",
		"ProtectSystem=strict", "ProtectHome=true", "PrivateTmp=true", "ReadWritePaths=/var/lib/v2vd", "WantedBy=multi-user.target",
	} {
		if !lines[want] {
			t.Errorf("v2vd.service has no line %q", want)
		}
	}
}

// constIn reads a constant that the engine or the plan package keeps unexported, so the bound below follows the code.
func constIn(t *testing.T, path, name string) ast.Expr {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, sp := range g.Specs {
				v := sp.(*ast.ValueSpec)
				for i, n := range v.Names {
					if n.Name == name {
						return v.Values[i]
					}
				}
			}
		}
	}
	t.Fatalf("%s has no constant %s", path, name)
	return nil
}

func minutesConst(t *testing.T, path, name string) time.Duration {
	t.Helper()
	switch e := constIn(t, path, name).(type) {
	case *ast.BasicLit:
		n, err := strconv.Atoi(e.Value)
		if err != nil {
			t.Fatal(err)
		}
		return time.Duration(n) * time.Minute
	case *ast.BinaryExpr: // 5 * time.Minute
		n, err := strconv.Atoi(e.X.(*ast.BasicLit).Value)
		if err != nil {
			t.Fatal(err)
		}
		return time.Duration(n) * time.Minute
	}
	t.Fatalf("%s: %s is not a plain number of minutes", path, name)
	return 0
}

// systemd kills v2vd when the stop timeout passes, and a move cut short in the middle of a fallback leaves the
// source VM off. The worst case is a SIGTERM during the stop of the source: that waits the longest stop wait a plan
// may ask for plus the engine's margin, and then the fallback stops the target and powers the source on, each under
// the engine's tidy timeout, and the move's last step is one more tidy timeout; five minutes cover the rest.
func TestUnitStopTimeoutOutlastsWorstFallback(t *testing.T) {
	var got time.Duration
	for l := range unitLines(t) {
		if v, ok := strings.CutPrefix(l, "TimeoutStopSec="); ok {
			m := regexp.MustCompile(`^(\d+)min$`).FindStringSubmatch(v)
			if m == nil {
				t.Fatalf("TimeoutStopSec=%s: the test reads whole minutes", v)
			}
			got, _ = time.ParseDuration(m[1] + "m")
		}
	}
	stopWait := minutesConst(t, "../internal/plan/plan.go", "maxWarmStopWaitMinutes")
	margin := minutesConst(t, "../internal/engine/warm.go", "stopMargin")
	tidy := engine.DefaultTimeouts().Tidy
	bound := stopWait + margin + 3*tidy + 5*time.Minute
	if got <= bound {
		t.Fatalf("TimeoutStopSec is %v, want more than %v (stop wait %v + margin %v + 3 tidy %v + 5 min)", got, bound, stopWait, margin, tidy)
	}
	if got%(30*time.Minute) != 0 {
		t.Errorf("TimeoutStopSec %v is not a multiple of 30 minutes", got)
	}
}

func TestInstallScriptParses(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if out, err := exec.Command(bash, "-n", "install.sh").CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

func TestInstallScriptSetsEverythingUp(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"v2vd", "/var/lib/v2vd", "/usr/local/bin/v2vd", "/etc/v2vd.env", "/etc/systemd/system/", "0700", "0640",
		"systemctl daemon-reload", "systemctl enable --now v2vd", "systemctl restart v2vd", "sudo -u v2vd v2v --local --data-dir /var/lib/v2vd", "V2V_URL",
		"/usr/local/bin/v2v\n", "<v2v binary>",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install.sh does not contain %q", want)
		}
	}
	// A second run finds the user there and upgrades in place.
	if !regexp.MustCompile(`id -u v2vd[^\n]*\|\|[^\n]*useradd`).MatchString(s) {
		t.Error("install.sh creates the user without checking whether it exists")
	}
}

// The env file holds the API key and the vCenter password. The script copies it and never reads it into a command's
// output.
func TestInstallScriptNeverEchoesEnv(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for n, line := range strings.Split(string(b), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "#") {
			continue
		}
		for _, bad := range []string{"set -x", "set -o xtrace", "bash -x", "cat ", "source ", "grep ", "head ", "tail ", "sed ", "awk ", "xargs"} {
			if strings.Contains(code, bad) {
				t.Errorf("install.sh line %d may print the env file (%q): %s", n+1, bad, code)
			}
		}
		if regexp.MustCompile(`^\s*(echo|printf)\b.*(\$ENV|\$\{ENV|\$2|\$\{2)`).MatchString(code) {
			t.Errorf("install.sh line %d prints the env file name or content: %s", n+1, code)
		}
	}
	// Run without root: the script must stop with an error that does not contain the file's content.
	if os.Getuid() == 0 {
		t.Skip("running as root; the script would install")
	}
	dir := t.TempDir()
	envFile, bin := filepath.Join(dir, "v2vd.env"), filepath.Join(dir, "v2vd")
	if err := os.WriteFile(envFile, []byte("IC_API_KEY=TOP-SECRET-VALUE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("\x7fELF"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "install.sh", bin, envFile).CombinedOutput()
	if err == nil {
		t.Fatal("install.sh ran as a normal user")
	}
	if strings.Contains(string(out), "TOP-SECRET-VALUE") {
		t.Fatalf("install.sh printed the env file:\n%s", out)
	}
}

func TestMakeBuildsReaderBeforeServer(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("no make")
	}
	out, err := exec.Command("make", "-n", "-C", "..", "v2vd").CombinedOutput()
	if err != nil {
		t.Fatalf("make -n v2vd: %v\n%s", err, out)
	}
	s := string(out)
	r, v := strings.Index(s, "cmd/v2v-reader"), strings.Index(s, "bin/v2vd-linux-amd64")
	if r < 0 || v < 0 || r > v {
		t.Fatalf("the reader is not built before the server:\n%s", s)
	}
	if !strings.Contains(s, "GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2vd-linux-amd64 ./cmd/v2vd") {
		t.Fatalf("the server is not built for linux/amd64 without cgo:\n%s", s)
	}
	b, err := exec.Command("make", "-n", "-C", "..", "build").CombinedOutput()
	if err != nil || !strings.Contains(string(b), "bin/v2vd-linux-amd64") {
		t.Fatalf("build does not build v2vd: %v\n%s", err, b)
	}
}

// The texts that send an operator to "v2v --local" must work on the control VSI: install.sh puts v2v there, and every
// text gives the data directory, because sudo drops V2V_DATA_DIR.
func TestV2vIsBuiltForTheControlVSIAndInstalled(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("no make")
	}
	out, err := exec.Command("make", "-n", "-C", "..", "v2v-linux").CombinedOutput()
	if err != nil {
		t.Fatalf("make -n v2v-linux: %v\n%s", err, out)
	}
	s := string(out)
	r, v := strings.Index(s, "cmd/v2v-reader"), strings.Index(s, "bin/v2v-linux-amd64")
	if r < 0 || v < 0 || r > v {
		t.Fatalf("the reader is not built before v2v:\n%s", s)
	}
	if !strings.Contains(s, "GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2v-linux-amd64 ./cmd/v2v") {
		t.Fatalf("v2v is not built for linux/amd64 without cgo:\n%s", s)
	}
	b, err := exec.Command("make", "-n", "-C", "..", "build").CombinedOutput()
	if err != nil || !strings.Contains(string(b), "bin/v2v-linux-amd64") {
		t.Fatalf("build does not build v2v for linux: %v\n%s", err, b)
	}
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`install -m 0755 -o root -g root "\$V2V" /usr/local/bin/v2v\n`).Match(script) {
		t.Error("install.sh does not install the v2v binary to /usr/local/bin/v2v")
	}
}

func TestEveryTextThatNamesSudoV2vGivesTheDataDir(t *testing.T) {
	for _, path := range []string{"install.sh", "../internal/help/table.go"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`sudo -u v2vd v2v[^\n"]*`).FindAllString(string(b), -1) {
			if !strings.Contains(m, "--data-dir /var/lib/v2vd") {
				t.Errorf("%s: %q does not give the data directory", path, m)
			}
		}
	}
}

func TestInstallScriptSaysAColdMoveIsNotResumed(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "resumes the moves left running") {
		t.Error("install.sh says an upgrade resumes every running move")
	}
	if !strings.Contains(s, "cold move") {
		t.Error("install.sh does not say that a cold move in flight is cancelled and tidied")
	}
}

// v2vd exits when it cannot reach vCenter at start, so the unit's restart delay must grow, or the journal fills with one
// error every 5 seconds for as long as vCenter is down. It must keep restarting, so v2vd recovers when vCenter returns:
// no StartLimit setting may make systemd give up (#124).
func TestUnitBacksOffRestartsWithoutGivingUp(t *testing.T) {
	b, err := os.ReadFile("v2vd.service")
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			set[k] = v
		}
	}
	steps, err := strconv.Atoi(set["RestartSteps"])
	if err != nil || steps < 2 {
		t.Errorf("RestartSteps=%q, want a number of 2 or more", set["RestartSteps"])
	}
	if set["RestartMaxDelaySec"] != "5min" {
		t.Errorf("RestartMaxDelaySec=%q, want 5min", set["RestartMaxDelaySec"])
	}
	for k, v := range set {
		if strings.HasPrefix(k, "StartLimit") && v != "0" {
			t.Errorf("%s=%s would make systemd stop restarting v2vd", k, v)
		}
	}
}

// systemctl reload v2vd sends SIGHUP, which reloads the sources and their logins without stopping moves, and v2vd is told
// which env file to read again for them (spec 3.4a).
func TestUnitReloadsWithSighupAndNamesTheEnvFile(t *testing.T) {
	lines := unitLines(t)
	for _, want := range []string{"ExecReload=/bin/kill -HUP $MAINPID", "Environment=V2V_ENV_FILE=/etc/v2vd.env"} {
		if !lines[want] {
			t.Errorf("v2vd.service has no line %q", want)
		}
	}
}
