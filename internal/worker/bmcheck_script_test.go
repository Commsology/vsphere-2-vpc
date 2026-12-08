package worker

import (
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const espGUID = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"

// bmFakeGuestfish stands in for guestfish. It serves one fixture: a root tree, an EFI partition tree and a partition table.
// It refuses to run without --ro and answers only commands that read, and it logs every call, so a test can see what the
// script asked for. A command that could write is logged as WRITE-OR-UNKNOWN and fails the run.
const bmFakeGuestfish = `#!/bin/sh
echo "ARGS $*" >> "$FAKE_LOG"
ro=0
insp=0
for a in "$@"; do [ "$a" = --ro ] && ro=1; [ "$a" = -i ] && insp=1; done
if [ $ro != 1 ]; then echo "NOT-READ-ONLY" >> "$FAKE_LOG"; exit 99; fi
cur=root
# The commands carry globs (/etc/default/grub.d/*.cfg) for the fake to expand against the fixture, never against the
# real machine's file system, which on a CI runner has files of its own there.
set -f
while IFS= read -r line; do
  ign=0
  case $line in -*) ign=1; line=${line#-} ;; esac
  set -- $line
  [ $# -gt 0 ] || continue
  cmd=$1; shift
  echo "CMD $cmd $*" >> "$FAKE_LOG"
  base=$FAKE/$cur
  fail() { [ $ign = 1 ] || exit 1; }
  case $cmd in
  run) if [ $insp = 1 ]; then echo "libguestfs: error: run: the appliance is already launched by -i" >&2; echo "RUN-WITH-INSPECT" >> "$FAKE_LOG"; exit 1; fi ;;
  mount-ro) if [ "$1" = "$FAKE_ESP_DEV" ]; then cur=esp; else cur=root; fi ;;
  mount-vfs) cur=root ;;
  echo)
    if [ -n "$FAKE_FAIL_NET" ] && [ "${1}" = "@@x" ]; then echo "libguestfs: error: launch: appliance died, secret-free reason" >&2; exit 1; fi
    echo "$*" ;;
  part-get-parttype) cat "$FAKE/parttype" ;;
  list-partitions) for n in $(cat "$FAKE/parts"); do echo "/dev/sda$n"; done ;;
  part-get-gpt-type) if [ "$(cat "$FAKE/parttype")" = gpt ] && [ -f "$FAKE/gpt-$2" ]; then cat "$FAKE/gpt-$2"; else fail; fi ;;
  part-get-mbr-id) if [ -f "$FAKE/mbr-$2" ]; then cat "$FAKE/mbr-$2"; else fail; fi ;;
  exists) if [ -e "$base$1" ]; then echo true; else echo false; fi ;;
  glob-expand) set +f; for g in $base$1; do [ -e "$g" ] && echo "${g#"$base"}"; done; set -f; true ;;
  ls) if [ -d "$base$1" ]; then ls -1 "$base$1"; else fail; fi ;;
  cat) if [ -n "$FAKE_FAIL_MODULES" ]; then echo "libguestfs: error: cat: cannot read the modules" >&2; exit 1; fi
    if [ -f "$base$1" ]; then cat "$base$1"; else fail; fi ;;
  find) if [ -d "$base$1" ]; then (cd "$base$1" && find . -mindepth 1 | sed 's#^\./##'); else fail; fi ;;
  tar-out) if [ -d "$base$1" ]; then tar -C "$base$1" -cf "$2" .; else fail; fi ;;
  filesize) if [ -f "$base$1" ]; then wc -c < "$base$1" | tr -d ' '; else fail; fi ;;
  download) if [ -f "$base$1" ]; then cp "$base$1" "$2"; else fail; fi ;;
  *) echo "WRITE-OR-UNKNOWN $cmd" >> "$FAKE_LOG"; exit 99 ;;
  esac
done
`

const bmFakeAptGet = `#!/bin/sh
echo "apt-get $*" >> "$FAKE_LOG"
for a; do case "$a" in Dir::Etc::sourcelist=*) cat "${a#*=}" >> "$FAKE_LOG" ;; esac; done
case "$*" in *" update") [ -z "$FAKE_APT_FAIL" ] || exit 100 ;; esac
exit 0
`

// bmFakeAptCache prints the policy of a package as apt does: a candidate and a version table with the source of each.
// FAKE_APT_<package with - and . as _> holds the suite the candidate comes from, or nothing for an unknown package.
const bmFakeAptCache = `#!/bin/sh
echo "apt-cache $*" >> "$FAKE_LOG"
for a; do pkg=$a; done
var=FAKE_APT_$(echo "$pkg" | tr '.+-' '___')
eval "suite=\${$var-}"
echo "$pkg:"
if [ -z "$suite" ]; then
  echo "  Installed: (none)"
  echo "  Candidate: (none)"
  echo "  Version table:"
else
  echo "  Installed: (none)"
  echo "  Candidate: 1:6.1.0"
  echo "  Version table:"
  echo "     1:6.1.0 500"
  echo "        500 http://mirror.example/debian $suite/main amd64 Packages"
fi
`

type bmFixture struct {
	dir, log, device string
	env              []string
}

// newBMFixture makes the fixture directory, a fake device file and the fake tools. files maps a path in the guest's root
// to its text; the partition table has partitions 1 to 3.
func newBMFixture(t *testing.T, parttype string, esp map[string]string, files map[string]string) *bmFixture {
	t.Helper()
	dir := t.TempDir()
	f := &bmFixture{dir: dir, log: filepath.Join(dir, "log"), device: filepath.Join(dir, "disk.img")}
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(f.device, "the boot disk of the guest")
	fx := filepath.Join(dir, "fx")
	write(filepath.Join(fx, "parttype"), parttype+"\n")
	write(filepath.Join(fx, "parts"), "1\n2\n3\n")
	if parttype == "gpt" {
		write(filepath.Join(fx, "gpt-1"), "21686148-6449-6E6F-744E-656564454649\n")
		write(filepath.Join(fx, "gpt-2"), espGUID+"\n")
		write(filepath.Join(fx, "gpt-3"), "0FC63DAF-8483-4772-8E79-3D69D8477DE4\n")
	}
	if parttype == "msdos" {
		write(filepath.Join(fx, "mbr-1"), "131\n")
	}
	for p, s := range esp {
		write(filepath.Join(fx, "esp", p), s)
	}
	if err := os.MkdirAll(filepath.Join(fx, "esp"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, s := range files {
		write(filepath.Join(fx, "root", p), s)
	}
	if err := os.MkdirAll(filepath.Join(fx, "root"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := writeStub(filepath.Join(bin, "guestfish"), []byte(bmFakeGuestfish), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeStub(filepath.Join(bin, "apt-get"), []byte(bmFakeAptGet), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeStub(filepath.Join(bin, "apt-cache"), []byte(bmFakeAptCache), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = append(os.Environ(), "FAKE="+fx, "FAKE_LOG="+f.log, "FAKE_ESP_DEV=/dev/sda2", "PATH="+bin+":"+os.Getenv("PATH"))
	return f
}

func (f *bmFixture) run(t *testing.T, extra ...string) string {
	t.Helper()
	script, err := scripts.ReadFile("scripts/bm-check.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(append(f.env, "DEVS="+f.device), extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		logged, _ := os.ReadFile(f.log)
		t.Fatalf("script failed: %v\n%s\nlog:\n%s", err, out, logged)
	}
	return string(out)
}

func (f *bmFixture) logText(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(f.log)
	return string(b)
}

func ubuntuFiles() map[string]string {
	return map[string]string{
		"lib/modules/6.8.0-100-generic/modules.dep":     "kernel/fs/ext4/ext4.ko.zst:\n",
		"lib/modules/6.8.0-139-generic/modules.dep":     "kernel/drivers/nvme/host/nvme.ko.zst:\nkernel/drivers/pci/controller/vmd.ko.zst:\n",
		"lib/modules/6.8.0-139-generic/modules.builtin": "kernel/drivers/net/virtio_net.ko\n",
		"lib/modules/6.8.0-100-generic/modules.builtin": "",
		"etc/fstab": "# <file system> <mount point> <type> <options> <dump> <pass>\nLABEL=cloudimg-rootfs / ext4 discard 0 1\nUUID=1234-ABCD /boot/efi vfat umask=0077 0 1\n",
	}
}

var goodESP = map[string]string{"EFI/BOOT/BOOTX64.EFI": "x", "EFI/ubuntu/shimx64.efi": "x"}

func TestBMCheckReadsTheDefaultKernelAndItsDrivers(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, ubuntuFiles())
	facts, err := ParseBareMetalFacts(f.run(t))
	if err != nil {
		t.Fatal(err)
	}
	if facts.Kernel != "6.8.0-139-generic" {
		t.Errorf("kernel %q: the highest version is the default entry", facts.Kernel)
	}
	if facts.HasIonic || !facts.HasVMD {
		t.Errorf("ionic %v vmd %v", facts.HasIonic, facts.HasVMD)
	}
	if facts.EFI != "fallback" || len(facts.FstabDevices) != 0 {
		t.Errorf("efi %q fstab %v", facts.EFI, facts.FstabDevices)
	}
}

func TestBMCheckFindsIonicBuiltInOrAsAModule(t *testing.T) {
	t.Parallel()
	files := ubuntuFiles()
	files["lib/modules/6.8.0-139-generic/modules.builtin"] = "kernel/drivers/net/ethernet/pensando/ionic/ionic.ko\n"
	facts, err := ParseBareMetalFacts(newBMFixture(t, "gpt", goodESP, files).run(t))
	if err != nil || !facts.HasIonic {
		t.Fatalf("built in: %+v %v", facts, err)
	}
	files = ubuntuFiles()
	files["lib/modules/6.8.0-139-generic/modules.dep"] += "kernel/drivers/net/ethernet/pensando/ionic/ionic.ko.zst: kernel/lib/x.ko.zst\n"
	facts, err = ParseBareMetalFacts(newBMFixture(t, "gpt", goodESP, files).run(t))
	if err != nil || !facts.HasIonic {
		t.Fatalf("module: %+v %v", facts, err)
	}
	// ionic_foo is a different driver.
	files = ubuntuFiles()
	files["lib/modules/6.8.0-139-generic/modules.dep"] += "kernel/drivers/net/ionic_lite.ko.zst:\n"
	facts, _ = ParseBareMetalFacts(newBMFixture(t, "gpt", goodESP, files).run(t))
	if facts.HasIonic {
		t.Error("a module whose name only starts with ionic counts as ionic")
	}
}

func TestBMCheckSeesNoEFIPartition(t *testing.T) {
	t.Parallel()
	// An MBR disk with a Linux partition and nothing of type EFI: a BIOS guest.
	bios, err := ParseBareMetalFacts(newBMFixture(t, "msdos", nil, ubuntuFiles()).run(t))
	if err != nil || bios.EFI != "none" {
		t.Fatalf("mbr: %+v %v", bios, err)
	}
	// A GPT disk whose BIOS boot partition is not an EFI system partition.
	f := newBMFixture(t, "gpt", goodESP, ubuntuFiles())
	os.WriteFile(filepath.Join(f.dir, "fx", "gpt-2"), []byte("0FC63DAF-8483-4772-8E79-3D69D8477DE4\n"), 0o644)
	got, err := ParseBareMetalFacts(f.run(t))
	if err != nil || got.EFI != "none" {
		t.Fatalf("gpt without esp: %+v %v", got, err)
	}
}

func TestBMCheckTellsFallbackFromLoaderFromEmpty(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		esp  map[string]string
		want string
	}{
		{"fallback in any case", map[string]string{"efi/boot/bootx64.efi": "x"}, "fallback"},
		{"guest's own shim", map[string]string{"EFI/ubuntu/shimx64.efi": "x"}, "loader"},
		{"guest's own grub", map[string]string{"EFI/redhat/GRUBX64.EFI": "x"}, "loader"},
		{"empty", map[string]string{"EFI/Microsoft/Boot/bootmgfw.efi": "x"}, "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			facts, err := ParseBareMetalFacts(newBMFixture(t, "gpt", c.esp, ubuntuFiles()).run(t))
			if err != nil || facts.EFI != c.want {
				t.Errorf("%s: %+v %v, want %s", c.name, facts, err, c.want)
			}
		})
	}
}

func TestBMCheckListsFstabEntriesNamedByDevice(t *testing.T) {
	t.Parallel()
	files := ubuntuFiles()
	files["etc/fstab"] = "# /dev/sda9 is a comment\n/dev/vda1 / ext4 defaults 0 1\nUUID=1 /boot ext4 defaults 0 2\n/dev/nvme0n1p2\t/data xfs defaults 0 2\n/dev/mapper/vg-root /var ext4 defaults 0 2\n/dev/disk/by-uuid/9 /x ext4 defaults 0 2\n/dev/sdb swap swap sw 0 0\n"
	facts, err := ParseBareMetalFacts(newBMFixture(t, "gpt", goodESP, files).run(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(facts.FstabDevices, ","); got != "/dev/vda1,/dev/nvme0n1p2,/dev/sdb" {
		t.Errorf("devices named by device name: %s", got)
	}
}

func TestBMCheckNeverWritesTheDevice(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, ubuntuFiles())
	sum := func() [32]byte { b, _ := os.ReadFile(f.device); return sha256.Sum256(b) }
	before := sum()
	f.run(t, "PKGS=linux-modules-extra-{kernel}")
	if sum() != before {
		t.Error("the device changed")
	}
	log := f.logText(t)
	if strings.Contains(log, "NOT-READ-ONLY") || strings.Contains(log, "WRITE-OR-UNKNOWN") {
		t.Errorf("a guestfish run was not read only or asked for a command that is not a read:\n%s", log)
	}
	if !strings.Contains(log, "ARGS --ro") || strings.Contains(log, "-a "+f.device+" --ro") {
		t.Errorf("--ro must lead every guestfish call:\n%s", log)
	}
	if n := strings.Count(log, "ARGS "); n != strings.Count(log, "ARGS --ro") || n < 4 {
		t.Errorf("%d guestfish calls, %d read only:\n%s", n, strings.Count(log, "ARGS --ro"), log)
	}
}

func TestBMCheckGivesTheChosenRootToGuestfish(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, ubuntuFiles())
	f.run(t, "ROOT=/dev/sda3")
	log := f.logText(t)
	if !strings.Contains(log, "CMD mount-ro /dev/sda3 /") {
		t.Errorf("the chosen root was not mounted:\n%s", log)
	}
	if strings.Contains(log, "ARGS --ro -i") {
		t.Error("guestfish inspected the guest although a root was chosen")
	}
}

func TestBMCheckScriptPassesShellcheck(t *testing.T) {
	t.Parallel()
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck is not installed")
	}
	if out, err := exec.Command(sc, "-s", "sh", filepath.Join("scripts", "bm-check.sh")).CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
	// the probe is shellchecked with the shared mirror snippet in front of it, as the worker runs it
	probe, _ := mirrorScript("bm-pkg-probe.sh")
	cmd := exec.Command(sc, "-s", "sh", "-")
	cmd.Stdin = strings.NewReader(probe)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
	if out, err := exec.Command(sc, "-s", "sh", filepath.Join("scripts", "apt-mirror.sh")).CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
}

func aptFiles() map[string]string {
	files := ubuntuFiles()
	files["etc/apt/sources.list"] = "deb http://archive.ubuntu.com/ubuntu noble main\n"
	files["usr/share/keyrings/ubuntu-archive-keyring.gpg"] = "k"
	return files
}

func decodeAptLine(t *testing.T, out, key string) map[string][]byte {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if w := strings.Fields(l); len(w) == 2 && w[0] == key {
			m, err := untarApt(w[1], "")
			if err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	return nil
}

// The script only reads the guest's apt settings; it asks apt nothing, so nothing in it contacts a host.
func TestBMCheckHandsOverTheGuestsAptSettingsAndRunsNoApt(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, aptFiles())
	out := f.run(t, "PKGS=linux-modules-extra-{kernel}")
	if got := decodeAptLine(t, out, "apt-etc"); string(got["sources.list"]) != "deb http://archive.ubuntu.com/ubuntu noble main\n" {
		t.Errorf("apt-etc: %v", got)
	}
	if got := decodeAptLine(t, out, "apt-keys"); string(got["ubuntu-archive-keyring.gpg"]) != "k" {
		t.Errorf("apt-keys: %v", got)
	}
	if strings.Contains(f.logText(t), "apt-get") || strings.Contains(f.logText(t), "apt-cache") {
		t.Error("the script ran apt")
	}
}

func TestBMCheckReadsAptOnlyWhenPackagesAreNeeded(t *testing.T) {
	t.Parallel()
	files := aptFiles()
	files["lib/modules/6.8.0-139-generic/modules.dep"] += "kernel/drivers/net/ethernet/pensando/ionic/ionic.ko.zst:\n"
	f := newBMFixture(t, "gpt", goodESP, files)
	if out := f.run(t, "PKGS=linux-modules-extra-{kernel}"); strings.Contains(out, "apt-etc") || strings.Contains(f.logText(t), "tar-out") {
		t.Error("apt settings were read although the kernel has the driver")
	}
	f = newBMFixture(t, "gpt", goodESP, aptFiles())
	if out := f.run(t); strings.Contains(out, "apt-etc") {
		t.Error("apt settings were read with no package asked about")
	}
}

// probeStubs puts the fakes the driver fetch tests use in front of the fixture's tools: apt-get, curl (FAKE_MIRROR_UP says
// IBM's mirror answers) and the given timeout.
func probeStubs(f *bmFixture, timeout string) {
	bin := filepath.Join(f.dir, "bin")
	writeStub(filepath.Join(bin, "apt-get"), []byte(fetchFakeAptGet), 0o755)
	writeStub(filepath.Join(bin, "timeout"), []byte(timeout), 0o755)
	writeStub(filepath.Join(bin, "curl"), []byte(fetchFakeCurl), 0o755)
}

// runProbeOn runs bm-pkg-probe.sh, with the shared mirror snippet in front as the worker sends it, on the tree the control
// side sends.
func runProbeOn(t *testing.T, tree map[string][]byte, pkgs string, env ...string) fetchRun {
	t.Helper()
	f := newBMFixture(t, "gpt", nil, nil)
	probeStubs(f, fakeTimeout)
	b64, err := packTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	return runProbeIn(t, f, b64, pkgs, env...)
}

// runProbeIn runs the probe in a fixture whose stubs are in place, on a tree already packed.
func runProbeIn(t *testing.T, f *bmFixture, b64, pkgs string, env ...string) fetchRun {
	t.Helper()
	script, err := mirrorScript("bm-pkg-probe.sh")
	if err != nil {
		t.Fatal(err)
	}
	r := fetchRun{aptDir: filepath.Join(f.dir, "aptdir")}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(append(f.env, "PKGS="+pkgs, "APT_DIR="+r.aptDir), env...)
	cmd.Stdin = strings.NewReader(b64)
	o, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	r.out, r.log, r.logPath = string(o), f.logText(t), f.log
	return r
}

func runProbe(t *testing.T, tree map[string][]byte, pkgs string, env ...string) (out string, log string, aptDir string) {
	t.Helper()
	r := runProbeOn(t, tree, pkgs, env...)
	return r.out, r.log, r.aptDir
}

func TestProbeVerifiesSignaturesAndUsesOnlyItsPrivateDirectory(t *testing.T) {
	t.Parallel()
	tree := map[string][]byte{"etc/apt/sources.list": []byte("deb http://archive.ubuntu.com/ubuntu noble main\n"), "usr/share/keyrings/k.gpg": []byte("k")}
	out, log, aptDir := runProbe(t, tree, "linux-modules-extra-6.8.0-139-generic linux-image-amd64@backports linux-image-other@backports",
		"FAKE_APT_linux_modules_extra_6_8_0_139_generic=noble", "FAKE_APT_linux_image_amd64=bookworm", "FAKE_APT_linux_image_other=bookworm-backports")
	for _, want := range []string{"pkg linux-modules-extra-6.8.0-139-generic yes", "pkg linux-image-amd64@backports no", "pkg linux-image-other@backports yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(log, "\n") {
		if !strings.HasPrefix(l, "apt-get") && !strings.HasPrefix(l, "apt-cache") {
			continue
		}
		for _, want := range []string{"Dir::Etc::sourcelist=" + aptDir, "Dir::State=" + aptDir, "APT::Get::AllowUnauthenticated=false", "Acquire::AllowInsecureRepositories=false", "Acquire::AllowDowngradeToInsecureRepositories=false", "Acquire::http::AllowRedirect=false"} {
			if !strings.Contains(l, want) {
				t.Errorf("apt call lacks %q: %s", want, l)
			}
		}
		for _, bad := range []string{"AllowUnauthenticated=true", "trusted=yes", "AllowInsecureRepositories=true"} {
			if strings.Contains(l, bad) {
				t.Errorf("apt call has %q", bad)
			}
		}
	}
	if _, err := os.Stat(aptDir); err == nil {
		t.Error("the private apt directory was left behind")
	}
}

func TestProbeReportsEveryPackageUnavailableWhenAptCannotRefresh(t *testing.T) {
	t.Parallel()
	out, _, _ := runProbe(t, map[string][]byte{"etc/apt/sources.list": []byte("deb http://archive.ubuntu.com/ubuntu noble main\n")}, "linux-modules-extra-6.8.0-139-generic",
		"FAKE_APT_FAIL=1", "FAKE_APT_linux_modules_extra_6_8_0_139_generic=noble")
	if !strings.Contains(out, "pkg linux-modules-extra-6.8.0-139-generic no") {
		t.Errorf("%s", out)
	}
}

func TestBMCheckReportsOverLimitInsteadOfSendingAHugeAptTree(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, aptFiles())
	out := f.run(t, "PKGS=linux-modules-extra-{kernel}", "APT_MAX=10")
	if !strings.Contains(out, "apt-etc over-limit\n") || !strings.Contains(out, "apt-keys over-limit\n") {
		t.Errorf("over limit not reported:\n%s", out)
	}
	if strings.Contains(out, "apt-etc H4sI") {
		t.Error("the tar was sent although over the limit")
	}
}

// bm-check.sh builds a skeleton of the guest, empty files and folders at the paths guest-fix.sh's probe tests, and runs
// the probe on it, so the check and the fix cannot disagree on what the guest uses.
func netToolOf(t *testing.T, files map[string]string) string {
	t.Helper()
	all := ubuntuFiles()
	for k, v := range files {
		all[k] = v
	}
	f := newBMFixture(t, "gpt", goodESP, all)
	fix, _ := scripts.ReadFile("scripts/guest-fix.sh")
	for _, l := range strings.Split(f.run(t, "FIX_SCRIPT="+string(fix)), "\n") {
		if v, ok := strings.CutPrefix(l, "net-tool "); ok {
			return v
		}
	}
	return "no net-tool line"
}

func TestBMCheckRunsTheFixScriptsProbeOnASkeletonOfTheGuest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"netplan":        {map[string]string{"etc/netplan/50-cloud-init.yaml": "x"}, "netplan"},
		"networkmanager": {map[string]string{"etc/NetworkManager/NetworkManager.conf": "x"}, "networkmanager"},
		"ifupdown":       {map[string]string{"etc/network/interfaces": "x"}, "ifupdown"},
		"networkd":       {map[string]string{"usr/lib/systemd/system/systemd-networkd.service": "x"}, "networkd"},
		"ifupdown with networkd files": {map[string]string{"etc/network/interfaces": "x", "etc/systemd/network/10-a.network": "x",
			"usr/lib/systemd/system/systemd-networkd.service": "x"}, "networkd"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := netToolOf(t, c.files); got != c.want {
				t.Errorf("%s: %q, want %q", name, got, c.want)
			}
		})
	}
	if got := netToolOf(t, map[string]string{"usr/sbin/wicked": "x"}); !strings.HasPrefix(got, "unsupported:") || !strings.Contains(got, "wicked") {
		t.Errorf("wicked: %q", got)
	}
	if got := netToolOf(t, nil); !strings.HasPrefix(got, "unsupported:") {
		t.Errorf("nothing: %q", got)
	}
}

