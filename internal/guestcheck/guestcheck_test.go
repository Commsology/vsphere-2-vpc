package guestcheck

import (
	"errors"
	"strings"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := m[p]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("no such file")
	}
}

const mounts = `26 1 253:0 / / rw,relatime shared:1 - ext4 /dev/vda1 rw
27 26 253:1 / /boot/efi rw,relatime shared:2 - vfat /dev/vda15 rw
28 26 0:30 / /proc rw - proc proc rw
29 26 253:16 / /data rw,relatime - zfs /dev/vdb rw
30 26 253:17 / /srv rw,relatime - ntfs /dev/vdb1 rw
31 26 253:18 / /ro ro,relatime - zfs /dev/vdb2 ro
`

func TestAHealthySystemReportsItsKernelAndNothingToWarnOf(t *testing.T) {
	f := Read(files(map[string]string{
		"/proc/sys/kernel/osrelease":       "6.8.0-1069-ibm\n",
		"/sys/kernel/security/lockdown":    "[none] integrity confidentiality\n",
		"/proc/sys/kernel/hung_task_panic": "0\n",
	}), strings.NewReader("26 1 253:0 / / rw,relatime shared:1 - ext4 /dev/vda1 rw\n"))
	if f.Kernel != "6.8.0-1069-ibm" || f.NoTracker != "" || f.HungTaskPanic || len(f.Unfreezable) != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestAnOldKernelAndLockdownSayWhyThereIsNoTracker(t *testing.T) {
	f := Read(files(map[string]string{"/proc/sys/kernel/osrelease": "3.10.0-1160.el7.x86_64"}), strings.NewReader(""))
	if !strings.Contains(f.NoTracker, "older than 5.14") {
		t.Fatalf("%+v", f)
	}
	f = Read(files(map[string]string{"/proc/sys/kernel/osrelease": "6.8.0", "/sys/kernel/security/lockdown": "none integrity [confidentiality]"}), strings.NewReader(""))
	if !strings.Contains(f.NoTracker, "lockdown") {
		t.Fatalf("%+v", f)
	}
}

func TestHungTaskPanicIsReadFromTheKernelSetting(t *testing.T) {
	for in, want := range map[string]bool{"1\n": true, "0\n": false, "": false} {
		m := map[string]string{"/proc/sys/kernel/osrelease": "6.8.0"}
		if in != "" {
			m["/proc/sys/kernel/hung_task_panic"] = in
		}
		if got := Read(files(m), strings.NewReader("")).HungTaskPanic; got != want {
			t.Errorf("%q: %v", in, got)
		}
	}
}

func TestOnlyWritableFilesystemsOnADiskThatCannotBeFrozenAreListed(t *testing.T) {
	f := Read(files(map[string]string{"/proc/sys/kernel/osrelease": "6.8.0"}), strings.NewReader(mounts))
	if len(f.Unfreezable) != 2 || f.Unfreezable[0].Path != "/data" || f.Unfreezable[0].FSType != "zfs" || f.Unfreezable[1].Path != "/srv" {
		t.Fatalf("the FAT boot partition, proc and the read-only mount must not be listed: %+v", f.Unfreezable)
	}
}
