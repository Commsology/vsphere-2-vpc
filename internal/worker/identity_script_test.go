// Copied from veeam-vpc-restore@14e0e58 internal/worker/identity_script_test.go; changed: none.

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runIdentityRead runs identity-read.sh with stub tools on PATH. The fake mount copies fixture into the
// mount point. The fake find does the real search, then reports an I/O error and exits 1, as the real find
// does when it meets an unreadable folder on a written volume.
func runIdentityRead(t *testing.T, fixture map[string]string) (stdout, stderr string, err error) {
	t.Helper()
	dir := t.TempDir()
	realFind, lookErr := exec.LookPath("find")
	if lookErr != nil {
		t.Skip("no find")
	}
	fix := filepath.Join(dir, "fixture")
	for rel, content := range fixture {
		writeFile(t, fix, rel, content)
	}
	os.MkdirAll(fix, 0o755)
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	stub := func(name, body string) {
		if werr := writeStub(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); werr != nil {
			t.Fatal(werr)
		}
	}
	stub("sfdisk", `echo '{}'`)
	stub("partprobe", "")
	stub("udevadm", "")
	stub("lsblk", `echo "vdb1 part"`)
	stub("umount", "")
	stub("hivexregedit", `echo exported`)
	stub("mount", `for last; do :; done; cp -R "`+fix+`/." "$last"`)
	stub("find", `"`+realFind+`" "$@"; echo "find: /scratch/identity/mnt1/ProgramData: Input/output error" >&2; exit 1`)
	sys := filepath.Join(dir, "sys")
	writeFile(t, sys, "vdb1/partition", "1\n")

	script, rerr := scripts.ReadFile("scripts/identity-read.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	body := strings.NewReplacer("/scratch", filepath.Join(dir, "scratch"), "/sys/class/block", sys).Replace(string(script))
	cmd := exec.Command("bash", "-c", body)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "DEVS=/dev/vdb")
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err = cmd.Run()
	return so.String(), se.String(), err
}

func TestIdentityReadIgnoresFindErrorsWhenTheIdentityIsFound(t *testing.T) {
	t.Parallel()
	out, errOut, err := runIdentityRead(t, map[string]string{
		"Windows/System32/config/SYSTEM": "hive",
		"EFI/Microsoft/Boot/BCD":         "hive",
	})
	if err != nil {
		t.Fatalf("an unreadable folder must not stop the read when the identity is found: %v\n%s", err, errOut)
	}
	if !strings.Contains(out, "@@ parts bcd=1 os=1") || !strings.Contains(out, "@@ end") {
		t.Errorf("output: %s", out)
	}
}

func TestIdentityReadFailsWithTheFindErrorWhenTheIdentityIsNotFound(t *testing.T) {
	t.Parallel()
	_, errOut, err := runIdentityRead(t, map[string]string{"data/file.txt": "x"})
	if err == nil {
		t.Fatal("must fail: find hit an error and the identity files were not found")
	}
	if !strings.Contains(errOut, "Input/output error") {
		t.Errorf("the failure must carry the find error: %q", errOut)
	}
}
