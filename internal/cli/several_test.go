package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// withSourcesFile gives the harness a sources file and the logins of its vCenters, and removes the legacy vCenter
// variables, so the install has only the file.
func (h *harness) withSourcesFile(body string, names ...string) {
	h.t.Helper()
	path := filepath.Join(h.dir, "v2vd-sources.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.env = map[string]string{"V2V_SOURCES_FILE": path, "GOVC_URL": "", "GOVC_USERNAME": "", "GOVC_PASSWORD": "", "GOVC_THUMBPRINT": ""}
	for _, n := range names {
		v := strings.ToUpper(strings.ReplaceAll(n, "-", "_"))
		h.env["V2V_SRC_"+v+"_USERNAME"] = "user-" + n
		h.env["V2V_SRC_"+v+"_PASSWORD"] = "pw-" + n
	}
}

const oneFileVCenter = `sources:
  - name: dc1
    kind: vcenter
    url: https://vc.example/sdk
    thumbprint: AA:BB
`

const twoFileVCenters = oneFileVCenter + `    default: true
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: "12:34"
`

func TestALocalPlanOnAnInstallWithOnlyASourcesFileIsTodaysPlan(t *testing.T) {
	h := newHarness(t)
	h.withSourcesFile(oneFileVCenter, "dc1")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--ip", "10.1.0.20")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "plan_default_source.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Fatalf("output changed:\n%s\nwant:\n%s", out, want)
	}
	if len(h.srcCfgs) != 1 || h.srcCfgs[0].User != "user-dc1" {
		t.Fatalf("logins: %+v", h.srcCfgs)
	}
}

func TestALocalPlanAndStartUseTheSourceNamed(t *testing.T) {
	h := newHarness(t)
	h.withSourcesFile(twoFileVCenters, "dc1", "paris-vc")
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--source-name", "paris-vc", "--vm", "app01", "--subnet", "sn-1", "--ip", "10.1.0.20", "-o", p)
	if code != 0 {
		t.Fatalf("plan: exit %d: %s", code, out)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "sourceName: paris-vc\n") || !strings.Contains(string(b), "vcenter: https://vc-paris.example.com/sdk\n") {
		t.Fatalf("the plan does not name Paris:\n%s", b)
	}
	if code, out := h.run("move", "start", "--cold", p); code != 0 {
		t.Fatalf("start: exit %d: %s", code, out)
	}
	if len(h.srcCfgs) != 2 || h.srcCfgs[1].User != "user-paris-vc" || h.srcCfgs[1].URL != "https://vc-paris.example.com/sdk" {
		t.Fatalf("logins: %+v", h.srcCfgs)
	}
}

func TestALocalPlanWithASourcesFileFaultGivesTheFault(t *testing.T) {
	h := newHarness(t)
	h.withSourcesFile("sources: [", "dc1")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1")
	if code == 0 || !strings.Contains(out, "sources-file-invalid") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(h.srcCfgs) != 0 {
		t.Fatal("vCenter was logged in to")
	}
}

func TestTheBackupListingsAskV2vdForTheSourceNamed(t *testing.T) {
	h := newHarness(t)
	var queries []string
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		jsonAnswer(w, 200, []any{})
	})
	if code, out := h.runRaw("backups", "list", "--source-name", "vbr-b"); code != 0 {
		t.Fatalf("list: exit %d: %s", code, out)
	}
	_, _ = h.runRaw("backups", "points", "--vm", "web01", "--source-name", "vbr-b")
	if len(queries) != 2 || !strings.HasSuffix(queries[0], "/vbr/vms?source=vbr-b") || !strings.HasSuffix(queries[1], "/vbr/vms/web01/restore-points?source=vbr-b") {
		t.Fatalf("queries: %q", queries)
	}
}

func TestABatchStartedWithASourceNameGivesItToEveryEntry(t *testing.T) {
	h := newHarness(t)
	var sent api.BatchRequest
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		jsonAnswer(w, 202, api.BatchStarted{ID: "b1"})
	})
	file := h.writeFile("b.yaml", batchYAML)
	if code, out := h.runRaw("move", "start", "--batch", file, "--source-name", "paris-vc"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if sent.SourceName != "paris-vc" {
		t.Fatalf("sent %+v", sent.Batch)
	}
	other := h.writeFile("c.yaml", "sourceName: london-vc\n"+batchYAML)
	if code, out := h.runRaw("move", "start", "--batch", other, "--source-name", "paris-vc"); code != ExitRefused || !strings.Contains(out, "batch-invalid") {
		t.Fatalf("two names: exit %d: %s", code, out)
	}
}

func TestALocalResumeOnALegacyInstallChecksTheRecordsAddress(t *testing.T) {
	h := newHarness(t)
	rec := store.Record{ID: "r1", Outcome: store.Outcome{Status: store.StatusRunning},
		Plan:   plan.Plan{Target: plan.Target{Region: "eu-de"}},
		Source: &store.SourceRef{Name: "vcenter", Kind: "vcenter", Address: "https://vc-old.example"}}
	if err := store.NewFileStore(h.dir).SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	code, out := h.run("move", "resume", "r1")
	if code == 0 || !strings.Contains(out, "source-address-mismatch") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if h.srcCalls != 0 {
		t.Fatal("the new vCenter was logged in to")
	}
}

// An old record (no Source block) counts as from the source its plan means now, locally as through v2vd.
func TestLocalSourceFilterCountsAnOldRecordAsFromTheSourceItsPlanMeansNow(t *testing.T) {
	h := newHarness(t)
	h.withSourcesFile(twoFileVCenters, "dc1", "paris-vc")
	old := store.Record{ID: "old1", Plan: plan.Plan{Mode: "cold", VM: plan.Source{Name: "app01", VCenter: "https://vc-paris.example.com/sdk"}}}
	other := store.Record{ID: "old2", Plan: plan.Plan{Mode: "cold", VM: plan.Source{Name: "app02", VCenter: "https://vc.example/sdk"}}}
	for _, r := range []store.Record{old, other} {
		saveRecord(t, h.dir, r)
	}
	code, out := h.run("move", "list", "--source", "paris-vc")
	if code != 0 || !strings.Contains(out, "old1") || strings.Contains(out, "old2") {
		t.Fatalf("list, exit %d:\n%s", code, out)
	}
	dst := filepath.Join(t.TempDir(), "x.tar.gz")
	if code, out = h.run("move", "export", "--source", "paris-vc", "--output", dst); code != 0 {
		t.Fatalf("export, exit %d: %s", code, out)
	}
	if files := untarFile(t, dst); files["old1/record.json"] == "" || files["old2/record.json"] != "" {
		t.Fatalf("files %v", files)
	}
}
