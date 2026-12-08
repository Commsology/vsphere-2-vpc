// Copied from veeam-vpc-restore@14e0e58 web/darktheme_test.go; changed: none.

package web

import (
	"os"
	"regexp"
	"testing"
)

// The web page follows the computer's setting: Carbon's white theme by default, and its g100 theme when the
// computer is set to dark.
func TestWebPageUsesCarbonsDarkThemeWhenTheComputerIsDark(t *testing.T) {
	b, err := os.ReadFile("src/styles/index.scss")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`@media\s*\(prefers-color-scheme:\s*dark\)\s*\{[^}]*themes\.\$g100`).Match(b) {
		t.Fatal("index.scss has no dark media query that applies the g100 theme")
	}
	if !regexp.MustCompile(`:root\s*\{[^}]*themes\.\$white`).Match(b) {
		t.Fatal("index.scss does not set the white theme by default")
	}
}

// The built stylesheet must carry the dark rules, so a stale web/dist cannot pass.
func TestBuiltStylesheetCarriesTheDarkTheme(t *testing.T) {
	m, _ := os.ReadDir("dist/assets")
	for _, e := range m {
		if regexp.MustCompile(`^index-.*\.css$`).MatchString(e.Name()) {
			b, _ := os.ReadFile("dist/assets/" + e.Name())
			if !regexp.MustCompile(`prefers-color-scheme:\s*dark`).Match(b) {
				t.Fatal("the built stylesheet has no dark media query")
			}
			return
		}
	}
	t.Fatal("no built stylesheet in dist/assets")
}
