//go:build !windows

package worker

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hvPassword has a space, a double quote, a dollar sign, a back quote and a backslash: it must reach the credentials
// file byte for byte and nowhere else.
const hvPassword = "p w\"$`x`\\9"

// hvWorld runs hyperv-fetch.sh, hyperv-status.sh and hyperv-cleanup.sh under bash with stand-ins for what the worker has:
// a mount that records its command line, its environment and the credentials file it was given, an umount, a qemu-img
// that copies the disk to the device file, and findmnt, blockdev and setsid. The share's content is a folder.
type hvWorld struct {
	dir, state, secrets, mnt, devs, bin string
	env                                 map[string]string
}

func newHVWorld(t *testing.T) *hvWorld {
	t.Helper()
	for _, tool := range []string{"bash", "base64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	w := &hvWorld{dir: dir, state: filepath.Join(dir, "state"), secrets: filepath.Join(dir, "run"), mnt: filepath.Join(dir, "mnt"),
		devs: filepath.Join(dir, "dev"), bin: filepath.Join(dir, "bin")}
	for _, d := range []string{w.state, w.devs, w.bin, filepath.Join(dir, "share", "VMs", "web01", "Virtual Hard Disks")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"VMs/web01/Virtual Hard Disks/web01.vhdx": "BOOTDISK", "VMs/web01/Virtual Hard Disks/data.vhd": "DATADISK"} {
		if err := os.WriteFile(filepath.Join(dir, "share", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "etc-hosts"), []byte("127.0.0.1 localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"vdb", "vdc"} {
		if err := os.WriteFile(filepath.Join(w.devs, d), []byte("OLD"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := writeStub(filepath.Join(w.bin, name), []byte("#!/usr/bin/env bash\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// mount "mounts" the share by making the mount point a link to the folder; it keeps what it was given
	write("mount", `printf '%s\n' "$@" > "$V2V_TEST_DIR/mount.argv"
env > "$V2V_TEST_DIR/mount.env"
cred=$(printf '%s\n' "$@" | grep -o 'credentials=[^,]*' | cut -d= -f2)
cp "$cred" "$V2V_TEST_DIR/mount.cred.seen"
perm=$(stat -c %a "$cred" 2>/dev/null || stat -f %Lp "$cred")
echo "$perm" > "$V2V_TEST_DIR/mount.cred.mode"
if [ -n "${MOUNT_FAIL:-}" ]; then echo "mount error(13): Permission denied" >&2; exit 32; fi
rmdir "$4" 2>/dev/null || rm -f "$4"
ln -s "$V2V_TEST_DIR/share" "$4"
`)
	write("umount", `echo "$1" >> "$V2V_TEST_DIR/umount.calls"
rm -f "$1"
mkdir -p "$1"
`)
	write("findmnt", `case "$*" in
  *FSTYPE*) echo "${FSTYPE:-tmpfs}" ;;
  *) [ -L "$2" ] ;;
esac
`)
	write("qemu-img", `if [ "$1" = info ]; then
  printf '%s\n' "$@" >> "$V2V_TEST_DIR/qemu.info.argv"
  f=${@: -1}
  case "${QEMU_INFO:-}" in
    qemu11) printf '{"children": [{"name": "file", "info": {"children": [], "virtual-size": 8388608, "filename": "%s", "format": "file", "actual-size": 1286144, "format-specific": {"type": "file", "data": {}}, "dirty-flag": false}}], "virtual-size": 800, "filename": "%s", "cluster-size": 8388608, "format": "vhdx", "actual-size": 1286144, "dirty-flag": false}\n' "$f" "$f"; exit 0;;
    noisy) echo "qemu-img: warning: a note on standard error" >&2; printf '{"virtual-size": 800, "filename": "%s", "format": "vhdx"}\n' "$f"; exit 0;;
    trailing) printf 'junk {"virtual-size": 800, "filename": "%s", "format": "vhdx"}\n' "$f"; exit 0;;
    qemu11raw) printf '{"children": [{"name": "file", "info": {"children": [], "virtual-size": 8388608, "filename": "%s", "format": "vhdx", "dirty-flag": false}}], "virtual-size": 800, "filename": "%s", "format": "raw", "dirty-flag": false}\n' "$f" "$f"; exit 0;;
  esac
  extra=""; fmt=vhdx; size=800; ext=""
  case "$f" in *.vhd) fmt=vpc;; esac
  case "${QEMU_INFO:-}" in backing) extra='"backing-filename": "/etc/shadow",';; foreign) extra='"data-file": "x", "other-filename": "/etc/shadow",';; format) fmt=raw;; big) size=5000;; repeated) ext='"extents": [{"filename": "'"$f"'"}], ';; esac
  echo '{"virtual-size": '$size', "filename": "'"$f"'", '"$extra"' "format": "'$fmt'", "format-specific": {"type": "'$fmt'", "data": {'"$ext"'"log-guid": "x"}}}'
  exit 0
fi
printf '%s\n' "$@" >> "$V2V_TEST_DIR/qemu.argv"
env > "$V2V_TEST_DIR/qemu.env"
src=${@: -2:1}; dst=${@: -1}
if [ "${QEMU_FAIL:-}" = read ]; then echo "qemu-img: error while reading at byte 1824522240: Bad file descriptor" >&2; exit 1; fi
if [ -n "${QEMU_FAIL:-}" ]; then echo "qemu-img: error while writing at byte 4096: No space left on device" >&2; exit 1; fi
cp "$src" "$dst"
echo "    (100.00/100%)"
`)
	// kinit keeps its command line, standard input and the two Kerberos variables, and makes the ticket cache file
	// with no KRB5CCNAME, the real kinit and kdestroy use the default cache, /tmp/krb5cc_<uid>; the world's default is a file
	// in its own folder
	write("kinit", `printf '%s\n' "$@" > "$V2V_TEST_DIR/kinit.argv"
cat > "$V2V_TEST_DIR/kinit.stdin"
env > "$V2V_TEST_DIR/kinit.env"
cp "$HV_KRB5CONF" "$V2V_TEST_DIR/kinit.conf.seen" 2>/dev/null
if [ -n "${KINIT_FAIL:-}" ]; then echo "kinit: Preauthentication failed while getting initial credentials" >&2; exit 1; fi
echo "$@" > "$V2V_TEST_DIR/kinit.flags"
cc=$(sed -n 's/^ *default_ccache_name = FILE:\(.*\)$/\1/p' "$HV_KRB5CONF" | sed "s/%{uid}/$(id -u)/")
echo TICKET > "$cc"
`)
	write("kdestroy", `echo called >> "$V2V_TEST_DIR/kdestroy.calls"
rm -f $(sed -n 's/^ *default_ccache_name = FILE:\(.*\)$/\1/p' "$HV_KRB5CONF" | sed "s/%{uid}/$(id -u)/")
`)
	// getent resolves the names in the hosts file only, as the worker does for a name its resolver does not know
	write("getent", `grep -qw -- "$2" "$HV_HOSTS"
`)
	write("blockdev", `echo 1000`)
	write("setsid", `exec "$@"`)
	write("sync", `exit 0`)
	w.env = map[string]string{
		"V2V_TEST_DIR": dir, "HV_STATE": w.state, "HV_SECRETS": w.secrets, "HV_MOUNT": w.mnt, "HV_DEV_DIR": w.devs, "HV_FILE_TARGETS": "1", "HV_POLL": "1",
		"HV_KRB5CONF": filepath.Join(dir, "etc-krb5.conf"), "HV_HOSTS": filepath.Join(dir, "etc-hosts"), "HV_KRBCC_DIR": filepath.Join(dir, "krbcc"),
		"TARGET_DEVS": "vdb vdc", "NO_ENCRYPTION": "0", "PATH": w.bin + ":" + os.Getenv("PATH"),
	}
	return w
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

var hvScriptDisks = [][3]string{
	{"vdb", "vhdx", "VMs/web01/Virtual Hard Disks/web01.vhdx"},
	{"vdc", "vpc", "VMs/web01/Virtual Hard Disks/data.vhd"},
}

func hvStdin(user, pass string, disks [][3]string) string {
	var b strings.Builder
	b.WriteString("SHARE " + b64("//hv.example/VMShare") + "\n")
	b.WriteString("USER " + b64(user) + "\n")
	b.WriteString("PASS " + b64(pass) + "\n")
	for _, d := range disks {
		b.WriteString("DISK " + d[0] + " " + d[1] + " " + b64(d[2]) + "\n")
	}
	return b.String()
}

func (w *hvWorld) script(t *testing.T, name string) string {
	t.Helper()
	body, err := fetchScript(name)
	if err != nil {
		t.Fatal(err)
	}
	exports := "export"
	for k := range w.env {
		exports += " " + k
	}
	return envHeader(w.env) + exports + "\n" + string(body)
}

func (w *hvWorld) start(t *testing.T, stdin string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", w.script(t, "hyperv-fetch.sh"))
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *hvWorld) waitExit(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(w.state, "hyperv.exit")); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fetch did not finish")
	return ""
}

func (w *hvWorld) runScript(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", w.script(t, name)).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", name, err, out)
	}
	return string(out)
}

func (w *hvWorld) read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// credentialsGone checks that no file anywhere in the world's folders holds the password, which is what a leftover
// credentials file would be, apart from the copy the stand-in mount took to inspect.
func (w *hvWorld) credentialsGone(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(w.secrets, "cred")); err == nil {
		t.Error("the credentials file is still there")
	}
	if entries, _ := os.ReadDir(w.secrets); len(entries) != 0 {
		t.Errorf("%s still holds %d entries", w.secrets, len(entries))
	}
	for _, f := range []string{"hyperv.log", "hyperv.progress", "hyperv.disks", "hyperv.exit", "hyperv-run.sh"} {
		if b, err := os.ReadFile(filepath.Join(w.state, f)); err == nil && strings.Contains(string(b), hvPassword) {
			t.Errorf("%s holds the password", f)
		}
	}
}

// ticketCache is where the default cache is: a file in the memory-backed folder the settings file names.
func (w *hvWorld) ticketCache() string {
	return filepath.Join(w.dir, "krbcc", fmt.Sprintf("krb5cc_%d", os.Getuid()))
}

func (w *hvWorld) unmounted(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(w.mnt); err == nil {
		if fi, _ := os.Lstat(w.mnt); fi.Mode()&os.ModeSymlink != 0 {
			t.Error("the share is still mounted")
		}
	}
}

// A bare metal drive is reused between runs and can end in the backup partition table of the guest it held before, so what lies
// after the disk is cleared there too (#581).
func TestHyperVFetchOnABareMetalDriveClearsWhatLiesAfterTheDisk(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["WHOLE_DRIVE"] = "1"
	if out, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	if st := w.runScript(t, "hyperv-status.sh"); !strings.Contains(st, "cleared vdb 200") || !strings.Contains(st, "cleared vdc 200") {
		t.Fatalf("status:\n%s", st)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb holds %q", got)
	}
}

func TestHyperVFetchMountsReadOnlyWritesEachDiskAndRemovesEverything(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if out, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb holds %q", got)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdc")); got != onVolume("DATADISK") {
		t.Fatalf("vdc holds %q", got)
	}
	w.credentialsGone(t)
	w.unmounted(t)
	st := w.runScript(t, "hyperv-status.sh")
	if !strings.HasPrefix(st, "exit 0\n") || !strings.Contains(st, "disk vdb ") || !strings.Contains(st, "disk vdc ") ||
		!strings.Contains(st, "cleared vdb 200") || !strings.Contains(st, "cleared vdc 200") {
		t.Fatalf("status:\n%s", st)
	}
	// the disks are read with the format the control side named, not the one the file claims
	q := w.read(t, filepath.Join(w.dir, "qemu.argv"))
	for _, want := range []string{"convert", "-p", "-f\nvhdx", "-f\nvpc", "-O\nraw"} {
		if !strings.Contains(q, want) {
			t.Errorf("qemu-img was not given %q:\n%s", want, q)
		}
	}
}

func TestHyperVFetchGivesTheCredentialsToMountInAFileOfModeZeroSixHundredAndOnlyThere(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	cred := w.read(t, filepath.Join(w.dir, "mount.cred.seen"))
	if cred != "username=admin\npassword="+hvPassword+"\ndomain=HV\n" {
		t.Fatalf("credentials file: %q", cred)
	}
	if mode := strings.TrimSpace(w.read(t, filepath.Join(w.dir, "mount.cred.mode"))); mode != "600" {
		t.Fatalf("credentials file mode %s", mode)
	}
	argv := w.read(t, filepath.Join(w.dir, "mount.argv"))
	for _, want := range []string{"-t\ncifs", "//hv.example/VMShare", "ro,", "vers=3.0", "seal", "credentials=" + w.secrets + "/cred"} {
		if !strings.Contains(argv, want) {
			t.Errorf("mount was not given %q:\n%s", want, argv)
		}
	}
	for name, text := range map[string]string{
		"mount's command line": argv, "mount's environment": w.read(t, filepath.Join(w.dir, "mount.env")),
		"qemu-img's command line": w.read(t, filepath.Join(w.dir, "qemu.argv")), "qemu-img's environment": w.read(t, filepath.Join(w.dir, "qemu.env")),
		"the worker's log": w.read(t, filepath.Join(w.state, "hyperv.log")), "the script": w.script(t, "hyperv-fetch.sh"),
	} {
		for _, secret := range []string{hvPassword, b64(hvPassword)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows %q", name, secret)
			}
		}
	}
}

func TestHyperVFetchMountsWithoutSealOnlyWhenTheSettingSaysSo(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["NO_ENCRYPTION"] = "1"
	if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	argv := w.read(t, filepath.Join(w.dir, "mount.argv"))
	if strings.Contains(argv, "seal") || !strings.Contains(argv, "vers=3.0") || !strings.Contains(argv, "ro,") {
		t.Fatalf("mount was given:\n%s", argv)
	}
}

// A bare metal drive holds the stock image's data, so a write that skips zeros would leave it behind: the fetch writes
// every byte (-S 0) when it is told the targets are drives, and only then (spec 15.2 item 4).
func TestHyperVFetchWritesEveryByteOnlyWhenTheTargetIsABareMetalDrive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		whole string
		want  bool
	}{{"bare metal drive", "1", true}, {"volume", "", false}} {
		w := newHVWorld(t)
		if tc.whole != "" {
			w.env["WHOLE_DRIVE"] = tc.whole
		}
		if out, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil || !strings.Contains(out, "started") {
			t.Fatalf("%s: start: %v %s", tc.name, err, out)
		}
		if code := w.waitExit(t); code != "0" {
			t.Fatalf("%s: exit %s, log:\n%s", tc.name, code, w.read(t, filepath.Join(w.state, "hyperv.log")))
		}
		qemu := w.read(t, filepath.Join(w.dir, "qemu.argv"))
		if got := strings.Contains(qemu, "-S\n0\n"); got != tc.want {
			t.Errorf("%s: -S 0 present is %v, want %v:\n%s", tc.name, got, tc.want, qemu)
		}
		if !tc.want && strings.Contains(qemu, "-S") {
			t.Errorf("%s: qemu-img was given -S:\n%s", tc.name, qemu)
		}
	}
}

