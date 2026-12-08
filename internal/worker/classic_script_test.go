//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classiccopy"
)

// readerBinary builds the real v2v-reader once for the tests, so the script runs the copy it runs on the worker.
var (
	readerOnce sync.Once
	readerPath string
	readerErr  error
)

func readerBinary(t *testing.T) string {
	t.Helper()
	readerOnce.Do(func() {
		dir, err := os.MkdirTemp("", "v2v-reader-test")
		if err != nil {
			readerErr = err
			return
		}
		readerPath = filepath.Join(dir, "v2v-reader")
		if out, err := exec.Command("go", "build", "-o", readerPath, "github.com/neil1taylor/vsphere-2-vpc/cmd/v2v-reader").CombinedOutput(); err != nil {
			readerErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if readerErr != nil {
		t.Fatal(readerErr)
	}
	return readerPath
}

// clWorld runs classic-fetch.sh and classic-status.sh under bash with stand-ins for what the worker has: block devices that
// are files and a blockdev that prints a file's size. READER is the real v2v-reader, which reads these files whole because
// they hold no filesystem, or a stub of it for the tests of the used-blocks path.
type clWorld struct {
	dir, state, devs, bin string
	env                   map[string]string
}

func newCLWorld(t *testing.T, srcSize, dstSize int) *clWorld {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	w := &clWorld{dir: dir, state: filepath.Join(dir, "state"), devs: filepath.Join(dir, "dev"), bin: filepath.Join(dir, "bin")}
	for _, d := range []string{w.state, w.devs, w.bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string]int{"csrc0": srcSize, "csrc2": srcSize, "vdb": dstSize, "vdc": dstSize} {
		body := strings.Repeat("x", size)
		if strings.HasPrefix(name, "csrc") {
			body = strings.Repeat(name[len(name)-1:], size)
		}
		if err := os.WriteFile(filepath.Join(w.devs, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := writeStub(filepath.Join(w.bin, name), []byte("#!/usr/bin/env bash\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("blockdev", `wc -c < "$2" | tr -d ' '`)
	write("setsid", `exec "$@"`)
	write("sync", `exit 0`)
	w.env = map[string]string{"V2V_TEST_DIR": dir, "CL_STATE": w.state, "CL_DEV_DIR": w.devs, "CL_FILE_TARGETS": "1", "CL_POLL": "1",
		"PAIRS": "csrc0:vdb:1 csrc2:vdc:0", "READER": readerBinary(t), "PATH": w.bin + ":" + os.Getenv("PATH")}
	return w
}

func (w *clWorld) script(t *testing.T, name string) string {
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

func (w *clWorld) start(t *testing.T) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "bash", "-c", w.script(t, "classic-fetch.sh")).CombinedOutput()
	return string(out), err
}

func (w *clWorld) waitExit(t *testing.T) string {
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

func (w *clWorld) status(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", w.script(t, "classic-status.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	return string(out)
}

func TestClassicFetchWritesASourceWithNoListableFilesystemWholeOntoItsTarget(t *testing.T) {
	w := newCLWorld(t, 4096, 8192)
	if out, err := w.start(t); err != nil || !strings.Contains(out, "started") {
		t.Fatalf("%v %s", err, out)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s\n%s", code, w.status(t))
	}
	for dst, c := range map[string]string{"vdb": "0", "vdc": "2"} {
		if b, _ := os.ReadFile(filepath.Join(w.devs, dst)); string(b[:4096]) != strings.Repeat(c, 4096) {
			t.Errorf("%s does not hold its source", dst)
		}
	}
	st := w.status(t)
	for _, want := range []string{"exit 0", "progress done 8192 8192", "disk vdb 4096", "disk vdc 4096"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
	if !strings.Contains(st, "whole disk is read") {
		t.Errorf("the log does not say why the whole disk was read:\n%s", st)
	}
	reports := reportLines(t, st)
	if len(reports) != 2 || reports[0].Source != "csrc0" || reports[1].Source != "csrc2" {
		t.Fatalf("status gave %+v:\n%s", reports, st)
	}
	for _, r := range reports {
		if !r.Whole || !strings.Contains(r.Reason, "no partition table") || r.WillWrite != 4096 || r.Size != 4096 || !r.Copied || r.Wrote != 4096 {
			t.Errorf("%+v", r)
		}
	}
}

// reportLines are the typed reports a status prints, one "report <json>" line for each disk.
func reportLines(t *testing.T, status string) []classiccopy.DiskReport {
	t.Helper()
	var out []classiccopy.DiskReport
	for _, l := range strings.Split(status, "\n") {
		if j, ok := strings.CutPrefix(l, "report "); ok {
			var r classiccopy.DiskReport
			if err := json.Unmarshal([]byte(j), &r); err != nil {
				t.Fatalf("%q: %v", l, err)
			}
			out = append(out, r)
		}
	}
	return out
}

// stubReader replaces v2v-reader with a script that lists one extent of 1024 bytes at offset 1024 for each disk and copies it,
// and records every call, so the script's handling of a list that is not the whole disk can be seen.
func (w *clWorld) stubReader(t *testing.T) {
	t.Helper()
	p := filepath.Join(w.bin, "reader-stub")
	body := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$V2V_TEST_DIR/reader.calls"
case "$1" in
  classic-list) echo "1024 1024" > "$4"; echo "1024 used"; echo "listed the used blocks" >&2 ;;
  classic-copy)
    [ -z "${STUB_RC:-}" ] || exit "$STUB_RC"
    dd if="$2" of="$3" bs=1 skip=1024 seek=1024 count=1024 conv=notrunc 2> /dev/null
    printf 'write %s %s\n' $(($7 + 1024)) "$8" > "$6" ;;
esac
`
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	w.env["READER"] = p
}

func TestClassicFetchCopiesOnlyTheListedBlocksAndTellsTheReaderWhichDiskBoots(t *testing.T) {
	w := newCLWorld(t, 4096, 8192)
	w.stubReader(t)
	if _, err := w.start(t); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s\n%s", code, w.status(t))
	}
	for dst, c := range map[string]string{"vdb": "0", "vdc": "2"} {
		b, _ := os.ReadFile(filepath.Join(w.devs, dst))
		if string(b[1024:2048]) != strings.Repeat(c, 1024) || b[0] != 'x' || b[2048] != 'x' {
			t.Errorf("%s: only the listed block should have been written", dst)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(w.dir, "reader.calls"))
	for _, want := range []string{
		"classic-list " + w.devs + "/csrc0 1 ", "classic-list " + w.devs + "/csrc2 0 ",
		"classic-copy " + w.devs + "/csrc0 " + w.devs + "/vdb 1 ", " 0 2048\n", " 1024 2048\n",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("the reader was not called with %q:\n%s", want, calls)
		}
	}
	st := w.status(t)
	for _, want := range []string{"progress done 2048 2048", "disk vdb 4096", "disk vdc 4096", "cleared vdb 4096", "used"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
}

func TestClassicFetchReportsTheReaderExitCodes(t *testing.T) {
	for rc, want := range map[string]string{"5": "5", "6": "6", "1": "6"} {
		w := newCLWorld(t, 4096, 8192)
		w.stubReader(t)
		w.env["STUB_RC"] = rc
		if _, err := w.start(t); err != nil {
			t.Fatal(err)
		}
		if code := w.waitExit(t); code != want {
			t.Errorf("reader exit %s gave %s", rc, code)
		}
	}
}

func TestClassicFetchRefusesATargetSmallerThanItsSource(t *testing.T) {
	w := newCLWorld(t, 4096, 100)
	if _, err := w.start(t); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "7" {
		t.Fatalf("exit %s", code)
	}
	if b, _ := os.ReadFile(filepath.Join(w.devs, "vdb")); strings.Contains(string(b), "0") {
		t.Fatal("something was written onto a target that is too small")
	}
}

func TestClassicFetchReportsAWriteFailureAndAnUnreadableSource(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a read-only file")
	}
	w := newCLWorld(t, 4096, 8192)
	if err := os.Chmod(filepath.Join(w.devs, "vdb"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := w.start(t); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "6" {
		t.Fatalf("exit %s", code)
	}
	w = newCLWorld(t, 0, 8192)
	if _, err := w.start(t); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "5" {
		t.Fatalf("exit %s", code)
	}
}

func TestClassicFetchRefusesNamesItDoesNotKnow(t *testing.T) {
	for _, pairs := range []string{"xvda:vdb", "csrc0:vdb;rm", "csrc0:", "csrc0:vdb:2", "csrc0:vdb:1:1", ""} {
		w := newCLWorld(t, 4096, 8192)
		w.env["PAIRS"] = pairs
		if out, err := w.start(t); err == nil {
			t.Errorf("%q accepted: %s", pairs, out)
		}
	}
}

func TestClassicFetchClearsWhatLiesAfterEachWrittenDiskBeforeItIsDone(t *testing.T) {
	w := newCLWorld(t, 4096, 8192)
	stale := []byte(strings.Repeat("x", 8192-512) + "EFI PART" + strings.Repeat("x", 504))
	for _, dst := range []string{"vdb", "vdc"} {
		if err := os.WriteFile(filepath.Join(w.devs, dst), stale, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.start(t); err != nil {
		t.Fatal(err)
	}
	if code := w.waitExit(t); code != "0" {
		t.Fatalf("exit %s\n%s", code, w.status(t))
	}
	for dst, c := range map[string]string{"vdb": "0", "vdc": "2"} {
		b, _ := os.ReadFile(filepath.Join(w.devs, dst))
		if len(b) != 8192 || string(b[:4096]) != strings.Repeat(c, 4096) {
			t.Fatalf("%s: written bytes are not its source (size %d)", dst, len(b))
		}
		if strings.Trim(string(b[4096:]), "\x00") != "" {
			t.Errorf("%s: what lies after the written bytes was not cleared", dst)
		}
	}
	st := w.status(t)
	for _, want := range []string{"disk vdb 4096", "cleared vdb 4096", "cleared vdc 4096"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
}
