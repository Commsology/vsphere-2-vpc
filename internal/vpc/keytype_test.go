// Copied from veeam-vpc-restore@14e0e58 internal/vpc/keytype_test.go; changed: none.

package vpc

import "testing"

func TestKeyTypeIsTakenFromThePublicKey(t *testing.T) {
	for pub, want := range map[string]string{
		"ssh-rsa AAAAB3NzaC1yc2E user": "rsa",
		"ssh-ed25519 AAAAC3Nza user":   "ed25519",
	} {
		if got := keyTypeOf(pub); got != want {
			t.Errorf("%q: got %s want %s", pub, got, want)
		}
	}
}
