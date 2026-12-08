package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// bmDrivesFixture runs the bm-*.sh worker scripts against stubs. The ssh stub runs the server's side here, in folders of
// the test, so the server-side scripts run for real; qemu-nbd, dmsetup, losetup and the rest only log. The fake copy
// agent creates its sockets as files, writes "boot drive unlocked" to its log on SIGUSR1, and logs "prepare".
type bmDrivesFixture struct {
	dir, wk, srvAgent, srvRun, sys, dev, state, calls string
	env                                               []string
}

const fakeAgent = `#!/bin/bash
case $1 in
prepare) shift; echo "agent prepare $*" >>"$CALLS" ;;
serve)
	shift
	echo "agent serve $*" >>"$CALLS"
	while [ $# -gt 0 ]; do touch "${2#*=}"; shift 2; done
	trap 'echo "v2v-agent: boot drive unlocked" >&2' USR1
	trap 'exit 0' TERM
	while :; do /bin/sleep 0.05; done
	;;
esac
`

// fakeRam stands in for bm-ram.sh on the server. RELEASE_FAILS (a file) holds how many releases still fail with 3.
// MODE=kexec "boots" the environment by writing its marker into the fake /proc/cmdline, unless env-never-up is set.
const fakeRam = `case $MODE in
start) if [ -e "$STATE/pivot-fails" ]; then echo failed >"$RUNDIR/v2v-bm-pivot.state"; exit 1; fi; echo ok >"$RUNDIR/v2v-bm-pivot.state"; echo /dev/nvme0n1 >"$RUNDIR/v2v-bm-boot-drive"; echo "ram start" >>"$CALLS" ;;
kexec)
	echo "ram kexec $LOGIN $MARKER $AGENT" >>"$CALLS"
	if [ -e "$STATE/kexec-fails" ]; then echo "bm-ram: the kernel refused to load" >&2; exit 1; fi
	[ -e "$STATE/env-never-up" ] || echo "BOOT_IMAGE=x v2v.env=$MARKER" >"$STATE/cmdline"
	echo /dev/nvme0n1 >"$RUNDIR/v2v-bm-boot-drive"
	;;
release)
	echo "ram release" >>"$CALLS"
	n=$(cat "$STATE/release-fails" 2>/dev/null || echo 0)
	if [ "$n" -gt 0 ]; then echo $((n - 1)) >"$STATE/release-fails"; exit 3; fi
	;;
esac
`

