package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
)

const mappingBody = `{"name":"lab","networks":{"VM Network":"v2v-sn"},"datastores":{"ds1":"general-purpose"},"resourceGroup":"vsphere-2-vpc-rg","tags":["project:vsphere-2-vpc"]}`

func put(h http.Handler, path, body string) *httptest.ResponseRecorder {
	return call(h, "PUT", path, body, "Bearer tok")
}

func del(h http.Handler, path string) *httptest.ResponseRecorder {
	return call(h, "DELETE", path, "", "Bearer tok")
}

func TestMappingsCanBeSavedListedReadAndDeleted(t *testing.T) {
	e := newEnv(t, 0)
	if got := decode[[]mapping.Mapping](t, get(e.h, "/mappings")); got == nil || len(got) != 0 {
		t.Fatalf("empty list: %v", got)
	}
	if rec := put(e.h, "/mappings/lab", mappingBody); rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	if rec := put(e.h, "/mappings/alpha", `{"networks":{"n":"s"}}`); rec.Code != http.StatusOK {
		t.Fatalf("put with the name left out: %d %s", rec.Code, rec.Body)
	}
	list := decode[[]mapping.Mapping](t, get(e.h, "/mappings"))
	if len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "lab" {
		t.Fatalf("list %+v", list)
	}
	one := decode[mapping.Mapping](t, get(e.h, "/mappings/lab"))
	if one.Networks["VM Network"] != "v2v-sn" || one.Datastores["ds1"] != "general-purpose" || one.ResourceGroup != "vsphere-2-vpc-rg" || len(one.Tags) != 1 {
		t.Fatalf("one %+v", one)
	}
	if rec := del(e.h, "/mappings/lab"); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	rec := get(e.h, "/mappings/lab")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("after delete: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "mapping-not-found")
}

func TestMappingPutRefusesAWrongNameAndAnInvalidMapping(t *testing.T) {
	e := newEnv(t, 0)
	for name, c := range map[string]struct{ path, body string }{
		"name differs":     {"/mappings/lab", `{"name":"other"}`},
		"bad name in path": {"/mappings/Bad_Name", `{}`},
		"unknown profile":  {"/mappings/lab", `{"datastores":{"ds1":"no-such-profile"}}`},
		"empty subnet":     {"/mappings/lab", `{"networks":{"n":""}}`},
	} {
		rec := put(e.h, c.path, c.body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		wantErrorCode(t, decodeError(t, rec), "mapping-invalid")
	}
	if rec := put(e.h, "/mappings/lab", `{"nme":"lab"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", rec.Code, rec.Body)
	}
	if got := decode[[]mapping.Mapping](t, get(e.h, "/mappings")); len(got) != 0 {
		t.Fatalf("a refused mapping was saved: %v", got)
	}
}

func TestMappingDeleteOfAMissingMappingIs404(t *testing.T) {
	e := newEnv(t, 0)
	rec := del(e.h, "/mappings/nothing")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "mapping-not-found")
}

func TestMappingRoutesNeedSignInAndWritesNeedTheCSRFToken(t *testing.T) {
	r := newSessionRig(t)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/mappings", ""}, {"GET", "/mappings/lab", ""},
		{"PUT", "/mappings/lab", mappingBody}, {"DELETE", "/mappings/lab", ""},
	} {
		if rec := call(r.h, c.method, c.path, c.body, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without sign-in: %d", c.method, c.path, rec.Code)
		}
	}
	c := cookieOf(t, signIn(r.h, goodKey))
	for _, m := range []string{"PUT", "DELETE"} {
		rec := withCookie(r.h, m, "/mappings/lab", c, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s with a cookie and no CSRF token: %d %s", m, rec.Code, rec.Body)
		}
		wantErrorCode(t, decodeError(t, rec), "csrf-token-missing")
	}
	if got := len(decode[[]mapping.Mapping](t, get(r.h, "/mappings"))); got != 0 {
		t.Fatalf("%d mappings saved", got)
	}
}

const parisBlockBody = `{"name":"lab","networks":{"VM Network":"v2v-sn"},"sources":{"paris-vc":{"networks":{"VM Network":"v2v-paris-sn"}}}}`

func TestSavingAMappingThatNamesASourceNotConfiguredIsRefusedAndNamesIt(t *testing.T) {
	e := newEnv(t, 0)
	e.withSeveralSources(t)
	rec := put(e.h, "/mappings/lab", strings.Replace(parisBlockBody, "paris-vc", "rome-vc", 1))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "mapping-source-unknown")
	if !strings.Contains(rec.Body.String(), "rome-vc") {
		t.Fatalf("the answer does not name the source: %s", rec.Body)
	}
	if rec := get(e.h, "/mappings/lab"); rec.Code != http.StatusNotFound {
		t.Fatalf("a refused mapping was saved: %d", rec.Code)
	}
	if rec := put(e.h, "/mappings/lab", parisBlockBody); rec.Code != http.StatusOK {
		t.Fatalf("a configured source was refused: %d %s", rec.Code, rec.Body)
	}
	if got := decode[mapping.Mapping](t, get(e.h, "/mappings/lab")); got.Sources["paris-vc"].Networks["VM Network"] != "v2v-paris-sn" {
		t.Fatalf("saved %+v", got)
	}
}
