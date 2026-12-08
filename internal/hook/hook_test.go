package hook

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// hooksDir makes a hooks folder that passes the safety checks.
func hooksDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hooks")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func install(t *testing.T, dir, name, script string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || help.CodeOf(err) != code {
		t.Fatalf("error %v (code %q), want code %s", err, help.CodeOf(err), code)
	}
}

func TestResolveGivesTheAbsolutePathOfAnInstalledHook(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "stop-app", "#!/bin/sh\n", 0o755)
	got, err := Resolve(dir, "stop-app")
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if got != filepath.Join(real, "stop-app") || !filepath.IsAbs(got) {
		t.Fatalf("path %q", got)
	}
}

func TestResolveRefusesNamesThatCouldLeaveTheFolder(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "ok", "#!/bin/sh\n", 0o755)
	for _, name := range []string{"", "../x", "sub/ok", "..", "a..b", filepath.Join(dir, "ok"), "/bin/sh", `a\b`} {
		_, err := Resolve(dir, name)
		wantCode(t, err, "hook-unsafe")
	}
}

func TestResolveRefusesAHookThatIsNotInstalled(t *testing.T) {
	dir := hooksDir(t)
	_, err := Resolve(dir, "nope")
	wantCode(t, err, "hook-not-installed")
	_, err = Resolve(filepath.Join(dir, "missing-folder"), "nope")
	wantCode(t, err, "hook-not-installed")
}

func TestResolveRefusesAFileThatIsNotExecutableOrNotARegularFile(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "plain", "#!/bin/sh\n", 0o644)
	_, err := Resolve(dir, "plain")
	wantCode(t, err, "hook-not-installed")
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(dir, "adir")
	wantCode(t, err, "hook-not-installed")
}

func TestResolveRefusesASymlinkWhoseTargetLeavesTheFolder(t *testing.T) {
	dir := hooksDir(t)
	outside := install(t, t.TempDir(), "evil", "#!/bin/sh\n", 0o755)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	_, err := Resolve(dir, "link")
	wantCode(t, err, "hook-unsafe")
}

func TestResolveAllowsASymlinkInsideTheFolder(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "real", "#!/bin/sh\n", 0o755)
	if err := os.Symlink("real", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(dir, "alias"); err != nil {
		t.Fatal(err)
	}
}

func TestResolveRefusesAFolderOrFileWritableByGroupOrOthers(t *testing.T) {
	for _, mode := range []os.FileMode{0o775, 0o757, 0o777} {
		dir := hooksDir(t)
		install(t, dir, "h", "#!/bin/sh\n", 0o755)
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		_, err := Resolve(dir, "h")
		wantCode(t, err, "hook-unsafe")
		if _, err := List(dir); help.CodeOf(err) != "hook-unsafe" {
			t.Fatalf("List of unsafe folder: %v", err)
		}
	}
	for _, mode := range []os.FileMode{0o775, 0o757} {
		dir := hooksDir(t)
		install(t, dir, "h", "#!/bin/sh\n", mode)
		_, err := Resolve(dir, "h")
		wantCode(t, err, "hook-unsafe")
	}
}

func TestListGivesTheInstalledHooksSorted(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "b", "#!/bin/sh\n", 0o755)
	install(t, dir, "a", "#!/bin/sh\n", 0o755)
	install(t, dir, "notexec", "x", 0o644)
	install(t, dir, "writable", "x", 0o777)
	_ = os.Mkdir(filepath.Join(dir, "d"), 0o755)
	got, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("list %v", got)
	}
	none, err := List(filepath.Join(dir, "absent"))
	if err != nil || len(none) != 0 {
		t.Fatalf("absent folder: %v %v", none, err)
	}
}

func TestParseTimeout(t *testing.T) {
	if d, err := ParseTimeout(""); err != nil || d != DefaultTimeout {
		t.Fatalf("%v %v", d, err)
	}
	if d, err := ParseTimeout("5m"); err != nil || d != 5*time.Minute {
		t.Fatalf("%v %v", d, err)
	}
	if d, err := ParseTimeout("2h"); err != nil || d != 2*time.Hour {
		t.Fatalf("%v %v", d, err)
	}
	for _, s := range []string{"2h1s", "soon", "-1m", "0s", "10"} {
		_, err := ParseTimeout(s)
		wantCode(t, err, "hook-timeout-invalid")
	}
}

type lines struct {
	mu sync.Mutex
	l  []string
}

func (c *lines) add(s string) { c.mu.Lock(); c.l = append(c.l, s); c.mu.Unlock() }
func (c *lines) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.l...)
}

