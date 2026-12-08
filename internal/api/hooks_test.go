package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installHook(t *testing.T, dataDir, name string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(dataDir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestGetHooksListsTheInstalledHooks(t *testing.T) {
	e := newEnv(t, 0)
	if got := decode[[]string](t, get(e.h, "/hooks")); got == nil || len(got) != 0 {
		t.Fatalf("no hooks folder: %v", got)
	}
	installHook(t, e.dir, "stop-app", 0o755)
	installHook(t, e.dir, "drain-lb", 0o755)
	installHook(t, e.dir, "not-executable", 0o644)
	if got := decode[[]string](t, get(e.h, "/hooks")); strings.Join(got, ",") != "drain-lb,stop-app" {
		t.Fatalf("hooks %v", got)
	}
	if rec := call(e.h, "GET", "/hooks", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without sign-in: %d", rec.Code)
	}
}

func TestGetHooksRefusesAFolderOthersCanWrite(t *testing.T) {
	e := newEnv(t, 0)
	dir := installHook(t, e.dir, "stop-app", 0o755)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	rec := get(e.h, "/hooks")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "hook-unsafe")
}

func TestPlanCheckAndMoveStartRefuseAHookThatIsNotInstalled(t *testing.T) {
	e := newEnv(t, 0)
	p := e.proposed(t, proposeBody)
	p.Plan.Hooks = nil
	body := mustJSON(t, p.Plan)
	body = strings.TrimSuffix(body, "}") + `,"hooks":{"afterAnswer":{"name":"missing"}}}`
	rec := post(e.h, "/plans/check", body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "hook-not-installed")
	rec = post(e.h, "/moves", `{"mode":"cold","plan":`+body+`}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("start status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "hook-not-installed")
	installHook(t, e.dir, "missing", 0o755)
	if rec := post(e.h, "/plans/check", body); rec.Code != http.StatusOK {
		t.Fatalf("installed: %d %s", rec.Code, rec.Body)
	}
}
