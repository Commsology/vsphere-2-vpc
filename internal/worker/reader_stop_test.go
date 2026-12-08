//go:build !windows

package worker

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runStop runs reader-stop.sh in the reader-start test world, for its device.
func (w *startWorld) runStop(t *testing.T) (string, error) {
	t.Helper()
	body, err := scripts.ReadFile("scripts/reader-stop.sh")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DEVICES": w.dev, "PROC": w.proc, "KILL_WAIT": "2", "PATH": w.env["PATH"]}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "bash", "-c", envHeader(env)+string(body)).CombinedOutput()
	return string(out), err
}

func TestReaderStopKillsTheReaderHoldingTheDeviceAndWaitsForIt(t *testing.T) {
	old := exec.Command("sleep", "60")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	go func() { gone <- old.Wait() }()
	pid := strconv.Itoa(old.Process.Pid)
	w := newStartWorld(t, pid, "kill -0 "+pid+" 2>/dev/null")
	out, err := w.runStop(t)
	if err != nil {
		_ = old.Process.Kill()
		t.Fatalf("the stop failed: %v\n%s", err, out)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		_ = old.Process.Kill()
		t.Fatal("the reader that held the device was not killed")
	}
}

func TestReaderStopFailsWhenTheReaderWillNotDie(t *testing.T) {
	w := newStartWorld(t, "999999", "true")
	out, err := w.runStop(t)
	if err == nil || !strings.Contains(out, "still has") {
		t.Fatalf("the stop must fail, saying why, while a reader holds the device: %v\n%s", err, out)
	}
}

func TestStopReadersNamesEachDeviceAndRefusesAnUnsafeName(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "stopped\n", nil })
	if err := s.StopReaders(context.Background(), []string{"bmd0", "bmd1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], "DEVICES='/dev/bmd0 /dev/bmd1'") {
		t.Fatalf("the script must be told the devices:\n%s", r.scripts[0][:200])
	}
	if err := s.StopReaders(context.Background(), []string{"bmd0;true"}); err == nil {
		t.Fatal("an unsafe device name must be refused")
	}
}