func TestHyperVFetchWritesNoCredentialsWhenRunIsNotAMemoryBackedFolder(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["FSTYPE"] = "ext4"
	out, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks))
	if err == nil || !strings.Contains(out, "not a tmpfs") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "mount.argv")); err == nil {
		t.Fatal("mount ran")
	}
	w.credentialsGone(t)
	if strings.Contains(out, hvPassword) {
		t.Fatal("the password is in the output")
	}
}

func TestHyperVFetchMountFailureStopsAtOnceAndLeavesNoCredentials(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["MOUNT_FAIL"] = "1"
	out, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks))
	if err == nil || !strings.Contains(out, "the SMB share could not be mounted") || !strings.Contains(out, "Permission denied") {
		t.Fatalf("%v %s", err, out)
	}
	w.credentialsGone(t)
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Fatalf("a volume was written: %q", got)
	}
}

func TestHyperVFetchMissingDiskFileExitsFiveAndUnmounts(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	disks := [][3]string{{"vdb", "vhdx", "VMs/web01/Virtual Hard Disks/nothere.vhdx"}}
	if _, err := w.start(t, hvStdin("admin", hvPassword, disks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "5" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	w.credentialsGone(t)
	w.unmounted(t)
}

func TestHyperVFetchRefusesAnImageWithABackingFileAForeignFileOrAnotherFormat(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"backing", "foreign", "format"} {
		w := newHVWorld(t)
		w.env["QEMU_INFO"] = mode
		if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
			t.Fatal(err)
		}
		if code := w.waitExit(t); code != "9" {
			t.Fatalf("%s: exit %s, log:\n%s", mode, code, w.read(t, filepath.Join(w.state, "hyperv.log")))
		}
		if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
			t.Fatalf("%s: a volume was written: %q", mode, got)
		}
		w.credentialsGone(t)
		w.unmounted(t)
	}
}

