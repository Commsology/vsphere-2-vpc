// Copied from veeam-vpc-restore@14e0e58 internal/worker/userdata.go; changed: KeyPair keeps its private half as PEM and ParseKeyPair rebuilds it, so a resumed move can reopen its session.

package worker

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/pem"
	"fmt"

	"golang.org/x/crypto/ssh"
)

const (
	// virtioWinISO is where virt-v2v looks for the Windows drivers. Ubuntu's virt-v2v does not provide it (P-03c).
	virtioWinISO    = "/usr/share/virtio-win/virtio-win.iso"
	virtioWinURL    = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"
	virtioWinSHA256 = "303f7ae40dad495d6ae474fdc571df58958a4dbc5c37a522d80f9a203867949d" // the stable ISO of P-04
	readyMarker     = "/var/lib/vvr-ready"
	pinMountsPath   = "/usr/local/sbin/v2v-pin-mounts" // where the user data writes scripts/pin-mounts.sh
)

// UserData is the cloud-init user data of the worker for a Linux restore. It installs the conversion tools
// from the distribution's repositories, sets the iSCSI timeouts that kept reads alive while VBR was busy
// (P-03b), and writes /var/lib/vvr-ready only when virt-v2v is installed, the worker's own file systems are pinned
// and the libguestfs appliance is built (readyStep). The prebuilt worker image (#20) replaces it.
func UserData() string { return userData(false) }

// WindowsUserData is UserData plus what a Windows restore needs on the worker: rhsrvany, the registry and
// NTFS tools, and the virtio-win ISO. The worker is ready only when the ISO matches its recorded checksum.
func WindowsUserData() string { return userData(true) }

// PrebuiltUserData is the user data for a worker made from the Terraform module's image, which already holds
// every package and the virtio-win ISO. It has no package step and no download, so it works in a subnet with no
// internet. It still sets the iSCSI timeouts and starts iscsid on every start, and has the same ready step as the
// stock user data (readyStep).
func PrebuiltUserData(windows bool) string {
	return "#cloud-config\n" + writePinMounts() + "runcmd:\n" + iscsiAndDirs + readyStep(windows)
}

// readyStep writes the ready marker only when virt-v2v, qemu-nbd, dmsetup and ssh are installed, the nbd module loads (and, for Windows, the virtio-win ISO matches its
// checksum), the worker's own file systems are pinned to the boot volume's PCI path, and the libguestfs appliance is
// built (issue 83). Building it here, while /boot is the worker's own, means the conversion reuses it and does not
// read /boot after the copy has started; a worker that cannot build it fails before the source is touched.
func readyStep(windows bool) string {
	// qemu-nbd, dmsetup, ssh and the nbd module are what a bare metal move needs (plan 2026-11-30-bare-metal-target, Task 17)
	checks := "command -v virt-v2v qemu-nbd dmsetup ssh >/dev/null && modprobe nbd"
	if windows {
		checks += " && echo \"" + virtioWinSHA256 + "  " + virtioWinISO + "\" | sha256sum -c --status"
	}
	return "  - sh -c '" + checks + " && sh " + pinMountsPath +
		" && LIBGUESTFS_BACKEND=direct libguestfs-test-tool >/var/log/v2v-appliance.log 2>&1 && touch " + readyMarker + "'\n"
}

// writePinMounts is the write_files entry that puts scripts/pin-mounts.sh on the worker.
func writePinMounts() string {
	script, err := scripts.ReadFile("scripts/pin-mounts.sh")
	if err != nil {
		panic(err) // embedded at build time
	}
	return "write_files:\n  - path: " + pinMountsPath + "\n    permissions: '0755'\n    encoding: b64\n    content: " +
		base64.StdEncoding.EncodeToString(script) + "\n"
}

const iscsiAndDirs = `  - sed -i 's/^node.session.timeo.replacement_timeout.*/node.session.timeo.replacement_timeout = 3600/; s/^node.conn\[0\].timeo.noop_out_interval.*/node.conn[0].timeo.noop_out_interval = 0/; s/^node.conn\[0\].timeo.noop_out_timeout.*/node.conn[0].timeo.noop_out_timeout = 0/' /etc/iscsi/iscsid.conf
  - systemctl enable --now iscsid
  - systemctl restart iscsid
  - mkdir -p /scratch /out
  - chmod 666 /dev/kvm || true
`

func userData(windows bool) string {
	// qemu-utils writes an OVA's disks and curl downloads the OVA (plan 2026-11-27-ova-source), and cifs-utils (with krb5-user and keyutils for a Kerberos mount) mounts a Hyper-V host's SMB
	// share (plan 2026-11-27-hyperv-source), so every worker has all three; python3 reads the JSON that qemu-img info prints in those fetch scripts
	packages := "  - virt-v2v\n  - libguestfs-tools\n  - qemu-utils\n  - curl\n  - cifs-utils\n  - krb5-user\n  - keyutils\n  - python3\n  - open-iscsi\n  - nbdkit\n  - sysstat\n  - linux-image-generic\n  - dmsetup\n  - openssh-client\n  - e2fsprogs\n"
	download := ""
	if windows {
		packages += "  - rhsrvany\n  - libhivex-bin\n  - libwin-hivex-perl\n  - ntfs-3g\n  - gdisk\n"
		download = "  - mkdir -p /usr/share/virtio-win\n" +
			"  - curl -fsSL --retry 5 -o " + virtioWinISO + " " + virtioWinURL + "\n"
	}
	return `#cloud-config
package_update: true
packages:
` + packages + writePinMounts() + `runcmd:
` + iscsiAndDirs + download + readyStep(windows)
}

// KeyPair is the SSH key made for one move. Private is the private half in OpenSSH PEM form, which the control
// side keeps in the move's folder so a resumed move can open a new session on the worker.
type KeyPair struct {
	Signer        ssh.Signer
	AuthorizedKey string // the public half, for VPC to inject
	Private       []byte
}

func newKeyPair(priv crypto.PrivateKey) (KeyPair, error) {
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return KeyPair{}, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return KeyPair{}, err
	}
	return KeyPair{Signer: signer, AuthorizedKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey())), Private: pem.EncodeToMemory(block)}, nil
}

// ParseKeyPair rebuilds a key pair from the private bytes SaveKey kept.
func ParseKeyPair(private []byte) (KeyPair, error) {
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		return KeyPair{}, fmt.Errorf("the saved worker key could not be read: %w", err)
	}
	return KeyPair{Signer: signer, AuthorizedKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey())), Private: private}, nil
}

// NewRSAKeyPair makes an RSA 4096 key for one Windows restore. VPC accepts only RSA keys on Windows images.
func NewRSAKeyPair() (KeyPair, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return KeyPair{}, err
	}
	return newKeyPair(priv)
}

// NewKeyPair makes an ed25519 key for one restore.
func NewKeyPair() (KeyPair, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, err
	}
	return newKeyPair(priv)
}
