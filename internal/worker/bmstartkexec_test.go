package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func kexecStart(f *bmDrivesFixture) []string {
	os.WriteFile(filepath.Join(f.state, "cmdline"), []byte("BOOT_IMAGE=x root=UUID=1 ro\n"), 0o644)
	return []string{"LOGIN=vpcuser", "KEXEC=1", "MARKER=0a1b2c"}
}

// D143, D145: the first login is the stock image's user; the agent goes up before the kexec; once the environment
// answers with this start's marker, every connection, the release included, logs in as root.
func TestBMStartKexecStartsTheEnvironmentThenLogsInAsRoot(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	out := f.mustRun(t, "bm-start.sh", kexecStart(f)...)
	if !strings.HasSuffix(out, "drive=/dev/nvme0n1 480103981056\ndrive=/dev/nvme2n1 3840755982336\ndrive=/dev/nvme10n1 3840755982336\n") {
		t.Fatalf("got %q", out)
	}
	iUpload, iKexec, iRelease := f.index("ssh "), f.index("ram kexec vpcuser 0a1b2c "+f.srvAgent+"/v2v-agent"), f.index("ram release")
	if iKexec < 0 || iRelease < iKexec || f.count("ram start") != 0 {
		t.Fatalf("calls %v", f.called())
	}
	if b, err := os.ReadFile(filepath.Join(f.srvAgent, "v2v-agent")); err != nil || !strings.Contains(string(b), "agent serve") {
		t.Fatalf("the agent was not put on the server before the kexec: %v", err)
	}
	calls := f.called()
	for _, c := range calls[iUpload:iKexec] {
		if strings.HasPrefix(c, "ssh ") && !strings.Contains(c, " vpcuser@10.250.202.10 ") {
			t.Errorf("before the kexec a connection did not use the stock login: %s", c)
		}
	}
	for _, c := range calls[iKexec+1:] {
		if strings.HasPrefix(c, "ssh ") && !strings.Contains(c, " root@10.250.202.10 ") {
			t.Errorf("after the kexec a connection did not log in as root: %s", c)
		}
	}
	// A server already in its environment is not started again.
	f.mustRun(t, "bm-start.sh", "LOGIN=vpcuser", "KEXEC=1", "MARKER=ffff")
	if f.count("ram kexec") != 1 || f.count("ram release") != 2 {
		t.Fatalf("calls %v", f.called())
	}
}

// D146: a refused load leaves the stock system; the start fails and names it.
func TestBMStartKexecFailsWhenTheLoadIsRefused(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	extra := kexecStart(f)
	os.WriteFile(filepath.Join(f.state, "kexec-fails"), nil, 0o644)
	out, err := f.run(t, "bm-start.sh", extra...)
	if err == nil || !strings.Contains(out, "could not start the tool's environment") || !strings.Contains(out, "refused to load") {
		t.Fatalf("%v %q", err, out)
	}
	if f.count("ram release") != 0 {
		t.Fatal("released after a refused load")
	}
}

// D146: an environment that never answers with this start's marker is exit 4, which the worker reports as
// ErrEnvNotUp and the engine recovers from by a reinitialize.
func TestBMStartKexecSaysWhenTheEnvironmentDoesNotComeUp(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	extra := kexecStart(f)
	os.WriteFile(filepath.Join(f.state, "env-never-up"), nil, 0o644)
	out, err := f.run(t, "bm-start.sh", extra...)
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 4 || !strings.Contains(out, "env-not-up") {
		t.Fatalf("want exit 4 and env-not-up, got %v %q", err, out)
	}
	if f.count("ram release") != 0 {
		t.Fatal("released with no environment")
	}
}

func TestBMStartKexecNeedsAMarker(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	if out, err := f.run(t, "bm-start.sh", append(kexecStart(f), "MARKER=")...); err == nil {
		t.Fatalf("accepted %q", out)
	}
	if f.count("ram kexec") != 0 {
		t.Fatal("kexec ran")
	}
}

// A try against an address that does not answer takes the connect timeout, so the wait for the environment is capped
// in time as well as in tries.
func TestBMStartKexecWaitIsCappedInTime(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	extra := append(kexecStart(f), "WAIT_TRIES=100000", "ENV_WAIT_SECONDS=0")
	os.WriteFile(filepath.Join(f.state, "env-never-up"), nil, 0o644)
	out, err := f.run(t, "bm-start.sh", extra...)
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 4 {
		t.Fatalf("want exit 4, got %v %q", err, out)
	}
}
