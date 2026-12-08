package cli

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func untarFile(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = string(b)
	}
}

func (h *harness) saveMove(id string) {
	h.t.Helper()
	if err := store.NewFileStore(h.dir).SaveRecord(store.Record{ID: id, Outcome: store.Outcome{Status: store.StatusSucceeded}}); err != nil {
		h.t.Fatal(err)
	}
}

func TestMoveExportRemoteWritesFile(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "id=m1&id=m2" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		w.Header().Set(api.ExportCountHeader, "2")
		w.Write([]byte("ARCHIVE"))
	})
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	code, text := h.runRaw("move", "export", "m1", "m2", "--output", out)
	if code != 0 || !strings.Contains(text, "saved 2 moves to "+out+" (7 bytes)") || f.called() != "GET /moves/export" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), text)
	}
	if b, _ := os.ReadFile(out); string(b) != "ARCHIVE" {
		t.Fatalf("file %q", b)
	}
}

func TestMoveExportLocal(t *testing.T) {
	h := newHarness(t)
	h.saveMove("m1")
	h.saveMove("m2")
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	code, text := h.run("move", "export", "m2", "--output", out)
	if code != 0 || !strings.Contains(text, "saved 1 moves to "+out) {
		t.Fatalf("exit %d: %s", code, text)
	}
	files := untarFile(t, out)
	if files["m2/record.json"] == "" || files["m1/record.json"] != "" || files["manifest.json"] == "" {
		t.Fatalf("files %v", files)
	}
	if code, text := h.run("move", "export", "nope", "--output", filepath.Join(t.TempDir(), "y.tar.gz")); code == 0 || !strings.Contains(text, "no move with id nope") {
		t.Fatalf("unknown id: exit %d: %s", code, text)
	}
}

func TestMoveExportLocalWritesNoSecret(t *testing.T) {
	h := newHarness(t)
	r := store.Record{ID: "m1", Warnings: []string{"login to https://admin:" + secretPW + "@vc/sdk with " + secretKey}}
	if err := store.NewFileStore(h.dir).SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	st := store.NewFileStore(h.dir)
	_ = st.AppendLog("m1", "pw "+secretPW)
	_ = st.SaveKey("m1", []byte("KEYFILESECRET"))
	_ = st.SaveToken("m1", "TOKENFILESECRET")
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if code, text := h.run("move", "export", "--output", out); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	files := untarFile(t, out)
	if len(files) == 0 {
		t.Fatal("empty")
	}
	for name, body := range files {
		for _, s := range []string{secretPW, secretKey, "KEYFILESECRET", "TOKENFILESECRET"} {
			if strings.Contains(body, s) {
				t.Errorf("%s holds %q", name, s)
			}
		}
	}
	if !strings.Contains(files["m1/record.json"], "****") {
		t.Errorf("record not redacted: %s", files["m1/record.json"])
	}
}

func TestMoveExportRefusesExistingFile(t *testing.T) {
	h := newHarness(t)
	h.saveMove("m1")
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := os.WriteFile(out, []byte("KEEP"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, text := h.run("move", "export", "--output", out)
	if code != ExitRefused || !strings.Contains(text, "already exists") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if b, _ := os.ReadFile(out); string(b) != "KEEP" {
		t.Fatalf("file overwritten: %q", b)
	}
}

func TestMoveExportRemovesPartialFileOnError(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 404, map[string]string{"error": "there is no move with id x", "next": "n", "code": "move-not-found"})
	})
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	code, text := h.runRaw("move", "export", "x", "--output", out)
	if code == 0 || !strings.Contains(text, "no move with id x") {
		t.Fatalf("exit %d: %s", code, text)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("partial file left behind")
	}
}

// An export that cannot know the secrets must not write an archive with no filter.
func TestMoveExportLocalRefusesWhenNoSecretIsKnown(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"IC_API_KEY": "", "GOVC_PASSWORD": "", "VBR_PASSWORD": "", "GOVC_URL": ""}
	r := store.Record{ID: "m1", Warnings: []string{"login failed with " + secretPW}}
	if err := store.NewFileStore(h.dir).SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	code, text := h.run("move", "export", "--output", out, "--env-file", filepath.Join(t.TempDir(), "missing.env"))
	if code != ExitRefused || !strings.Contains(text, "--env-file") || strings.Contains(text, secretPW) {
		t.Fatalf("exit %d: %s", code, text)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("an archive was written with no filter")
	}
}

