// Copied from veeam-vpc-restore@14e0e58 internal/worker/winuserdata_test.go; changed: none.

package worker

import (
	"strings"
	"testing"
)

func TestWindowsUserDataAddsPackagesAndTheVirtioISO(t *testing.T) {
	u := WindowsUserData()
	if !strings.HasPrefix(u, "#cloud-config\n") {
		t.Fatal("not cloud-config")
	}
	for _, want := range []string{
		"  - virt-v2v\n", "  - rhsrvany\n", "  - libhivex-bin\n", "  - libwin-hivex-perl\n", "  - ntfs-3g\n", "  - gdisk\n", "  - curl\n",
		"https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso",
		"/usr/share/virtio-win/virtio-win.iso",
		"303f7ae40dad495d6ae474fdc571df58958a4dbc5c37a522d80f9a203867949d",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("user data lacks %q", want)
		}
	}
}

func TestWindowsUserDataReadyNeedsTheISOChecksum(t *testing.T) {
	u := WindowsUserData()
	i := strings.Index(u, "/var/lib/vvr-ready")
	if i < 0 {
		t.Fatal("no ready marker")
	}
	ready := u[strings.LastIndex(u[:i], "\n"):]
	for _, want := range []string{"command -v virt-v2v", "sha256sum -c", "303f7ae4"} {
		if !strings.Contains(ready, want) {
			t.Errorf("the ready command lacks %q: %s", want, ready)
		}
	}
	if strings.Index(u, "virtio-win.iso\n") > i && !strings.Contains(u[:i], "curl") {
		t.Error("the ISO must be downloaded before the ready marker")
	}
	if strings.Index(u, "curl") > i {
		t.Error("the download comes after the ready marker")
	}
}

func TestLinuxUserDataDoesNotNeedTheISO(t *testing.T) {
	u := UserData()
	for _, not := range []string{"virtio-win", "rhsrvany", "fedorapeople", "ntfs-3g"} {
		if strings.Contains(u, not) {
			t.Errorf("Linux user data must not change: found %q", not)
		}
	}
}
