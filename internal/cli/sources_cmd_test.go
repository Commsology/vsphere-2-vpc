package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourcesListAsksV2vdAndShowsReachability(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 200, []map[string]any{
			{"name": "vcenter", "kind": "vcenter", "address": "https://vc.example", "certificate": "pinned", "default": true, "state": "active", "reachable": true, "checkedAt": "2026-11-29T10:00:00Z"},
			{"name": "paris-vc", "kind": "vcenter", "address": "https://vc-paris.example", "certificate": "pinned", "default": false, "state": "active", "reachable": false, "checkedAt": "2026-11-29T10:00:00Z", "problem": "cannot connect"},
		})
	})
	code, out := h.runRaw("sources", "list")
	if code != 0 || f.called() != "GET /sources" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), out)
	}
	for _, want := range []string{"NAME", "KIND", "ADDRESS", "CERTIFICATE", "DEFAULT", "REACHABLE", "paris-vc", "https://vc-paris.example", "no", "yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	code, out = h.runRaw("sources", "list", "-o", "json")
	var list []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || len(list) != 2 || list[1]["problem"] != "cannot connect" {
		t.Fatalf("json: exit %d: %s", code, out)
	}
}

func TestSourcesListLocalReadsTheSameVariablesAndFile(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "sources.yaml")
	if err := os.WriteFile(p, []byte("sources:\n  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419', insecureTls: true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{"V2V_SOURCES_FILE": p, "V2V_SRC_LAB_VBR_PASSWORD": "lab-pw-do-not-print", "V2V_SRC_LAB_VBR_USERNAME": "svc"}
	code, out := h.run("sources", "list")
	if code != 0 || !strings.Contains(out, "lab-vbr") || !strings.Contains(out, "not checked") || !strings.Contains(out, "vcenter") || strings.Contains(out, "do-not-print") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	h.env["V2V_SOURCES_FILE"] = filepath.Join(h.dir, "missing.yaml")
	if code, out := h.run("sources", "list"); code == 0 || !strings.Contains(out, "sources-file-unreadable") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}