func TestHyperVFetchRefusesADiskLargerThanItsVolume(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_INFO"] = "big"
	if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "7" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Fatalf("a volume was written: %q", got)
	}
}

func TestHyperVFetchWriteFailureExitsSixAndUnmounts(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_FAIL"] = "1"
	if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "6" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	w.credentialsGone(t)
	w.unmounted(t)
}

// A copy that fails while qemu-img reads the VHDX from the share (the share removed, the host gone) is not a failed write
// to the server's volume: it exits ten and its log says reading (#489).
func TestHyperVFetchReadFailureFromTheShareExitsTenAndNamesTheRead(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_FAIL"] = "read"
	if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	log := func() string { return w.read(t, filepath.Join(w.state, "hyperv.log")) }
	if code := w.waitExit(t); code != "10" {
		t.Fatalf("exit %s, log:\n%s", code, log())
	}
	if got := log(); !strings.Contains(got, "could not read") || strings.Contains(got, "could not write") {
		t.Fatalf("the log should name the read side only:\n%s", got)
	}
	w.credentialsGone(t)
	w.unmounted(t)
}

func TestHyperVFetchRefusesInputThatIsNotTheAgreedForm(t *testing.T) {
	t.Parallel()
	good := hvStdin("admin", hvPassword, hvScriptDisks)
	for name, in := range map[string]string{
		"unknown tag":       "WHAT x\n" + good,
		"no disks":          hvStdin("admin", hvPassword, nil),
		"no share":          strings.Replace(good, "SHARE "+b64("//hv.example/VMShare"), "SHARE ", 1),
		"share not smb":     strings.Replace(good, b64("//hv.example/VMShare"), b64("/etc"), 1),
		"bad device":        hvStdin("admin", hvPassword, [][3]string{{"../vdb", "vhdx", "a.vhdx"}}),
		"bad format":        hvStdin("admin", hvPassword, [][3]string{{"vdb", "raw", "a.vhdx"}}),
		"dot dot":           hvStdin("admin", hvPassword, [][3]string{{"vdb", "vhdx", "VMs/../../etc/shadow"}}),
		"absolute":          hvStdin("admin", hvPassword, [][3]string{{"vdb", "vhdx", "/etc/shadow"}}),
		"newline password":  hvStdin("admin", "a\nb", hvScriptDisks),
		"not base64 user":   strings.Replace(good, "USER "+b64("admin"), "USER ***", 1),
		"newline in a path": hvStdin("admin", hvPassword, [][3]string{{"vdb", "vhdx", "a\nb.vhdx"}}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHVWorld(t)
			out, err := w.start(t, in)
			if err == nil {
				t.Errorf("%s: accepted: %s", name, out)
			}
			if _, err := os.Stat(filepath.Join(w.dir, "mount.argv")); err == nil {
				t.Errorf("%s: mount ran", name)
			}
			w.credentialsGone(t)
		})
	}
}