func TestRunGivesTheHookTheMovesDetailsAsJSONOnStandardInput(t *testing.T) {
	dir := hooksDir(t)
	out := filepath.Join(t.TempDir(), "stdin.json")
	install(t, dir, "h", "#!/bin/sh\ncat > "+out+"\n", 0o755)
	path, err := Resolve(dir, "h")
	if err != nil {
		t.Fatal(err)
	}
	in := Input{MoveID: "m1", VM: "web1", ServerName: "web1-vsi", OldAddress: "10.0.0.5", NewAddress: "10.0.0.6", Step: "confirm", Point: "afterAnswer", Mode: "warm", Warm: true}
	res, err := Run(context.Background(), path, in, 10*time.Second, func(string) {})
	if err != nil || res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Start.IsZero() || res.End.Before(res.Start) {
		t.Fatalf("times %+v", res)
	}
	raw, _ := os.ReadFile(out)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("stdin was %q", raw)
	}
	want := map[string]any{"moveId": "m1", "vm": "web1", "serverName": "web1-vsi", "oldAddress": "10.0.0.5", "newAddress": "10.0.0.6", "step": "confirm", "point": "afterAnswer", "mode": "warm", "warm": true}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestRunGivesTheHookOnlyPathHomeLangAndTheMoveID(t *testing.T) {
	t.Setenv("IC_API_KEY", "fake-ibm-key")
	t.Setenv("GOVC_PASSWORD", "fake-vcenter")
	t.Setenv("VBR_PASSWORD", "fake-vbr")
	t.Setenv("LANG", "C.UTF-8")
	dir := hooksDir(t)
	install(t, dir, "h", "#!/bin/sh\n/usr/bin/env\npwd\n", 0o755)
	path, _ := Resolve(dir, "h")
	var c lines
	if _, err := Run(context.Background(), path, Input{MoveID: "m7"}, 10*time.Second, c.add); err != nil {
		t.Fatal(err)
	}
	vars := map[string]bool{}
	for _, l := range c.all() {
		if k, _, ok := strings.Cut(l, "="); ok {
			vars[k] = true
		}
		if strings.Contains(l, "fake-") {
			t.Fatalf("a credential reached the hook: %q", l)
		}
	}
	for k := range vars {
		switch k {
		case "PATH", "HOME", "LANG", "V2V_MOVE_ID", "PWD", "SHLVL", "_", "OLDPWD":
			// PWD, SHLVL, _ and OLDPWD are set by the shell itself
		default:
			t.Errorf("unexpected variable %s", k)
		}
	}
	for _, k := range []string{"PATH", "HOME", "LANG", "V2V_MOVE_ID"} {
		if !vars[k] {
			t.Errorf("missing %s", k)
		}
	}
	found := false
	for _, l := range c.all() {
		if l == "V2V_MOVE_ID=m7" {
			found = true
		}
	}
	if !found {
		t.Fatalf("V2V_MOVE_ID not m7: %v", c.all())
	}
	real, _ := filepath.EvalSymlinks(dir)
	last := c.all()[len(c.all())-1]
	if gotReal, _ := filepath.EvalSymlinks(last); gotReal != real {
		t.Fatalf("working folder %q, want %q", last, real)
	}
}

func TestRunSendsOutputLinesToTheLog(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "h", "#!/bin/sh\necho one\necho two >&2\nprintf partial\n", 0o755)
	path, _ := Resolve(dir, "h")
	var c lines
	if _, err := Run(context.Background(), path, Input{}, 10*time.Second, c.add); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(c.all(), "|")
	for _, w := range []string{"one", "two", "partial"} {
		if !strings.Contains(got, w) {
			t.Errorf("log %q lacks %q", got, w)
		}
	}
}

func TestRunReportsANonZeroExit(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "h", "#!/bin/sh\nexit 3\n", 0o755)
	path, _ := Resolve(dir, "h")
	res, err := Run(context.Background(), path, Input{}, 10*time.Second, func(string) {})
	if err == nil || res.ExitCode != 3 || res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRunRefusesATimeoutOverTwoHours(t *testing.T) {
	dir := hooksDir(t)
	install(t, dir, "h", "#!/bin/sh\n", 0o755)
	path, _ := Resolve(dir, "h")
	_, err := Run(context.Background(), path, Input{}, 3*time.Hour, func(string) {})
	wantCode(t, err, "hook-timeout-invalid")
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// deadlineNow is a context whose deadline passes when the test says so, so a test decides when the hook times out
// instead of racing a wall-clock timeout against how fast the machine starts the hook.
type deadlineNow struct {
	context.Context
	done chan struct{}
}

func (d *deadlineNow) Done() <-chan struct{} { return d.done }
func (d *deadlineNow) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestRunKillsTheWholeProcessGroupAtTheTimeout(t *testing.T) {
	dir := hooksDir(t)
	pids := filepath.Join(t.TempDir(), "pids")
	install(t, dir, "h", "#!/bin/sh\nsleep 60 &\necho $$ $! > "+pids+".tmp\nmv "+pids+".tmp "+pids+"\nsleep 60\n", 0o755)
	path, _ := Resolve(dir, "h")
	ctx := &deadlineNow{Context: context.Background(), done: make(chan struct{})}
	type outcome struct {
		res Result
		err error
	}
	ended := make(chan outcome, 1)
	go func() {
		res, err := Run(ctx, path, Input{}, time.Hour, func(string) {})
		ended <- outcome{res, err}
	}()
	// the deadline passes once the hook has started its child and said so, however long that takes
	var f []string
	for waited := time.Now(); len(f) != 2; {
		raw, _ := os.ReadFile(pids)
		f = strings.Fields(string(raw))
		if len(f) != 2 {
			if time.Since(waited) > 60*time.Second {
				t.Fatal("the hook never wrote its process ids")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	close(ctx.done)
	var got outcome
	select {
	case got = <-ended:
	case <-time.After(60 * time.Second):
		t.Fatal("Run did not return after the deadline")
	}
	if got.err == nil || !got.res.TimedOut {
		t.Fatalf("%+v %v", got.res, got.err)
	}
	for _, s := range f {
		pid, _ := strconv.Atoi(s)
		deadline := time.Now().Add(30 * time.Second)
		for alive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if alive(pid) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("process %d still runs after the timeout", pid)
		}
	}
}
