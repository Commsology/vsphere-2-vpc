package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const driverResult = "var/lib/v2v/bm-driver.result"

// installTools are fake dpkg, depmod, update-initramfs, update-grub and grub-editenv acting on ROOT. A fake package is a
// text file: each line is a path in the guest and the text to write there. depmod rebuilds modules.dep from the module
// files, as the real one does, and update-grub writes a grub.cfg entry for each /boot/vmlinuz, newest first.
const fakeDpkg = `#!/bin/sh
if [ "$1" = --compare-versions ]; then
  [ "$2" != "$4" ] || { [ "$3" = eq ] || [ "$3" = le ] || [ "$3" = ge ]; exit; }
  first=$(printf '%s\n%s\n' "$2" "$4" | sort -V | head -n 1)
  case "$3" in lt | le) [ "$first" = "$2" ] ;; *) [ "$first" = "$4" ] ;; esac
  exit
fi
echo "dpkg $*" >> "$FAKE_LOG"
[ -z "$FAKE_DPKG_FAIL" ] || { echo "dpkg: error processing archive: $FAKE_DPKG_FAIL" >&2; exit 1; }
for a; do
  case "$a" in *.deb)
    while read -r p text; do [ -n "$p" ] || continue; mkdir -p "$ROOT/$(dirname "$p")"; printf '%s\n' "$text" > "$ROOT/$p"; done < "$a" ;;
  esac
done
`

// fakeDpkgDeb answers -f <file> Package|Version from the file name, name_version_arch.deb with %3a for an epoch's colon.
const fakeDpkgDeb = `#!/bin/sh
b=$(basename "$2" .deb)
case "$3" in
Package) echo "${b%%_*}" ;;
Version) v=${b#*_}; v=${v%%_*}; echo "$v" | sed 's/%3a/:/' ;;
esac
`

// fakeDpkgQuery answers the installed version from FAKE_INSTALLED, lines of name=version, and fails for any other name.
const fakeDpkgQuery = `#!/bin/sh
for n; do :; done
printf '%s\n' "$FAKE_INSTALLED" | sed -n "s/^$n=//p" | grep .
`

const fakeDepmod = `#!/bin/sh
echo "depmod $*" >> "$FAKE_LOG"
for k; do [ "$k" = -a ] && continue; d="$ROOT/lib/modules/$k"; (cd "$d" && find . -name '*.ko*' | sed 's#^\./##; s#$#:#') > "$d/modules.dep"; done
`

const fakeUpdateGrub = `#!/bin/sh
echo "update-grub $*" >> "$FAKE_LOG"
mkdir -p "$ROOT/boot/grub"
for v in $(ls "$ROOT/boot" | sed -n 's/^vmlinuz-//p' | sort -V -r); do printf "menuentry 'Linux %s' {\n\tlinux /boot/vmlinuz-%s\n}\n" "$v" "$v"; done > "$ROOT/boot/grub/grub.cfg"
`