func TestHyperVFetchStartedAgainUnmountsTheEarlierShareFirst(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.Symlink(filepath.Join(w.dir, "share"), w.mnt); err != nil {
		t.Fatal(err)
	}
	if _, err := w.start(t, hvStdin("admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s", code)
	}
	if !strings.Contains(w.read(t, filepath.Join(w.dir, "umount.calls")), w.mnt) {
		t.Fatal("the earlier mount was not unmounted before the new one")
	}
}

func TestHyperVCleanupRemovesCredentialsAndTheMountAndIsSafeToRepeat(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.MkdirAll(w.secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.secrets, "cred"), []byte("password="+hvPassword), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(w.dir, "share"), w.mnt); err != nil {
		t.Fatal(err)
	}
	w.runScript(t, "hyperv-cleanup.sh")
	w.runScript(t, "hyperv-cleanup.sh")
	w.credentialsGone(t)
	w.unmounted(t)
	if _, err := os.Stat(filepath.Join(w.dir, "share")); err != nil {
		t.Fatal("cleanup removed the share's content")
	}
}

func TestHyperVStatusOfADeadFetchWithNoExitFileIsExitEight(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.WriteFile(filepath.Join(w.state, "hyperv.pid"), []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := w.runScript(t, "hyperv-status.sh"); !strings.HasPrefix(st, "exit 8\n") {
		t.Fatalf("status %q", st)
	}
}

// qemu-img versions differ in how often they print the file's own name; every name that is the disk file itself is
// accepted, so the number of lines is not part of the rule.
func TestHyperVFetchAcceptsAnImageWhoseOnlyFileNamesAreTheDiskFileWhateverTheirNumber(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_INFO"] = "repeated"
	if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
}

// qemu-img 11 lists the file protocol layer as a child, before the image's own format. The format that counts is the
// top-level one, and a child's file name is the disk file itself.
func TestHyperVFetchReadsTheTopLevelFormatOfQemu11Output(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_INFO"] = "qemu11"
	if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks[:1])); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
}

