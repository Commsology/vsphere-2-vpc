//go:build !windows

package worker

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const imgToken = "iam-Tok3n-AbCdEf123456"

// imgWorld runs classic-image-fetch.sh with its status and cleanup scripts under bash with stand-ins for what the worker has:
// a curl that records its command line, environment and header file and then serves a file by the last part of the address;
// a qemu-img whose info answers with the virtual size it is given and whose convert copies the downloaded file onto the target
// file, keeping the target's own tail; blockdev, findmnt, setsid and sync. The disk is "DISK" repeated.
type imgWorld struct {
	dir, state, secrets, devs, bin, bodies string
	env                                    map[string]string
}

func newImgWorld(t *testing.T, objectSize, virtualSize, targetSize int) *imgWorld {
	t.Helper()
	for _, tool := range []string{"bash", "base64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	w := &imgWorld{dir: dir, state: filepath.Join(dir, "state"), secrets: filepath.Join(dir, "run"), devs: filepath.Join(dir, "dev"),
		bin: filepath.Join(dir, "bin"), bodies: filepath.Join(dir, "bodies")}
	for _, d := range []string{w.state, w.devs, w.bin, w.bodies} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(w.bodies, "disk-0.vhd"), []byte(strings.Repeat("D", objectSize)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.devs, "vdb"), []byte(strings.Repeat("x", targetSize)), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := writeStub(filepath.Join(w.bin, name), []byte("#!/usr/bin/env bash\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("curl", `printf '%s\n' "$@" >> "$V2V_TEST_DIR/curl.argv"
env > "$V2V_TEST_DIR/curl.env"
url= out= hdr= prev=
for a in "$@"; do
  case "$prev" in --url) url=$a;; -o) out=$a;; -H) hdr=${a#@};; esac
  prev=$a
done
cp "$hdr" "$V2V_TEST_DIR/curl.hdr.seen"
perm=$(stat -c %a "$hdr" 2>/dev/null || stat -f %Lp "$hdr")
echo "$perm" > "$V2V_TEST_DIR/curl.hdr.mode"
if [ -n "${CURL_FAIL:-}" ]; then echo "curl: (22) The requested URL returned error: 403" >&2; exit "$CURL_FAIL"; fi
cp "$V2V_TEST_DIR/bodies/$(basename "$url")" "$out"
`)
	write("qemu-img", `printf '%s\n' "$@" >> "$V2V_TEST_DIR/qemu.argv"
case "$1" in
  info) printf '{\n    "children": [\n        {\n            "name": "file",\n            "info": {\n                "virtual-size": 1234,\n                "format": "file"\n            }\n        }\n    ],\n    "virtual-size": %s,\n    "format": "vpc"\n}\n' "${QEMU_VIRTUAL:-0}" ;;
  convert)
    dst=${@: -1}; file=
    for a in "$@"; do case "$a" in *file.filename=*) file=${a##*file.filename=};; esac; done
    if [ -n "${QEMU_FAIL:-}" ]; then echo "qemu-img: error writing" >&2; exit 1; fi
    n=$(wc -c < "$file" | tr -d ' ')
    dd if="$file" of="$dst" bs="$n" count=1 conv=notrunc 2> /dev/null
    echo "    (100.00/100%)" ;;
esac
`)
	write("findmnt", `case "$*" in *FSTYPE*) echo "${FSTYPE:-tmpfs}" ;; *) exit 1 ;; esac
