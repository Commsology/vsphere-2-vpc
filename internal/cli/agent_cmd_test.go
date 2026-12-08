package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
)

func agentHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Disposition", `attachment; filename="v2v-guest"`)
	w.Header().Set(api.InstallCommandHeader, "sudo ./v2v-guest install")
	w.Write([]byte("AGENT-WITH-KEY"))
}

func TestMoveAgentSavesTheFileOwnerOnlyAndShowsTheOneInstallCommand(t *testing.T) {
	h := newHarness(t)
	f := h.remote(agentHandler)
	out := filepath.Join(t.TempDir(), "v2v-guest")
	code, text := h.runRaw("move", "agent", "m1", "--output", out)
	if code != 0 || f.called() != "GET /moves/m1/agent" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), text)
	}
	if !strings.Contains(text, "saved the agent for move m1 to "+out+" (14 bytes)") || !strings.Contains(text, "sudo ./v2v-guest install") {
		t.Fatalf("text %q", text)
	}
	if b, _ := os.ReadFile(out); string(b) != "AGENT-WITH-KEY" {
		t.Fatalf("file %q", b)
	}
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestMoveAgentNamesTheFileAsV2vdOffersItAndNeverOverwrites(t *testing.T) {
	h := newHarness(t)
	h.remote(agentHandler)
	dir := t.TempDir()
	t.Chdir(dir)
	if code, text := h.runRaw("move", "agent", "m1"); code != 0 || !strings.Contains(text, "to v2v-guest ") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if code, _ := h.runRaw("move", "agent", "m1"); code == 0 {
		t.Fatal("an existing file was overwritten")
	}
}

func TestMoveAgentIgnoresAPathInTheNameV2vdOffers(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="../../evil"`)
		w.Write([]byte("x"))
	})
	dir := t.TempDir()
	t.Chdir(dir)
	if code, text := h.runRaw("move", "agent", "m1"); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil")); err != nil {
		t.Fatalf("the file is not in the current folder: %v", err)
	}
}

func TestMoveAgentNeedsV2vdAndRemovesAFileItCouldNotComplete(t *testing.T) {
	h := newHarness(t)
	if code, text := h.runRaw("move", "agent", "m1"); code == 0 || !strings.Contains(text, "V2V_URL") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if code, text := h.run("move", "agent", "m1"); code == 0 || !strings.Contains(text, "cli-agent-needs-v2vd") {
		t.Fatalf("local: exit %d: %s", code, text)
	}
	h.remote(func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, 404, map[string]string{"error": "no file", "next": "n", "code": "agent-file-unavailable"})
	})
	out := filepath.Join(t.TempDir(), "v2v-guest")
	if code, _ := h.runRaw("move", "agent", "m1", "--output", out); code == 0 {
		t.Fatal("a failed download exited 0")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a file was left behind")
	}
}
