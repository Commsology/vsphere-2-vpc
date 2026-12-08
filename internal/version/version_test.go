// Copied from veeam-vpc-restore@14e0e58 internal/version/version_test.go; changed: none.

package version

import "testing"

func TestAPlainGoBuildIsDev(t *testing.T) {
	if Version != "dev" {
		t.Fatalf("Version = %q, want dev unless the build sets it", Version)
	}
}
