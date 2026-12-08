//go:build !windows

package worker

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ocpvToken = "exp-Tok3n-AbCdEf123456"

const ocpvCA = "-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----"

// ocpvWorld runs ocpv-fetch.sh, ocpv-status.sh and ocpv-cleanup.sh under bash with stand-ins for what the worker has: a
// curl that records its command line, its environment, the header file it was given and the address it was told to connect
// to, and then serves a body by the last part of the address; a dd that keeps what it is given in the device file;
// blockdev, findmnt and setsid. gzip, od and head are the real ones.
type ocpvWorld struct {
	dir, state, secrets, devs, bin, bodies string
	env                                    map[string]string
}

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func newOCPVWorld(t *testing.T) *ocpvWorld {
	t.Helper()
	for _, tool := range []string{"bash", "base64", "gzip", "od"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	w := &ocpvWorld{dir: dir, state: filepath.Join(dir, "state"), secrets: filepath.Join(dir, "run"), devs: filepath.Join(dir, "dev"),
		bin: filepath.Join(dir, "bin"), bodies: filepath.Join(dir, "bodies")}
	for _, d := range []string{w.state, w.devs, w.bin, w.bodies} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string][]byte{"root.img.gz": gz(t, "BOOTDISK"), "data.img": []byte("DATADISK")} {
		if err := os.WriteFile(filepath.Join(w.bodies, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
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
	write("curl", `printf '%s\n' "$@" >> "$V2V_TEST_DIR/curl.argv"
env > "$V2V_TEST_DIR/curl.env"
url= pin= hdr= prev=
for a in "$@"; do
  case "$prev" in --url) url=$a;; --connect-to) pin=$a;; -H) hdr=${a#@};; esac
  prev=$a
done
cp "$hdr" "$V2V_TEST_DIR/curl.hdr.seen"
perm=$(stat -c %a "$hdr" 2>/dev/null || stat -f %Lp "$hdr")
echo "$perm" > "$V2V_TEST_DIR/curl.hdr.mode"
ip=${pin#::}; ip=${ip%:*}
if [ -n "${CURL_FAIL:-}" ]; then echo "curl: (22) The requested URL returned error: 401" >&2; exit "$CURL_FAIL"; fi
cat "$V2V_TEST_DIR/bodies/$(basename "$url")"
echo "${CURL_REMOTE:-$ip}" >&2
`)
	write("dd", `case "$*" in *if=*) exec /bin/dd "$@" ;; esac
printf '%s\n' "$@" >> "$V2V_TEST_DIR/dd.argv"
env > "$V2V_TEST_DIR/dd.env"
of=; for a in "$@"; do case "$a" in of=*) of=${a#of=};; esac; done
cat > "$of"
n=$(wc -c < "$of" | tr -d ' ')
if [ -n "${DD_LIMIT:-}" ] && [ "$n" -gt "$DD_LIMIT" ]; then echo "dd: error writing '$of': No space left on device" >&2; exit 1; fi
if [ -n "${DD_FAIL:-}" ]; then echo "dd: failed to write" >&2; exit 1; fi
echo "$n bytes (${n} B) copied, 0 s, 1 MB/s" >&2
`)
	write("findmnt", `case "$*" in *FSTYPE*) echo "${FSTYPE:-tmpfs}" ;; *) exit 1 ;; esac
`)
	write("blockdev", `echo 1000`)
	write("setsid", `exec "$@"`)
	write("sync", `exit 0`)
	w.env = map[string]string{"V2V_TEST_DIR": dir, "OCPV_STATE": w.state, "OCPV_SECRETS": w.secrets, "OCPV_DEV_DIR": w.devs, "OCPV_FILE_TARGETS": "1", "OCPV_POLL": "1",
		"TARGET_DEVS": "vdb vdc", "PATH": w.bin + ":" + os.Getenv("PATH")}
	return w
}

var ocpvScriptDisks = [][3]string{
	{"vdb", "gzip", "https://exp.example/v/root.img.gz"},
	{"vdc", "raw", "https://exp.example/v/data.img"},
}

func ocpvStdin(token, ca string, disks [][3]string) string {
	var b strings.Builder
	b.WriteString("TOKEN " + b64(token) + "\n")
	b.WriteString("RESOLVE exp.example 443 10.1.2.3\n")
	if ca != "" {
		b.WriteString("CA " + b64(ca) + "\n")
	}
	for _, d := range disks {
		b.WriteString("DISK " + d[0] + " " + d[1] + " " + b64(d[2]) + "\n")
	}
	return b.String()
}

func (w *ocpvWorld) script(t *testing.T, name string) string {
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

func (w *ocpvWorld) start(t *testing.T, stdin string, extra ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", w.script(t, "ocpv-fetch.sh"))
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *ocpvWorld) waitExit(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(w.state, "ocpv.exit")); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fetch did not finish")
	return ""
}

func (w *ocpvWorld) runScript(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", w.script(t, name)).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", name, err, out)
	}
	return string(out)
}

func (w *ocpvWorld) read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tokenGone checks that the folder for secrets is empty and that no file the fetch kept holds the token.
func (w *ocpvWorld) tokenGone(t *testing.T) {
	t.Helper()
	if entries, _ := os.ReadDir(w.secrets); len(entries) != 0 {
		t.Errorf("%s still holds %d entries", w.secrets, len(entries))
	}
	for _, f := range []string{"ocpv.log", "ocpv.progress", "ocpv.disks", "ocpv.exit", "ocpv-run.sh", "ocpv.curl.err", "ocpv.dd.out"} {
		if b, err := os.ReadFile(filepath.Join(w.state, f)); err == nil && (strings.Contains(string(b), ocpvToken) || strings.Contains(string(b), b64(ocpvToken))) {
			t.Errorf("%s holds the token", f)
		}
	}
}

func TestOCPVFetchStreamsGzipThroughGzipAndRawStraightToEachVolumeThenRemovesTheToken(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if out, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ocpv.log")))
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb holds %q: a gzip image must be decompressed", got)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdc")); got != onVolume("DATADISK") {
		t.Fatalf("vdc holds %q", got)
	}
	w.tokenGone(t)
	st := w.runScript(t, "ocpv-status.sh")
	if !strings.HasPrefix(st, "exit 0\n") || !strings.Contains(st, "disk vdb 1000") || !strings.Contains(st, "disk vdc 1000") || !strings.Contains(st, "progress done") ||
		!strings.Contains(st, "cleared vdb 992") || !strings.Contains(st, "cleared vdc 992") {
		t.Fatalf("status:\n%s", st)
	}
	dd := w.read(t, filepath.Join(w.dir, "dd.argv"))
	for _, want := range []string{"of=" + filepath.Join(w.devs, "vdb"), "oflag=direct", "iflag=fullblock", "bs=4M"} {
		if !strings.Contains(dd, want) {
			t.Errorf("dd was not given %q:\n%s", want, dd)
		}
	}
}

