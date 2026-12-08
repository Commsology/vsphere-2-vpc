package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nbdagent"
)

func TestParseServe(t *testing.T) {
	got, err := parseServe([]string{"--boot", "/dev/nvme0n1=/run/v2v-agent/nvme0n1.sock", "--data", "/dev/nvme1n1=/run/v2v-agent/nvme1n1.sock"})
	if err != nil {
		t.Fatal(err)
	}
	want := []nbdagent.Drive{
		{Path: "/dev/nvme0n1", Socket: "/run/v2v-agent/nvme0n1.sock", Name: "nvme0n1", Boot: true},
		{Path: "/dev/nvme1n1", Socket: "/run/v2v-agent/nvme1n1.sock", Name: "nvme1n1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseServeRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no drive":        {},
		"no address":      {"--boot", "/dev/nvme0n1"},
		"unknown flag":    {"--listen", "0.0.0.0:1"},
		"stray argument":  {"--boot", "/dev/a=/run/a.sock", "extra"},
		"two boot drives": {"--boot", "/dev/a=/run/a.sock", "--boot", "/dev/b=/run/b.sock"},
		"empty path":      {"--data", "=/run/x.sock"},
	} {
		if _, err := parseServe(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestImageWritesTheArchiveOutsideTheTree(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "initrd.img")
	if err := run([]string{"image", root, out}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 || st.Mode().Perm() != 0o600 {
		t.Fatalf("archive %v %v", st, err)
	}
	for name, args := range map[string][]string{
		"inside the tree": {"image", root, filepath.Join(root, "x.img")},
		"no output":       {"image", root},
		"relative output": {"image", root, "x.img"},
	} {
		if err := run(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestKexecLoadRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no marker":  {"kexec-load", "/boot/vmlinuz", "/run/i.img"},
		"bad marker": {"kexec-load", "/boot/vmlinuz", "/run/i.img", "a b"},
		"extra":      {"kexec-load", "/boot/vmlinuz", "/run/i.img", "ab", "x"},
		"exec args":  {"kexec-exec", "now"},
	} {
		if err := run(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseServeReadOnly(t *testing.T) {
	got, err := parseServe([]string{"--ro", "/dev/xvda=/var/lib/v2v-agent/xvda.sock", "--ro", "/dev/xvdc=/var/lib/v2v-agent/xvdc.sock"})
	if err != nil {
		t.Fatal(err)
	}
	want := []nbdagent.Drive{
		{Path: "/dev/xvda", Socket: "/var/lib/v2v-agent/xvda.sock", Name: "xvda", ReadOnly: true},
		{Path: "/dev/xvdc", Socket: "/var/lib/v2v-agent/xvdc.sock", Name: "xvdc", ReadOnly: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
