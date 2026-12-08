package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goldenOf is everything a plan file's checks say, as text: the plan as written back, each refusal and each warning
// with its code.
func goldenOf(t *testing.T, path string) string {
	t.Helper()
	p, err := Load(path)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	out, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.Write(out)
	for _, e := range p.Check("10.0.0.0/24") {
		fmt.Fprintf(&b, "refusal: %v\n", e)
	}
	for _, w := range p.Warnings() {
		fmt.Fprintf(&b, "warning %s: %s\n", w.Code, w.Message)
	}
	return b.String()
}

// A plan with no target.kind is a virtual server plan and behaves as before bare metal existed (acceptance 1). The
// golden files were made from main before the bare metal fields were added.
func TestEveryExistingPlanBehavesAsBeforeBareMetal(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.yaml")
	if len(files) == 0 {
		t.Fatal("no plans in testdata")
	}
	for _, f := range files {
		want, err := os.ReadFile(filepath.Join("testdata/golden", strings.TrimSuffix(filepath.Base(f), ".yaml")+".golden"))
		if err != nil {
			t.Fatal(err)
		}
		if got := goldenOf(t, f); got != string(want) {
			t.Errorf("%s changed:\n--- want\n%s\n--- got\n%s", f, want, got)
		}
	}
}