// A bare metal drive holds the stock image's data, so a write that skips zeros would leave it behind. The fetch never skips
// zeros: dd writes every byte that arrives, for a gzip image and a raw one, with no sparse option, no seek and no skip, so
// the same script serves a volume and a bare metal drive and needs no whole-drive flag (spec 18).
func TestOCPVFetchWritesEveryByteItIsGivenSoABareMetalDriveKeepsNoOldData(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if out, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("start: %v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s, log:\n%s", code, w.read(t, filepath.Join(w.state, "ocpv.log")))
	}
	dd := w.read(t, filepath.Join(w.dir, "dd.argv"))
	for _, arg := range strings.Fields(dd) {
		for _, banned := range []string{"conv=", "seek=", "skip=", "count="} {
			if strings.HasPrefix(arg, banned) {
				t.Errorf("dd was given %q, which can leave old data on the drive:\n%s", arg, dd)
			}
		}
	}
	// every disk was written by dd, boot disk first
	if got := strings.Count(dd, "of="); got != 2 {
		t.Errorf("dd ran for %d disks, want 2:\n%s", got, dd)
	}
	body, err := scripts.ReadFile("scripts/ocpv-fetch.sh")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "sparse") || strings.Contains(string(body), "conv=") {
		t.Error("the fetch script has a sparse option")
	}
}