func TestHyperVFetchRefusesAnImageWhoseTopLevelFormatIsWrongEvenIfAChildHasTheRightOne(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["QEMU_INFO"] = "qemu11raw"
	if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks[:1])); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.dir, "state", "hyperv.log")))
	}
}

// The image check reads qemu-img's standard output as one JSON document: a warning on standard error does not stop a
// good image, and anything on standard output besides the one document is refused (security review of #279).
func TestHyperVFetchReadsOnlyOneJSONDocumentFromStandardOutput(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"noisy": "0", "trailing": "9"} {
		w := newHVWorld(t)
		w.env["QEMU_INFO"] = mode
		if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks[:1])); err != nil {
			t.Fatal(err)
		}
		if code := w.waitExit(t); code != want {
			t.Errorf("%s: exit %s, want %s, log:\n%s", mode, code, want, w.read(t, filepath.Join(w.dir, "state", "hyperv.log")))
		}
	}
}

const hvKrbConf = "[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n  udp_preference_limit = 1\n"

// hvKrbStdin is the fetch's standard input with the Kerberos lines, which come after the password.
func hvKrbStdin(user, pass string) string {
	in := hvStdin(user, pass, hvScriptDisks)
	return strings.Replace(in, "DISK", "KRBREALM "+b64("CORP.EXAMPLE.COM")+"\nKRBCONF "+b64(hvKrbConf)+"\nHOSTADDR "+b64("10.250.108.70")+"\nDISK", 1)
}

