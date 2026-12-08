package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var sameKernelDriver = &DriverInstall{Mode: DriverSameKernel, Kernel: ubuntuK, Packages: []DriverPackage{
	{Name: "linux-modules-extra-" + ubuntuK, Version: "6.8.0-139.149", File: extra}, {Name: "wireless-regdb", Version: "1", File: regdb}}}

// driverCache makes a worker cache holding files.
func driverCache(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("deb"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runFixWithCache runs the script FixGuest sent with a fake virt-customize, the cache at dir, and returns its output and
// the virt-customize arguments (nil when it did not run).
func runFixWithCache(t *testing.T, script, dir string) (string, []string) {
	t.Helper()
	bin, argsFile := fakeVirtCustomize(t)
	writeStub(filepath.Join(bin, "virt-cat"), []byte("#!/bin/sh\nfor a; do last=$a; done\ncase \"$last\" in */bm-driver.result) echo VVR_BM_DRIVER=installed:"+ubuntuK+" ;; *) exit 1 ;; esac\n"), 0o755)
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net", "V2V_DRIVER_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(argsFile)
	if err != nil {
		return string(out), nil
	}
	return string(out), strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestFixGuestInstallsTheDriverOfflineBeforeTheGuestFixes(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "VVR_BM_DRIVER=installed:" + ubuntuK + "\n", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true, Driver: sameKernelDriver}); err != nil {
		t.Fatal(err)
	}
	dir := driverCache(t, extra, regdb)
	out, args := runFixWithCache(t, r.last(), dir)
	if indexOf(args, "--no-network") < 0 {
		t.Error("the guest has network while the packages are installed")
	}
	for _, f := range []string{extra, regdb} {
		if indexOf(args, dir+"/"+f+":/var/cache/v2v-bm-driver/"+f) < 0 {
			t.Errorf("%s not uploaded: %v", f, args)
		}
	}
	drv := indexOf(args, "DRIVER_KERNEL='"+ubuntuK+"' DRIVER_MODE='same-kernel' sh /tmp/vvr-bm-driver.sh")
	fix := indexOf(args, "BARE_METAL=1 RESET_REGISTRATION='' sh /tmp/vvr-guest-fix.sh")
	if drv < 0 || fix < 0 || drv > fix {
		t.Errorf("the driver must be installed before guest-fix.sh, whose LUKS step rebuilds every initramfs: %v", args)
	}
	want, _ := scripts.ReadFile("scripts/bm-driver-install.sh")
	if got := readOr("/tmp/vvr-bm-driver.sh"); strings.TrimSpace(got) != strings.TrimSpace(string(want)) {
		t.Error("the uploaded install script is not bm-driver-install.sh")
	}
	if !strings.Contains(out, "VVR_BM_DRIVER=installed:"+ubuntuK) {
		t.Errorf("result not read back: %q", out)
	}
}

func TestFixGuestStopsWhenTheCacheLacksAPackage(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true, Driver: sameKernelDriver})
	out, args := runFixWithCache(t, r.last(), driverCache(t, extra))
	if args != nil || !strings.Contains(out, "VVR_BM_DRIVER=failed:") || !strings.Contains(out, regdb) {
		t.Errorf("out %q args %v", out, args)
	}
}

func TestFixGuestVirtualServerKeepsItsCommand(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	s.FixGuest(context.Background(), "vdb", GuestFix{})
	if _, args := runFixWithCache(t, r.last(), t.TempDir()); indexOf(args, "--no-network") >= 0 {
		t.Error("a virtual server move's command changed")
	}
}

func TestFixGuestFailsTheMoveOnADriverFailure(t *testing.T) {
	t.Parallel()
	for name, out := range map[string]string{
		"failed":    "VVR_BM_DRIVER=failed:kernel 6.8.0-139-generic has no ionic driver after the packages were installed\n",
		"no result": "VVR_SERIAL_CONSOLE=already\n",
	} {
		s, _ := newSession(func(string) (string, error) { return out, nil })
		_, err := s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true, Driver: sameKernelDriver})
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if name == "failed" && !strings.Contains(err.Error(), "has no ionic driver") {
			t.Errorf("reason lost: %v", err)
		}
	}
}

func TestFixGuestRefusesAnUnsafeDriverStep(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "VVR_BM_DRIVER=installed:x\n", nil })
	ctx := context.Background()
	for name, f := range map[string]GuestFix{
		"not bare metal": {Driver: sameKernelDriver},
		"bad file":       {BareMetal: true, Driver: &DriverInstall{Mode: DriverSameKernel, Kernel: ubuntuK, Packages: []DriverPackage{{Name: "x", Version: "1", File: "../x.deb"}}}},
		"bad kernel":     {BareMetal: true, Driver: &DriverInstall{Mode: DriverSameKernel, Kernel: "x'; reboot", Packages: sameKernelDriver.Packages}},
		"bad mode":       {BareMetal: true, Driver: &DriverInstall{Mode: "any", Kernel: ubuntuK, Packages: sameKernelDriver.Packages}},
		"no packages":    {BareMetal: true, Driver: &DriverInstall{Mode: DriverSameKernel, Kernel: ubuntuK}},
	} {
		if _, err := s.FixGuest(ctx, "vdb", f); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(r.scripts) != 0 {
		t.Error("a script ran")
	}
}