func TestOCPVFetchPinsTheAddressFollowsNoRedirectAndTrustsTheExportsCertificate(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if _, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	argv := w.read(t, filepath.Join(w.dir, "curl.argv"))
	for _, want := range []string{"--connect-to\n::10.1.2.3:443", "--max-redirs\n0", "--proto\n=https", "--fail", "--cacert\n" + w.secrets + "/ca.pem",
		"-H\n@" + w.secrets + "/hdr", "%{stderr}%{remote_ip}", "--url\nhttps://exp.example/v/root.img.gz"} {
		if !strings.Contains(argv, want) {
			t.Errorf("curl was not given %q:\n%s", want, argv)
		}
	}
	for _, never := range []string{"--retry", "--continue-at", "--insecure", "-k\n"} {
		if strings.Contains(argv, never) {
			t.Errorf("curl was given %q", never)
		}
	}
	if hdr := w.read(t, filepath.Join(w.dir, "curl.hdr.seen")); hdr != "x-kubevirt-export-token: "+ocpvToken+"\n" {
		t.Fatalf("header file %q", hdr)
	}
	if mode := strings.TrimSpace(w.read(t, filepath.Join(w.dir, "curl.hdr.mode"))); mode != "600" {
		t.Fatalf("header file mode %s", mode)
	}
}

func TestOCPVFetchUsesTheSystemCertificatesWhenTheExportGivesNone(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if _, err := w.start(t, ocpvStdin(ocpvToken, "", ocpvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	if argv := w.read(t, filepath.Join(w.dir, "curl.argv")); strings.Contains(argv, "--cacert") {
		t.Fatalf("curl was given a certificate:\n%s", argv)
	}
}

func TestOCPVFetchTokenIsOnStandardInputAndInTheHeaderFileOnly(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	out, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks))
	if err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	for name, text := range map[string]string{
		"start's output": out, "curl's command line": w.read(t, filepath.Join(w.dir, "curl.argv")), "curl's environment": w.read(t, filepath.Join(w.dir, "curl.env")),
		"dd's command line": w.read(t, filepath.Join(w.dir, "dd.argv")), "dd's environment": w.read(t, filepath.Join(w.dir, "dd.env")),
		"the worker's log": w.read(t, filepath.Join(w.state, "ocpv.log")), "the script": w.script(t, "ocpv-fetch.sh"),
	} {
		for _, secret := range []string{ocpvToken, b64(ocpvToken)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows %q", name, secret)
			}
		}
	}
}

func (w *ocpvWorld) failsWith(t *testing.T, code string, extra ...string) string {
	t.Helper()
	if _, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks), extra...); err != nil {
		t.Fatal(err)
	}
	if got := w.waitExit(t); got != code {
		t.Fatalf("exit %s, want %s; log:\n%s", got, code, w.read(t, filepath.Join(w.state, "ocpv.log")))
	}
	w.tokenGone(t)
	return w.read(t, filepath.Join(w.state, "ocpv.log"))
}

