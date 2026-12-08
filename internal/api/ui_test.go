// Copied from veeam-vpc-restore@14e0e58 internal/api/ui_test.go; changed: the helper's test environment is replaced by this repo's (newEnv); the tests are named for what v2vd serves, and the page is shown to need no sign-in and to leave the API paths alone.

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// pageEnv is a test environment whose server also serves a small built page.
func pageEnv(t *testing.T) http.Handler {
	t.Helper()
	e := newEnv(t, 1)
	d := e.deps
	d.UI = fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>v2v</title>")},
		"assets/app.js":    {Data: []byte("console.log(1)")},
		"assets/style.css": {Data: []byte("a{}")},
	}
	return New(d)
}

// pageDo makes a call at a path as written, with no API prefix and no sign-in.
func pageDo(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestPageServedOutsideTheAPI(t *testing.T) {
	h := pageEnv(t)
	rec := pageDo(h, "GET", "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>v2v</title>") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type %q", ct)
	}
	css := pageDo(h, "GET", "/assets/style.css")
	if css.Code != http.StatusOK || css.Body.String() != "a{}" || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("%d %q %q", css.Code, css.Body, css.Header().Get("Content-Type"))
	}
}

func TestUnknownPathServesIndexForReload(t *testing.T) {
	h := pageEnv(t)
	for _, p := range []string{"/moves/abc", "/moves/2026-11-26.a1b2", "/help/plan-no-subnet", "/settings"} {
		rec := pageDo(h, "GET", p)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>v2v</title>") {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := pageDo(h, "POST", "/moves/abc"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("a POST to a page link is %d, want 405", rec.Code)
	}
}

func TestMissingAssetIs404(t *testing.T) {
	rec := pageDo(pageEnv(t), "GET", "/assets/missing.js")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPageHasTheContentSecurityPolicy(t *testing.T) {
	rec := pageDo(pageEnv(t), "GET", "/")
	h := rec.Header()
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers %v", h)
	}
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy %q lacks %q", csp, want)
		}
	}
}

func TestAPIPathsNeverServeThePage(t *testing.T) {
	h := pageEnv(t)
	rec := call(h, "GET", "/nope", "", "Bearer tok")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if e := decodeError(t, rec); e.Code != "no-such-call" {
		t.Fatalf("code %q", e.Code)
	}
	if rec := pageDo(h, "GET", Prefix); strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("%s answered with the page", Prefix)
	}
}

func TestPageNeedsNoSignIn(t *testing.T) {
	h := pageEnv(t)
	if rec := pageDo(h, "GET", "/"); rec.Code != http.StatusOK {
		t.Fatalf("the page without a sign-in: %d", rec.Code)
	}
	if rec := pageDo(h, "GET", Prefix+"/moves"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the API without a sign-in: %d, want 401", rec.Code)
	}
}

func TestBuiltFilesAreCachedForeverAndThePageIsNot(t *testing.T) {
	h := pageEnv(t)
	if cc := pageDo(h, "GET", "/assets/app.js").Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("an asset's Cache-Control is %q", cc)
	}
	if cc := pageDo(h, "GET", "/").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("the page's Cache-Control is %q", cc)
	}
	if cc := pageDo(h, "GET", "/moves/abc").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("a reloaded page link's Cache-Control is %q", cc)
	}
}
