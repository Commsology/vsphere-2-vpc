//go:build !windows

package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// clear-tails.sh clears what lies after the disk on each device it is given: the Veeam move's copy is written by virt-v2v
// onto the target volumes, so the tail is cleared once it is done (#581).
func TestClearTailsScriptClearsEachDeviceAfterItsDiskAndSaysHowMuch(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := writeStub(filepath.Join(bin, "blockdev"), []byte("#!/usr/bin/env bash\nwc -c < \"$2\" | tr -d ' '\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const size, w0, w1 = 8 * mib, 5*mib + 100, 3 * mib
	v0, v1 := staleVolume(t, size, w0), staleVolume(t, size, w1)
	before0, before1 := sumRange(t, v0, 0, w0), sumRange(t, v1, 0, w1)
	body, err := fetchScript("clear-tails.sh")
	if err != nil {
		t.Fatal(err)
	}
	env := fmt.Sprintf("DISKS='%s:%d %s:%d'\n", v0, w0, v1, w1)
	cmd := exec.Command("bash", "-c", env+string(body))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, want := range []string{fmt.Sprintf("cleared %s %d", v0, size-w0), fmt.Sprintf("cleared %s %d", v1, size-w1)} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no line %q in %q", want, out)
		}
	}
	if sumRange(t, v0, 0, w0) != before0 || sumRange(t, v1, 0, w1) != before1 {
		t.Error("a written byte changed")
	}
	if !allZero(t, v0, w0, size-w0) || !allZero(t, v1, w1, size-w1) {
		t.Error("what lies after a disk was not cleared")
	}
}

func TestClearTailsScriptStopsAtADeviceItCannotClear(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	body, err := fetchScript("clear-tails.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", "DISKS='/nonexistent/dev:100'\n"+string(body))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("a device that cannot be read was accepted: %s", out)
	}
}

func TestSessionClearTailsGivesTheScriptEachDeviceAndItsDiskSizeAndReadsWhatWasCleared(t *testing.T) {
	var script string
	s, _ := newSession(func(sc string) (string, error) {
		script = sc
		return "cleared /dev/vdb 100\ncleared /dev/vdc 0\n", nil
	})
	got, err := s.ClearTails(context.Background(), []string{"vdb", "vdc"}, []int64{300, 400})
	if err != nil || len(got) != 2 || got[0] != 100 || got[1] != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if !strings.Contains(script, "DISKS='/dev/vdb:300 /dev/vdc:400'") {
		t.Fatalf("script header: %q", script[:min(len(script), 200)])
	}
	if _, err := s.ClearTails(context.Background(), []string{"vdb"}, []int64{1, 2}); err == nil {
		t.Fatal("a size missing for a device was accepted")
	}
}