func TestMoveExportLocalReadsTheSettingsFile(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"IC_API_KEY": "", "GOVC_PASSWORD": "", "VBR_PASSWORD": "", "GOVC_URL": ""}
	r := store.Record{ID: "m1", Warnings: []string{"login failed with " + secretPW + " and " + secretKey}}
	if err := store.NewFileStore(h.dir).SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "v2vd.env")
	content := "# settings\nGOVC_URL=https://vc.example/sdk\nGOVC_PASSWORD=\"" + secretPW + "\"\nIC_API_KEY=" + secretKey + "\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if code, text := h.run("move", "export", "--output", out, "--env-file", envFile); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	files := untarFile(t, out)
	body := files["m1/record.json"] + files["m1/summary.txt"]
	if strings.Contains(body, secretPW) || strings.Contains(body, secretKey) || !strings.Contains(body, "****") {
		t.Fatalf("not filtered: %s", body)
	}
}

func TestMoveExportLocalFiltersTheFilesValueAndTheEnvironmentsValue(t *testing.T) {
	h := newHarness(t)
	// the operator's own key is in the environment; v2vd's key is in its settings file
	h.env = map[string]string{"IC_API_KEY": "operators-own-key", "GOVC_PASSWORD": "", "VBR_PASSWORD": "", "GOVC_URL": ""}
	r := store.Record{ID: "m1", Warnings: []string{"failed with " + secretKey + " and operators-own-key"}}
	if err := store.NewFileStore(h.dir).SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "v2vd.env")
	if err := os.WriteFile(envFile, []byte("IC_API_KEY="+secretKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if code, text := h.run("move", "export", "--output", out, "--env-file", envFile); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	body := untarFile(t, out)["m1/record.json"]
	if strings.Contains(body, secretKey) || strings.Contains(body, "operators-own-key") {
		t.Fatalf("not filtered: %s", body)
	}
}

func TestMoveExportLocalRefusesAnUnusableSettingsFile(t *testing.T) {
	h := newHarness(t) // the environment holds secrets
	h.saveMove("m1")
	dir := t.TempDir()
	// a file named with --env-file that is missing
	out := filepath.Join(dir, "a.tar.gz")
	code, text := h.run("move", "export", "--output", out, "--env-file", filepath.Join(dir, "missing.env"))
	if code != ExitRefused || !strings.Contains(text, "missing.env") {
		t.Fatalf("missing: exit %d: %s", code, text)
	}
	// a file that exists and cannot be read
	bad := filepath.Join(dir, "bad.env")
	if err := os.Mkdir(bad, 0o700); err != nil { // a folder cannot be read as a file, whoever runs the test
		t.Fatal(err)
	}
	code, text = h.run("move", "export", "--output", out, "--env-file", bad)
	if code != ExitRefused || !strings.Contains(text, "bad.env") {
		t.Fatalf("unreadable: exit %d: %s", code, text)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("an archive was written")
	}
}

func TestSettingsFileQuotesFollowSystemd(t *testing.T) {
	f := filepath.Join(t.TempDir(), "e")
	if err := os.WriteFile(f, []byte("A=\"a\\\"b\\\\c\"\nB='x\\y'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	vars, err := readSettingsFile(f)
	if err != nil || vars["A"] != `a"b\c` || vars["B"] != `x\y` {
		t.Fatalf("%q %v", vars, err)
	}
}

func TestMoveExportLocalOneValueInsideAnotherLeavesNothingShowing(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"IC_API_KEY": "shortkey-then-the-long-tail", "GOVC_PASSWORD": "", "VBR_PASSWORD": "", "GOVC_URL": ""}
	r := store.Record{ID: "m1", Warnings: []string{"failed with shortkey-then-the-long-tail"}}
	if err := store.NewFileStore(h.dir).SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "v2vd.env")
	if err := os.WriteFile(envFile, []byte("IC_API_KEY=shortkey\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if code, text := h.run("move", "export", "--output", out, "--env-file", envFile); code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	body := untarFile(t, out)["m1/record.json"]
	if strings.Contains(body, "long-tail") || strings.Contains(body, "then-the") {
		t.Fatalf("part of a secret shows: %s", body)
	}
}

func TestMoveExportBySourceLocalAndRemote(t *testing.T) {
	h := newHarness(t)
	for _, r := range namedRecords() {
		saveRecord(t, h.dir, r)
	}
	out := filepath.Join(t.TempDir(), "x.tar.gz")
	code, text := h.run("move", "export", "--source", "paris-vc", "--output", out)
	if code != 0 || !strings.Contains(text, "saved 1 moves") {
		t.Fatalf("exit %d: %s", code, text)
	}
	files := untarFile(t, out)
	if files["b2/record.json"] == "" || files["a1/record.json"] != "" || !strings.Contains(files["manifest.json"], `"source": "paris-vc"`) {
		t.Fatalf("files %v", files)
	}

	h2 := newHarness(t)
	h2.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "id=m1&source=paris-vc" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		w.Header().Set(api.ExportCountHeader, "1")
		w.Write([]byte("ARCHIVE"))
	})
	if code, text := h2.runRaw("move", "export", "m1", "--source", "paris-vc", "--output", filepath.Join(t.TempDir(), "r.tar.gz")); code != 0 {
		t.Fatalf("remote exit %d: %s", code, text)
	}
}