// hvKrbStdinNoAddr is the same with no HOSTADDR line.
func hvKrbStdinNoAddr(user, pass string) string {
	return strings.Replace(hvKrbStdin(user, pass), "HOSTADDR "+b64("10.250.108.70")+"\n", "", 1)
}

func TestHyperVFetchWithKerberosGetsATicketAndMountsWithSignedKerberos(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "hyperv.log")))
	}
	if got := w.read(t, filepath.Join(w.dir, "kinit.argv")); got != "-l\n12h\nsvc-v2v@CORP.EXAMPLE.COM\n" {
		t.Fatalf("kinit was given %q", got)
	}
	if got := w.read(t, filepath.Join(w.dir, "kinit.stdin")); got != hvPassword+"\n" {
		t.Fatalf("kinit's standard input is %q", got)
	}
	// the kernel's cifs.upcall sees neither a private cache nor a private settings file (lab run B-26), so the system
	// settings file and the default ticket cache are used: no variable names either
	env := w.read(t, filepath.Join(w.dir, "kinit.env"))
	mountEnv := w.read(t, filepath.Join(w.dir, "mount.env"))
	for name, e := range map[string]string{"kinit": env, "mount": mountEnv} {
		if strings.Contains(e, "KRB5CCNAME=") || strings.Contains(e, "KRB5_CONFIG=") {
			t.Errorf("%s's environment names a private ticket cache or settings file:\n%s", name, e)
		}
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-krb5.conf")); got != hvKrbConf+"\n[libdefaults]\n  default_ccache_name = FILE:"+filepath.Join(w.dir, "krbcc")+"/krb5cc_%{uid}\n" {
		t.Errorf("the system settings file holds %q", got)
	}
	if got := w.read(t, filepath.Join(w.dir, "kinit.conf.seen")); !strings.HasPrefix(got, hvKrbConf) {
		t.Errorf("kinit ran before the settings file was written: %q", got)
	}
	argv := w.read(t, filepath.Join(w.dir, "mount.argv"))
	for _, want := range []string{"-t\ncifs", "//hv.example/VMShare", "ro,", "vers=3.1.1", "sec=krb5i", "seal"} {
		if !strings.Contains(argv, want) {
			t.Errorf("mount was not given %q:\n%s", want, argv)
		}
	}
	if strings.Contains(argv, "credentials=") || strings.Contains(argv, "password") {
		t.Errorf("a Kerberos mount has no credentials file:\n%s", argv)
	}
	for name, text := range map[string]string{
		"mount's command line": argv, "mount's environment": mountEnv, "kinit's command line": w.read(t, filepath.Join(w.dir, "kinit.argv")),
		"kinit's environment": env, "the worker's log": w.read(t, filepath.Join(w.state, "hyperv.log")), "the script": w.script(t, "hyperv-fetch.sh"),
	} {
		for _, secret := range []string{hvPassword, b64(hvPassword)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows %q", name, secret)
			}
		}
	}
	w.credentialsGone(t)
	w.unmounted(t)
	// the ticket is destroyed when the fetch ends, and the name pin is taken out of the hosts file
	if _, err := os.Stat(w.ticketCache()); err == nil {
		t.Error("the ticket cache is still there")
	}
	if got := w.read(t, filepath.Join(w.dir, "kdestroy.calls")); got != "called\n" {
		t.Errorf("kdestroy calls: %q", got)
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
		t.Errorf("the hosts file after the fetch: %q", got)
	}
}

