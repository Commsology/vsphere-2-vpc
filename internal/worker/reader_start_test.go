//go:build !windows

package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startWorld runs reader-start.sh under bash with stand-ins: a /proc tree whose holder has the device open, a pgrep
// that lists the holder while the holder lives, a setsid that only runs its command, and a v2v-reader that records
// whether the holder was still alive when it started.
type startWorld struct {
	dir, proc, dev, marker string
	env                    map[string]string
}

func newStartWorld(t *testing.T, holderPID string, alive string) *startWorld {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	w := &startWorld{dir: dir, proc: filepath.Join(dir, "proc"), dev: filepath.Join(dir, "vdb"), marker: filepath.Join(dir, "marker")}
	if err := os.WriteFile(w.dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fd := filepath.Join(w.proc, holderPID, "fd")
	if err := os.MkdirAll(fd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(w.dev, filepath.Join(fd, "5")); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0o700)
	write := func(name, body string) {
		if err := writeStub(filepath.Join(bin, name), []byte("#!/usr/bin/env bash\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// pgrep lists the holder as a v2v-reader while the alive test says it lives
	write("pgrep", `[ "$1" = "-x" ] && [ "$2" = "v2v-reader" ] || exit 2
if `+alive+`; then echo `+holderPID+`; else exit 1; fi
`)
	write("setsid", `exec "$@"`)
	write("v2v-reader", `cat > /dev/null
if `+alive+`; then echo old-alive > `+w.marker+`; else echo old-gone > `+w.marker+`; fi
`)
	w.env = map[string]string{
		"STATUS_FILE": filepath.Join(dir, "status", "vdb.status.json"), "LOG_FILE": filepath.Join(dir, "vdb.log"),
		"DEVICE": w.dev, "PROC": w.proc, "KILL_WAIT": "2", "READER": filepath.Join(bin, "v2v-reader"),
		"PATH": bin + ":" + os.Getenv("PATH"),
	}
	return w
}

func (w *startWorld) run(t *testing.T) (string, error) {
	t.Helper()
	body, err := scripts.ReadFile("scripts/reader-start.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", envHeader(w.env)+string(body))
	cmd.Stdin = strings.NewReader(`{"Device":"/dev/vdb"}`)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *startWorld) waitMarker(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(w.marker); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ""
}

func TestReaderStartKillsAReaderStillHoldingTheDeviceBeforeStartingTheNew(t *testing.T) {
	t.Parallel()
	old := exec.Command("sleep", "60")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	go func() { gone <- old.Wait() }() // reaps the holder once it is killed
	pid := strconv.Itoa(old.Process.Pid)
	w := newStartWorld(t, pid, "kill -0 "+pid+" 2>/dev/null")
	out, err := w.run(t)
	if err != nil {
		_ = old.Process.Kill()
		t.Fatalf("the start failed: %v\n%s", err, out)
	}
	select {
	case werr := <-gone:
		if werr == nil || !strings.Contains(werr.Error(), "killed") {
			t.Errorf("the old reader must be killed with SIGKILL: %v", werr)
		}
	case <-time.After(180 * time.Second):
		_ = old.Process.Kill()
		t.Fatal("the old reader that held the device was not killed")
	}
	if got := w.waitMarker(t); got != "old-gone" {
		t.Fatalf("the new reader must start only after the old one is gone, it saw %q\n%s", got, out)
	}
}

func TestReaderStartFailsWhenTheOldReaderWillNotDie(t *testing.T) {
	t.Parallel()
	// a pid that kill cannot reach, which pgrep keeps listing: the start must give up after its wait
	w := newStartWorld(t, "999999", "true")
	out, err := w.run(t)
	if err == nil {
		t.Fatalf("the start must fail while a reader still holds the device:\n%s", out)
	}
	if !strings.Contains(out, "still has") {
		t.Errorf("the failure must say why:\n%s", out)
	}
	if _, err := os.Stat(w.marker); err == nil {
		t.Fatal("no new reader may start while the old one holds the device")
	}
	if _, err := os.Stat(w.env["STATUS_FILE"]); err == nil {
		t.Fatal("the status file must not be touched")
	}
}

func TestStartReaderPassesTheDevice(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartReader(context.Background(), readerJob()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], "DEVICE='"+readerJob().Device+"'") {
		t.Fatalf("the script must be told the device, so it can find a reader still writing it:\n%s", r.scripts[0][:200])
	}
}
