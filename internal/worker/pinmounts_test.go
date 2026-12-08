package worker

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// pinMountsFixture makes a fake fstab, a fake /dev/disk/by-path and a fake findmnt that reports the worker's own
// file systems mounted from vda1, vda16 and vda15.
func pinMountsFixture(t *testing.T, fstab string, mounted map[string]string) (dir string, env []string) {
	t.Helper()
	dir = t.TempDir()
	dev := filepath.Join(dir, "dev")
	bypath := filepath.Join(dir, "by-path")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{dev, bypath, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"vda", "vda1", "vda15", "vda16", "vdd16"} {
		if err := os.WriteFile(filepath.Join(dev, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"pci-0000:00:04.0": "vda", "pci-0000:00:04.0-part1": "vda1", "pci-0000:00:04.0-part15": "vda15",
		"pci-0000:00:04.0-part16": "vda16", "pci-0000:00:09.0-part16": "vdd16",
	} {
		if err := os.Symlink(filepath.Join(dev, target), filepath.Join(bypath, link)); err != nil {
			t.Fatal(err)
		}
	}
	var fm strings.Builder
	fm.WriteString("#!/bin/sh\n# called as: findmnt -n -o SOURCE --mountpoint <dir>\nfor a; do m=$a; done\ncase $m in\n")
	for mp, d := range mounted {
		fm.WriteString(mp + ") echo " + filepath.Join(dev, d) + " ;;\n")
	}
	fm.WriteString("*) exit 1 ;;\nesac\n")
	if err := writeStub(filepath.Join(bin, "findmnt"), []byte(fm.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	// The script reloads systemd after it rewrites the file. A stand-in records the call, so no test depends on the
	// runner's systemd, which refuses a reload without an interactive login.
	if err := writeStub(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> \""+filepath.Join(dir, "systemctl.log")+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fstab"), []byte(fstab), 0o644); err != nil {
		t.Fatal(err)
	}
	env = append(os.Environ(), "FSTAB="+filepath.Join(dir, "fstab"), "BYPATH="+bypath, "PATH="+bin+":"+os.Getenv("PATH"))
	return dir, env
}

func runPinMounts(t *testing.T, env []string) (string, error) {
	t.Helper()
	script, err := scripts.ReadFile("scripts/pin-mounts.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Issue 83: the copied guest disk can carry the same labels and UUIDs as the worker's own disk. Mounted by
// LABEL= or UUID=, the worker's /boot was unmounted by systemd when the copy was written, and the conversion
// then found no kernel. The worker's own file systems must be mounted by the boot volume's PCI path.
func TestPinMountsRewritesTheWorkersOwnFileSystemsToTheirPCIPath(t *testing.T) {
	t.Parallel()
	fstab := "# comment\n" +
		"LABEL=cloudimg-rootfs\t/\t ext4\tdiscard,commit=30,errors=remount-ro\t0 1\n" +
		"LABEL=BOOT\t/boot\text4\tdefaults\t0 2\n" +
		"UUID=4912-0E45\t/boot/efi\tvfat\tumask=0077\t0 1\n" +
		"LABEL=extra\t/mnt/extra\text4\tnoauto\t0 0\n" +
		"/swap.img\tnone\tswap\tsw\t0 0\n"
	dir, env := pinMountsFixture(t, fstab, map[string]string{"/": "vda1", "/boot": "vda16", "/boot/efi": "vda15"})
	if out, err := runPinMounts(t, env); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if reloads, _ := os.ReadFile(filepath.Join(dir, "systemctl.log")); string(reloads) != "daemon-reload\n" {
		t.Errorf("systemd was not reloaded once after the rewrite: %q", reloads)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "fstab"))
	bp := filepath.Join(dir, "by-path")
	want := "# comment\n" +
		bp + "/pci-0000:00:04.0-part1\t/\t ext4\tdiscard,commit=30,errors=remount-ro\t0 1\n" +
		bp + "/pci-0000:00:04.0-part16\t/boot\text4\tdefaults\t0 2\n" +
		bp + "/pci-0000:00:04.0-part15\t/boot/efi\tvfat\tumask=0077\t0 1\n" +
		"LABEL=extra\t/mnt/extra\text4\tnoauto\t0 0\n" + // not mounted, so nothing can unmount it
		"/swap.img\tnone\tswap\tsw\t0 0\n"
	if string(got) != want {
		t.Errorf("fstab:\n%s\nwant:\n%s", got, want)
	}
}

func TestPinMountsFailsWhenAMountedFileSystemHasNoStablePath(t *testing.T) {
	t.Parallel()
	fstab := "LABEL=BOOT\t/boot\text4\tdefaults\t0 2\n"
	dir, env := pinMountsFixture(t, fstab, map[string]string{"/boot": "nowhere"})
	if out, err := runPinMounts(t, env); err == nil {
		t.Fatalf("the script must fail, so the worker is never marked ready; it printed:\n%s", out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "fstab"))
	if string(got) != fstab {
		t.Errorf("fstab changed on failure:\n%s", got)
	}
}

// Every worker, stock or prebuilt, Linux or Windows, pins its mounts and builds the libguestfs appliance before it
// writes the ready marker, so the conversion does not depend on /boot after the copy starts and a worker that
// cannot build the appliance fails before the source is touched.
func TestEveryWorkerUserDataPinsMountsAndBuildsTheApplianceBeforeReady(t *testing.T) {
	t.Parallel()
	script, err := scripts.ReadFile("scripts/pin-mounts.sh")
	if err != nil {
		t.Fatal(err)
	}
	for name, u := range map[string]string{
		"linux": UserData(), "windows": WindowsUserData(), "prebuilt linux": PrebuiltUserData(false), "prebuilt windows": PrebuiltUserData(true),
	} {
		var doc struct {
			WriteFiles []struct {
				Path, Encoding, Content, Permissions string
			} `yaml:"write_files"`
			Runcmd []string `yaml:"runcmd"`
		}
		if err := yaml.Unmarshal([]byte(u), &doc); err != nil {
			t.Fatalf("%s: user data is not valid YAML: %v\n%s", name, err, u)
		}
		var found bool
		for _, f := range doc.WriteFiles {
			if f.Path != pinMountsPath {
				continue
			}
			found = true
			if f.Encoding != "b64" {
				t.Errorf("%s: encoding %q", name, f.Encoding)
			}
			body, err := base64.StdEncoding.DecodeString(f.Content)
			if err != nil || string(body) != string(script) {
				t.Errorf("%s: the written script is not scripts/pin-mounts.sh (err %v)", name, err)
			}
		}
		if !found {
			t.Errorf("%s: user data does not write %s", name, pinMountsPath)
		}
		if len(doc.Runcmd) == 0 {
			t.Fatalf("%s: no runcmd", name)
		}
		ready := doc.Runcmd[len(doc.Runcmd)-1]
		pin := strings.Index(ready, "sh "+pinMountsPath)
		build := strings.Index(ready, "libguestfs-test-tool")
		touch := strings.Index(ready, "touch "+readyMarker)
		if pin < 0 || build < 0 || touch < 0 || !(pin < build && build < touch) {
			t.Errorf("%s: the ready step must pin the mounts, then build the appliance, then write the marker, joined by &&: %q", name, ready)
		}
		if strings.Count(ready[:touch], "&&") < 3 {
			t.Errorf("%s: every step before the marker must be joined by &&: %q", name, ready)
		}
	}
}

// D37: putting the backup source back into the worker must not change how the worker pins its own mounts.
func TestPinnedMountsUnchanged(t *testing.T) {
	t.Parallel()
	for name, u := range map[string]string{
		"linux": UserData(), "windows": WindowsUserData(), "prebuilt linux": PrebuiltUserData(false), "prebuilt windows": PrebuiltUserData(true),
	} {
		if !strings.Contains(u, pinMountsPath) || !strings.Contains(u, "sh "+pinMountsPath) {
			t.Errorf("%s: the user data no longer pins the worker's mounts by PCI path", name)
		}
	}
}
