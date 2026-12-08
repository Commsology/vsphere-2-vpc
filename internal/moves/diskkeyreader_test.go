package moves

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

func TestDiskKeyReaderGivesTheEngineTheKeysAndAFilterThatHidesThem(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(KeyDir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := KeyDir(data)
	name := keyFile(t, dir, "file-pass-9Zq\n", 0o600)
	t.Setenv("V2V_DISK_KEY_ROOT", "env-pass-7Xk")
	p := keysPlan(plan.DiskKey{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}, plan.DiskKey{Device: "/dev/sda3", From: "file:" + name})
	keys, filter, err := DiskKeyReader(data)(p)
	if err != nil || len(keys) != 2 || keys[0].Device != "all" || keys[0].Value != "env-pass-7Xk" || keys[1].Value != "file-pass-9Zq" {
		t.Fatalf("%+v %v", keys, err)
	}
	got := filter(func(s string) string { return s + " (base ran)" })("pw env-pass-7Xk and file-pass-9Zq")
	if strings.Contains(got, "7Xk") || strings.Contains(got, "file-pass") || !strings.Contains(got, "****") || !strings.Contains(got, "base ran") {
		t.Errorf("filter: %q", got)
	}
}

func TestDiskKeyReaderStillGivesTheFilterWhenALaterKeyFails(t *testing.T) {
	data := t.TempDir()
	t.Setenv("V2V_DISK_KEY_ROOT", "env-pass-7Xk")
	p := keysPlan(plan.DiskKey{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}, plan.DiskKey{Device: "all", From: "file:" + filepath.Base("missing")})
	_, filter, err := DiskKeyReader(data)(p)
	if err == nil {
		t.Fatal("the missing file must fail")
	}
	if strings.Contains(filter(nil)("env-pass-7Xk"), "7Xk") {
		t.Error("a value read before the failure must be hidden")
	}
}
