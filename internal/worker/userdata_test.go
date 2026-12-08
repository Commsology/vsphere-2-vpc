// Copied from veeam-vpc-restore@14e0e58 internal/worker/userdata_test.go; changed: none.

package worker

import (
	"crypto/rsa"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestUserDataInstallsToolsAndSignalsReady(t *testing.T) {
	u := UserData()
	if !strings.HasPrefix(u, "#cloud-config\n") {
		t.Fatal("not cloud-config")
	}
	for _, want := range []string{"virt-v2v", "libguestfs-tools", "open-iscsi", "qemu-utils", "nbdkit", "linux-image-generic",
		"sysstat", "replacement_timeout = 3600", "noop_out_interval = 0", "noop_out_timeout = 0", "/var/lib/vvr-ready"} {
		if !strings.Contains(u, want) {
			t.Errorf("user data lacks %q", want)
		}
	}
	// the ready marker must not be written when the tools are missing
	if !strings.Contains(u, "command -v virt-v2v") {
		t.Error("ready marker must depend on virt-v2v being installed")
	}
}

func TestNewRSAKeyPairIs4096BitsForWindows(t *testing.T) {
	kp, err := NewRSAKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(kp.AuthorizedKey))
	if err != nil || pub.Type() != "ssh-rsa" {
		t.Fatalf("type %v err %v", pub, err)
	}
	if cp, ok := pub.(ssh.CryptoPublicKey); !ok || cp.CryptoPublicKey().(*rsa.PublicKey).N.BitLen() != 4096 {
		t.Fatal("the key must be RSA 4096")
	}
	if kp.Signer == nil {
		t.Fatal("no signer")
	}
}

func TestNewKeyPairMakesUsablePublicKey(t *testing.T) {
	kp, err := NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(kp.AuthorizedKey))
	if err != nil {
		t.Fatalf("authorized key not parseable: %v", err)
	}
	if pub.Type() != "ssh-ed25519" {
		t.Fatalf("type %s", pub.Type())
	}
	if kp.Signer == nil {
		t.Fatal("no signer")
	}
}

// A worker made from the prebuilt image (the Terraform module's) has every package and the ISO already. Its user
// data must not reach for a package source, because a subnet with no internet has none (issue 90).
func TestPrebuiltUserDataHasNoPackageOrDownloadStep(t *testing.T) {
	for name, u := range map[string]string{"linux": PrebuiltUserData(false), "windows": PrebuiltUserData(true)} {
		if !strings.HasPrefix(u, "#cloud-config\n") {
			t.Errorf("%s: not cloud-config", name)
		}
		for _, banned := range []string{"package_update", "package_upgrade", "packages:", "apt", "curl", "http://", "https://", "virtio-win.iso -", "-o /usr/share"} {
			if strings.Contains(u, banned) {
				t.Errorf("%s: prebuilt user data contains %q", name, banned)
			}
		}
		for _, want := range []string{"replacement_timeout = 3600", "noop_out_interval = 0", "noop_out_timeout = 0", "iscsid", "/var/lib/vvr-ready", "command -v virt-v2v"} {
			if !strings.Contains(u, want) {
				t.Errorf("%s: user data lacks %q", name, want)
			}
		}
	}
	if !strings.Contains(PrebuiltUserData(true), virtioWinSHA256) {
		t.Error("a Windows worker must still check the ISO in the image against its checksum before it is ready")
	}
}

func TestStockUserDataKeepsItsPackageStep(t *testing.T) {
	for _, u := range []string{UserData(), WindowsUserData()} {
		if !strings.Contains(u, "package_update: true") || !strings.Contains(u, "packages:") {
			t.Error("a stock image still needs the package step")
		}
	}
}

func TestKeyPairRoundTripsThroughItsPrivateBytes(t *testing.T) {
	for name, make := range map[string]func() (KeyPair, error){"ed25519": NewKeyPair, "rsa": NewRSAKeyPair} {
		kp, err := make()
		if err != nil {
			t.Fatal(err)
		}
		if len(kp.Private) == 0 {
			t.Fatalf("%s: no private bytes to keep", name)
		}
		back, err := ParseKeyPair(kp.Private)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if back.AuthorizedKey != kp.AuthorizedKey {
			t.Errorf("%s: public half changed", name)
		}
	}
	if _, err := ParseKeyPair([]byte("not a key")); err == nil {
		t.Error("garbage parsed")
	}
}

// An OVA move downloads with curl and writes disks with qemu-img (from qemu-utils), on every worker made from the stock
// image. The image build file installs every package of this list, which deploy's test holds it to.
func TestEveryStockUserDataInstallsCurlAndQemuUtilsForOVAMoves(t *testing.T) {
	for name, u := range map[string]string{"linux": UserData(), "windows": WindowsUserData()} {
		for _, want := range []string{"  - curl\n", "  - qemu-utils\n"} {
			if strings.Count(u, want) != 1 {
				t.Errorf("%s user data must list %q once", name, strings.TrimSpace(want))
			}
		}
	}
}

// A bare metal move attaches the server's drives with qemu-nbd, joins the first MiB with dmsetup and reaches the
// server over ssh (plan 2026-11-30-bare-metal-target, Task 17), so a worker is ready only when all three and the nbd
// kernel module are there, on the stock user data and on the prebuilt image's alike.
func TestWorkerReadyOnlyWithTheBareMetalTools(t *testing.T) {
	for name, u := range map[string]string{"stock": UserData(), "windows": WindowsUserData(), "prebuilt": PrebuiltUserData(false), "prebuilt windows": PrebuiltUserData(true)} {
		for _, want := range []string{"command -v virt-v2v qemu-nbd dmsetup ssh", "modprobe nbd"} {
			if !strings.Contains(u, want) {
				t.Errorf("the %s user data does not check %q before the ready marker", name, want)
			}
		}
		if strings.Index(u, "modprobe nbd") > strings.Index(u, "touch /var/lib/vvr-ready") {
			t.Errorf("the %s user data loads the nbd module after the ready marker", name)
		}
	}
	for _, p := range []string{"dmsetup", "openssh-client"} {
		if !strings.Contains(UserData(), "  - "+p+"\n") {
			t.Errorf("the stock user data does not install %s", p)
		}
	}
}