func TestOCPVFetchExitsTenWhenCurlConnectedToAnotherAddress(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if log := w.failsWith(t, "10", "CURL_REMOTE=10.9.9.9"); !strings.Contains(log, "10.9.9.9") || !strings.Contains(log, "10.1.2.3") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestOCPVFetchExitsFourWhenTheDownloadFails(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if log := w.failsWith(t, "4", "CURL_FAIL=22"); !strings.Contains(log, "curl exit 22") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestOCPVFetchExitsElevenForAGzipImageThatIsNotGzip(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if err := os.WriteFile(filepath.Join(w.bodies, "root.img.gz"), []byte("this is not gzip data at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.failsWith(t, "11")
}

func TestOCPVFetchExitsElevenForATruncatedGzipStream(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	b := gz(t, strings.Repeat("0123456789", 5000))
	if err := os.WriteFile(filepath.Join(w.bodies, "root.img.gz"), b[:len(b)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	w.failsWith(t, "11")
}

func TestOCPVFetchExitsSevenWhenTheImageDoesNotFitAndSixWhenTheWriteFails(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if log := w.failsWith(t, "7", "DD_LIMIT=4"); !strings.Contains(log, "does not fit") {
		t.Fatalf("log:\n%s", log)
	}
	w = newOCPVWorld(t)
	w.failsWith(t, "6", "DD_FAIL=1")
}

func TestOCPVFetchRefusesAQcow2FileWhereRawBytesWereExpected(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if err := os.WriteFile(filepath.Join(w.bodies, "data.img"), []byte("QFI\xfb\x00\x00\x00\x03rest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if log := w.failsWith(t, "9"); !strings.Contains(log, "qcow2") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestOCPVFetchRefusesInputThatIsNotTheAgreedFormAndLeavesNoToken(t *testing.T) {
	t.Parallel()
	good := ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks)
	bad := map[string]string{
		"no token":         strings.Replace(good, "TOKEN "+b64(ocpvToken)+"\n", "", 1),
		"space in token":   strings.Replace(good, b64(ocpvToken), b64("a b"), 1),
		"newline token":    strings.Replace(good, b64(ocpvToken), b64("a\nb"), 1),
		"no resolve":       strings.Replace(good, "RESOLVE exp.example 443 10.1.2.3\n", "", 1),
		"bad address":      strings.Replace(good, "10.1.2.3", "10.1.2.3;rm", 1),
		"bad host":         strings.Replace(good, "RESOLVE exp.example", "RESOLVE exp.example;rm", 1),
		"no disks":         "TOKEN " + b64(ocpvToken) + "\nRESOLVE exp.example 443 10.1.2.3\n",
		"bad device":       strings.Replace(good, "DISK vdb", "DISK ../vdb", 1),
		"bad format":       strings.Replace(good, "DISK vdb gzip", "DISK vdb tar.gz", 1),
		"http address":     ocpvStdin(ocpvToken, ocpvCA, [][3]string{{"vdb", "raw", "http://exp.example/v/data.img"}}),
		"other host":       ocpvStdin(ocpvToken, ocpvCA, [][3]string{{"vdb", "raw", "https://evil.example/v/data.img"}}),
		"quote in address": ocpvStdin(ocpvToken, ocpvCA, [][3]string{{"vdb", "raw", `https://exp.example/v/"x`}}),
		"not a PEM":        ocpvStdin(ocpvToken, "just text", ocpvScriptDisks),
		"unknown line":     good + "EXTRA x\n",
	}
	for name, in := range bad {
		w := newOCPVWorld(t)
		out, err := w.start(t, in)
		if err == nil || strings.Contains(out, "started") {
			t.Errorf("%s: accepted: %s", name, out)
		}
		w.tokenGone(t)
		if _, err := os.Stat(filepath.Join(w.state, "ocpv.pid")); err == nil {
			t.Errorf("%s: a fetch was started", name)
		}
	}
}

func TestOCPVFetchWritesNoTokenWhenRunIsNotAMemoryBackedFolder(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	out, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks), "FSTYPE=ext4")
	if err == nil || !strings.Contains(out, "not a tmpfs") {
		t.Fatalf("err %v out %s", err, out)
	}
	if _, err := os.Stat(w.secrets); err == nil {
		t.Fatal("the folder for secrets was made")
	}
}

func TestOCPVCleanupRemovesTheTokenAndIsSafeToRepeat(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if err := os.MkdirAll(w.secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.secrets, "hdr"), []byte("x-kubevirt-export-token: "+ocpvToken), 0o600); err != nil {
		t.Fatal(err)
	}
	w.runScript(t, "ocpv-cleanup.sh")
	w.runScript(t, "ocpv-cleanup.sh")
	w.tokenGone(t)
	if _, err := os.Stat(w.secrets); err == nil {
		t.Fatal("the folder is still there")
	}
}

func TestOCPVStatusOfADeadFetchWithNoExitFileIsExitEight(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	if err := os.WriteFile(filepath.Join(w.state, "ocpv.pid"), []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := w.runScript(t, "ocpv-status.sh"); !strings.HasPrefix(st, "exit 8") {
		t.Fatalf("status %q", st)
	}
}

func TestOCPVFetchStartedAgainAfterAFailureWritesEveryDiskAgain(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	w.failsWith(t, "4", "CURL_FAIL=22")
	if _, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, ocpvScriptDisks)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s", code)
	}
	if got := w.read(t, filepath.Join(w.devs, "vdb")); got != onVolume("BOOTDISK") {
		t.Fatalf("vdb %q", got)
	}
}

func TestOCPVFetchRefusesATargetThatIsNotABlockDeviceAndCreatesNothing(t *testing.T) {
	t.Parallel()
	w := newOCPVWorld(t)
	delete(w.env, "OCPV_FILE_TARGETS")
	out, err := w.start(t, ocpvStdin(ocpvToken, ocpvCA, [][3]string{{"nodev", "raw", "https://exp.example/v/data.img"}}))
	if err == nil || strings.Contains(out, "started") || !strings.Contains(out, "nodev") || !strings.Contains(out, "not a block device") {
		t.Fatalf("want a refusal naming nodev as not a block device, got %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(w.devs, "nodev")); err == nil {
		t.Error("a file was created for the target")
	}
	w.tokenGone(t)
}
