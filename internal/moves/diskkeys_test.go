package moves

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// keyFolder makes a key folder, and keyFile writes a file into it, returning the folder and the file's name.
func keyFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "disk-keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

var keyFiles int

func keyFile(t *testing.T, dir, content string, mode os.FileMode) string {
	t.Helper()
	keyFiles++
	name := fmt.Sprintf("key-%d", keyFiles)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return name
}

func keysPlan(keys ...plan.DiskKey) plan.Plan {
	var p plan.Plan
	p.Guest.DiskKeys = keys
	return p
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestReadKeysReadsEnvAndFileAndRedactsAtOnce(t *testing.T) {
	dir := keyFolder(t)
	name := keyFile(t, dir, "file-pass-9Zq\n", 0o600)
	red := &KeyRedaction{}
	src := KeySource{Dir: dir, Getenv: envOf(map[string]string{"V2V_DISK_KEY_ROOT": "env-pass-7Xk"})}
	keys, err := ReadKeys(keysPlan(
		plan.DiskKey{Device: "all", From: "env:V2V_DISK_KEY_ROOT"},
		plan.DiskKey{Device: "/dev/sda3", From: "file:" + name, Kind: "bitlocker"},
	), src, red)
	if err != nil {
		t.Fatal(err)
	}
	want := []Key{{Device: "all", Kind: "luks", Value: "env-pass-7Xk"}, {Device: "/dev/sda3", Kind: "bitlocker", Value: "file-pass-9Zq"}}
	if len(keys) != 2 || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("keys %+v", keys)
	}
	// the redaction already holds both values, so a log line that echoes one comes out hidden
	line := "virt-v2v: could not open with env-pass-7Xk and \"file-pass-9Zq\""
	got := red.Redact(line)
	if strings.Contains(got, "env-pass-7Xk") || strings.Contains(got, "file-pass-9Zq") || strings.Count(got, "****") != 2 {
		t.Fatalf("redacted: %s", got)
	}
	var buf bytes.Buffer
	_, _ = red.Writer(&buf).Write([]byte(line))
	if strings.Contains(buf.String(), "env-pass-7Xk") {
		t.Fatalf("writer: %s", buf.String())
	}
}

func TestKeyRedactionChainsAfterABaseFilter(t *testing.T) {
	red := &KeyRedaction{}
	red.Add("k3y-value")
	f := red.Func(func(s string) string { return strings.ReplaceAll(s, "base", "****") })
	if got := f("base k3y-value"); got != "**** ****" {
		t.Fatal(got)
	}
	if got := (&KeyRedaction{}).Func(nil)("plain"); got != "plain" {
		t.Fatal(got)
	}
}

