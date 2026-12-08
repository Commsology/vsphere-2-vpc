// Copied from veeam-vpc-restore@14e0e58 internal/worker/licence_test.go; changed: none.

package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func inspectorXML(distro, product string, major int) string {
	return `<?xml version="1.0"?><operatingsystems><operatingsystem><root>/dev/sda3</root><name>linux</name>` +
		`<arch>x86_64</arch><distro>` + distro + `</distro><product_name>` + product + `</product_name>` +
		`<major_version>` + string(rune('0'+major)) + `</major_version><minor_version>4</minor_version></operatingsystem></operatingsystems>`
}

func TestParseInspector(t *testing.T) {
	t.Parallel()
	g, err := ParseInspector(inspectorXML("rhel", "Red Hat Enterprise Linux 9.4 (Plow)", 9))
	if err != nil || g.Distro != "rhel" || g.Major != 9 || !strings.Contains(g.Product, "Red Hat") {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := ParseInspector("<operatingsystems></operatingsystems>"); err == nil {
		t.Fatal("no operating system must be an error")
	}
	if _, err := ParseInspector("not xml"); err == nil {
		t.Fatal("bad output must be an error")
	}
}

func TestLicenceFamily(t *testing.T) {
	t.Parallel()
	for distro, want := range map[string]string{"rhel": "rhel", "sles": "sles", "sled": "sles", "ubuntu": "other", "rocky": "other", "centos": "other", "opensuse-leap": "other"} {
		if got := (GuestOS{Distro: distro}).LicenceFamily(); got != want {
			t.Errorf("%s: %q, want %q", distro, got, want)
		}
	}
}

func TestInspectGuestReadsTheDisksReadOnly(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) {
		return inspectorXML("sles", "SUSE Linux Enterprise Server 15 SP5", 5), nil
	})
	g, err := s.InspectGuest(context.Background(), []string{"sdb", "sdc"})
	if err != nil || g.Distro != "sles" {
		t.Fatalf("%+v %v", g, err)
	}
	got := r.last()
	for _, want := range []string{"virt-inspector", "--format=raw", "DEVS='/dev/sdb /dev/sdc'", `-a "$d"`, "LIBGUESTFS_BACKEND=direct"} {
		if !strings.Contains(got, want) {
			t.Errorf("script lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"virt-customize", "virt-v2v", "mount ", "dd "} {
		if strings.Contains(got, bad) {
			t.Errorf("an inspection must write nothing; script has %q", bad)
		}
	}
}

func TestInspectGuestErrorsAreWrapped(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", errors.New("exit 1: no root device found") })
	if _, err := s.InspectGuest(context.Background(), []string{"sdb"}); err == nil || !strings.Contains(err.Error(), "distribution") {
		t.Fatalf("err = %v", err)
	}
}

func TestFixGuestPassesTheRegistrationToReset(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{ResetRegistration: "rhel"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "RESET_REGISTRATION='rhel'") {
		t.Errorf("script lacks the reset:\n%s", r.last())
	}
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "RESET_REGISTRATION=''") {
		t.Error("an empty reset must be passed as empty")
	}
}

// runGuestFix runs guest-fix.sh against a fake root, as the tests above do.
func runGuestFix(t *testing.T, root, reset string) {
	t.Helper()
	script, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root, "RESET_REGISTRATION="+reset)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileExists(root, rel string) bool {
	_, err := os.Stat(filepath.Join(root, rel))
	return err == nil
}

const classicRhsm = "[server]\nhostname = cap.adn.networklayer.com\nprefix = /rhsm\nport = 443\ninsecure = 0\n\n[rhsm]\nbaseurl = https://cap.adn.networklayer.com/pulp/content\nrepo_ca_cert = %(ca_cert_dir)skatello-server-ca.pem\nmanage_repos = 1\n"

func TestGuestFixLeavesARHELRegistrationToIBMsFirstBootScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/pki/consumer/cert.pem", "x")
	writeFile(t, root, "etc/pki/entitlement/1.pem", "x")
	writeFile(t, root, "etc/rhsm/rhsm.conf", classicRhsm)
	runGuestFix(t, root, "rhel")
	b, _ := os.ReadFile(filepath.Join(root, "etc/rhsm/rhsm.conf"))
	if string(b) != classicRhsm || !fileExists(root, "etc/pki/consumer/cert.pem") || !fileExists(root, "etc/pki/entitlement/1.pem") {
		t.Error("IBM's first-boot script replaces a Red Hat registration itself (B-76); the worker must not touch it")
	}
}

func TestGuestFixResetsASLESRegistrationOffline(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/zypp/credentials.d/SCCcredentials", "x")
	writeFile(t, root, "etc/SUSEConnect", "x")
	writeFile(t, root, "etc/zypp/services.d/SUSE_Linux_Enterprise_Server.service", "x")
	writeFile(t, root, "etc/zypp/zypp.conf", "keep")
	runGuestFix(t, root, "sles")
	for _, gone := range []string{"etc/zypp/credentials.d/SCCcredentials", "etc/SUSEConnect", "etc/zypp/services.d/SUSE_Linux_Enterprise_Server.service"} {
		if fileExists(root, gone) {
			t.Errorf("%s should have been removed", gone)
		}
	}
	if !fileExists(root, "etc/zypp/zypp.conf") {
		t.Error("zypp.conf is not part of the registration")
	}
}

func TestGuestFixKeepsTheRegistrationWhenNotAsked(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/pki/consumer/cert.pem", "x")
	writeFile(t, root, "etc/pki/entitlement/1.pem", "x")
	writeFile(t, root, "etc/rhsm/rhsm.conf", classicRhsm)
	writeFile(t, root, "etc/zypp/credentials.d/SCCcredentials", "x")
	writeFile(t, root, "etc/SUSEConnect", "x")
	runGuestFix(t, root, "")
	b, _ := os.ReadFile(filepath.Join(root, "etc/rhsm/rhsm.conf"))
	if string(b) != classicRhsm || !fileExists(root, "etc/pki/consumer/cert.pem") || !fileExists(root, "etc/pki/entitlement/1.pem") ||
		!fileExists(root, "etc/zypp/credentials.d/SCCcredentials") || !fileExists(root, "etc/SUSEConnect") {
		t.Error("with no reset the registration must not change")
	}
}
