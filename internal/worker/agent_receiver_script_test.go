//go:build !windows

package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A stand-in v2v-reader: "receive" keeps the job it was given on stdin, "ctl info" answers once the job is there.
func TestAgentReceiverStartScriptStartsTheReceiverAndPrintsItsInfo(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "v2v-reader")
	stub := `#!/usr/bin/env bash
case "$1" in
receive) cat > "` + dir + `/job"; sleep 30 ;;
ctl) [ -s "` + dir + `/job" ] && echo '{"fingerprint":"AA:BB","addr":":9443"}' ;;
esac
`
	if err := writeStub(bin, []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeStub(filepath.Join(dir, "setsid"), []byte("#!/usr/bin/env bash\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := scripts.ReadFile("scripts/agent-receiver-start.sh")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"JOB_DIR": filepath.Join(dir, "run"), "LOG_FILE": filepath.Join(dir, "log"), "READER": bin, "WAIT_S": "20",
		"PATH": dir + ":" + os.Getenv("PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", envHeader(env)+string(body))
	cmd.Stdin = strings.NewReader(`{"moveId":"m-1"}`)
	out, err := cmd.CombinedOutput()
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(dir, "run", "receiver.pid")); err == nil {
			_ = exec.Command("kill", strings.TrimSpace(string(pid))).Run()
		}
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"fingerprint":"AA:BB"`) {
		t.Fatalf("output %q", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "job")); string(b) != `{"moveId":"m-1"}` {
		t.Fatalf("the receiver was given %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dir, "run")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder must be owner only: %v", err)
	}
}
