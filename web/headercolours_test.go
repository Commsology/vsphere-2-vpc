// Copied from veeam-vpc-restore@14e0e58 web/headercolours_test.go; changed: the CSS classes use the prefix v2v-.

package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Carbon header on the web page is white. Text drawn with $text-on-color is white too, so it cannot be seen.
func TestHeaderTextIsNotWhiteOnTheWhiteHeader(t *testing.T) {
	b, err := os.ReadFile("src/styles/index.scss")
	if err != nil {
		t.Fatal(err)
	}
	for _, cls := range []string{"v2v-version", "v2v-user"} {
		m := regexp.MustCompile(`\.` + cls + `\s*\{([^}]*)\}`).FindSubmatch(b)
		if m == nil {
			t.Fatalf(".%s has no style block", cls)
		}
		if strings.Contains(string(m[1]), "$text-on-color") {
			t.Errorf(".%s is drawn with $text-on-color, white on the white header", cls)
		}
	}
}
