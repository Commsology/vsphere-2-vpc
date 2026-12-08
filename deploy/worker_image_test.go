package deploy

import (
	"go/ast"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const buildFile = "worker-image/build.yaml.tftpl"

// packagesOf is the entries of the "packages:" list of a cloud-config document.
func packagesOf(userData string) []string {
	var out []string
	in := false
	for _, l := range strings.Split(userData, "\n") {
		switch {
		case strings.TrimSpace(l) == "packages:":
			in = true
		case in && strings.HasPrefix(l, "  - "):
			out = append(out, strings.TrimSpace(strings.TrimPrefix(l, "  - ")))
		case in:
			return out
		}
	}
	return out
}

func readBuildFile(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(buildFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The build file installs exactly the union of what the worker installs at start: a package missing from it leaves a
// prebuilt worker without a tool, and an extra one is an image that is not what the worker asks for.
func TestBuildFileInstallsEveryWorkerPackage(t *testing.T) {
	have := map[string]bool{}
	for _, p := range packagesOf(readBuildFile(t)) {
		have[p] = true
	}
	if len(have) == 0 {
		t.Fatal("the build file has no packages list")
	}
	union := map[string]bool{}
	for name, u := range map[string]string{"linux": worker.UserData(), "windows": worker.WindowsUserData()} {
		want := packagesOf(u)
		if len(want) == 0 {
			t.Fatalf("the %s user data has no packages list", name)
		}
		for _, p := range want {
			union[p] = true
			if !have[p] {
				t.Errorf("the worker's %s user data installs %s; the build file does not", name, p)
			}
		}
	}
	for p := range have {
		if !union[p] {
			t.Errorf("the build file installs %s, which no worker user data installs", p)
		}
	}
}

func TestBuildFileChecksTheWorkersISO(t *testing.T) {
	lit, ok := constIn(t, "../internal/worker/userdata.go", "virtioWinSHA256").(*ast.BasicLit)
	if !ok {
		t.Fatal("virtioWinSHA256 is not a string literal")
	}
	sum, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatal(err)
	}
	f := readBuildFile(t)
	if !strings.Contains(f, sum+"  /usr/share/virtio-win/virtio-win.iso") {
		t.Errorf("the build file does not check the ISO against the worker's checksum %s", sum)
	}
	if !strings.Contains(f, "${virtio_win_url}") {
		t.Error("the build file takes no virtio_win_url")
	}
}

func TestBuildFilePowersOffOnlyWhenVerified(t *testing.T) {
	f := readBuildFile(t)
	if !strings.Contains(f, "test -f /var/lib/v2v-image-verified || exit 0") || !strings.Contains(f, "poweroff") {
		t.Error("the build file must power off only when the verified marker exists")
	}
	if strings.Contains(f, "vvr-image-verified") || !strings.Contains(f, "rm -f /var/lib/vvr-ready") {
		t.Error("the image marker is v2v-image-verified and the ready marker is the worker's own")
	}
}

// The build VSI powers off only when the tools of a bare metal move are there: qemu-nbd (nbd-client is absent from the
// image, issue 370), dmsetup, ssh and the nbd kernel module.
func TestBuildFileChecksTheBareMetalTools(t *testing.T) {
	var line string
	for _, l := range strings.Split(readBuildFile(t), "\n") {
		if strings.Contains(l, "touch /var/lib/v2v-image-verified") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("the build file has no verify line")
	}
	for _, want := range []string{"qemu-nbd", "dmsetup", "ssh ", "nbd.ko"} {
		if !strings.Contains(line, want) {
			t.Errorf("the verify line does not check %s", want)
		}
	}
	have := map[string]bool{}
	for _, p := range packagesOf(readBuildFile(t)) {
		have[p] = true
	}
	for _, p := range []string{"dmsetup", "openssh-client", "qemu-utils"} {
		if !have[p] {
			t.Errorf("the build file does not install %s", p)
		}
	}
}

// #299: Ubuntu 24.04's cryptsetup (2.7.0) cannot open a BitLocker volume whose protection is suspended. The build
// makes a newer one from the release on kernel.org, checked against a pinned SHA-256, with libcryptsetup inside the
// binary, over the packaged /usr/sbin/cryptsetup; the libguestfs appliance copies that file from the host. The package is
// held, so an update cannot put 2.7.0 back.
func TestBuildFileBuildsACryptsetupThatOpensAClearKey(t *testing.T) {
	f := readBuildFile(t)
	if !strings.Contains(f, "curl -fsSL --retry 5 -o /root/cryptsetup-build/cryptsetup.tar.xz '${cryptsetup_url}'") {
		t.Error("the build file does not download the cryptsetup release from cryptsetup_url")
	}
	release := regexp.MustCompile(`^https://cdn\.kernel\.org/pub/linux/utils/cryptsetup/v\d+\.\d+/cryptsetup-(\d+\.\d+\.\d+)\.tar\.xz$`)
	script, err := os.ReadFile("worker-image/build.sh")
	if err != nil {
		t.Fatal(err)
	}
	vars, err := os.ReadFile("terraform/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	def := regexp.MustCompile(`(?m)^DEFAULT_CRYPTSETUP_URL=(\S+)$`).FindSubmatch(script)
	tf := regexp.MustCompile(`(?s)variable "cryptsetup_url" \{.*?default\s*=\s*"([^"]+)"`).FindSubmatch(vars)
	if def == nil || tf == nil || string(def[1]) != string(tf[1]) {
		t.Fatalf("build.sh and the Terraform module must default to the same cryptsetup release: %q %q", def, tf)
	}
	m := release.FindStringSubmatch(string(def[1]))
	if m == nil {
		t.Fatalf("the default cryptsetup address %s is not a kernel.org release", def[1])
	}
	if !(worker.BitLockerState{Cryptsetup: m[1]}).OpensClearKey() {
		t.Errorf("the build file builds cryptsetup %s, older than %s", m[1], worker.ClearKeyCryptsetup)
	}
	if !strings.Contains(f, "cd cryptsetup-"+m[1]+";") {
		t.Errorf("the build file does not build the release the default address names (%s)", m[1])
	}
	if !regexp.MustCompile(`echo "[0-9a-f]{64}  cryptsetup\.tar\.xz" \| sha256sum -c`).MatchString(f) {
		t.Error("the cryptsetup download is not checked against a pinned SHA-256")
	}
	for _, want := range []string{"--disable-shared", "install -m 0755 cryptsetup /usr/sbin/cryptsetup", "apt-mark hold cryptsetup-bin", "apt-get purge -y --auto-remove"} {
		if !strings.Contains(f, want) {
			t.Errorf("the build file lacks %q", want)
		}
	}
	if strings.Contains(f, "dpkg-divert") {
		t.Error("a diverted file is copied into the libguestfs appliance from its packaged copy (supermin), so the build must not divert")
	}
	var verify string
	build := strings.Index(f, "install -m 0755 cryptsetup /usr/sbin/cryptsetup")
	for _, l := range strings.Split(f, "\n") {
		if strings.Contains(l, "touch /var/lib/v2v-image-verified") {
			verify = l
		}
	}
	if verify == "" || build < 0 || strings.Index(f, verify) < build {
		t.Fatal("the verify line must come after the cryptsetup build")
	}
	for _, want := range []string{
		`dpkg --compare-versions "$(cryptsetup --version | cut -d" " -f2)" ge ` + worker.ClearKeyCryptsetup,
		"cryptsetup open --test-passphrase --type bitlk -r " + clearKeyImage,
		"guestfish --keys-from-stdin --ro -a " + clearKeyImage,
	} {
		if !strings.Contains(verify, want) {
			t.Errorf("the verify line does not check %q:\n%s", want, verify)
		}
	}
	if !strings.Contains(f, "rm -rf /var/tmp/.guestfs-") || strings.Index(f, "rm -rf /var/tmp/.guestfs-") < strings.Index(f, verify) {
		t.Error("the libguestfs appliance cache the check made must be removed after the check, before the image is made")
	}
}

// The build file is YAML that cloud-init reads: every runcmd entry is one command line.
func TestBuildFileIsCloudConfig(t *testing.T) {
	var doc struct {
		Runcmd []string `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(readBuildFile(t)), &doc); err != nil {
		t.Fatalf("the build file is not YAML: %v", err)
	}
	if len(doc.Runcmd) == 0 {
		t.Fatal("the build file has no runcmd")
	}
	for _, c := range doc.Runcmd {
		if strings.Count(strings.TrimSpace(c), "\n") != 0 {
			t.Errorf("a runcmd entry spans lines: %q", c)
		}
	}
}

// clearKeyImage is the BitLocker test image with a clear key only, from the cryptsetup release's own tests.
const clearKeyImage = "/root/cryptsetup-build/bitlk-images/bitlk-aes-xts-128-clearkey-only.img"
