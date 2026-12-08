//go:build !windows

package worker

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ovaWorld runs ova-fetch.sh and ova-status.sh under bash with stand-ins for what the worker has: a curl that writes a
// tar file and records its command line, environment and configuration file, a qemu-img that copies the disk to the
// device file, and findmnt, blockdev and setsid. The state, secret, scratch and device folders are temporary ones.
type ovaWorld struct {
	dir, state, secrets, scratch, devs, bin string
	env                                     map[string]string
}

func newOVAWorld(t *testing.T, tarMembers map[string]string) *ovaWorld {
	t.Helper()
	return newOVAWorldWith(t, tarMembers, nil)
}

// newOVAWorldWith is newOVAWorld with symbolic links among the tar members: name -> target.
func newOVAWorldWith(t *testing.T, tarMembers map[string]string, links map[string]string) *ovaWorld {
	t.Helper()
	for _, tool := range []string{"bash", "tar", "base64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	w := &ovaWorld{dir: dir, state: filepath.Join(dir, "state"), secrets: filepath.Join(dir, "run"), scratch: filepath.Join(dir, "scratch"),
		devs: filepath.Join(dir, "dev"), bin: filepath.Join(dir, "bin")}
	for _, d := range []string{w.state, w.scratch, w.devs, w.bin, filepath.Join(dir, "src")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// the OVA the stand-in curl "downloads"
	src := filepath.Join(dir, "src")
	var names []string
	for name, body := range tarMembers {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	ova := filepath.Join(dir, "web01.ova")
	if out, err := exec.Command("tar", append([]string{"-cf", ova, "-C", src}, names...)...).CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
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
	write("curl", `printf '%s\n' "$@" > "$V2V_TEST_DIR/curl.argv"
env > "$V2V_TEST_DIR/curl.env"
cfg=""
while [ $# -gt 0 ]; do case "$1" in --config) cfg=$2; shift;; --output) out=$2; shift;; esac; shift; done
cp "$cfg" "$V2V_TEST_DIR/curl.cfg.seen"
printf '%s' "${CURL_REMOTE_IP:-93.184.216.34}"
if [ -n "${CURL_FAIL:-}" ]; then echo "curl: (22) The requested URL returned error: 403" >&2; exit 22; fi
cp "$V2V_TEST_OVA" "$out"
`)
	write("qemu-img", `if [ "$1" = info ]; then
  f=${@: -1}
  if [ "${QEMU_INFO:-}" = qemu11 ]; then
    printf '{"children": [{"name": "file", "info": {"children": [], "virtual-size": 196608, "filename": "%s", "format": "file", "format-specific": {"type": "file", "data": {}}, "dirty-flag": false}}], "virtual-size": 800, "filename": "%s", "cluster-size": 65536, "format": "vmdk", "format-specific": {"type": "vmdk", "data": {"create-type": "streamOptimized", "extents": [{"compressed": true, "virtual-size": 800, "filename": "%s", "cluster-size": 65536, "format": ""}]}}, "dirty-flag": false}\n' "$f" "$f" "$f"; exit 0
  fi
  if [ "${QEMU_INFO:-}" = raw ]; then
    printf '{"children": [{"name": "file", "info": {"filename": "%s", "format": "vmdk"}}], "filename": "%s", "format": "raw"}\n' "$f" "$f"; exit 0
  fi
  extra=""; ext="$f"
  more=""
  case "${QEMU_INFO:-}" in backing) extra='"backing-filename": "/etc/shadow",';; foreign) ext=/etc/shadow;; repeated) more=', {"filename": "'"$f"'", "format": "SPARSE"}';; esac
  echo '{"virtual-size": 800, "filename": "'"$f"'", '"$extra"' "format": "vmdk", "format-specific": {"type": "vmdk", "data": {"extents": [{"filename": "'"$ext"'", "format": "SPARSE"}'"$more"']}}}'
  exit 0
fi
printf '%s\n' "$@" >> "$V2V_TEST_DIR/qemu.argv"
# the last two arguments are the source file and the device
src=${@: -2:1}; dst=${@: -1}
if [ -n "${QEMU_FAIL:-}" ]; then echo "qemu-img: error writing" >&2; exit 1; fi
cp "$src" "$dst"
echo "    (100.00/100%)"
`)
	write("findmnt", `exit 0`)
	write("blockdev", `echo 1000`)
	write("setsid", `exec "$@"`)
	write("sync", `exit 0`)
	if _, err := exec.LookPath("sha256sum"); err != nil {
		write("sha256sum", `shasum -a 256 "$@"`)
	}
	w.env = map[string]string{
		"V2V_TEST_DIR": dir, "V2V_TEST_OVA": ova, "OVA_STATE": w.state, "OVA_SECRETS": w.secrets, "OVA_SCRATCH": w.scratch, "OVA_DEV_DIR": w.devs, "OVA_FILE_TARGETS": "1",
		"TOTAL_BYTES": "1000", "SCRATCH_BYTES": "1000", "TARGET_DEVS": "vdb vdc",
		"PATH": w.bin + ":" + os.Getenv("PATH"), "OVA_POLL": "1",
	}
	return w
}

func (w *ovaWorld) stdin(url string, disks map[string]string) string {
	var b strings.Builder
	b.WriteString("URL " + url + "\n")
	b.WriteString("RESOLVE s3.eu-de.example 443 93.184.216.34\n")
	for _, dev := range []string{"vdb", "vdc"} {
		if f, ok := disks[dev]; ok {
			b.WriteString("DISK " + dev + " " + base64.StdEncoding.EncodeToString([]byte(f)) + "\n")
		}
	}
	return b.String()
}

func (w *ovaWorld) script(t *testing.T, name string) string {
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

func (w *ovaWorld) start(t *testing.T, stdin string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", w.script(t, "ova-fetch.sh"))
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *ovaWorld) waitExit(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(w.state, "ova.exit")); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fetch did not finish")
	return ""
}

func (w *ovaWorld) status(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", w.script(t, "ova-status.sh"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	return string(out)
}

func (w *ovaWorld) read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (w *ovaWorld) nothingLeft(t *testing.T) {
	t.Helper()
	for _, dir := range []string{w.scratch, w.secrets} {
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("%s still holds %v", dir, names)
		}
	}
}

var ovaDisks = map[string]string{"vdb": "web01-disk1.vmdk", "vdc": "web01-disk2.vmdk"}
var ovaMembers = map[string]string{"web01-disk1.vmdk": "BOOTDISK", "web01-disk2.vmdk": "DATADISK", "web01.ovf": "<Envelope/>"}

func TestOVAFetchDownloadsWritesEachDiskAndRemovesTheScratchFiles(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	if out, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb holds %q", got)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdc")); got != onVolume("DATADISK") {
		t.Fatalf("vdc holds %q", got)
	}
	w.nothingLeft(t)
	st := w.status(t)
	if !strings.HasPrefix(st, "exit 0\n") || !strings.Contains(st, "disk vdb ") || !strings.Contains(st, "disk vdc ") ||
		!strings.Contains(st, "cleared vdb 200") || !strings.Contains(st, "cleared vdc 200") {
		t.Fatalf("status:\n%s", st)
	}
}