func TestHyperVFetchWithKerberosPinsTheShareHostNameBeforeItGetsATicket(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	// the pin is read while the mount runs, so the stand-in mount keeps the hosts file it saw
	mount := "#!/usr/bin/env bash\ncp \"$HV_HOSTS\" \"$V2V_TEST_DIR/hosts.at.mount\"\nrmdir \"$4\" 2>/dev/null || rm -f \"$4\"\nln -s \"$V2V_TEST_DIR/share\" \"$4\"\n"
	if err := writeStub(filepath.Join(w.bin, "mount"), []byte(mount), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.waitExit(t)
	if got := w.read(t, filepath.Join(w.dir, "hosts.at.mount")); got != "127.0.0.1 localhost\n10.250.108.70 hv.example # v2v-hyperv\n" {
		t.Errorf("the hosts file while mounted: %q", got)
	}
}

func TestHyperVFetchWithKerberosHasNoAddressAndAnUnknownNameStopsWithTheMissingPinNamed(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	out, err := w.start(t, hvKrbStdinNoAddr("svc-v2v", hvPassword))
	if err == nil || !strings.Contains(out, "the SMB share could not be mounted: ") || !strings.Contains(out, "hv.example") || !strings.Contains(out, "HYPERV_HOST_ADDR") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "kinit.argv")); err == nil {
		t.Error("kinit ran for a name the worker cannot resolve")
	}
	if _, err := os.Stat(filepath.Join(w.dir, "mount.argv")); err == nil {
		t.Error("mount ran for a name the worker cannot resolve")
	}
}

func TestHyperVFetchWithKerberosHasNoAddressButANameThatResolvesStillMounts(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.WriteFile(filepath.Join(w.dir, "etc-hosts"), []byte("10.1.1.1 hv.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := w.start(t, hvKrbStdinNoAddr("svc-v2v", hvPassword)); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s", code)
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "10.1.1.1 hv.example\n" {
		t.Errorf("the hosts file changed: %q", got)
	}
}

func TestHyperVFetchRefusesAnUnsafeHostAddressAndOneWithoutKerberos(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"not an address": strings.Replace(hvKrbStdin("svc", hvPassword), b64("10.250.108.70"), b64("1.2.3.4 evil"), 1),
		"newline":        strings.Replace(hvKrbStdin("svc", hvPassword), b64("10.250.108.70"), b64("1.2.3.4\n6.6.6.6 hv.example"), 1),
		"basic":          strings.Replace(hvStdin("HV\\admin", hvPassword, hvScriptDisks), "DISK", "HOSTADDR "+b64("10.250.108.70")+"\nDISK", 1),
	} {
		w := newHVWorld(t)
		if out, err := w.start(t, in); err == nil || !strings.Contains(out, "unexpected host address") {
			t.Errorf("%s: %v %s", name, err, out)
		}
		if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
			t.Errorf("%s: the hosts file changed: %q", name, got)
		}
	}
}

func TestHyperVFetchWithKerberosReplacesAPinOfAnEarlierFetch(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.WriteFile(filepath.Join(w.dir, "etc-hosts"), []byte("127.0.0.1 localhost\n10.9.9.9 hv.example # v2v-hyperv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.waitExit(t)
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
		t.Errorf("the hosts file: %q", got)
	}
}

func TestHyperVFetchBasicStillMountsWithSMBThreeZeroAndWritesNoKerberosFiles(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if _, err := w.start(t, hvStdin("HV\\admin", hvPassword, hvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	if argv := w.read(t, filepath.Join(w.dir, "mount.argv")); !strings.Contains(argv, "vers=3.0") || strings.Contains(argv, "3.1.1") {
		t.Errorf("mount was given:\n%s", argv)
	}
	for _, f := range []string{"etc-krb5.conf", "kdestroy.calls"} {
		if _, err := os.Stat(filepath.Join(w.dir, f)); err == nil {
			t.Errorf("a Basic fetch wrote or ran %s", f)
		}
	}
}

func TestHyperVFetchWithKerberosKeepsSigningWhenEncryptionIsOff(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["NO_ENCRYPTION"] = "1"
	if _, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	argv := w.read(t, filepath.Join(w.dir, "mount.argv"))
	if strings.Contains(argv, "seal") || !strings.Contains(argv, "sec=krb5i") {
		t.Fatalf("mount was given:\n%s", argv)
	}
}

func TestHyperVFetchWithKerberosStopsWhenThereIsNoTicketAndLeavesNothing(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["KINIT_FAIL"] = "1"
	out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword))
	if err == nil || !strings.Contains(out, "the SMB share could not be mounted: ") || !strings.Contains(out, "Kerberos ticket") {
		t.Fatalf("%v %s", err, out)
	}
	if strings.Contains(out, hvPassword) {
		t.Fatalf("the output shows the password: %s", out)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "mount.argv")); err == nil {
		t.Error("mount was run without a ticket")
	}
	if _, err := os.Stat(filepath.Join(w.dir, "kdestroy.calls")); err != nil {
		t.Error("kdestroy was not run after the ticket failed")
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
		t.Errorf("the pin was left in the hosts file: %q", got)
	}
	w.credentialsGone(t)
}