func newBMDrivesFixture(t *testing.T) *bmDrivesFixture {
	t.Helper()
	f := &bmDrivesFixture{dir: t.TempDir()}
	f.wk = filepath.Join(f.dir, "wk")
	f.srvAgent = filepath.Join(f.dir, "srv", "agent")
	f.srvRun = filepath.Join(f.dir, "srv", "run")
	f.sys = filepath.Join(f.dir, "sys")
	f.dev = filepath.Join(f.dir, "dev")
	f.state = filepath.Join(f.dir, "state")
	f.calls = filepath.Join(f.dir, "calls.log")
	bin := filepath.Join(f.dir, "bin")
	for _, d := range []string{f.wk, f.srvRun, f.dev + "/mapper", f.state, bin, f.sys + "/nbd0", f.sys + "/nbd1", f.sys + "/nbd2"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"nbd0", "nbd1", "nbd2"} { // a kernel's NBD queue: requests up to 32 MiB allowed, 1280 KiB used
		q := filepath.Join(f.sys, n, "queue")
		if err := os.MkdirAll(q, 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(q, "max_hw_sectors_kb"), "32768\n", 0o644)
		write(filepath.Join(q, "max_sectors_kb"), "1280\n", 0o644)
	}
	write(filepath.Join(f.wk, "v2v-agent"), fakeAgent, 0o700)
	write(filepath.Join(f.wk, "bm-ram.sh"), fakeRam, 0o600)
	write(filepath.Join(f.wk, "id"), "key", 0o600)
	stub := func(name, body string) {
		if err := writeStub(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	logged := func(name, extra string) { stub(name, `echo "`+name+` $*" >>"$CALLS"`+"\n"+extra) }
	// ssh: options are skipped; -N -L makes the local socket and stays up until the test ends (stopAll or bm-detach.sh end it), so a slow machine cannot outlast it; "true" answers unless the server
	// is down; anything else runs here.
	stub("ssh", `fwd=""; nofwd=""; args=()
while [ $# -gt 0 ]; do
	case $1 in
	-i|-o|-c) args+=("$1 $2"); shift 2 ;;
	-L) fwd=$2; shift 2 ;;
	-N) nofwd=1; shift ;;
	*) break ;;
	esac
done
target=$1; shift
echo "ssh ${args[*]} $target ${fwd:+-L $fwd }$*" >>"$CALLS"
[ -e "$STATE/server-down" ] && { echo "ssh: connect to host: Connection timed out" >&2; exit 255; }
if [ -n "$nofwd" ]; then touch "${fwd%%:*}"; exec /bin/sleep 120; fi
exec bash -c "$*"
`)
	stub("sudo", `[ "$1" = -n ] && shift; exec "$@"`)
	stub("setsid", `exec "$@"`)
	stub("nohup", `exec "$@"`)
	// The stand-in sleep is 50 times shorter than a second, so the waits that count whole sleeps are given 50 times the
	// tries: WAIT_SECONDS above, and the 30 tries that bm-attach.sh has no setting for. A slow machine then has 30 s, not
	// the half second a plain 30 tries of the shorter sleep would give.
	stub("sleep", `exec /bin/sleep 0.02`)
	stub("seq", `if [ "$1 $2" = "1 30" ]; then exec /usr/bin/seq 1 1500; fi; exec /usr/bin/seq "$@"`)
	stub("findmnt", `case "$*" in *OPTIONS*) cat "$STATE/mountopts" 2>/dev/null || echo rw,relatime ;; *) cat "$STATE/fstype" 2>/dev/null || echo tmpfs ;; esac`)
	logged("modprobe", "")
	logged("sync", "")
	logged("sgdisk", "")
	logged("dd", "")
	logged("qemu-nbd", `case $1 in
--connect=*) d=${1#--connect=}; touch "$SYS_BLOCK/${d##*/}/pid" ;;
--disconnect) rm -f "$SYS_BLOCK/${2##*/}/pid" ;;
esac`)
	logged("blockdev", `case $1 in
--getsz) echo 937703088 ;;
--getsize64) case $2 in */nvme0n1) echo 480103981056 ;; *) echo 3840755982336 ;; esac ;;
esac`)
	stub("dmsetup", `case $1 in
info) [ -e "$STATE/dm-$2" ] ;;
create|reload) t=$(cat); printf '%s\n' "$t" >"$STATE/dm-$2"; echo "dmsetup $1 $2 $(printf '%s' "$t" | tr '\n' '|')" >>"$CALLS" ;;
remove) rm "$STATE/dm-$2"; echo "dmsetup remove $2" >>"$CALLS" ;;
*) echo "dmsetup $*" >>"$CALLS" ;;
esac`)
	stub("losetup", `case $1 in
-j) [ -e "$STATE/loop" ] && echo "/dev/loop0: []: ($2)" ;;
--find) touch "$STATE/loop"; echo "losetup --find" >>"$CALLS"; echo /dev/loop0 ;;
-d) rm -f "$STATE/loop"; echo "losetup -d $2" >>"$CALLS" ;;
esac`)
	stub("blkid", `echo "${PTTYPE:-gpt}"`)
	stub("lsblk", `printf 'nvme0n1 480103981056 disk\nnvme10n1 3840755982336 disk\nnvme2n1 3840755982336 disk\nsda 1000 disk\nloop0 1 loop\n'`)
	f.env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CALLS="+f.calls, "STATE="+f.state,
		"V2V_BM_DIR="+f.wk, "V2V_BM_HEAD_DIR="+filepath.Join(f.dir, "head"), "SYS_BLOCK="+f.sys, "DEV_DIR="+f.dev,
		"SRV_AGENT_DIR="+f.srvAgent, "SRV_RUN_DIR="+f.srvRun, "WAIT_TRIES=3", "WAIT_SECONDS=1500", "RETRY_SECONDS=0",
		"TUNNEL_RETRY_SECONDS=0", "SERVER=10.250.202.10", "LOGIN=root", "SRV_CMDLINE="+filepath.Join(f.state, "cmdline"))
	t.Cleanup(f.stopAll)
	return f
}

// stopAll ends the fake agent and the forward loops the scripts left running.
func (f *bmDrivesFixture) stopAll() {
	for _, p := range []string{filepath.Join(f.srvAgent, "agent.pid")} {
		if b, err := os.ReadFile(p); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
	pids, _ := filepath.Glob(filepath.Join(f.wk, "tunnel-*.pid"))
	for _, p := range pids {
		n := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "tunnel-"), ".pid")
		os.WriteFile(filepath.Join(f.wk, "stop-"+n), nil, 0o644)
		if b, err := os.ReadFile(p); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				exec.Command("pkill", "-TERM", "-P", strconv.Itoa(pid)).Run()
				syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
	time.Sleep(200 * time.Millisecond)
}

func (f *bmDrivesFixture) run(t *testing.T, name string, extra ...string) (string, error) {
	t.Helper()
	common, err := scripts.ReadFile("scripts/bm-ssh.sh")
	if err != nil {
		t.Fatal(err)
	}
	body, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if name != "bm-key.sh" {
		text = string(common) + text
	}
	cmd := exec.Command("bash", "-c", text)
	cmd.Env = append(append([]string(nil), f.env...), extra...)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out) + string(ee.Stderr), err
	}
	return string(out), err
}

