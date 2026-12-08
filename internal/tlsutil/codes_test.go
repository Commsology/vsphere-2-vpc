// Copied from veeam-vpc-restore@14e0e58 internal/tlsutil/codes_test.go; changed: import path.

package tlsutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestCertificateSettingsCarryTheirCodes(t *testing.T) {
	dir := t.TempDir()
	_, _, err := LoadOrCreate(dir, "c.pem", "")
	if help.CodeOf(err) != "tls-cert-without-key" {
		t.Errorf("code = %q", help.CodeOf(err))
	}
	_, _, err = LoadOrCreate(dir, "", "k.pem")
	if help.CodeOf(err) != "tls-key-without-cert" {
		t.Errorf("code = %q", help.CodeOf(err))
	}
	_, _, err = LoadOrCreate(dir, filepath.Join(dir, "none.pem"), filepath.Join(dir, "none.key"))
	if help.CodeOf(err) != "tls-keypair-unloadable" {
		t.Errorf("code = %q (%v)", help.CodeOf(err), err)
	}
}

func TestClientSettingsCarryTheirCodes(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.pem")
	if err := os.WriteFile(empty, []byte("no certificate here"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, ca, fp, code string
	}{
		{"both", "x", "y", "cli-tls-both-settings"},
		{"unreadable CA file", filepath.Join(dir, "none.pem"), "", "cli-ca-file-unreadable"},
		{"empty CA file", empty, "", "cli-ca-file-empty"},
		{"bad fingerprint", "", "zz", "cli-fingerprint-invalid"},
	}
	for _, c := range cases {
		_, err := ClientConfig(c.ca, c.fp)
		if help.CodeOf(err) != c.code {
			t.Errorf("%s: code = %q (%v)", c.name, help.CodeOf(err), err)
		}
	}
}

func TestPinnedFingerprintRefusalsCarryTheirCodes(t *testing.T) {
	cfg, err := ClientConfig("", Fingerprint([]byte("pinned")))
	if err != nil {
		t.Fatal(err)
	}
	if c := help.CodeOf(cfg.VerifyPeerCertificate(nil, nil)); c != "tls-no-certificate" {
		t.Errorf("code = %q", c)
	}
	if c := help.CodeOf(cfg.VerifyPeerCertificate([][]byte{[]byte("other")}, nil)); c != "tls-fingerprint-mismatch" {
		t.Errorf("code = %q", c)
	}
}
