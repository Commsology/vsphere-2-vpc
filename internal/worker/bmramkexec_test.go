package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kexecFixture is the bm-ram.sh fixture with what MODE=kexec reads besides: the login user's key in the RAM copy, the
// stock SSH and cloud-init settings, a stock kernel and a fake copy agent that logs its calls. agentFails names the
// agent command that fails.
func kexecFixture(t *testing.T, agentFails string, bad ...string) (*bmRamFixture, []string) {
	t.Helper()
	f := newBMRamFixture(t, bad...)
	boot := filepath.Join(f.dir, "boot")
	files := map[string]string{
		f.ram + "/home/vpcuser/.ssh/authorized_keys":   "ssh-rsa AAAAmovekey move\n",
		f.ram + "/root/.ssh/authorized_keys":           "no-port-forwarding,command=\"echo 'Please login as the user \\\"vpcuser\\\"'\" ssh-rsa AAAAmovekey\n",
		f.ram + "/etc/ssh/sshd_config":                 "Include /etc/ssh/sshd_config.d/*.conf\nPermitRootLogin no\nPasswordAuthentication no\n",
		f.ram + "/etc/ssh/sshd_config.d/50-cloud.conf": "permitrootlogin no\nX11Forwarding no\n",
		f.ram + "/etc/cloud/cloud.cfg":                 "disable_root: true\n",
		boot + "/vmlinuz-5.14.0-611.el9.x86_64":        "kernel",
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(f.dir, "bin")
	stub := func(name, body string) {
		if err := writeStub(filepath.Join(bin, name), []byte("#!/bin/sh\necho \""+name+" $*\" >>\"$CALLS\"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("getent", `[ "$1 $2" = "passwd vpcuser" ] && echo "vpcuser:x:1000:1000::/home/vpcuser:/bin/bash"`)
	stub("uname", `echo 5.14.0-611.el9.x86_64`)
	stub("sync", "")
	stub("lsblk", `case "$*" in
"-ndo PKNAME /dev/nvme0n1p4"|"-ndo PKNAME /dev/nvme0n1p3"|"-ndo PKNAME /dev/nvme0n1p2") echo nvme0n1 ;;
"-ndo SERIAL /dev/nvme0n1") echo R3SH3BE00HZ ;;
"-dn -o NAME,SERIAL") printf 'nvme0n1 OTHER0001\nnvme1n1 R3SH3BE00HZ\n' ;;
esac`)
	agent := filepath.Join(f.dir, "agent", "v2v-agent")
	if err := os.MkdirAll(filepath.Dir(agent), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\necho \"agent $*\" >>\"$CALLS\"\n"
	if agentFails != "" {
		body += "[ \"$1\" = " + agentFails + " ] && { echo 'v2v-agent: the kernel refused to load' >&2; exit 1; }\n"
	}
	body += "exit 0\n"
	if err := writeStub(agent, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	extra := []string{"LOGIN=vpcuser", "MARKER=0a1b2c", "AGENT=" + agent, "BOOTDIR=" + boot, "ENVDIR=" + filepath.Join(f.dir, "envdir")}
	return f, extra
}

// waitCall waits for a call the detached part of the script makes, and returns the calls then. The detached part is a
// separate process the script does not wait for, so how long it takes depends on the load on the machine; the wait
// ends when the call appears, or at the test binary's own deadline, and has no limit of its own.
func waitCall(t *testing.T, f *bmRamFixture, prefix string) []string {
	t.Helper()
	deadline, bounded := t.Deadline()
	for !bounded || time.Now().Before(deadline) {
		if calls := f.called(t); callIndex(calls, prefix) >= 0 {
			return calls
		}
		time.Sleep(20 * time.Millisecond)
	}
	return f.called(t)
}

func callIndex(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

// D141 to D144: the environment is the server's own root, packed from the RAM copy, started on the server's own
// kernel. Root logs in with the move's key; cloud-init does not run; nothing in it mounts the drive.
func TestBMRamKexecPacksTheRAMCopyAndLoadsTheStockKernel(t *testing.T) {
	t.Parallel()
	f, extra := kexecFixture(t, "")
	out, err := f.run(t, "kexec", extra...)
	if err != nil {
		t.Fatalf("kexec failed: %v\n%s", err, out)
	}
	run := filepath.Join(f.dir, "run")
	img := run + "/v2v-env.img"
	calls := waitCall(t, f, "systemctl kexec")
	iImage := callIndex(calls, "agent image "+f.ram+" "+img)
	iUmount := callIndex(calls, "umount "+f.ram)
	iLoad := callIndex(calls, "agent kexec-load "+filepath.Join(f.dir, "boot")+"/vmlinuz-5.14.0-611.el9.x86_64 "+img+" 0a1b2c")
	iKexec := callIndex(calls, "systemctl kexec")
	if iImage < 0 || iUmount < iImage || iLoad < iUmount || iKexec < iLoad {
		t.Fatalf("want image, then the RAM copy freed, then load, then kexec: %v", calls)
	}
	if callIndex(calls, "tar ") < 0 || callIndex(calls, "pivot_root") >= 0 {
		t.Errorf("the root must be copied as for the pivot, and never pivoted: %v", calls)
	}
	read := func(p string) string {
		b, err := os.ReadFile(f.ram + p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("/root/.ssh/authorized_keys"); got != "ssh-rsa AAAAmovekey move\n" {
		t.Errorf("root's keys are not the login user's: %q", got)
	}
	if st, err := os.Stat(f.ram + "/root/.ssh/authorized_keys"); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("root's keys file: %v %v", st, err)
	}
	cfg := read("/etc/ssh/sshd_config")
	if !strings.HasPrefix(cfg, "PermitRootLogin prohibit-password\n") || strings.Contains(strings.ToLower(cfg), "permitrootlogin no") {
		t.Errorf("sshd_config:\n%s", cfg)
	}
	if strings.Contains(strings.ToLower(read("/etc/ssh/sshd_config.d/50-cloud.conf")), "permitrootlogin") {
		t.Errorf("a drop-in still sets PermitRootLogin")
	}
	if _, err := os.Stat(f.ram + "/etc/cloud/cloud-init.disabled"); err != nil {
		t.Errorf("cloud-init is not turned off in the environment: %v", err)
	}
	if got := read("/etc/fstab"); got != "tmpfs /tmp tmpfs defaults 0 0\n" {
		t.Errorf("fstab keeps a drive line:\n%s", got)
	}
	if got := read("/etc/v2v-bm/boot-serial"); got != "R3SH3BE00HZ\n" {
		t.Errorf("boot drive serial: %q", got)
	}
	if !strings.Contains(out, "boot-drive=/dev/nvme0n1\n") || !strings.Contains(out, "bm-ram: kexec started") {
		t.Errorf("output:\n%s", out)
	}
}

// D146: a refused load leaves the stock system running, and says so.
func TestBMRamKexecStopsWhenTheKernelRefusesTheLoad(t *testing.T) {
	t.Parallel()
	f, extra := kexecFixture(t, "kexec-load")
	out, err := f.run(t, "kexec", extra...)
	if err == nil || !strings.Contains(out, "the kernel refused to load") {
		t.Fatalf("want a load failure, got %v\n%s", err, out)
	}
	if f.count(t, "systemctl kexec") != 0 || f.count(t, "agent kexec-exec") != 0 {
		t.Errorf("kexec ran after a refused load: %v", f.called(t))
	}
}

// When systemd will not do the kexec, the agent does it after a sync.
func TestBMRamKexecFallsBackToTheAgentAfterASync(t *testing.T) {
	t.Parallel()
	f, extra := kexecFixture(t, "", "systemctl")
	out, err := f.run(t, "kexec", extra...)
	if err != nil {
		t.Fatalf("kexec failed: %v\n%s", err, out)
	}
	calls := waitCall(t, f, "agent kexec-exec")
	if i, j := callIndex(calls, "sync"), callIndex(calls, "agent kexec-exec"); i < 0 || j < i {
		t.Errorf("want sync then the agent's kexec: %v", calls)
	}
}

func TestBMRamKexecRefuses(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *bmRamFixture, extra []string) []string{
		"no key for the login user": func(f *bmRamFixture, extra []string) []string {
			os.Remove(f.ram + "/home/vpcuser/.ssh/authorized_keys")
			return extra
		},
		"no marker": func(_ *bmRamFixture, extra []string) []string { return append(extra, "MARKER=") },
		"no kernel": func(f *bmRamFixture, extra []string) []string {
			os.Remove(filepath.Join(f.dir, "boot", "vmlinuz-5.14.0-611.el9.x86_64"))
			return extra
		},
	} {
		f, extra := kexecFixture(t, "")
		out, err := f.run(t, "kexec", change(f, extra)...)
		if err == nil {
			t.Errorf("%s: accepted\n%s", name, out)
		}
		if f.count(t, "agent kexec-load") != 0 {
			t.Errorf("%s: loaded a kernel", name)
		}
	}
}

// D144: after the kexec, /run is new and the drive may have another name; release finds it by the serial number the
// kexec step put in the environment, and rereads its partition table.
func TestBMRamReleaseInTheEnvironmentFindsTheDriveBySerial(t *testing.T) {
	t.Parallel()
	f, extra := kexecFixture(t, "")
	envdir := filepath.Join(f.dir, "envdir")
	if err := os.MkdirAll(envdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envdir+"/boot-serial", []byte("R3SH3BE00HZ\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "release", extra...)
	if err != nil {
		t.Fatalf("release failed: %v\n%s", err, out)
	}
	if callIndex(f.called(t), "blockdev --rereadpt /dev/nvme1n1") < 0 {
		t.Errorf("the drive with the serial was not reread: %v", f.called(t))
	}
	got, _ := os.ReadFile(filepath.Join(f.dir, "run", "v2v-bm-boot-drive"))
	if string(got) != "/dev/nvme1n1\n" {
		t.Errorf("boot drive file: %q", got)
	}
}

func TestBMRamKexecContinuesWhenTarReportsAChangedFileAndStopsOnARealFailure(t *testing.T) {
	t.Parallel()
	f, extra := kexecFixture(t, "")
	if out, err := f.run(t, "kexec", append(extra, "TAR_RC=1")...); err != nil || !strings.Contains(out, "kexec started") {
		t.Fatalf("tar exit 1 stopped the kexec start: %v\n%s", err, out)
	}
	f2, extra2 := kexecFixture(t, "")
	if out, err := f2.run(t, "kexec", append(extra2, "TAR_RC=2")...); err == nil {
		t.Fatalf("a failed copy did not stop the kexec start:\n%s", out)
	}
}

// The agent runs from the RAM root's own folder: /run is mounted noexec on IBM's Ubuntu 24.04 image (#407).
func TestBMScriptsDoNotRunTheAgentFromRun(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"bm-ssh.sh", "bm-ram.sh", "bm-attach.sh", "bm-prepare.sh", "bm-start.sh"} {
		b, _ := scripts.ReadFile("scripts/" + n)
		if strings.Contains(string(b), "/run/v2v-agent") {
			t.Errorf("%s runs the agent from /run", n)
		}
	}
	b, _ := scripts.ReadFile("scripts/bm-ssh.sh")
	if !strings.Contains(string(b), "/var/lib/v2v-agent") {
		t.Error("the agent folder is not /var/lib/v2v-agent")
	}
}

func TestBMPrepareFailsClearlyWhenTheAgentFolderIsNoExec(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f.state, "mountopts"), []byte("rw,nosuid,nodev,noexec,relatime\n"), 0o644)
	out, err := f.run(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1")
	if err == nil || !strings.Contains(out, "noexec") || f.count("agent prepare") != 0 {
		t.Fatalf("%v %q", err, out)
	}
}
