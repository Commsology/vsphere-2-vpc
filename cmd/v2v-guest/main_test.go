package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

func TestSettingsAreReadFromTheRunningFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent")
	want := guestlink.Settings{MoveID: "m-9", WorkerAddr: "10.0.0.1:9443"}
	if err := os.WriteFile(p, guestlink.Append([]byte("bin"), want), 0o700); err != nil {
		t.Fatal(err)
	}
	got, file, err := readOwnFile(p)
	if err != nil || got != want || string(file) != string(guestlink.Append([]byte("bin"), want)) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestAPlainBinaryIsRefusedWithAnExplanation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent")
	_ = os.WriteFile(p, []byte("bin"), 0o700)
	if _, _, err := readOwnFile(p); err == nil || !strings.Contains(err.Error(), "per-move file") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownCommandIsRefused(t *testing.T) {
	if err := run([]string{"frobnicate"}); err == nil {
		t.Fatal("want an error")
	}
	if err := run(nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("err = %v", err)
	}
}

// The agent never writes a source disk (spec 9, D266): nothing in this command opens a file for writing except through
// the data folder helpers in internal/guestinstall.
func TestNoSourceCodeOpensAFileWritable(t *testing.T) {
	re := regexp.MustCompile(`O_WRONLY|O_RDWR|os\.Create\(`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		if re.Match(b) {
			t.Errorf("%s opens a file writable", f)
		}
	}
}
