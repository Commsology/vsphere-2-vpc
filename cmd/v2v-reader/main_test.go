package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestCtlRefusesAVerbItDoesNotKnow(t *testing.T) {
	err := dispatch([]string{"ctl", "format-disk"}, strings.NewReader(""), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "format-disk") {
		t.Fatalf("err %v", err)
	}
}

func TestReceiveRefusesAJobWithNoDisks(t *testing.T) {
	err := dispatch([]string{"receive"}, strings.NewReader(`{"moveId":"m-1","dir":"/nonexistent/x"}`), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "disks") {
		t.Fatalf("err %v", err)
	}
}

func TestCtlNeedsAVerb(t *testing.T) {
	if err := dispatch([]string{"ctl"}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("want an error")
	}
}

func TestClassicListAndCopyMoveTheUsedBlocksOfAFile(t *testing.T) {
	dir := t.TempDir()
	src, dst, list, prog := dir+"/src", dir+"/dst", dir+"/list", dir+"/progress"
	if err := os.WriteFile(src, bytes.Repeat([]byte("s"), 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	// a file with no partition table and no filesystem is read whole, on any system
	if err := dispatch([]string{"classic-list", src, "1", list}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "1048576 whole" {
		t.Fatalf("listed %q", got)
	}
	if err := dispatch([]string{"classic-copy", src, dst, "1", list, prog, "0", "1048576"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, bytes.Repeat([]byte("s"), 1<<20)) {
		t.Fatal("the disk was not copied whole")
	}
}

func TestClassicCopyExitCodesNameTheSideThatFailed(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	err := dispatch([]string{"classic-list", dir + "/missing", "0", dir + "/list"}, strings.NewReader(""), &out)
	if exitCode(err) != 5 {
		t.Fatalf("a source that cannot be read: exit %d (%v)", exitCode(err), err)
	}
	os.WriteFile(dir+"/src", []byte("x"), 0o600)
	os.WriteFile(dir+"/list", []byte("0 1\n"), 0o600)
	err = dispatch([]string{"classic-copy", dir + "/src", dir + "/nodir/dst", "0", dir + "/list", dir + "/p", "0", "1"}, strings.NewReader(""), &out)
	if exitCode(err) != 6 {
		t.Fatalf("a target that cannot be written: exit %d (%v)", exitCode(err), err)
	}
	if exitCode(dispatch([]string{"classic-copy", "a"}, strings.NewReader(""), &out)) != 1 {
		t.Error("missing arguments are not exit 1")
	}
}