func installTools(t *testing.T) (bin, log string) {
	t.Helper()
	bin = t.TempDir()
	log = filepath.Join(t.TempDir(), "calls")
	for n, body := range map[string]string{
		"dpkg": fakeDpkg, "dpkg-deb": fakeDpkgDeb, "dpkg-query": fakeDpkgQuery, "depmod": fakeDepmod, "update-grub": fakeUpdateGrub,
		"update-initramfs": "#!/bin/sh\necho \"update-initramfs $*\" >> \"$FAKE_LOG\"\n",
		"grub-editenv":     "#!/bin/sh\necho \"grub-editenv $*\" >> \"$FAKE_LOG\"\n",
	} {
		if err := writeStub(filepath.Join(bin, n), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin, log
}

// driverGuest is a guest root with kernel old (image and modules, no ionic) and the given packages uploaded into its cache.
func driverGuest(t *testing.T, old string, debs map[string]string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "boot/vmlinuz-"+old, "k")
	writeFile(t, root, "boot/initrd.img-"+old, "i")
	writeFile(t, root, "lib/modules/"+old+"/kernel/drivers/nvme/host/nvme.ko", "m")
	writeFile(t, root, "lib/modules/"+old+"/modules.dep", "kernel/drivers/nvme/host/nvme.ko:\n")
	writeFile(t, root, "lib/modules/"+old+"/modules.builtin", "")
	for n, c := range debs {
		writeFile(t, root, "var/cache/v2v-bm-driver/"+n, c)
	}
	for p, c := range files {
		writeFile(t, root, p, c)
	}
	return root
}

func runInstall(t *testing.T, root, kernel, mode string, env ...string) (result, calls string) {
	t.Helper()
	bin, log := installTools(t)
	script, err := scripts.ReadFile("scripts/bm-driver-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(append(os.Environ(), "ROOT="+root, "PATH="+bin+":/usr/bin:/bin", "FAKE_LOG="+log, "DRIVER_KERNEL="+kernel, "DRIVER_MODE="+mode), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(readOr(filepath.Join(root, driverResult))), readOr(log)
}

const ubuntuK = "6.8.0-139-generic"

var extraDeb = map[string]string{extra: "lib/modules/" + ubuntuK + "/kernel/drivers/net/ethernet/pensando/ionic/ionic.ko.zst x\n", regdb: "lib/firmware/regulatory.db r\n"}

func TestInstallSameKernelPackageAndRebuildItsInitramfs(t *testing.T) {
	t.Parallel()
	root := driverGuest(t, ubuntuK, extraDeb, map[string]string{"etc/default/grub": "GRUB_DEFAULT=0\n"})
	res, calls := runInstall(t, root, ubuntuK, "same-kernel")
	if res != "VVR_BM_DRIVER=installed:"+ubuntuK {
		t.Fatalf("result %q\n%s", res, calls)
	}
	if !strings.Contains(calls, "dpkg --refuse-downgrade -i ") || !strings.Contains(calls, extra) || !strings.Contains(calls, regdb) || strings.Count(calls, "dpkg ") != 1 {
		t.Errorf("all packages go in one dpkg call:\n%s", calls)
	}
	if !strings.Contains(calls, "update-initramfs -u -k "+ubuntuK) {
		t.Errorf("initramfs not rebuilt for the boot kernel:\n%s", calls)
	}
	if strings.Contains(calls, "update-grub") || strings.Contains(calls, "grub-editenv") || bmFile(root, "etc/default/grub") != "GRUB_DEFAULT=0\n" {
		t.Errorf("same-kernel changed the boot menu:\n%s", calls)
	}
	if fileExists(root, "var/cache/v2v-bm-driver/"+extra) {
		t.Error("the uploaded packages were left in the guest")
	}
}

func TestInstallSameKernelRefusesAPackageThatAddsAKernel(t *testing.T) {
	t.Parallel()
	debs := map[string]string{"linux-image-6.8.0-200-generic_1_amd64.deb": "boot/vmlinuz-6.8.0-200-generic k\nlib/modules/6.8.0-200-generic/kernel/ionic.ko x\n"}
	res, _ := runInstall(t, driverGuest(t, ubuntuK, debs, nil), ubuntuK, "same-kernel")
	if !strings.HasPrefix(res, "VVR_BM_DRIVER=failed:") || !strings.Contains(res, "6.8.0-200-generic") || !strings.Contains(res, "same-kernel") {
		t.Errorf("result %q", res)
	}
}

const debK = "6.1.0-56-cloud-amd64"
const bpoK = "6.12.95+bpo-amd64"

var bpoDebs = map[string]string{bpoImage: "boot/vmlinuz-" + bpoK + " k\nlib/modules/" + bpoK + "/kernel/drivers/net/ethernet/pensando/ionic/ionic.ko x\n", bpoMeta: "usr/share/doc/linux-image-amd64/copyright c\n"}

func TestInstallNewerKernelMakesItTheDefaultAndKeepsTheOldOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		grub        string
		wantEditenv bool
		wantDefault string
	}{
		"first entry":   {"GRUB_DEFAULT=0\n", false, "0"},
		"no setting":    {"GRUB_TIMEOUT=5\n", false, ""},
		"saved":         {"GRUB_DEFAULT=saved\n", true, "saved"},
		"pinned to old": {"GRUB_DEFAULT=\"Advanced options for Debian GNU/Linux>Debian GNU/Linux, with Linux " + debK + "\"\n", false, "0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := driverGuest(t, debK, bpoDebs, map[string]string{"etc/default/grub": c.grub, "boot/grub/grubenv": "# GRUB Environment Block\n"})
			res, calls := runInstall(t, root, debK, "newer-kernel")
			if res != "VVR_BM_DRIVER=installed:"+bpoK {
				t.Errorf("%s: result %q\n%s", name, res, calls)
				return
			}
			if !strings.Contains(calls, "update-initramfs -c -k "+bpoK) || !strings.Contains(calls, "update-grub") {
				t.Errorf("%s: calls\n%s", name, calls)
			}
			if got := strings.Contains(calls, "grub-editenv "+filepath.Join(root, "boot/grub/grubenv")+" unset saved_entry"); got != c.wantEditenv {
				t.Errorf("%s: saved entry cleared %v\n%s", name, got, calls)
			}
			if got := grubSetting(t, root, "GRUB_DEFAULT"); got != c.wantDefault {
				t.Errorf("%s: GRUB_DEFAULT %q, want %q", name, got, c.wantDefault)
			}
			cfg := bmFile(root, "boot/grub/grub.cfg")
			if !strings.Contains(cfg, "vmlinuz-"+bpoK) || !strings.Contains(cfg, "vmlinuz-"+debK) || strings.Index(cfg, bpoK) > strings.Index(cfg, debK) {
				t.Errorf("%s: the new kernel must come first and the old one stay:\n%s", name, cfg)
			}
		})
	}
}

