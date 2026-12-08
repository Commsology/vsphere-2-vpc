package api

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func untar(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("not gzip: %v (%d %s)", err, rec.Code, rec.Body.String())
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

func saveMoves(t *testing.T, e *env, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := e.st.SaveRecord(store.Record{ID: id, Outcome: store.Outcome{Status: store.StatusSucceeded}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExportRouteAnswersGzipWithCount(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1", "m2")
	rec := get(e.h, "/moves/export")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/gzip" || rec.Header().Get(ExportCountHeader) != "2" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="v2v-records-`) || !strings.HasSuffix(cd, `.tar.gz"`) {
		t.Errorf("Content-Disposition %q", cd)
	}
	files := untar(t, rec)
	if files["m1/record.json"] == "" || files["m2/summary.txt"] == "" || files["manifest.json"] == "" {
		t.Errorf("files: %v", files)
	}
}

func TestExportRouteIsNotAMoveID(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1")
	if rec := get(e.h, "/moves/export"); rec.Code != 200 || rec.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("GET /moves/export: %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(e.h, "/moves/m1"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"m1"`) {
		t.Fatalf("GET /moves/m1: %d", rec.Code)
	}
	if rec := get(e.h, "/moves/nope"); rec.Code != 404 {
		t.Fatalf("GET /moves/nope: %d", rec.Code)
	}
}

func TestExportRouteChosenIDsAndUnknownID(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1", "m2", "m3")
	rec := get(e.h, "/moves/export?id=m1&id=m3")
	if rec.Code != 200 || rec.Header().Get(ExportCountHeader) != "2" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if files := untar(t, rec); files["m2/record.json"] != "" || files["m3/record.json"] == "" {
		t.Errorf("files: %v", files)
	}
	if cd := rec.Header().Get("Content-Disposition"); strings.Contains(cd, "v2v-record-") {
		t.Errorf("two ids named like one: %q", cd)
	}
	if one := get(e.h, "/moves/export?id=m1"); !strings.Contains(one.Header().Get("Content-Disposition"), `v2v-record-m1-`) {
		t.Errorf("Content-Disposition %q", one.Header().Get("Content-Disposition"))
	}
	bad := get(e.h, "/moves/export?id=m1&id=nope")
	if bad.Code != 404 || !strings.Contains(bad.Body.String(), `"code":"move-not-found"`) {
		t.Fatalf("%d %s", bad.Code, bad.Body.String())
	}
}

func TestExportNeedsLogin(t *testing.T) {
	e := newEnv(t, 0)
	saveMoves(t, e, "m1")
	if rec := call(e.h, "GET", "/moves/export", "", ""); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
}

// A secret in a record, a log or a warning never reaches the archive through the API.
func TestExportRedactsSecretsEndToEnd(t *testing.T) {
	e := newEnv(t, 0)
	r := store.Record{ID: "m1", Warnings: []string{"login to https://admin:" + secretPW + "@vc/sdk with " + secretKey}}
	r.Outcome = store.Outcome{Status: store.StatusFailed, Error: "key " + secretKey}
	if err := e.st.SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	if err := e.st.AppendLog("m1", "pw "+secretPW); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveKey("m1", []byte("KEYFILESECRET")); err != nil {
		t.Fatal(err)
	}
	files := untar(t, get(e.h, "/moves/export"))
	if len(files) == 0 {
		t.Fatal("empty archive")
	}
	for name, body := range files {
		for _, s := range []string{secretPW, secretKey, "KEYFILESECRET"} {
			if strings.Contains(body, s) {
				t.Errorf("%s holds %q", name, s)
			}
		}
	}
	if !strings.Contains(files["m1/record.json"], "****") {
		t.Errorf("record not redacted: %s", files["m1/record.json"])
	}
}

func TestExportRouteKeepsTheOVALinkQueryOutOfEveryFile(t *testing.T) {
	e := newEnv(t, 0)
	const link = "https://s3.example/b/web01.ova?sig=SECRET123"
	r := store.Record{ID: "m1", Plan: plan.Plan{Kind: plan.SourceOVA, OVA: &plan.OVA{URL: link}}, Outcome: store.Outcome{Status: store.StatusFailed}}
	r.Warnings = []string{"fetch of " + link + " failed"}
	if err := e.st.SaveRecord(r); err != nil {
		t.Fatal(err)
	}
	rec := get(e.h, "/moves/export")
	files := untar(t, rec)
	if len(files) == 0 {
		t.Fatalf("empty archive: %d", rec.Code)
	}
	for n, d := range files {
		if strings.Contains(d, "SECRET123") {
			t.Errorf("%s holds the signature:\n%s", n, d)
		}
	}
	if !strings.Contains(files["m1/record.json"], "https://s3.example/b/web01.ova") {
		t.Errorf("record.json:\n%s", files["m1/record.json"])
	}
}
