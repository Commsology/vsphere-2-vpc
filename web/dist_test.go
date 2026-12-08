// Copied from veeam-vpc-restore@14e0e58 web/dist_test.go; changed: the page title is vSphere to VPC.

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestBuiltPageIsEmbedded(t *testing.T) {
	b, err := fs.ReadFile(Dist(), "index.html")
	if err != nil {
		t.Fatalf("web/dist/index.html is not embedded: %v (run npm run build in web/)", err)
	}
	if !strings.Contains(string(b), "<title>vSphere to VPC</title>") {
		t.Fatalf("index.html is not the page: %s", b)
	}
}

var external = regexp.MustCompile(`(?i)(https?:)?//[a-z0-9.-]+\.[a-z]{2,}`)

// The page must work with no internet access: no font, style, script or image is fetched from elsewhere.
func TestBuiltPageLoadsNothingFromTheInternet(t *testing.T) {
	err := fs.WalkDir(Dist(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !(strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".html")) {
			return err
		}
		b, err := fs.ReadFile(Dist(), p)
		if err != nil {
			return err
		}
		if m := external.FindString(string(b)); m != "" {
			t.Errorf("%s refers to %q", p, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
