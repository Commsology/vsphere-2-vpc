// Copied from veeam-vpc-restore@14e0e58 web/fresh_test.go; changed: none.

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// sourceHash must give the same answer as scripts/stamp.mjs: SHA-256 over one line per source file, in
// path order, "<path>\0<SHA-256 of the file>\n". Tests are left out because they do not change the build.
func sourceHash(t *testing.T) string {
	t.Helper()
	files := []string{"index.html", "package.json", "package-lock.json", "vite.config.ts", "tsconfig.json"}
	err := filepath.WalkDir("src", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		p = filepath.ToSlash(p)
		if strings.HasPrefix(p, "src/test/") || strings.Contains(p, ".test.") {
			return nil
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(h, "%s\x00%s\n", f, hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestCommittedBuildMatchesTheSource(t *testing.T) {
	stamp, err := os.ReadFile("dist/source.sha256")
	if err != nil {
		t.Fatalf("web/dist has no source.sha256: run npm run build in web/ and commit web/dist (%v)", err)
	}
	if got, want := strings.TrimSpace(string(stamp)), sourceHash(t); got != want {
		t.Fatalf("web/dist is older than the source in web/ (built from %s, source is %s): run npm run build in web/ and commit web/dist", got, want)
	}
}

// distHash must give the same answer as scripts/stamp.mjs: SHA-256 over one line per built file, in path order,
// "<path>\0<SHA-256 of the file>\n", leaving out the two stamps.
func distHash(t *testing.T) string {
	t.Helper()
	var files []string
	err := filepath.WalkDir("dist", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		p = filepath.ToSlash(p)
		if p == "dist/source.sha256" || p == "dist/dist.sha256" {
			return nil
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(h, "%s\x00%s\n", f, hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// A hand-edited file in web/dist, or one added or removed, does not match what the build wrote.
func TestCommittedBuildFilesAreWhatTheBuildWrote(t *testing.T) {
	stamp, err := os.ReadFile("dist/dist.sha256")
	if err != nil {
		t.Fatalf("web/dist has no dist.sha256: run make web and commit web/dist (%v)", err)
	}
	if got, want := strings.TrimSpace(string(stamp)), distHash(t); got != want {
		t.Fatalf("the files in web/dist are not what the build wrote (stamp %s, files %s): run make web and commit web/dist, and do not edit web/dist by hand", got, want)
	}
}
