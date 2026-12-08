package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// placeSources runs install.sh's place_sources function alone, with a sources file argument (or "") a destination and an
// env file, in a directory the test owns. It returns the destination's text (empty if absent) and the env file's text.
func placeSources(t *testing.T, src, destExists, envText string) (dest, env string) {
	t.Helper()
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "place_sources() {")
	if i < 0 {
		t.Fatal("install.sh has no place_sources function")
	}
	j := strings.Index(s[i:], "\n}\n")
	if j < 0 {
		t.Fatal("place_sources has no end")
	}
	fn := s[i : i+j+3]
	k := strings.Index(s, "refuse_link() {")
	if k < 0 {
		t.Fatal("install.sh has no refuse_link function")
	}
	fn += s[k : k+strings.Index(s[k:], "\n}\n")+3]
	dir := t.TempDir()
	destPath, envPath := filepath.Join(dir, "v2vd-sources.yaml"), filepath.Join(dir, "v2vd.env")
	srcPath := ""
	if src != "" {
		srcPath = filepath.Join(dir, "given.yaml")
		if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if destExists != "" {
		if err := os.WriteFile(destPath, []byte(destExists), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(envPath, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "set -euo pipefail\n" + fn + "\nplace_sources \"$1\" \"$2\" \"$3\"\n"
	cmd := exec.Command("bash", "-c", script, "x", srcPath, destPath, envPath)
	cmd.Env = append(os.Environ(), rootEnv(t)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("place_sources: %v\n%s", err, out)
	}
	if d, err := os.ReadFile(destPath); err == nil {
		dest = string(d)
	}
	e, _ := os.ReadFile(envPath)
	if destExists != "" || src != "" {
		checkEnvFileMode(t, envPath)
	}
	return dest, string(e)
}

func TestInstallSourcesCopiesTheFileAndNamesItInTheEnvFile(t *testing.T) {
	dest, env := placeSources(t, "sources:\n- name: a\n", "", "IC_API_KEY=k\n")
	if dest != "sources:\n- name: a\n" {
		t.Errorf("the sources file was not copied: %q", dest)
	}
	if !strings.Contains(env, "IC_API_KEY=k\n") || !strings.Contains(env, "V2V_SOURCES_FILE=/") {
		t.Errorf("env file lost its settings or lacks V2V_SOURCES_FILE: %q", env)
	}
}

func TestInstallSourcesReplacesAnEarlierPointerAndFile(t *testing.T) {
	dest, env := placeSources(t, "new\n", "old\n", "V2V_SOURCES_FILE=/somewhere/else.yaml\nIC_API_KEY=k\n")
	if dest != "new\n" {
		t.Errorf("--sources must replace the file: %q", dest)
	}
	if strings.Contains(env, "/somewhere/else.yaml") || strings.Count(env, "V2V_SOURCES_FILE=") != 1 {
		t.Errorf("the env file must name the installed file once: %q", env)
	}
}

func TestInstallWithoutSourcesKeepsAnExistingFileAndPointsTheEnvFileAtIt(t *testing.T) {
	dest, env := placeSources(t, "", "kept\n", "IC_API_KEY=k\n")
	if dest != "kept\n" {
		t.Errorf("an upgrade without --sources must keep the file: %q", dest)
	}
	if strings.Count(env, "V2V_SOURCES_FILE=") != 1 {
		t.Errorf("a new env file must not drop the pointer to the kept file: %q", env)
	}
}

func TestInstallWithoutSourcesLeavesAnEnvFilePointerAlone(t *testing.T) {
	_, env := placeSources(t, "", "kept\n", "V2V_SOURCES_FILE=/own/path.yaml\n")
	if env != "V2V_SOURCES_FILE=/own/path.yaml\n" {
		t.Errorf("the pointer in the env file given must stay: %q", env)
	}
}

func TestInstallWithNoSourcesAnywhereChangesNothing(t *testing.T) {
	dest, env := placeSources(t, "", "", "IC_API_KEY=k\n")
	if dest != "" || env != "IC_API_KEY=k\n" {
		t.Errorf("with no sources file given or kept the env file stays as it is: %q %q", dest, env)
	}
}

func TestInstallScriptTakesSourcesAndStillRestarts(t *testing.T) {
	b, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"--sources", "/etc/v2vd-sources.yaml", "usage: install.sh [--sources <sources file>]", "systemctl restart v2vd"} {
		if !strings.Contains(s, want) {
			t.Errorf("install.sh does not contain %q", want)
		}
	}
	out, err := exec.Command("bash", "install.sh", "--sources").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "usage:") {
		t.Errorf("--sources without a file must print the usage and fail: %v %s", err, out)
	}
}