func (f *bmDrivesFixture) called() []string {
	b, _ := os.ReadFile(f.calls)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *bmDrivesFixture) count(prefix string) int {
	n := 0
	for _, c := range f.called() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *bmDrivesFixture) index(prefix string) int {
	for i, c := range f.called() {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func (f *bmDrivesFixture) mustRun(t *testing.T, name string, extra ...string) string {
	t.Helper()
	out, err := f.run(t, name, extra...)
	if err != nil {
		t.Fatalf("%s: %v\n%s\ncalls: %v", name, err, out, f.called())
	}
	return out
}

func (f *bmDrivesFixture) attached(t *testing.T) {
	t.Helper()
	f.mustRun(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1 /dev/nvme2n1")
	out := f.mustRun(t, "bm-attach.sh", "DRIVES=0=/dev/nvme0n1 1=/dev/nvme2n1")
	if out != "attached bmd0\nattached bmd1\n" {
		t.Fatalf("attach printed %q", out)
	}
}

func TestBMKeyNeedsTmpfs(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f.wk, "known_hosts"), []byte("10.250.202.10 ssh-ed25519 AAAA\n"), 0o600)
	os.Remove(filepath.Join(f.wk, "id"))
	cmd := exec.Command("bash", "-c", mustScript(t, "bm-key.sh"))
	cmd.Env = f.env
	cmd.Stdin = strings.NewReader("THE KEY")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(f.wk, "id")); string(b) != "THE KEY" {
		t.Fatalf("key file %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(f.wk, "id")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(f.wk, "known_hosts")); len(b) != 0 {
		t.Fatal("the old host key was kept")
	}

	os.WriteFile(filepath.Join(f.state, "fstype"), []byte("ext4\n"), 0o644)
	os.Remove(filepath.Join(f.wk, "id"))
	cmd = exec.Command("bash", "-c", mustScript(t, "bm-key.sh"))
	cmd.Env = f.env
	cmd.Stdin = strings.NewReader("THE KEY")
	if _, err := cmd.CombinedOutput(); err == nil {
		t.Fatal("a key was written off a tmpfs")
	}
	if _, err := os.Stat(filepath.Join(f.wk, "id")); err == nil {
		t.Fatal("the key file exists")
	}
}

func mustScript(t *testing.T, name string) string {
	b, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBMStartLearnsTheHostKeyOnceAndListsDrives(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	out := f.mustRun(t, "bm-start.sh")
	want := "drive=/dev/nvme0n1 480103981056\ndrive=/dev/nvme2n1 3840755982336\ndrive=/dev/nvme10n1 3840755982336\n"
	if out != want {
		t.Fatalf("got %q", out)
	}
	ssh := []string{}
	for _, c := range f.called() {
		if strings.HasPrefix(c, "ssh ") {
			ssh = append(ssh, c)
		}
	}
	if !strings.HasPrefix(ssh[0], "ssh -o StrictHostKeyChecking=accept-new ") {
		t.Fatalf("the first connection does not record the host key: %s", ssh[0])
	}
	for _, c := range ssh[1:] {
		if strings.Contains(c, "accept-new") || !strings.Contains(c, "-o StrictHostKeyChecking=yes") {
			t.Fatalf("a later connection does not check the host key: %s", c)
		}
	}
	if f.count("ram start") != 1 || f.count("ram release") != 1 {
		t.Fatalf("calls %v", f.called())
	}
	// a server already in RAM is not moved again
	f.mustRun(t, "bm-start.sh")
	if f.count("ram start") != 1 {
		t.Fatal("the server was moved to RAM twice")
	}
}

func TestBMStartRetriesTheReleaseOnce(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f.state, "release-fails"), []byte("1"), 0o644)
	out := f.mustRun(t, "bm-start.sh")
	if !strings.HasPrefix(out, "release-retried\ndrive=/dev/nvme0n1") {
		t.Fatalf("got %q", out)
	}
	f2 := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f2.state, "release-fails"), []byte("2"), 0o644)
	if out, err := f2.run(t, "bm-start.sh"); err == nil || !strings.Contains(out, "could not be freed") {
		t.Fatalf("two failed releases: %v %q", err, out)
	}
	if f2.count("ram release") != 2 {
		t.Fatalf("releases %d", f2.count("ram release"))
	}
}

func TestBMStartFailsClearlyWhenTheServerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f.state, "server-down"), nil, 0o644)
	out, err := f.run(t, "bm-start.sh")
	if err == nil || !strings.Contains(out, "did not answer SSH") || !strings.Contains(out, "timed out") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestBMPrepareZeroesOncePerRunFromRAM(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	head := filepath.Join(f.dir, "head", "head-0.img")
	f.mustRun(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1 /dev/nvme2n1")
	if f.count("agent prepare /dev/nvme0n1 /dev/nvme2n1") != 1 {
		t.Fatalf("calls %v", f.called())
	}
	if fi, err := os.Stat(head); err != nil || fi.Size() != 1<<20 {
		t.Fatalf("head file %v %v", fi, err)
	}
	// the copy has written the held-back MiB; a second prepare must neither zero the drives nor the file
	os.WriteFile(head, []byte("copied partition table"), 0o600)
	f.mustRun(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1 /dev/nvme2n1")
	if f.count("agent prepare") != 1 {
		t.Fatal("the drives were zeroed twice")
	}
	if b, _ := os.ReadFile(head); string(b) != "copied partition table" {
		t.Fatal("the held-back MiB was replaced")
	}
}

func TestBMAttachHoldsBackTheBootDrivesFirstMiB(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	if f.count("agent serve --boot /dev/nvme0n1="+f.srvAgent+"/nvme0n1.sock --data /dev/nvme2n1="+f.srvAgent+"/nvme2n1.sock") != 1 {
		t.Fatalf("agent not started as expected: %v", f.called())
	}
	boot := "dmsetup create v2v-bm-0 0 2048 linear /dev/loop0 0|2048 937701040 linear " + f.dev + "/nbd0 2048"
	if f.count(boot) != 1 {
		t.Fatalf("boot table wrong: %v", f.called())
	}
	if f.count("dmsetup create v2v-bm-1 0 937703088 linear "+f.dev+"/nbd1 0") != 1 {
		t.Fatalf("data table wrong: %v", f.called())
	}
	if f.count("qemu-nbd --connect="+f.dev+"/nbd0 --image-opts driver=raw,file.driver=nbd,file.server.type=unix,file.server.path="+f.wk+"/fwd/0.sock,file.export=nvme0n1,") != 1 {
		t.Fatalf("qemu-nbd: %v", f.called())
	}
	if l, err := os.Readlink(filepath.Join(f.dev, "bmd0")); err != nil || l != f.dev+"/mapper/v2v-bm-0" {
		t.Fatalf("link %q %v", l, err)
	}
	// nothing can have written the server's first MiB: no unlock, no copy onto the drive
	if f.count("dd ") != 0 || f.count("sgdisk") != 0 {
		t.Fatalf("written before WriteHead: %v", f.called())
	}
	if b, _ := os.ReadFile(filepath.Join(f.srvAgent, "agent.log")); strings.Contains(string(b), "unlocked") {
		t.Fatal("the agent was unlocked by attach")
	}
}

func TestBMAttachAgainKeepsWhatIsAttached(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	if out := f.mustRun(t, "bm-attach.sh", "DRIVES=0=/dev/nvme0n1 1=/dev/nvme2n1"); out != "attached bmd0\nattached bmd1\n" {
		t.Fatalf("second attach printed %q", out)
	}
	if n := f.count("qemu-nbd --connect"); n != 2 {
		t.Fatalf("qemu-nbd connected %d times", n)
	}
	if n := f.count("dmsetup create"); n != 2 {
		t.Fatalf("dm created %d times", n)
	}
	if n := f.count("agent serve"); n != 1 {
		t.Fatalf("agent started %d times", n)
	}
}

// TestBMAttachTunesTheCopyPath checks the settings that keep the copy above the spec's 60 MB/s (#409): the forward
// prefers AES-GCM, each NBD device takes requests as large as the kernel allows before the device-mapper device is
// built on it, and both devices read ahead 4 MiB.
func TestBMAttachTunesTheCopyPath(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	fwd := 0
	for _, c := range f.called() {
		if strings.HasPrefix(c, "ssh ") && strings.Contains(c, " -L ") {
			fwd++
			if !strings.Contains(c, "-c aes128-gcm@openssh.com,chacha20-poly1305@openssh.com") || !strings.Contains(c, "-o Compression=no") {
				t.Fatalf("forward without the cipher list or with compression: %s", c)
			}
		}
	}
	if fwd != 2 {
		t.Fatalf("%d forwards: %v", fwd, f.called())
	}
	for _, n := range []string{"nbd0", "nbd1"} {
		if b, _ := os.ReadFile(filepath.Join(f.sys, n, "queue", "max_sectors_kb")); strings.TrimSpace(string(b)) != "32768" {
			t.Fatalf("%s max_sectors_kb %q", n, b)
		}
	}
	for _, want := range []string{"blockdev --setra 8192 " + f.dev + "/nbd0", "blockdev --setra 8192 " + f.dev + "/mapper/v2v-bm-0",
		"blockdev --setra 8192 " + f.dev + "/nbd1", "blockdev --setra 8192 " + f.dev + "/mapper/v2v-bm-1"} {
		if f.count(want) != 1 {
			t.Fatalf("no %q: %v", want, f.called())
		}
	}
	if f.index("blockdev --setra 8192 "+f.dev+"/nbd0") > f.index("dmsetup create v2v-bm-0") {
		t.Fatal("the NBD device was tuned after the device-mapper device was built on it")
	}
}

func TestBMAttachRefusesWithoutTheHeldBackMiB(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	out, err := f.run(t, "bm-attach.sh", "DRIVES=0=/dev/nvme0n1")
	if err == nil || !strings.Contains(out, "held-back first MiB") {
		t.Fatalf("%v %q", err, out)
	}
	if f.count("qemu-nbd") != 0 || f.count("agent serve") != 0 {
		t.Fatal("attached anyway")
	}
}

func TestBMAttachFailsClearlyWhenAConnectionIsGone(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	os.Remove(filepath.Join(f.sys, "nbd1", "pid"))
	out, err := f.run(t, "bm-attach.sh", "DRIVES=0=/dev/nvme0n1 1=/dev/nvme2n1")
	if err == nil || !strings.Contains(out, "drive 1") {
		t.Fatalf("%v %q", err, out)
	}
	if out := f.mustRun(t, "bm-links.sh"); !strings.Contains(out, "nbd-down 1") {
		t.Fatalf("links %q", out)
	}
}

func TestBMWriteHeadUnlocksWritesAndJoinsInOrder(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	f.mustRun(t, "bm-head.sh")
	if b, _ := os.ReadFile(filepath.Join(f.srvAgent, "agent.log")); !strings.Contains(string(b), "boot drive unlocked") {
		t.Fatal("the agent was not unlocked")
	}
	dd := f.index("dd if=/dev/loop0 of=" + f.dev + "/nbd0 bs=1048576 count=1")
	reload := f.index("dmsetup reload v2v-bm-0 0 937703088 linear " + f.dev + "/nbd0 0")
	sg := f.index("sgdisk -e " + f.dev + "/bmd0")
	if dd < 0 || reload < dd || sg < reload {
		t.Fatalf("order dd %d reload %d sgdisk %d: %v", dd, reload, sg, f.called())
	}
	// run again: only the backup table move is repeated
	f.mustRun(t, "bm-head.sh")
	if f.count("dd ") != 1 || f.count("sgdisk -e") != 2 {
		t.Fatalf("second run: %v", f.called())
	}
	// an attach after the head is written maps the whole drive
	f.mustRun(t, "bm-detach.sh")
	f.mustRun(t, "bm-attach.sh", "DRIVES=0=/dev/nvme0n1 1=/dev/nvme2n1")
	if f.count("dmsetup create v2v-bm-0 0 937703088 linear "+f.dev+"/nbd") != 1 {
		t.Fatalf("reattach after head: %v", f.called())
	}
}

func TestBMWriteHeadRefusesADiskWithoutGPT(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	out, err := f.run(t, "bm-head.sh", "PTTYPE=dos")
	if err == nil || !strings.Contains(out, "no GPT") || f.count("sgdisk") != 0 {
		t.Fatalf("%v %q", err, out)
	}
}

func TestBMDetachRemovesEverythingAndCanRunAgain(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	f.mustRun(t, "bm-detach.sh")
	for _, want := range []string{"dmsetup remove v2v-bm-0", "dmsetup remove v2v-bm-1", "losetup -d /dev/loop0", "qemu-nbd --disconnect " + f.dev + "/nbd0", "qemu-nbd --disconnect " + f.dev + "/nbd1"} {
		if f.count(want) != 1 {
			t.Fatalf("missing %q: %v", want, f.called())
		}
	}
	if f.index("dmsetup remove v2v-bm-0") > f.index("qemu-nbd --disconnect "+f.dev+"/nbd0") {
		t.Fatal("the network block device went before the device over it")
	}
	if _, err := os.Lstat(filepath.Join(f.dev, "bmd0")); err == nil {
		t.Fatal("bmd0 is still there")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "head", "head-0.img")); err != nil {
		t.Fatal("the held-back MiB was removed")
	}
	f.mustRun(t, "bm-detach.sh")
	f.mustRun(t, "bm-agent-stop.sh")
	f.mustRun(t, "bm-agent-stop.sh")
	if _, err := os.Stat(filepath.Join(f.srvAgent, "agent.pid")); err == nil {
		t.Fatal("the agent was not stopped")
	}
}

func TestBMLinksReportsEachProblem(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	if out := f.mustRun(t, "bm-links.sh"); out != "ok\n" {
		t.Fatalf("got %q", out)
	}
	f.mustRun(t, "bm-agent-stop.sh")
	if out := f.mustRun(t, "bm-links.sh"); !strings.Contains(out, "agent-stopped") {
		t.Fatalf("got %q", out)
	}
	os.WriteFile(filepath.Join(f.state, "server-down"), nil, 0o644)
	if out := f.mustRun(t, "bm-links.sh"); !strings.HasPrefix(out, "server-unreachable ") {
		t.Fatalf("got %q", out)
	}
}

func TestBMStartStopsWhenThePivotFailed(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	os.WriteFile(filepath.Join(f.state, "pivot-fails"), nil, 0o644)
	out, err := f.run(t, "bm-start.sh")
	if err == nil || !strings.Contains(out, "did not move to RAM (state 'failed')") || f.count("ram release") != 0 {
		t.Fatalf("%v %q", err, out)
	}
}

// A connection that drops after the server marked its drives prepared, but before the worker kept its zeroed first
// MiB, must not leave the move unable to attach; and a head is never made from nothing.
func TestBMPrepareFinishesAnInterruptedRun(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	head := filepath.Join(f.dir, "head", "head-0.img")
	os.MkdirAll(f.srvAgent, 0o700)
	os.WriteFile(filepath.Join(f.srvAgent, "prepared"), nil, 0o600)
	f.mustRun(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1")
	if _, err := os.Stat(head); err == nil {
		t.Fatal("a head was made with no prepare of this run behind it")
	}
	os.MkdirAll(filepath.Dir(head), 0o700)
	os.WriteFile(head+".pending", make([]byte, 1<<20), 0o600)
	f.mustRun(t, "bm-prepare.sh", "DRIVES=/dev/nvme0n1")
	if fi, err := os.Stat(head); err != nil || fi.Size() != 1<<20 {
		t.Fatalf("the pending head was not kept: %v", err)
	}
	if f.count("agent prepare") != 0 {
		t.Fatal("the drives were zeroed")
	}
}

// A server lost during the copy must be noticed in under two minutes (#477). The SSH forward notices the loss after
// ServerAliveInterval x ServerAliveCountMax (60 s, bm-ssh.sh), and qemu-nbd then keeps retrying for its reconnect delay
// before it fails the reads, which is when the copy sees the loss. The two together stay under two minutes.
func TestBMAttachGivesQemuNbdAShortReconnectDelay(t *testing.T) {
	t.Parallel()
	f := newBMDrivesFixture(t)
	f.attached(t)
	for _, n := range []string{"0", "1"} {
		if f.count("qemu-nbd --connect="+f.dev+"/nbd"+n+" ") != 1 {
			t.Fatalf("qemu-nbd for drive %s: %v", n, f.called())
		}
	}
	for _, c := range f.called() {
		if strings.HasPrefix(c, "qemu-nbd --connect=") && !strings.HasSuffix(c, ",file.reconnect-delay=30") {
			t.Fatalf("qemu-nbd does not give up after 30 s: %s", c)
		}
	}
}