// A launch or root mount that fails is not a guest with no network tool: the check says the disk could not be read.
func TestBMCheckSaysTheDiskCouldNotBeReadWhenGuestfishFailsOnTheNetworkProbe(t *testing.T) {
	t.Parallel()
	all := ubuntuFiles()
	all["etc/netplan/50-cloud-init.yaml"] = "x"
	f := newBMFixture(t, "gpt", goodESP, all)
	fix, _ := scripts.ReadFile("scripts/guest-fix.sh")
	out := f.run(t, "FIX_SCRIPT="+string(fix), "FAKE_FAIL_NET=1")
	if !strings.Contains(out, "net-tool unsupported:the guest's disk could not be read: ") || !strings.Contains(out, "appliance died") {
		t.Errorf("got:\n%s", out)
	}
	if strings.Contains(out, "none of netplan") {
		t.Errorf("a read failure was reported as a missing tool:\n%s", out)
	}
}

func TestBMCheckFailsWhenGuestfishCannotReadTheModuleLists(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, ubuntuFiles())
	script, _ := scripts.ReadFile("scripts/bm-check.sh")
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(append(f.env, "DEVS="+f.device), "FAKE_FAIL_MODULES=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "the guest's kernel modules could not be read") || strings.Contains(string(out), "module ionic") {
		t.Errorf("%v\n%s", err, out)
	}
}

// Every path the probe looks at is one bm-check.sh puts in the skeleton.
func TestBMCheckSkeletonCoversEveryPathTheProbeTests(t *testing.T) {
	t.Parallel()
	fix, _ := scripts.ReadFile("scripts/guest-fix.sh")
	check, _ := scripts.ReadFile("scripts/bm-check.sh")
	s := string(fix)
	probe := s[strings.Index(s, "bm_net_tool() {"):strings.Index(s, "# BM_PROBE")]
	paths := regexp.MustCompile(`"\$R(/[^"]+)"`).FindAllStringSubmatch(probe, -1)
	if len(paths) < 6 {
		t.Fatalf("found only %d paths in the probe", len(paths))
	}
	for _, m := range paths {
		if !strings.Contains(string(check), strings.TrimSuffix(m[1], "/*.network")) {
			t.Errorf("bm-check.sh does not look for %s", m[1])
		}
	}
}