func TestOVAFetchKeepsTheURLOutOfEveryCommandLineAndEnvironment(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	argv := w.read(t, filepath.Join(w.dir, "curl.argv"))
	for _, want := range []string{"--fail", "--retry", "--continue-at\n-", "--proto\n=https", "--proto-redir\n=https", "--max-redirs\n0", "--connect-to\n::93.184.216.34:443"} {
		if !strings.Contains(argv, want) {
			t.Errorf("curl was not given %q:\n%s", want, argv)
		}
	}
	for name, text := range map[string]string{"curl's command line": argv, "curl's environment": w.read(t, filepath.Join(w.dir, "curl.env"))} {
		if strings.Contains(text, "SECRETSIG123") || strings.Contains(text, "X-Amz") || strings.Contains(text, "bucket/web01") {
			t.Errorf("%s shows the URL's path or query:\n%s", name, text)
		}
		if strings.Contains(text, "--location") {
			t.Errorf("%s follows redirects:\n%s", name, text)
		}
	}
	if cfg := w.read(t, filepath.Join(w.dir, "curl.cfg.seen")); !strings.Contains(cfg, `url = "`+ovaURL+`"`) {
		t.Fatalf("curl was not given the URL in its configuration file: %q", cfg)
	}
	if strings.Contains(w.read(t, filepath.Join(w.state, "ova.log")), "SECRETSIG123") {
		t.Fatal("the worker's log shows the URL")
	}
	qemu := w.read(t, filepath.Join(w.dir, "qemu.argv"))
	for _, want := range []string{"convert", "-p", "-O\nraw"} {
		if !strings.Contains(qemu, want) {
			t.Errorf("qemu-img was not given %q:\n%s", want, qemu)
		}
	}
}