func TestReadKeysAddsTheValueToRedactionEvenWhenALaterKeyFails(t *testing.T) {
	red := &KeyRedaction{}
	src := KeySource{Getenv: envOf(map[string]string{"V2V_DISK_KEY_A": "first-secret-1"}), Log: func(string) {}}
	_, err := ReadKeys(keysPlan(plan.DiskKey{Device: "all", From: "env:V2V_DISK_KEY_A"}, plan.DiskKey{Device: "all", From: "env:V2V_DISK_KEY_B"}), src, red)
	if help.CodeOf(err) != "disk-key-unavailable" {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(red.Redact("first-secret-1"), "first-secret-1") {
		t.Fatal("a value read before the failure must stay redacted")
	}
}

func TestReadKeysGivesOneRefusalForMissingEmptyAndUnsafeAndLogsTheReason(t *testing.T) {
	dir := keyFolder(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	openDir := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(openDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(openDir, 0o777); err != nil {
		t.Fatal(err)
	}
	inOpen := keyFile(t, openDir, "s3cret", 0o600)
	cases := []struct {
		name   string
		key    plan.DiskKey
		src    KeySource
		reason string
	}{
		{"unset env", plan.DiskKey{Device: "/dev/sda2", From: "env:V2V_DISK_KEY_NOPE"}, KeySource{Getenv: envOf(nil)}, "not set"},
		{"empty env", plan.DiskKey{Device: "/dev/sda2", From: "env:V2V_DISK_KEY_E"}, KeySource{Getenv: envOf(map[string]string{"V2V_DISK_KEY_E": ""})}, "not set"},
		{"missing file", plan.DiskKey{Device: "/dev/sda2", From: "file:none"}, KeySource{Dir: dir}, "does not exist"},
		{"empty file", plan.DiskKey{Device: "/dev/sda2", From: "file:" + keyFile(t, dir, "", 0o600)}, KeySource{Dir: dir}, "empty"},
		{"group readable", plan.DiskKey{Device: "/dev/sda2", From: "file:" + keyFile(t, dir, "s3cret", 0o640)}, KeySource{Dir: dir}, "mode"},
		{"world readable", plan.DiskKey{Device: "/dev/sda2", From: "file:" + keyFile(t, dir, "s3cret", 0o644)}, KeySource{Dir: dir}, "mode"},
		{"directory", plan.DiskKey{Device: "/dev/sda2", From: "file:adir"}, KeySource{Dir: dir}, "regular"},
		{"other owner", plan.DiskKey{Device: "/dev/sda2", From: "file:" + keyFile(t, dir, "s3cret", 0o600)}, KeySource{Dir: dir, UID: func() int { return os.Getuid() + 1 }}, "another user"},
		{"symlink out of the folder", plan.DiskKey{Device: "/dev/sda2", From: "file:link"}, KeySource{Dir: dir}, "outside"},
		{"folder group writable", plan.DiskKey{Device: "/dev/sda2", From: "file:" + inOpen}, KeySource{Dir: openDir}, "writable"},
		{"no folder", plan.DiskKey{Device: "/dev/sda2", From: "file:x"}, KeySource{Dir: filepath.Join(dir, "nope")}, "does not exist"},
	}
	var texts []string
	for _, c := range cases {
		var logged []string
		c.src.Log = func(l string) { logged = append(logged, l) }
		_, err := ReadKeys(keysPlan(c.key), c.src, &KeyRedaction{})
		if help.CodeOf(err) != "disk-key-unavailable" {
			t.Errorf("%s: code %q (%v)", c.name, help.CodeOf(err), err)
			continue
		}
		texts = append(texts, err.Error())
		if strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "/dev/sda2") {
			t.Errorf("%s: %v", c.name, err)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], c.reason) || strings.Contains(logged[0], "s3cret") {
			t.Errorf("%s: the reason must be logged once without a value: %q (want %q)", c.name, logged, c.reason)
		}
		// the same check, as the plan check runs it, gives the same caller text
		var checked []string
		c.src.Log = func(l string) { checked = append(checked, l) }
		if r := CheckKeys(keysPlan(c.key), c.src); len(r) != 1 || r[0].Code != "disk-key-unavailable" || r[0].Message != err.Error() {
			t.Errorf("%s: check %v", c.name, r)
		}
	}
	for _, x := range texts {
		if x != texts[0] {
			t.Fatalf("a caller can tell the cases apart: %q vs %q", x, texts[0])
		}
	}
}

func TestReadKeysRefusesMalformedReferencesAsInvalid(t *testing.T) {
	for _, from := range []string{"env:IC_API_KEY", "file:/etc/passwd", "file:../x", "literal:s3cret"} {
		_, err := ReadKeys(keysPlan(plan.DiskKey{Device: "all", From: from}), KeySource{Getenv: envOf(map[string]string{"IC_API_KEY": "s3cret"})}, &KeyRedaction{})
		if help.CodeOf(err) != "disk-key-invalid" || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", from, err)
		}
	}
}

func TestCheckPlanRefusesUnavailableKeysWithoutReadingTheValue(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	var logged []string
	d.Log = func(l string) { logged = append(logged, l) }
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_NO_SUCH"}}
	_, err = d.CheckPlan(context.Background(), p)
	if help.CodeOf(err) != "disk-key-unavailable" || len(logged) != 1 {
		t.Fatalf("missing: %v %q", err, logged)
	}
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:IC_API_KEY"}}
	_, err = d.CheckPlan(context.Background(), p)
	if help.CodeOf(err) != "disk-key-invalid" {
		t.Fatalf("outside the prefix: %v", err)
	}
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "sda", From: "env:V2V_DISK_KEY_K"}}
	_, err = d.CheckPlan(context.Background(), p)
	if help.CodeOf(err) != "disk-key-invalid" {
		t.Fatalf("malformed: %v", err)
	}
}

func TestCheckPlanAcceptsKeysFromTheDataDirKeyFolderAndWarns(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	dir := KeyDir(d.Store.Dir())
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := keyFile(t, dir, "do-not-print-me", 0o600)
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "file:" + name}}
	warns, err := d.CheckPlan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, w := range warns {
		if w.Code == "disk-key-boot-warning" {
			found = true
		}
		if strings.Contains(w.Message, "do-not-print-me") {
			t.Fatal("a warning shows the value")
		}
	}
	if !found {
		t.Fatalf("warnings %v", warns)
	}
}
