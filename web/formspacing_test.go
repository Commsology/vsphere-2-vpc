package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The forms of Create a mapping and Start a batch lay their parts out with Carbon spacing tokens: a gap between
// fields, room above each section heading, and room under the last button so it is not cut off.
func TestFormPagesSpaceTheirPartsWithCarbonTokens(t *testing.T) {
	b, err := os.ReadFile("src/styles/index.scss")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	block := regexp.MustCompile(`(?s)\.v2v-form-stack\s*\{(.*?)\n\}`).FindStringSubmatch(css)
	if block == nil {
		t.Fatal(".v2v-form-stack has no style block")
	}
	for _, want := range []string{"gap: $spacing-06", "margin-block-start: $spacing-08", "padding-block-end: $spacing-09"} {
		if !strings.Contains(block[1], want) {
			t.Errorf(".v2v-form-stack lacks %q", want)
		}
	}
	if regexp.MustCompile(`\d+px`).MatchString(block[1]) {
		t.Error(".v2v-form-stack uses pixels, not Carbon spacing tokens")
	}
	for _, f := range []string{"src/pages/MappingForm.tsx", "src/pages/BatchNew.tsx"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "v2v-form-stack") {
			t.Errorf("%s does not use v2v-form-stack", f)
		}
	}
}
