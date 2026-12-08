package api

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

const docsPath = "/api/docs"

// scriptTag matches a script element; one with no src holds inline code.
var scriptTag = regexp.MustCompile(`(?is)<script([^>]*)>`)

// anyURL matches an address that leaves the program.
var anyURL = regexp.MustCompile(`(?i)(src|href)\s*=\s*["']?(https?:)?//`)

func TestInteractiveDocsPageIsServedWithNoSignIn(t *testing.T) {
	h := pageEnv(t)
	for _, p := range []string{docsPath, docsPath + "/"} {
		rec := pageDo(h, "GET", p)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
		body := rec.Body.String()
		if !strings.Contains(body, `id="swagger-ui"`) || strings.Contains(body, "<title>v2v</title>") {
			t.Fatalf("%s is not the reference page: %s", p, body)
		}
	}
}

func TestInteractiveDocsPageIsServedWhenThereIsNoWebInterface(t *testing.T) {
	rec := pageDo(newEnv(t, 0).h, "GET", docsPath)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="swagger-ui"`) {
		t.Fatalf("%d", rec.Code)
	}
}

// The page and every file it names come from the program: no inline script, nothing from another address.
func TestInteractiveDocsLoadsOnlyFromTheProgram(t *testing.T) {
	h := pageEnv(t)
	page := pageDo(h, "GET", docsPath).Body.String()
	if anyURL.MatchString(page) {
		t.Fatalf("the page names an outside address: %s", page)
	}
	srcs := regexp.MustCompile(`(?i)(?:src|href)="([^"]+)"`).FindAllStringSubmatch(page, -1)
	scripts := 0
	for _, m := range scriptTag.FindAllStringSubmatch(page, -1) {
		scripts++
		if !strings.Contains(strings.ToLower(m[1]), "src=") {
			t.Fatalf("an inline script: %s", m[0])
		}
	}
	if scripts < 2 || len(srcs) < 3 {
		t.Fatalf("expected the bundle, the starter and the style: %v", srcs)
	}
	for _, m := range srcs {
		if !strings.HasPrefix(m[1], docsPath+"/") {
			continue
		}
		rec := pageDo(h, "GET", m[1])
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", m[1], rec.Code, rec.Body.Len())
		}
		if strings.HasSuffix(m[1], ".js") && !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
			t.Errorf("%s: content type %q", m[1], rec.Header().Get("Content-Type"))
		}
	}
	if len(srcs) != len(regexp.MustCompile(`(?i)(?:src|href)="`+docsPath+`/`).FindAllString(page, -1)) {
		t.Errorf("the page names a file outside %s/: %v", docsPath, srcs)
	}
}

func TestInteractiveDocsStarterReadsTheServedSpecAndSendsTheCSRFToken(t *testing.T) {
	h := pageEnv(t)
	js := pageDo(h, "GET", docsPath+"/init.js").Body.String()
	for _, want := range []string{Prefix + "/openapi.yaml", Prefix + "/session", "X-CSRF-Token", "same-origin"} {
		if !strings.Contains(js, want) {
			t.Errorf("init.js lacks %q", want)
		}
	}
	if strings.Contains(js, "http://") || strings.Contains(js, "https://") || strings.Contains(js, "petstore") {
		t.Errorf("init.js names an outside address")
	}
	if rec := pageDo(h, "GET", Prefix+"/openapi.yaml"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the description the page reads still needs a login: %d", rec.Code)
	}
	var served bool
	for _, rt := range (&Server{}).routes() {
		served = served || Prefix+rt.path == Prefix+"/openapi.yaml"
	}
	if !served {
		t.Fatal("openapi.yaml is not a route")
	}
}

func TestInteractiveDocsKeepTheContentSecurityPolicyAsItWas(t *testing.T) {
	h := pageEnv(t)
	for _, p := range []string{docsPath, docsPath + "/init.js", docsPath + "/swagger-ui-bundle.js", docsPath + "/swagger-ui.css"} {
		rec := pageDo(h, "GET", p)
		hd := rec.Header()
		if hd.Get("Content-Security-Policy") != contentSecurityPolicy || hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", p, hd)
		}
	}
	for _, bad := range []string{"script-src", "unsafe-eval", "https:", "http:"} {
		if strings.Contains(contentSecurityPolicy, bad) {
			t.Errorf("the policy holds %q", bad)
		}
	}
	if !strings.Contains(contentSecurityPolicy, "default-src 'self'") {
		t.Error("scripts must come from the program only")
	}
}

func TestInteractiveDocsBundleIsApacheLicensed(t *testing.T) {
	h := pageEnv(t)
	rec := pageDo(h, "GET", docsPath+"/LICENSE")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Apache License") {
		t.Fatalf("%d", rec.Code)
	}
	if rec := pageDo(h, "GET", docsPath+"/NOTICE"); rec.Code != http.StatusOK {
		t.Fatalf("notice %d", rec.Code)
	}
}

func TestInteractiveDocsRefuseOtherMethodsAndUnknownFiles(t *testing.T) {
	h := pageEnv(t)
	if rec := pageDo(h, "POST", docsPath); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST %d", rec.Code)
	}
	rec := pageDo(h, "GET", docsPath+"/nope.js")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<title>v2v</title>") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := pageDo(h, "GET", docsPath+"/../index.html"); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "swagger") {
		t.Fatalf("path escape")
	}
}
