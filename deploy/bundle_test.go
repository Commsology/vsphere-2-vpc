package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// elfHeader is the first 20 bytes of a Linux x86-64 executable: magic, 64-bit, little-endian, machine 0x3e.
func elfHeader(machine byte) []byte {
	h := make([]byte, 20)
	copy(h, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	h[18] = machine
	return append(h, []byte("body")...)
}

// bundleTree is a temporary copy of the files the bundle holds, with fake programs in bin/.
func bundleTree(t *testing.T, v2vd, v2v []byte) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"install.sh", "check-tagging.sh", "v2vd.service", "worker-image/build.sh", "worker-image/build.yaml.tftpl"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "deploy", f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "v2vd-linux-amd64"), v2vd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "v2v-linux-amd64"), v2v, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func runBundle(t *testing.T, root string, env ...string) (string, string, error) {
	t.Helper()
	out := filepath.Join(root, "out", "v2v-bundle-test.tar.gz")
	cmd := exec.Command("bash", "../tools/bundle.sh", out)
	cmd.Env = append(os.Environ(), append([]string{"ROOT=" + root}, env...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	return out, stderr.String(), err
}

func readArchive(t *testing.T, path string) map[string][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = b
	}
}

func TestBundleHoldsEverythingWithChecksums(t *testing.T) {
	root := bundleTree(t, elfHeader(0x3e), elfHeader(0x3e))
	out, stderr, err := runBundle(t, root)
	if err != nil {
		t.Fatalf("bundle.sh failed: %v\n%s", err, stderr)
	}
	files := readArchive(t, out)
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	want := []string{"SHA256SUMS", "check-tagging.sh", "install.sh", "v2v", "v2vd", "v2vd.service", "worker-image/build.sh", "worker-image/build.yaml.tftpl"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("the archive holds %v, want %v", names, want)
	}
	listed := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(files["SHA256SUMS"])), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			t.Fatalf("bad SHA256SUMS line %q", l)
		}
		listed[strings.TrimPrefix(f[1], "*")] = f[0]
	}
	for n, b := range files {
		if n == "SHA256SUMS" {
			continue
		}
		sum := sha256.Sum256(b)
		if listed[n] != hex.EncodeToString(sum[:]) {
			t.Errorf("SHA256SUMS has %q for %s, want %x", listed[n], n, sum)
		}
	}
	if len(listed) != len(want)-1 {
		t.Errorf("SHA256SUMS lists %d files, want %d", len(listed), len(want)-1)
	}
}

func TestBundleRefusesMacBinary(t *testing.T) {
	mach := append([]byte{0xcf, 0xfa, 0xed, 0xfe}, make([]byte, 20)...)
	arm := elfHeader(0xb7)
	for name, tc := range map[string][2][]byte{
		"v2vd is a Mac program": {mach, elfHeader(0x3e)},
		"v2v is a Mac program":  {elfHeader(0x3e), mach},
		"v2vd is an arm64 ELF":  {arm, elfHeader(0x3e)},
		"v2v is a short, empty": {elfHeader(0x3e), nil},
	} {
		t.Run(name, func(t *testing.T) {
			root := bundleTree(t, tc[0], tc[1])
			out, stderr, err := runBundle(t, root)
			if err == nil {
				t.Fatal("bundle.sh accepted it")
			}
			if !strings.Contains(stderr, "not a Linux x86-64 program") {
				t.Errorf("the refusal does not say why: %s", stderr)
			}
			if _, statErr := os.Stat(out); statErr == nil {
				t.Error("an archive was written")
			}
		})
	}
}

func TestBundleNeverHoldsAnEnvFile(t *testing.T) {
	root := bundleTree(t, elfHeader(0x3e), elfHeader(0x3e))
	for _, p := range []string{"deploy/prod.env", "deploy/worker-image/x.env", "bin/v2vd.env", "secrets.env"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte("IC_API_KEY=secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, stderr, err := runBundle(t, root)
	if err != nil {
		t.Fatalf("bundle.sh failed: %v\n%s", err, stderr)
	}
	for n, b := range readArchive(t, out) {
		if strings.HasSuffix(n, ".env") || bytes.Contains(b, []byte("IC_API_KEY=secret")) {
			t.Errorf("the archive holds %s", n)
		}
	}
	// A program given with an env file name is refused rather than archived.
	_, stderr, err = runBundle(t, root, "V2VD="+filepath.Join(root, "bin", "v2vd.env"))
	if err == nil || !strings.Contains(stderr, "env file") {
		t.Errorf("an input named *.env was not refused: %v %s", err, stderr)
	}
}

func TestGuideNamesEveryPrivateAddress(t *testing.T) {
	b, err := os.ReadFile("../docs/guide/install-without-internet.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<region>.private.iaas.cloud.ibm.com", "private.iam.cloud.ibm.com", "tags.private.global-search-tagging.cloud.ibm.com",
		"V2V_PRIVATE_ENDPOINTS=true", "V2V_WORKER_IMAGE", "sha256sum -c SHA256SUMS", "sudo ./install.sh v2vd", "curl -m 5 https://cloud.ibm.com",
		"9419", "3260 to 3300", "902",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the guide does not mention %q", want)
		}
	}
}

// B-8 gap 8: the health check URL answered the web page, and no step put the VBR certificate in place.
func TestGuideChecksHealthAndInstallsTheVBRCertificate(t *testing.T) {
	b, err := os.ReadFile("../docs/guide/install-without-internet.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "localhost:8443/healthz") || !strings.Contains(s, "curl -sk https://localhost:8443/api/v1/healthz") {
		t.Error("the health check must use /api/v1/healthz; /healthz is answered by the web page")
	}
	for _, want := range []string{"VBR_CA_FILE=/etc/v2vd-vbr-ca.pem", "openssl s_client", "sudo install -m 0644"} {
		if !strings.Contains(s, want) {
			t.Errorf("the guide lacks the certificate step %q", want)
		}
	}
}

// The install without internet takes a sources file with the same --sources option, and the bundle never holds one.
func TestBundleInstallTakesSources(t *testing.T) {
	root := bundleTree(t, elfHeader(0x3e), elfHeader(0x3e))
	out, stderr, err := runBundle(t, root)
	if err != nil {
		t.Fatalf("bundle.sh failed: %v\n%s", err, stderr)
	}
	files := readArchive(t, out)
	if !strings.Contains(string(files["install.sh"]), "--sources <sources file>") {
		t.Error("the bundle's install.sh does not take --sources")
	}
	for n := range files {
		if strings.Contains(n, "sources") {
			t.Errorf("the bundle holds %s; a sources file is given to install.sh, never bundled", n)
		}
	}
}
