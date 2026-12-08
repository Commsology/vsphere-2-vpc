package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
)

const mappingYAML = "name: lab\nnetworks:\n  VM Network: v2v-sn\ndatastores:\n  ds1: general-purpose\nresourceGroup: vsphere-2-vpc-rg\ntags:\n  - project:vsphere-2-vpc\n"

func (h *harness) writeFile(name, body string) string {
	h.t.Helper()
	p := filepath.Join(h.dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func TestMappingSaveListShowDeleteLocal(t *testing.T) {
	h := newHarness(t)
	if code, out := h.run("mapping", "list"); code != 0 || !strings.Contains(out, "NAME") {
		t.Fatalf("empty list: exit %d: %s", code, out)
	}
	f := h.writeFile("lab.yaml", mappingYAML)
	if code, out := h.run("mapping", "save", f); code != 0 || !strings.Contains(out, "lab") {
		t.Fatalf("save: exit %d: %s", code, out)
	}
	if _, err := mapping.NewStore(h.dir).Load("lab"); err != nil {
		t.Fatalf("not in the data directory: %v", err)
	}
	j := h.writeFile("beta.json", `{"name":"beta","networks":{"n":"s"}}`)
	if code, out := h.run("mapping", "save", j); code != 0 {
		t.Fatalf("save json: exit %d: %s", code, out)
	}
	code, out := h.run("mapping", "list")
	if code != 0 || strings.Index(out, "beta") < 0 || strings.Index(out, "beta") > strings.Index(out, "lab") {
		t.Fatalf("list: exit %d: %s", code, out)
	}
	code, out = h.run("mapping", "list", "-o", "json")
	var all []mapping.Mapping
	if code != 0 || json.Unmarshal([]byte(out), &all) != nil || len(all) != 2 {
		t.Fatalf("list json: exit %d: %s", code, out)
	}
	code, out = h.run("mapping", "show", "lab")
	if code != 0 || !strings.Contains(out, "name: lab") || !strings.Contains(out, "VM Network: v2v-sn") {
		t.Fatalf("show: exit %d: %s", code, out)
	}
	if code, out := h.run("mapping", "delete", "lab"); code != 0 {
		t.Fatalf("delete: exit %d: %s", code, out)
	}
	code, out = h.run("mapping", "show", "lab")
	if code == 0 || !strings.Contains(out, "mapping-not-found") {
		t.Fatalf("show after delete: exit %d: %s", code, out)
	}
	if code, out := h.run("mapping", "delete", "lab"); code == 0 || !strings.Contains(out, "mapping-not-found") {
		t.Fatalf("second delete: exit %d: %s", code, out)
	}
}

func TestMappingSaveRefusesAnInvalidFileBeforeAnyCall(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) { jsonAnswer(w, 200, mapping.Mapping{}) })
	for _, body := range []string{
		"name: Bad_Name\n",
		"name: lab\ndatastores:\n  ds1: no-such-profile\n",
		"name: lab\nnetworkz: {}\n",
		"networks:\n  n: s\n",
	} {
		p := h.writeFile("bad.yaml", body)
		code, out := h.runRaw("mapping", "save", p)
		if code != ExitRefused || !strings.Contains(out, "mapping-invalid") {
			t.Fatalf("%q: exit %d: %s", body, code, out)
		}
	}
	if f.called() != "" {
		t.Fatalf("v2vd was called: %q", f.called())
	}
	if code, _ := h.runRaw("mapping", "save", filepath.Join(h.dir, "missing.yaml")); code == 0 {
		t.Fatal("a missing file saved")
	}
}

func TestMappingCommandsRemote(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/mappings":
			jsonAnswer(w, 200, []mapping.Mapping{{Name: "from-v2vd"}})
		case r.Method == "GET":
			jsonAnswer(w, 200, mapping.Mapping{Name: "lab", Networks: map[string]string{"n": "s"}})
		case r.Method == "PUT":
			var m mapping.Mapping
			_ = json.NewDecoder(r.Body).Decode(&m)
			jsonAnswer(w, 200, m)
		default:
			jsonAnswer(w, 200, map[string]string{"deleted": "lab"})
		}
	})
	if code, out := h.runRaw("mapping", "list"); code != 0 || !strings.Contains(out, "from-v2vd") {
		t.Fatalf("list: exit %d: %s", code, out)
	}
	if code, out := h.runRaw("mapping", "show", "lab"); code != 0 || !strings.Contains(out, ": s") {
		t.Fatalf("show: exit %d: %s", code, out)
	}
	if code, out := h.runRaw("mapping", "save", h.writeFile("lab.yaml", mappingYAML)); code != 0 {
		t.Fatalf("save: exit %d: %s", code, out)
	}
	if code, out := h.runRaw("mapping", "delete", "lab"); code != 0 {
		t.Fatalf("delete: exit %d: %s", code, out)
	}
	if got := f.called(); got != "GET /mappings,GET /mappings/lab,PUT /mappings/lab,DELETE /mappings/lab" {
		t.Fatalf("calls %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.dir, "mappings")); len(entries) != 0 {
		t.Fatal("a remote command wrote to the local data directory")
	}
}

func TestMappingRemoteRefusalExitsRefused(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 422, map[string]string{"error": "the mapping is not valid: x", "next": "n", "code": "mapping-invalid"})
	})
	if code, out := h.runRaw("mapping", "save", h.writeFile("lab.yaml", mappingYAML)); code != ExitRefused || !strings.Contains(out, "mapping is not valid") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestMappingSaveLocalRefusesASourceNotConfigured(t *testing.T) {
	h := newHarness(t)
	h.withSourcesFile(twoFileVCenters, "dc1", "paris-vc")
	body := mappingYAML + "sources:\n  rome-vc:\n    networks:\n      VM Network: v2v-paris-sn\n"
	code, out := h.runRaw("--local", "mapping", "save", h.writeFile("lab.yaml", body))
	if code != ExitRefused || !strings.Contains(out, "mapping-source-unknown") || !strings.Contains(out, "rome-vc") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, err := mapping.NewStore(h.dir).Load("lab"); err == nil {
		t.Fatal("a refused mapping was saved")
	}
	body = strings.Replace(body, "rome-vc", "paris-vc", 1)
	if code, out := h.runRaw("--local", "mapping", "save", h.writeFile("lab.yaml", body)); code != 0 {
		t.Fatalf("a configured source was refused: exit %d: %s", code, out)
	}
}