// A bare metal drive holds the stock image's data, so a write that skips zeros would leave it behind: the fetch writes
// every byte (-S 0) when it is told the target is a drive, and only then (spec 15.2 item 4).
func TestOVAFetchWritesEveryByteOnlyWhenTheTargetIsABareMetalDrive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		whole string
		want  bool
	}{{"bare metal drive", "1", true}, {"volume", "", false}} {
		w := newOVAWorld(t, ovaMembers)
		if tc.whole != "" {
			w.env["WHOLE_DRIVE"] = tc.whole
		}
		if out, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil || !strings.Contains(out, "started") {
			t.Fatalf("%s: start: %v %s", tc.name, err, out)
		}
		if code := w.waitExit(t); code != "0" {
			t.Fatalf("%s: exit %s, log:\n%s", tc.name, code, w.read(t, filepath.Join(w.state, "ova.log")))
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

// A bare metal drive is reused between runs and can end in the backup partition table of the guest it held before, so what lies
// after the disk is cleared there too (#581).
func TestOVAFetchOnABareMetalDriveClearsWhatLiesAfterTheDisk(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["WHOLE_DRIVE"] = "1"
	if out, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
	if st := w.status(t); !strings.Contains(st, "cleared vdb 200") || !strings.Contains(st, "cleared vdc 200") {
		t.Fatalf("status:\n%s", st)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb holds %q", got)
	}
}

func TestOVAFetchChecksumMismatchExitsThreeWritesNothingAndRemovesTheScratchFiles(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["SHA256"] = strings.Repeat("0", 64)
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "3" {
		t.Fatalf("exit %s", code)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Fatalf("a volume was written after a bad checksum: %q", got)
	}
	w.nothingLeft(t)
	st := w.status(t)
	if !strings.HasPrefix(st, "exit 3\n") || !strings.Contains(st, "log sha256 mismatch: want "+strings.Repeat("0", 64)) {
		t.Fatalf("status:\n%s", st)
	}
}

func TestOVAFetchAcceptsTheRightChecksumInAnyCase(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	sum, err := exec.Command("bash", "-c", "PATH='"+w.env["PATH"]+"'; sha256sum '"+filepath.Join(w.dir, "web01.ova")+"' | cut -d' ' -f1").Output()
	if err != nil {
		t.Fatal(err)
	}
	w.env["SHA256"] = strings.ToUpper(strings.TrimSpace(string(sum)))
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
}

func TestOVAFetchDownloadFailureExitsFourAndRemovesTheScratchFiles(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["CURL_FAIL"] = "1"
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "4" {
		t.Fatalf("exit %s", code)
	}
	w.nothingLeft(t)
}

func TestOVAFetchExitsTenAndDeletesTheDownloadWhenCurlConnectedElsewhere(t *testing.T) {
	t.Parallel()
	for name, ip := range map[string]string{"another address": "10.0.0.1", "v4-mapped spelling": "::ffff:93.184.216.34"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOVAWorld(t, ovaMembers)
			w.env["CURL_REMOTE_IP"] = ip
			if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
				t.Fatal(err)
			}
			if code := w.waitExit(t); code != "10" {
				t.Fatalf("%s: exit %s, log:\n%s", name, code, w.read(t, filepath.Join(w.state, "ova.log")))
			}
			w.nothingLeft(t)
			if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
				t.Fatalf("%s: a volume was written: %q", name, got)
			}
		})
	}
}

func TestOVAFetchAcceptsAnIPv6AddressCurlReportsWithoutBrackets(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["CURL_REMOTE_IP"] = "2001:db8::1"
	in := strings.Replace(w.stdin(ovaURL, ovaDisks), "s3.eu-de.example 443 93.184.216.34", "s3.eu-de.example 443 2001:DB8::1", 1)
	if _, err := w.start(t, in); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
	if argv := w.read(t, filepath.Join(w.dir, "curl.argv")); !strings.Contains(argv, "--connect-to\n::[2001:DB8::1]:443") {
		t.Fatalf("curl was not pinned to the bracketed address:\n%s", argv)
	}
}

func TestOVAFetchMissingDiskMemberExitsFive(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, map[string]string{"web01-disk1.vmdk": "BOOTDISK", "web01.ovf": "<Envelope/>"})
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "5" {
		t.Fatalf("exit %s", code)
	}
	if st := w.status(t); !strings.Contains(st, "web01-disk2.vmdk") {
		t.Fatalf("status must name the missing file:\n%s", st)
	}
	w.nothingLeft(t)
}

func TestOVAFetchConvertFailureExitsSixAndRemovesTheScratchFiles(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["QEMU_FAIL"] = "1"
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "6" {
		t.Fatalf("exit %s", code)
	}
	w.nothingLeft(t)
}

func TestOVAFetchRefusesInputThatIsNotTheAgreedForm(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"not https": "URL http://x.example/a.ova\nDISK vdb " + base64.StdEncoding.EncodeToString([]byte("a.vmdk")) + "\n",
		"no tag":    "https://x.example/a.ova\n",
		"no disks":  "URL https://x.example/a.ova\n",
		"bad dev":   "URL https://x.example/a.ova\nDISK vd/b Zm9v\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run(name, func(t *testing.T) {
				w := newOVAWorld(t, ovaMembers)
				if out, err := w.start(t, in); err == nil {
					t.Fatalf("must fail, printed %s", out)
				}
				w.nothingLeft(t)
			})
		})
	}
}

