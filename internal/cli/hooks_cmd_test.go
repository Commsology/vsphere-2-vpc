package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installHook(t *testing.T, dataDir, name string) {
	t.Helper()
	dir := filepath.Join(dataDir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHooksListLocalAndRemote(t *testing.T) {
	h := newHarness(t)
	if code, out := h.run("hooks", "list"); code != 0 || !strings.Contains(out, "NAME") {
		t.Fatalf("no folder: exit %d: %s", code, out)
	}
	installHook(t, h.dir, "stop-app")
	installHook(t, h.dir, "drain-lb")
	code, out := h.run("hooks", "list")
	if code != 0 || strings.Index(out, "drain-lb") < 0 || strings.Index(out, "drain-lb") > strings.Index(out, "stop-app") {
		t.Fatalf("local: exit %d: %s", code, out)
	}
	code, out = h.run("hooks", "list", "-o", "json")
	var names []string
	if code != 0 || json.Unmarshal([]byte(out), &names) != nil || len(names) != 2 {
		t.Fatalf("json: exit %d: %s", code, out)
	}
	h = newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) { jsonAnswer(w, 200, []string{"from-v2vd"}) })
	code, out = h.runRaw("hooks", "list")
	if code != 0 || !strings.Contains(out, "from-v2vd") || f.called() != "GET /hooks" {
		t.Fatalf("remote: exit %d calls %q: %s", code, f.called(), out)
	}
}

func TestLocalMoveStartRefusesAHookThatIsNotInstalled(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	b, _ := os.ReadFile(pf)
	bad := filepath.Join(h.dir, "hooked.yaml")
	_ = os.WriteFile(bad, append(b, []byte("hooks:\n  afterAnswer: {name: missing}\n")...), 0o600)
	code, out := h.run("move", "start", "--cold", bad)
	if code != ExitRefused || !strings.Contains(out, "hook-not-installed") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(h.mover.moved) != 0 {
		t.Fatal("a refused start ran a move")
	}
}