func TestHyperVFetchWithKerberosLeavesNoTicketOrPinWhenTheMountFails(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["MOUNT_FAIL"] = "1"
	out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword))
	if err == nil || !strings.Contains(out, "the SMB share could not be mounted: ") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(w.ticketCache()); err == nil {
		t.Error("the ticket cache is still there")
	}
	if _, err := os.Stat(filepath.Join(w.dir, "kdestroy.calls")); err != nil {
		t.Error("kdestroy was not run")
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
		t.Errorf("the pin was left in the hosts file: %q", got)
	}
	w.credentialsGone(t)
}

func TestHyperVFetchWithKerberosRefusesAUserNameWithARealmOrDomain(t *testing.T) {
	t.Parallel()
	for _, user := range []string{"svc@corp.example.com", `CORP\svc`} {
		w := newHVWorld(t)
		if out, err := w.start(t, hvKrbStdin(user, hvPassword)); err == nil || !strings.Contains(out, "unexpected user name") {
			t.Errorf("%s: %v %s", user, err, out)
		}
	}
}

func TestHyperVFetchWithKerberosAsksForAShortTicketAndKeepsItInTheMemoryBackedFolder(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	mount := "#!/usr/bin/env bash\ncp \"" + w.ticketCache() + "\" \"$V2V_TEST_DIR/ticket.at.mount\"\nrmdir \"$4\" 2>/dev/null || rm -f \"$4\"\nln -s \"$V2V_TEST_DIR/share\" \"$4\"\n"
	if err := writeStub(filepath.Join(w.bin, "mount"), []byte(mount), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.waitExit(t)
	if got := w.read(t, filepath.Join(w.dir, "kinit.flags")); !strings.Contains(got, "-l 12h") {
		t.Errorf("kinit was given %q", got)
	}
	if got := w.read(t, filepath.Join(w.dir, "ticket.at.mount")); got != "TICKET\n" {
		t.Errorf("the ticket was not in the folder while mounted: %q", got)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "krbcc")); err == nil {
		t.Error("the ticket folder is still there")
	}
}

func TestHyperVFetchWithKerberosRefusesToRunWhenRunIsNotMemoryBacked(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	w.env["FSTYPE"] = "ext4"
	if out, err := w.start(t, hvKrbStdin("svc-v2v", hvPassword)); err == nil || !strings.Contains(out, "is not a tmpfs") {
		t.Fatalf("%v %s", err, out)
	}
}

// the cleanup script, which runs when a move is cancelled or ends, removes a Kerberos fetch's ticket and name pin
func TestHyperVCleanupDestroysTheTicketAndRemovesTheNamePin(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	if err := os.MkdirAll(filepath.Join(w.dir, "krbcc"), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := "[libdefaults]\n  default_ccache_name = FILE:" + filepath.Join(w.dir, "krbcc") + "/krb5cc_%{uid}\n"
	if err := os.WriteFile(filepath.Join(w.dir, "etc-krb5.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.ticketCache(), []byte("TICKET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "etc-hosts"), []byte("127.0.0.1 localhost\n10.9.9.9 hv.example # v2v-hyperv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.runScript(t, "hyperv-cleanup.sh")
	w.runScript(t, "hyperv-cleanup.sh")
	if _, err := os.Stat(filepath.Join(w.dir, "krbcc")); err == nil {
		t.Error("the ticket is still there")
	}
	if got := w.read(t, filepath.Join(w.dir, "kdestroy.calls")); got != "called\n" {
		t.Errorf("kdestroy calls: %q", got)
	}
	if got := w.read(t, filepath.Join(w.dir, "etc-hosts")); got != "127.0.0.1 localhost\n" {
		t.Errorf("the hosts file: %q", got)
	}
}

func TestHyperVFetchRefusesATargetThatIsNotABlockDeviceAndCreatesNothing(t *testing.T) {
	t.Parallel()
	w := newHVWorld(t)
	delete(w.env, "HV_FILE_TARGETS")
	stdin := hvStdin("HV\\admin", hvPassword, [][3]string{{"vdb", "vhdx", "VMs/web01/Virtual Hard Disks/web01.vhdx"}, {"nodev", "vpc", "VMs/web01/Virtual Hard Disks/data.vhd"}})
	out, err := w.start(t, stdin)
	if err == nil || strings.Contains(out, "started") || !strings.Contains(out, "target vdb ") || !strings.Contains(out, "not a block device") {
		t.Fatalf("want a refusal naming vdb as not a block device, got %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(w.devs, "nodev")); err == nil {
		t.Error("a file was created for the target")
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Errorf("vdb was written: %q", got)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "mount.argv")); err == nil {
		t.Error("the share was mounted before the target was refused")
	}
}