func TestOVACleanupRemovesScratchFilesAndSecretsAndIsSafeToRepeat(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	_ = os.MkdirAll(filepath.Join(w.scratch, "disks"), 0o700)
	_ = os.WriteFile(filepath.Join(w.scratch, "ova.tar"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(w.scratch, "disks", "a.vmdk"), []byte("x"), 0o600)
	_ = os.MkdirAll(w.secrets, 0o700)
	_ = os.WriteFile(filepath.Join(w.secrets, "curl.cfg"), []byte(`url = "https://x"`), 0o600)
	for i := 0; i < 2; i++ {
		cmd := exec.Command("bash", "-c", w.script(t, "ova-cleanup.sh"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run %d: %v %s", i, err, out)
		}
	}
	w.nothingLeft(t)
}

func TestOVAStatusOfADeadFetchWithNoExitFileIsExitEight(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	if err := os.WriteFile(filepath.Join(w.state, "ova.pid"), []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := w.status(t); !strings.HasPrefix(st, "exit 8\n") {
		t.Fatalf("status:\n%s", st)
	}
}

func TestOVAFetchRefusesAMemberThatIsASymbolicLinkWritesNothingAndRemovesTheScratchFiles(t *testing.T) {
	t.Parallel()
	w := newOVAWorldWith(t, ovaMembers, map[string]string{"link.vmdk": "/etc/passwd"})
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Fatalf("a volume was written: %q", got)
	}
	if st := w.status(t); !strings.Contains(st, "link.vmdk") {
		t.Fatalf("status must name the member:\n%s", st)
	}
	w.nothingLeft(t)
}

func TestOVAFetchRefusesAMemberTheDescriptorWouldNotNameAndAPlanDiskThatIsALink(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, map[string]string{"web01-disk1.vmdk": "BOOTDISK", "web01-disk2.vmdk": "DATADISK", "web01.ovf": "<Envelope/>", "evil.sh": "#!/bin/sh"})
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("exit %s", code)
	}
	w.nothingLeft(t)

	w = newOVAWorldWith(t, map[string]string{"web01-disk2.vmdk": "DATADISK", "web01.ovf": "<Envelope/>"}, map[string]string{"web01-disk1.vmdk": "/etc/passwd"})
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("a disk that is a link: exit %s", code)
	}
}

// Some qemu-img versions print the file name more than once for a stream-optimised VMDK; every name that is the member
// file itself is accepted, so the number of lines is not part of the rule.
func TestOVAFetchAcceptsAnImageWhoseOnlyFileNamesAreTheMemberFileWhateverTheirNumber(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["QEMU_INFO"] = "repeated"
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
}

func TestOVAFetchRefusesAnImageWithABackingFileOrAForeignExtent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"backing", "foreign"} {
		w := newOVAWorld(t, ovaMembers)
		w.env["QEMU_INFO"] = mode
		if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
			t.Fatal(err)
		}
		if code := w.waitExit(t); code != "9" {
			t.Fatalf("%s: exit %s, log:\n%s", mode, code, w.read(t, filepath.Join(w.state, "ova.log")))
		}
		if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
			t.Fatalf("%s: a volume was written: %q", mode, got)
		}
		w.nothingLeft(t)
	}
}

// qemu-img 11 lists the file protocol layer as a child before the image's own description.
func TestOVAFetchAcceptsQemu11OutputAndRefusesAWrongTopLevelFormat(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	w.env["QEMU_INFO"] = "qemu11"
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("qemu 11: exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ova.log")))
	}
	w = newOVAWorld(t, ovaMembers)
	w.env["QEMU_INFO"] = "raw"
	if _, err := w.start(t, w.stdin(ovaURL, ovaDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("raw: exit %s", code)
	}
}

func TestOVAFetchRefusesATargetThatIsNotABlockDeviceAndCreatesNothing(t *testing.T) {
	t.Parallel()
	w := newOVAWorld(t, ovaMembers)
	delete(w.env, "OVA_FILE_TARGETS")
	out, err := w.start(t, w.stdin(ovaURL, ovaDisks))
	if err == nil || strings.Contains(out, "started") || !strings.Contains(out, "vdb") || !strings.Contains(out, "not a block device") {
		t.Fatalf("want a refusal naming vdb as not a block device, got %v: %s", err, out)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != "OLD" {
		t.Errorf("vdb was written: %q", got)
	}
}
