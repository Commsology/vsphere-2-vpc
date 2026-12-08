package deploy

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const taggingHost = "tags.private.global-search-tagging.cloud.ibm.com"

// runCheckTagging runs check-tagging.sh on an env file with a fake getent first on PATH.
func runCheckTagging(t *testing.T, env, getent string, extraEnv ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "getent"), []byte("#!/bin/bash\necho \"$@\" >> '"+dir+"/calls'\n"+getent), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "v2vd.env")
	if err := os.WriteFile(envFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "check-tagging.sh", envFile)
	cmd.Env = append(append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_CHECK_TRIES=2", "V2V_CHECK_WAIT=0"), extraEnv...)
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	return string(out) + "\ncalls:\n" + string(calls), err
}

// B-8 gap 2: the private tagging name resolves only through an endpoint gateway in the VPC. The install says so when
// it does not resolve, and does not stop: tagging failures only warn.
func TestCheckTaggingWarnsWhenTheNameDoesNotResolve(t *testing.T) {
	out, err := runCheckTagging(t, "IC_API_KEY=x\nV2V_PRIVATE_ENDPOINTS=true\n", "exit 2\n")
	if err != nil {
		t.Fatalf("the check must not fail the install: %v\n%s", err, out)
	}
	for _, want := range []string{taggingHost, "endpoint gateway", "untagged"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "ahostsv4 "+taggingHost) != 2 {
		t.Errorf("want two tries:\n%s", out)
	}
}

// listen opens a local port that accepts connections, for the TCP check.
func listen(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

const resolvesLocal = "echo \"127.0.0.1 STREAM $2\"\n"

func TestCheckTaggingSaysWhenTheNameResolvesAndAnswers(t *testing.T) {
	out, err := runCheckTagging(t, "V2V_PRIVATE_ENDPOINTS=true\n", resolvesLocal, "V2V_CHECK_PORT="+listen(t))
	if err != nil || !strings.Contains(out, "127.0.0.1") || strings.Contains(out, "WARNING") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

// Review minor 5: a name that resolves through a gateway whose security group blocks the control VSI still tags nothing.
func TestCheckTaggingWarnsWhenTheAddressDoesNotAnswer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	out, err := runCheckTagging(t, "V2V_PRIVATE_ENDPOINTS=true\n", resolvesLocal, "V2V_CHECK_PORT="+port)
	if err != nil || !strings.Contains(out, "WARNING") || !strings.Contains(out, "security group") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

// Review minor 4: v2vd takes the same values for on as a Go boolean, in any case.
func TestCheckTaggingTakesEveryValueV2vdTakesForOn(t *testing.T) {
	for _, v := range []string{"true", "TRUE", "True", "1", "t", "T", "\"true\""} {
		out, _ := runCheckTagging(t, "V2V_PRIVATE_ENDPOINTS="+v+"\n", "exit 2\n")
		if !strings.Contains(out, "ahostsv4") {
			t.Errorf("V2V_PRIVATE_ENDPOINTS=%s was not checked:\n%s", v, out)
		}
	}
	for _, v := range []string{"false", "0", "f", ""} {
		out, _ := runCheckTagging(t, "V2V_PRIVATE_ENDPOINTS="+v+"\n", "exit 2\n")
		if strings.Contains(out, "ahostsv4") {
			t.Errorf("V2V_PRIVATE_ENDPOINTS=%s was checked:\n%s", v, out)
		}
	}
}

func TestCheckTaggingDoesNothingWithPublicEndpoints(t *testing.T) {
	out, err := runCheckTagging(t, "IC_API_KEY=x\n", "echo must not be called; exit 9\n")
	if err != nil || strings.Contains(out, "ahostsv4") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestInstallAndFirstBootRunTheTaggingCheck(t *testing.T) {
	for _, f := range []string{"install.sh", scripts + "v2v-first-boot.sh"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "check-tagging") {
			t.Errorf("%s does not run the tagging check", f)
		}
	}
}
