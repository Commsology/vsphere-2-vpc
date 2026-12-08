package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts that write the env file run as root in a folder on the data volume. A link put where the env file goes
// must never redirect root's write, so each refuses it and leaves the link's target as it was.

func TestSetCredentialsRefusesAnEnvFileThatIsALink(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	target := filepath.Join(realTempDir(t), "elsewhere")
	if err := os.WriteFile(target, []byte("ROOT_ONLY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(r.dir, "env")
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, env); err != nil {
		t.Fatal(err)
	}
	out, err := r.runWith(t, "vcenter", "u\npw-do-not-print\n")
	if err == nil || !strings.Contains(out, "link") {
		t.Fatalf("a link was written through: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(target); string(b) != "ROOT_ONLY=1\n" {
		t.Fatalf("the link's target changed: %q", b)
	}
}

func TestSetCredentialsRefusesAnEnvFolderOthersCanWrite(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	if err := os.Chmod(r.dir, 0o770); err != nil {
		t.Fatal(err)
	}
	out, err := r.runWith(t, "vcenter", "u\np\n")
	if err == nil || !strings.Contains(out, "owned by root and writable by no one else") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestSetCredentialsSetsTheModeAndGroupItself(t *testing.T) {
	r := newCredsRig(t, "IC_API_KEY=\"k\"\nGOVC_URL=https://vc\n", "", true, 0)
	if err := os.Chmod(filepath.Join(r.dir, "env"), 0o604); err != nil {
		t.Fatal(err)
	}
	if out, err := r.runWith(t, "vcenter", "u\np\n"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkEnvFileMode(t, filepath.Join(r.dir, "env"))
}

func TestWriteEnvRefusesAnEnvFileThatIsALink(t *testing.T) {
	dir := realTempDir(t)
	data := filepath.Join(dir, "data", "etc", "v2vd.env")
	if err := os.MkdirAll(filepath.Dir(data), 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, []byte("ROOT_ONLY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, data); err != nil {
		t.Fatal(err)
	}
	set := filepath.Join(dir, "settings.env")
	if err := os.WriteFile(set, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scripts+"v2v-write-env.sh", set, data, filepath.Join(dir, "link"))
	cmd.Env = append(os.Environ(), rootEnv(t)...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("a link was written through:\n%s", out)
	}
	if b, _ := os.ReadFile(target); string(b) != "ROOT_ONLY=1\n" {
		t.Fatalf("the link's target changed: %q", b)
	}
}

// A data volume from before this layout holds the env file in the v2vd user's own folder. The new file takes its
// credentials, and never through a link.
func TestWriteEnvTakesTheCredentialsOfTheEarlierLayout(t *testing.T) {
	dir := realTempDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "data", "etc"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "v2vd.env"), []byte("IC_API_KEY=\"old-key\"\nVBR_URL=https://old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := runWriteEnv(t, dir)
	got, _ := os.ReadFile(data)
	if !strings.Contains(string(got), "IC_API_KEY=\"old-key\"") || strings.Contains(string(got), "https://old") {
		t.Fatalf("%s", got)
	}
	checkEnvFileMode(t, data)
}

func TestInstallRefusesAnEnvFileThatIsALink(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "refuse_link() {")
	if i < 0 {
		t.Fatal("install.sh has no refuse_link function")
	}
	j := strings.Index(s[i:], "\n}\n")
	fn := s[i : i+j+3]
	dir := realTempDir(t)
	link, plain := filepath.Join(dir, "v2vd.env"), filepath.Join(dir, "plain.env")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	run := func(path string) error {
		cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+fn+"\nrefuse_link \"$1\"\n", "x", path)
		cmd.Env = append(os.Environ(), rootEnv(t)...)
		return cmd.Run()
	}
	if run(link) == nil {
		t.Error("a link at the env file's place is accepted")
	}
	if err := run(plain); err != nil {
		t.Errorf("a plain file of root is refused: %v", err)
	}
	if err := run(filepath.Join(dir, "absent")); err != nil {
		t.Errorf("an absent file is refused: %v", err)
	}
	if !strings.Contains(s, `refuse_link /etc/v2vd.env`) || !strings.Contains(s, `refuse_link "$dest"`) {
		t.Error("install.sh does not check the env file and the sources file before it writes them")
	}
}
