package api

import (
	"net/http"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
)

func withAgentFiles(t *testing.T, e *env) *guestpush.Store {
	t.Helper()
	files := guestpush.NewStore(t.TempDir())
	e.deps.AgentFiles = files
	e.h = New(e.deps)
	return files
}

func TestAgentFileRouteOffersTheMovesFileWithItsInstallCommand(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1")
	files := withAgentFiles(t, e)
	if err := files.Put("m1", "linux", []byte("AGENT-WITH-KEY")); err != nil {
		t.Fatal(err)
	}
	rec := get(e.h, "/moves/m1/agent")
	if rec.Code != 200 || rec.Body.String() != "AGENT-WITH-KEY" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Disposition") != `attachment; filename="v2v-guest"` ||
		rec.Header().Get(InstallCommandHeader) != guestpush.CustomerInstallLinux || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%v", rec.Header())
	}
}

func TestAgentFileRouteNeedsALoginAndAKnownMove(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1")
	files := withAgentFiles(t, e)
	_ = files.Put("m1", "linux", []byte("x"))
	if rec := call(e.h, "GET", "/moves/m1/agent", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no login: %d", rec.Code)
	}
	rec := get(e.h, "/moves/nope/agent")
	if rec.Code != 404 {
		t.Fatalf("unknown move: %d", rec.Code)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "move-not-found")
}

func TestAgentFileRouteSaysSoWhenTheMoveHasNoFile(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1")
	for name, set := range map[string]func(){"no store": func() {}, "empty store": func() { withAgentFiles(t, e) }} {
		set()
		rec := get(e.h, "/moves/m1/agent")
		if rec.Code != 404 {
			t.Fatalf("%s: %d", name, rec.Code)
		}
		wantErrorCode(t, decode[errorBody](t, rec), "agent-file-unavailable")
	}
}