`)
	write("blockdev", `wc -c < "$2" | tr -d ' '`)
	write("setsid", `exec "$@"`)
	write("sync", `exit 0`)
	w.env = map[string]string{"V2V_TEST_DIR": dir, "CL_STATE": w.state, "CL_SECRETS": w.secrets, "CL_DEV_DIR": w.devs, "CL_FILE_TARGETS": "1", "CL_POLL": "1",
		"QEMU_VIRTUAL": strconv.Itoa(virtualSize), "TARGET": "vdb", "HOST": "s3.direct.eu-de.cloud-object-storage.appdomain.cloud", "BUCKET": "v2v-move-1",
		"KEY": "disk-0.vhd", "OBJECT_BYTES": strconv.Itoa(objectSize), "DISK_BYTES": strconv.Itoa(virtualSize), "PATH": w.bin + ":" + os.Getenv("PATH")}
	return w
}

func (w *imgWorld) script(t *testing.T, name string) string {
	t.Helper()
	body, err := fetchScript(name)
	if err != nil {
		t.Fatal(err)
	}
	// StartClassicImageFetch sends these six variables as plain assignments, not exported, so the fetch script must pass them on
	// to the run script it starts itself. The test's own settings (folders, stand-ins, PATH) are exported as before.
	sent := map[string]bool{"TARGET": true, "HOST": true, "BUCKET": true, "KEY": true, "OBJECT_BYTES": true, "DISK_BYTES": true}
	exports := "export"
	for k := range w.env {
		if name == "classic-image-fetch.sh" && sent[k] {
			continue
		}
		exports += " " + k
	}
	exports += "\n"
	return envHeader(w.env) + exports + string(body)
}

func (w *imgWorld) start(t *testing.T, stdin string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", w.script(t, "classic-image-fetch.sh"))
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *imgWorld) waitExit(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(w.state, "classic.exit")); err == nil && len(b) > 0 {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fetch did not finish")
	return ""
}

func (w *imgWorld) status(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", w.script(t, "classic-status.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	return string(out)
}

func (w *imgWorld) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.dir, name))
	if err != nil {
		return ""
	}
	return string(b)
}

func imgStdin(token string) string {
	return "TOKEN " + base64.StdEncoding.EncodeToString([]byte(token)) + "\n"
}

// tokenGone checks that the folder for secrets is empty, the downloaded file is gone and nothing the fetch kept holds the token.
func (w *imgWorld) tokenGone(t *testing.T) {
	t.Helper()
	if entries, _ := os.ReadDir(w.secrets); len(entries) != 0 {
		t.Errorf("%s still holds %d entries", w.secrets, len(entries))
	}
	if _, err := os.Stat(filepath.Join(w.state, "classic-image.vhd")); err == nil {
		t.Error("the downloaded disk is still on the scratch volume")
	}
	for _, f := range []string{"classic.log", "classic.progress", "classic.disks", "classic.exit", "classic-run.sh"} {
		if b, err := os.ReadFile(filepath.Join(w.state, f)); err == nil && (strings.Contains(string(b), imgToken) || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte(imgToken)))) {
			t.Errorf("%s holds the token", f)
		}
	}
}

func TestClassicImageFetchDownloadsTheDiskAndConvertsItWithTheCurrentSizeOntoItsVolume(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	if out, err := w.start(t, imgStdin(imgToken)); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("%v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s\n%s", code, w.status(t))
	}
	st := w.status(t)
	for _, want := range []string{"exit 0", "progress done 4096 4096", "disk vdb 4096", "cleared vdb 4096"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
	argv := w.read(t, "qemu.argv")
	for _, want := range []string{"force_size_calc=current_size", "driver=vpc", "--image-opts", "-n", "-S\n0", "raw"} {
		if !strings.Contains(argv, want) {
			t.Errorf("qemu-img was not asked for %q: %s", want, argv)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(w.devs, "vdb")); !strings.HasPrefix(string(b), strings.Repeat("D", 3000)) || strings.Trim(string(b[4096:]), "\x00") != "" {
		t.Error("the volume does not hold the disk, or what lies after it was not cleared")
	}
	w.tokenGone(t)
}

func TestClassicImageFetchKeepsTheTokenOnlyInAHeaderFileThatCurlReadsAndNothingElse(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	if _, err := w.start(t, imgStdin(imgToken)); err != nil {
		t.Fatal(err)
	}
	w.waitExit(t)
	if got := w.read(t, "curl.hdr.seen"); strings.TrimSpace(got) != "Authorization: Bearer "+imgToken {
		t.Errorf("header file %q", got)
	}
	if mode := strings.TrimSpace(w.read(t, "curl.hdr.mode")); mode != "600" {
		t.Errorf("the header file had mode %s", mode)
	}
	for _, name := range []string{"curl.argv", "curl.env", "qemu.argv"} {
		if strings.Contains(w.read(t, name), imgToken) {
			t.Errorf("%s holds the token", name)
		}
	}
	argv := w.read(t, "curl.argv")
	for _, want := range []string{"--fail", "--proto\n=https", "--max-redirs\n0", "https://s3.direct.eu-de.cloud-object-storage.appdomain.cloud/v2v-move-1/disk-0.vhd"} {
		if !strings.Contains(argv, want) {
			t.Errorf("curl was not given %q:\n%s", want, argv)
		}
	}
	if strings.Contains(argv, "--retry") {
		t.Error("curl retries")
	}
}

func TestClassicImageFetchReportsAFailedDownloadAndLeavesTheVolumeAlone(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	w.env["CURL_FAIL"] = "22"
	if _, err := w.start(t, imgStdin(imgToken)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "4" {
		t.Fatalf("exit %s", code)
	}
	if b, _ := os.ReadFile(filepath.Join(w.devs, "vdb")); strings.Contains(string(b), "D") {
		t.Error("something was written")
	}
	w.tokenGone(t)
}

func TestClassicImageFetchRefusesADiskWhoseSizeIsNotTheOneExpected(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	w.env["DISK_BYTES"] = "4000"
	if _, err := w.start(t, imgStdin(imgToken)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "9" {
		t.Fatalf("exit %s\n%s", code, w.status(t))
	}
	if b, _ := os.ReadFile(filepath.Join(w.devs, "vdb")); strings.Contains(string(b), "D") {
		t.Error("something was written")
	}
	w.tokenGone(t)
}

func TestClassicImageFetchRefusesAVolumeSmallerThanTheDiskAndReportsAWriteFailure(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 100)
	if _, err := w.start(t, imgStdin(imgToken)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "7" {
		t.Fatalf("exit %s", code)
	}
	w = newImgWorld(t, 3000, 4096, 8192)
	w.env["QEMU_FAIL"] = "1"
	if _, err := w.start(t, imgStdin(imgToken)); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "6" {
		t.Fatalf("exit %s", code)
	}
	w.tokenGone(t)
}

func TestClassicImageFetchWritesNothingWhenRunIsNotMemoryBacked(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	w.env["FSTYPE"] = "ext4"
	if out, err := w.start(t, imgStdin(imgToken)); err == nil {
		t.Fatalf("started on a worker whose /run is on disk: %s", out)
	}
	if entries, _ := os.ReadDir(w.secrets); len(entries) != 0 {
		t.Error("the token reached a folder that is not memory-backed")
	}
}

func TestClassicImageFetchRefusesNamesItDoesNotKnow(t *testing.T) {
	for name, edit := range map[string]func(map[string]string){
		"key up": func(e map[string]string) { e["KEY"] = "../x.vhd" },
		"key sp": func(e map[string]string) { e["KEY"] = "a b.vhd" },
		"host":   func(e map[string]string) { e["HOST"] = "evil.example/x" },
		"bucket": func(e map[string]string) { e["BUCKET"] = "B;rm" },
		"target": func(e map[string]string) { e["TARGET"] = "vd b" },
		"bytes":  func(e map[string]string) { e["DISK_BYTES"] = "12x" },
	} {
		w := newImgWorld(t, 3000, 4096, 8192)
		edit(w.env)
		if out, err := w.start(t, imgStdin(imgToken)); err == nil {
			t.Errorf("%s accepted: %s", name, out)
		}
	}
	w := newImgWorld(t, 3000, 4096, 8192)
	if out, err := w.start(t, "TOKEN not base64 !!\n"); err == nil {
		t.Errorf("a bad token was accepted: %s", out)
	}
	if out, err := w.start(t, ""); err == nil {
		t.Errorf("no token was accepted: %s", out)
	}
}

func TestClassicCleanupRemovesTheTokenFileAndTheDownloadedDisk(t *testing.T) {
	w := newImgWorld(t, 3000, 4096, 8192)
	for _, f := range []string{filepath.Join(w.secrets, "auth"), filepath.Join(w.state, "classic-image.vhd")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(imgToken), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("bash", "-c", w.script(t, "classic-cleanup.sh")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.tokenGone(t)
}