func TestInstallFailsClearly(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		kernel, mode string
		debs         map[string]string
		env          []string
		want         string
	}{
		"no new kernel under newer-kernel": {debK, "newer-kernel", map[string]string{bpoMeta: "usr/share/doc/x c\n"}, nil, "no new kernel"},
		"dpkg failed":                      {ubuntuK, "same-kernel", extraDeb, []string{"FAKE_DPKG_FAIL=dependency problems"}, "dependency problems"},
		"still no ionic":                   {ubuntuK, "same-kernel", map[string]string{regdb: "lib/firmware/regulatory.db r\n"}, nil, "ionic"},
		"nothing uploaded":                 {ubuntuK, "same-kernel", nil, nil, "no driver package"},
		"unknown mode":                     {ubuntuK, "any-kernel", extraDeb, nil, "mode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			old := c.kernel
			res, _ := runInstall(t, driverGuest(t, old, c.debs, nil), c.kernel, c.mode, c.env...)
			if !strings.HasPrefix(res, "VVR_BM_DRIVER=failed:") || !strings.Contains(res, c.want) {
				t.Errorf("%s: result %q", name, res)
			}
		})
	}
}

func TestInstallStopsWhenTheGuestHasANewerVersionThanTheFetchedPackage(t *testing.T) {
	t.Parallel()
	installed := "FAKE_INSTALLED=linux-image-amd64=6.12.95-1~bpo12+2\nlinux-image-6.12.95+bpo-amd64=6.12.95-1~bpo12+1"
	root := driverGuest(t, debK, bpoDebs, nil)
	res, calls := runInstall(t, root, debK, "newer-kernel", installed)
	want := "VVR_BM_DRIVER=guest-newer:linux-image-amd64 6.12.95-1~bpo12+2 6.12.95-1~bpo12+1"
	if res != want {
		t.Errorf("result %q, want %q", res, want)
	}
	if strings.Contains(calls, "dpkg --refuse-downgrade") || fileExists(root, "boot/vmlinuz-"+bpoK) {
		t.Errorf("a package was installed:\n%s", calls)
	}
}

func TestInstallGoesAheadWhenTheGuestHasTheSameOlderOrNoVersion(t *testing.T) {
	t.Parallel()
	for name, installed := range map[string]string{
		"same":          "FAKE_INSTALLED=linux-image-amd64=6.12.95-1~bpo12+1",
		"older":         "FAKE_INSTALLED=linux-image-amd64=6.12.95-1~bpo12+0",
		"not installed": "FAKE_INSTALLED=",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, calls := runInstall(t, driverGuest(t, debK, bpoDebs, nil), debK, "newer-kernel", installed)
			if res != "VVR_BM_DRIVER=installed:"+bpoK || !strings.Contains(calls, "dpkg --refuse-downgrade -i ") {
				t.Errorf("result %q\n%s", res, calls)
			}
		})
	}
}

func TestDriverGuestNewerReadsTheStepResult(t *testing.T) {
	t.Parallel()
	pkg, guest, fetched, ok := driverGuestNewer("x\nVVR_BM_DRIVER=guest-newer:linux-image-amd64 1:2+b1 1:2\n")
	if !ok || pkg != "linux-image-amd64" || guest != "1:2+b1" || fetched != "1:2" {
		t.Errorf("got %q %q %q %v", pkg, guest, fetched, ok)
	}
	if _, _, _, ok := driverGuestNewer("VVR_BM_DRIVER=installed:6.8\n"); ok {
		t.Error("an installed result was read as guest-newer")
	}
}

func TestInstallScriptPassesShellcheck(t *testing.T) {
	t.Parallel()
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck is not installed")
	}
	if out, err := exec.Command(sc, "-s", "sh", filepath.Join("scripts", "bm-driver-install.sh")).CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
}
