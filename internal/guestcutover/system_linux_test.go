package guestcutover

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxFreezerListsTheMountsOfTheGivenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(p, []byte(mountinfo), 0o600); err != nil {
		t.Fatal(err)
	}
	m, _, err := (&LinuxFreezer{MountInfo: p}).Mounts()
	if err != nil || len(m) != 5 || m[len(m)-1].Path != "/" {
		t.Fatalf("mounts %+v err %v", m, err)
	}
}

func TestLinuxFreezerThawOfAMountThatIsGoneIsAnError(t *testing.T) {
	if err := (&LinuxFreezer{}).Thaw(Mount{Path: filepath.Join(t.TempDir(), "gone")}); err == nil {
		t.Fatal("expected an error")
	}
}

// TestLabFreezeAndThaw freezes a real filesystem. It is for the proving run (#533): it runs only as root with
// V2V_LAB_FREEZE set to a mount point of a scratch ext4, XFS or btrfs filesystem, never the root of a machine in use.
func TestLabFreezeAndThaw(t *testing.T) {
	path := os.Getenv("V2V_LAB_FREEZE")
	if path == "" || os.Geteuid() != 0 {
		t.Skip("needs root and V2V_LAB_FREEZE=<scratch mount point>")
	}
	f := &LinuxFreezer{}
	m := Mount{Path: path}
	if err := f.Freeze(m); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- os.WriteFile(filepath.Join(path, "probe"), []byte("x"), 0o600) }()
	select {
	case <-done:
		f.Thaw(m)
		t.Fatal("a write completed on a frozen filesystem")
	case <-time.After(500 * time.Millisecond):
	}
	if err := f.Thaw(m); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(path, "probe"))
}
