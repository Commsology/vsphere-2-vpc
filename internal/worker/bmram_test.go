package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bmRamFixture builds stub commands on PATH that log every call, a fake RAM root and a fake /proc. The script
// never touches the machine it runs on in these tests. bad names stubs that fail.
type bmRamFixture struct {
	dir, ram, proc, calls string
	env                   []string
}

func newBMRamFixture(t *testing.T, bad ...string) *bmRamFixture {
	t.Helper()
	f := &bmRamFixture{dir: t.TempDir()}
	f.ram = filepath.Join(f.dir, "ram")
	f.proc = filepath.Join(f.dir, "proc")
	f.calls = filepath.Join(f.dir, "calls.log")
	run := filepath.Join(f.dir, "run")
	bin := filepath.Join(f.dir, "bin")
	for _, d := range []string{f.ram + "/etc", f.ram + "/usr/sbin", f.ram + "/usr/lib/systemd", f.proc + "/self", run, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/usr/sbin/sshd", "/usr/lib/systemd/systemd"} {
		if err := os.WriteFile(f.ram+p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fstab := "UUID=1111 / xfs defaults 0 1\nUUID=2222 /boot xfs defaults 0 2\nUUID=3333 /boot/efi vfat umask=0077 0 2\n" +
		"/dev/nvme0n1p5 none swap sw 0 0\ntmpfs /tmp tmpfs defaults 0 0\n"
	if err := os.WriteFile(f.ram+"/etc/fstab", []byte(fstab), 0o644); err != nil {
		t.Fatal(err)
	}
	isBad := map[string]bool{}
	for _, b := range bad {
		isBad[b] = true
	}
	logging := func(name, extra string) {
		body := "#!/bin/sh\necho \"" + name + " $*\" >>\"$CALLS\"\n" + extra
		if isBad[name] {
			body += "exit 1\n"
		}
		if err := writeStub(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	logging("mount", "")
	logging("tar", "[ -z \"$TAR_RC\" ] || exit $TAR_RC\n")
	logging("pivot_root", "")
	logging("nsenter", "")
	logging("umount", "")
	logging("fakekill", "")
	logging("blockdev", "")
	logging("sleep", "exec /bin/sleep 0.1\n") // the stub pauses briefly so the detached part can finish
	// setsid and nohup run their command at once, so the detached part has finished when the script looks.
	logging("setsid", "exec \"$@\"\n")
	logging("nohup", "exec \"$@\"\n")
	logging("systemctl", `case $1 in
list-units) printf 'ssh.service loaded active running OpenBSD Secure Shell server\ncups.service loaded active running CUPS\nauditd.service loaded active running Security Auditing\nsystemd-journald.service loaded active running Journal\nNetworkManager.service loaded active running NM\n' ;;
esac
`)
	logging("findmnt", `case "$*" in
"-n -o SOURCE /") echo /dev/nvme0n1p4 ;;
"-rn -o TARGET,SOURCE") printf '/ tmpfs\n/boot /dev/nvme0n1p3\n/boot/efi /dev/nvme0n1p2\n/data /dev/sdb1\n' ;;
esac
`)
	logging("lsblk", `case "$*" in
"-ndo PKNAME /dev/nvme0n1p4"|"-ndo PKNAME /dev/nvme0n1p3"|"-ndo PKNAME /dev/nvme0n1p2") echo nvme0n1 ;;
"-ndo PKNAME /dev/sdb1") echo sdb ;;
esac
`)
	for _, pm := range []string{"apt", "apt-get", "dpkg", "dnf", "yum", "rpm", "zypper", "pip", "pip3"} {
		logging(pm, "")
	}
	f.env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CALLS="+f.calls, "RAMDIR="+f.ram,
		"PROCDIR="+f.proc, "RUNDIR="+run, "POLL_SECONDS=100", "KILLCMD=fakekill")
	return f
}

// started puts the files a finished start leaves, so a release test does not run the start again.
func (f *bmRamFixture) started(t *testing.T) {
	t.Helper()
	run := filepath.Join(f.dir, "run")
	if err := os.WriteFile(filepath.Join(run, "v2v-bm-pivot.state"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "v2v-bm-boot-drive"), []byte("/dev/nvme0n1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *bmRamFixture) run(t *testing.T, mode string, extra ...string) (string, error) {
	t.Helper()
	body, err := scripts.ReadFile("scripts/bm-ram.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", string(body))
	cmd.Env = append(append(f.env, "MODE="+mode), extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *bmRamFixture) called(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(f.calls)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *bmRamFixture) count(t *testing.T, prefix string) int {
	n := 0
	for _, c := range f.called(t) {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// fakeProc makes /proc/<pid> entries: mnt namespace ids and links to the old root.
func (f *bmRamFixture) fakeProc(t *testing.T, pid, ns, cwd string) {
	t.Helper()
	d := filepath.Join(f.proc, pid)
	if err := os.MkdirAll(filepath.Join(d, "ns"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("mnt:["+ns+"]", filepath.Join(d, "ns", "mnt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cwd, filepath.Join(d, "cwd")); err != nil {
		t.Fatal(err)
	}
}

func TestBMRamStartReportsTheBootDriveFoundInsideTheOS(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	out, err := f.run(t, "start")
	if err != nil {
		t.Fatalf("start failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "boot-drive=/dev/nvme0n1\n") {
		t.Errorf("the boot drive (the parent of the device mounted on /) is not reported:\n%s", out)
	}
}

// S-354: tar without --selinux loses the labels, and RHEL's sshd then fails under Enforcing. /boot is not copied: the
// RAM root never mounts it.
func TestBMRamStartCopiesTheRootWithLabelsAndSkipsOtherFileSystems(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	if out, err := f.run(t, "start"); err != nil {
		t.Fatalf("start failed: %v\n%s", err, out)
	}
	var creates int
	for _, c := range f.called(t) {
		if strings.HasPrefix(c, "tar ") && strings.Contains(c, " -c") {
			creates++
			for _, flag := range []string{"--selinux", "--xattrs", "--acls", "--one-file-system"} {
				if !strings.Contains(c, flag) {
					t.Errorf("tar call lacks %s: %s", flag, c)
				}
			}
		}
	}
	if creates != 1 {
		t.Errorf("want one tar create, got %d: %v", creates, f.called(t))
	}
}

// S-354: systemd mounted /boot again from the RAM root's fstab, and that mount blocked the partition table reread.
func TestBMRamStartDropsEveryDriveLineFromTheRAMRootsFstab(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	if out, err := f.run(t, "start"); err != nil {
		t.Fatalf("start failed: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(f.ram + "/etc/fstab")
	if string(got) != "tmpfs /tmp tmpfs defaults 0 0\n" {
		t.Errorf("fstab keeps a line that mounts a drive:\n%s", got)
	}
}

func TestBMRamStartStopsBeforeThePivotWhenTheCopyIsIncomplete(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	os.Remove(f.ram + "/usr/sbin/sshd")
	out, err := f.run(t, "start")
	if err == nil || !strings.Contains(out, "sshd") {
		t.Fatalf("want a failure naming sshd, got %v\n%s", err, out)
	}
	if f.count(t, "pivot_root") != 0 {
		t.Errorf("pivot_root ran with an incomplete copy")
	}
}

func TestBMRamStartStopsWhenTheCopyFails(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	if out, err := f.run(t, "start", "TAR_RC=2"); err == nil {
		t.Fatalf("a failed copy must fail the script:\n%s", out)
	}
	if f.count(t, "pivot_root") != 0 {
		t.Errorf("pivot_root ran after a failed copy")
	}
	// bm-start.sh polls this file; "failed" makes it stop at once instead of waiting for its tries (#406).
	if b, _ := os.ReadFile(filepath.Join(f.dir, "run", "v2v-bm-pivot.state")); strings.TrimSpace(string(b)) != "failed" {
		t.Errorf("the pivot state is %q, want failed", b)
	}
}

// GNU tar exits 1 for "file changed as we read it", which is not a failed copy (#406).
func TestBMRamStartContinuesWhenTarReportsAChangedFile(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	out, err := f.run(t, "start", "TAR_RC=1")
	if err != nil || !strings.Contains(out, "bm-ram: pivoted") {
		t.Fatalf("tar exit 1 stopped the start: %v\n%s", err, out)
	}
	if !strings.Contains(strings.Join(f.called(t), "\n"), "--warning=no-file-changed") {
		t.Errorf("the copy does not silence the changed-file warning:\n%v", f.called(t))
	}
}

func TestBMRamStartWritesFailedForAnyErrorBeforeThePivot(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t, "lsblk")
	if _, err := f.run(t, "start"); err == nil {
		t.Fatal("expected a failure")
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, "run", "v2v-bm-pivot.state")); strings.TrimSpace(string(b)) != "failed" {
		t.Errorf("the pivot state is %q, want failed", b)
	}
}

// S-286's trap: mount --move can warn on a mount. The script goes on.
func TestBMRamStartContinuesWhenMountMoveWarns(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	body := "#!/bin/sh\necho \"mount $*\" >>\"$CALLS\"\ncase \"$*\" in *--move*) echo 'mount: warning' >&2; exit 32 ;; esac\n"
	if err := writeStub(filepath.Join(f.dir, "bin", "mount"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "start")
	if err != nil {
		t.Fatalf("a mount --move warning stopped the script: %v\n%s", err, out)
	}
	if f.count(t, "mount -n --move") != 4 {
		t.Errorf("want /dev /proc /sys /run each moved with -n: %v", f.called(t))
	}
	if f.count(t, "pivot_root") != 1 {
		t.Errorf("pivot_root did not run after the warning")
	}
}

func TestBMRamStartRestartsSSHAndNetworkingButNotAuditd(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	if out, err := f.run(t, "start"); err != nil {
		t.Fatalf("start failed: %v\n%s", err, out)
	}
	calls := strings.Join(f.called(t), "\n")
	for _, u := range []string{"ssh.service", "NetworkManager.service", "systemd-journald.service", "cups.service"} {
		if !strings.Contains(calls, "systemctl restart "+u) {
			t.Errorf("%s was not restarted", u)
		}
	}
	if strings.Contains(calls, "restart auditd.service") {
		t.Errorf("auditd refuses a manual restart and must be left alone")
	}
	if strings.Index(calls, "restart ssh.service") > strings.Index(calls, "restart cups.service") {
		t.Errorf("ssh and the network must be back before the other services")
	}
	if !strings.Contains(calls, "systemctl daemon-reexec") {
		t.Errorf("systemd was not re-executed from the new root")
	}
}

// Spec 3.5: the script installs nothing.
func TestBMRamNeverCallsAPackageManager(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	f.fakeProc(t, "10", "1", "/oldroot/x")
	for _, mode := range []string{"start", "release"} {
		if out, err := f.run(t, mode); err != nil && mode == "start" {
			t.Fatalf("start failed: %v\n%s", err, out)
		}
	}
	for _, c := range f.called(t) {
		for _, pm := range []string{"apt ", "apt-get ", "dpkg ", "dnf ", "yum ", "rpm ", "zypper ", "pip ", "pip3 "} {
			if strings.HasPrefix(c, pm) {
				t.Errorf("package manager called: %s", c)
			}
		}
	}
	body, _ := scripts.ReadFile("scripts/bm-ram.sh")
	if strings.Contains(string(body), "fuser") || strings.Contains(string(body), "rsync") {
		t.Errorf("the script must use only tar, mount, pivot_root, nsenter and systemd, not fuser or rsync")
	}
}

func TestBMRamReleaseUnmountsTheOldRootInEveryNamespaceThatHoldsIt(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	f.started(t)
	// own namespace 100; two others, one with two processes
	f.fakeProc(t, "1", "100", "/")
	f.fakeProc(t, "20", "201", "/")
	f.fakeProc(t, "21", "201", "/")
	f.fakeProc(t, "30", "302", "/")
	os.MkdirAll(filepath.Join(f.proc, "self", "ns"), 0o755)
	os.Symlink("mnt:[100]", filepath.Join(f.proc, "self", "ns", "mnt"))
	out, err := f.run(t, "release")
	if err != nil {
		t.Fatalf("release failed: %v\n%s", err, out)
	}
	n := 0
	for _, c := range f.called(t) {
		if strings.HasPrefix(c, "nsenter ") && strings.HasSuffix(c, "-m umount -R /oldroot") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("want one nsenter unmount for each of the 2 other namespaces, got %d: %v", n, f.called(t))
	}
	if f.count(t, "umount -R /oldroot") < 1 {
		t.Errorf("the main namespace's old root was not unmounted")
	}
}

func TestBMRamReleaseKillsProcessesHoldingTheOldRootAndRetries(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	f.started(t)
	f.fakeProc(t, "40", "100", "/oldroot/home/vpcuser")
	f.fakeProc(t, "41", "100", "/")
	if _, err := f.run(t, "release"); err != nil {
		t.Fatalf("release failed: %v", err)
	}
	var killed []string
	for _, c := range f.called(t) {
		if strings.HasPrefix(c, "fakekill ") {
			killed = append(killed, c)
		}
	}
	if len(killed) != 1 || !strings.HasSuffix(killed[0], " 40") {
		t.Errorf("only the process whose directory is in the old root is killed: %v", killed)
	}
}

func TestBMRamReleaseUnmountsDriveMountsThenRereadsThePartitionTable(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	f.started(t)
	out, err := f.run(t, "release")
	if err != nil {
		t.Fatalf("release failed: %v\n%s", err, out)
	}
	calls := f.called(t)
	var iBoot, iEfi, iData, iReread = -1, -1, -1, -1
	for i, c := range calls {
		switch c {
		case "umount /boot":
			iBoot = i
		case "umount /boot/efi":
			iEfi = i
		case "umount /data":
			iData = i
		case "blockdev --rereadpt /dev/nvme0n1":
			iReread = i
		}
	}
	if iBoot < 0 || iEfi < 0 {
		t.Errorf("a mount from the boot drive was not unmounted: %v", calls)
	}
	if iData >= 0 {
		t.Errorf("a mount from another drive must be left alone")
	}
	if iReread < 0 || iReread < iBoot || iReread < iEfi {
		t.Errorf("the partition table must be reread after the unmounts: %v", calls)
	}
	if !strings.Contains(out, "bm-ram: ready") {
		t.Errorf("no ready line:\n%s", out)
	}
}

// Spec 3.5: the engine retries once and records it, so a held drive is a distinct, readable failure.
func TestBMRamReleaseFailsClearlyWhenTheDriveIsStillHeld(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t, "blockdev")
	f.started(t)
	out, err := f.run(t, "release")
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 3 {
		t.Fatalf("want exit status 3, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "bm-ram: the boot drive /dev/nvme0n1 is still held") {
		t.Errorf("message does not name the drive:\n%s", out)
	}
}

func TestBMRamReleaseRefusesWhenTheStartDidNotFinish(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t)
	out, err := f.run(t, "release")
	if err == nil || !strings.Contains(out, "bm-ram: start did not finish") {
		t.Fatalf("release must refuse without a finished start, got %v\n%s", err, out)
	}
	if f.count(t, "blockdev") != 0 {
		t.Errorf("blockdev ran without a pivot")
	}
}

func TestBMRamStartFailsWhenPivotRootFails(t *testing.T) {
	t.Parallel()
	f := newBMRamFixture(t, "pivot_root")
	out, err := f.run(t, "start")
	if err == nil || !strings.Contains(out, "bm-ram: the pivot did not finish") {
		t.Fatalf("want a pivot failure, got %v\n%s", err, out)
	}
	if f.count(t, "systemctl restart") != 0 {
		t.Errorf("services were restarted after a failed pivot")
	}
}
