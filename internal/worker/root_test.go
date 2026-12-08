package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const snapRoot = "btrfsvol:/dev/sda3/@/.snapshots/2/snapshot"

// suseXML is what virt-inspector prints for a SUSE guest with snapper snapshots: one operating system for the live
// root and one for the snapshot subvolume.
func suseXML(roots ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><operatingsystems>`)
	for _, r := range roots {
		b.WriteString(`<operatingsystem><root>` + r + `</root><name>linux</name><arch>x86_64</arch><distro>sles</distro>` +
			`<product_name>SUSE Linux Enterprise Server 15 SP7</product_name><major_version>15</major_version><minor_version>7</minor_version></operatingsystem>`)
	}
	b.WriteString(`</operatingsystems>`)
	return b.String()
}

func TestParseInspectorReadsTheRealRootNotTheSnapshot(t *testing.T) {
	t.Parallel()
	g, err := ParseInspector(strings.Replace(suseXML(snapRoot, "/dev/sda3"), "SP7", "SP7", 1))
	if err != nil || g.Root != "/dev/sda3" || g.Distro != "sles" {
		t.Fatalf("%+v %v", g, err)
	}
	g, err = ParseInspector(suseXML("/dev/sda3", snapRoot))
	if err != nil || g.Root != "/dev/sda3" {
		t.Fatalf("%+v %v", g, err)
	}
}

func TestParseInspectorOneRootNeedsNoRootOption(t *testing.T) {
	t.Parallel()
	g, err := ParseInspector(inspectorXML("rhel", "Red Hat Enterprise Linux 9.4 (Plow)", 9))
	if err != nil || g.Root != "" {
		t.Fatalf("one root must leave Root empty: %+v %v", g, err)
	}
	// a lone snapshot root is still the only root, so nothing is chosen
	if g, err = ParseInspector(suseXML(snapRoot)); err != nil || g.Root != "" {
		t.Fatalf("%+v %v", g, err)
	}
}

func TestParseInspectorRefusesTwoRealRoots(t *testing.T) {
	t.Parallel()
	_, err := ParseInspector(suseXML("/dev/sda3", "/dev/sda5", snapRoot))
	if help.CodeOf(err) != "guest-multi-boot" {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"/dev/sda3", "/dev/sda5"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message must name %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), ".snapshots") {
		t.Errorf("a snapshot is not a real root and must not be named: %v", err)
	}
}

func TestParseInspectorRefusesARootNameItWillNotPass(t *testing.T) {
	t.Parallel()
	_, err := ParseInspector(suseXML("/dev/sda3; reboot", snapRoot))
	if err == nil || !strings.Contains(err.Error(), "reboot") {
		t.Fatalf("err = %v", err)
	}
}

func TestChooseRootReadsOnlyAndReturnsTheRealRoot(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return suseXML(snapRoot, "/dev/sda3"), nil })
	root, err := s.ChooseRoot(context.Background(), []string{"sdb"})
	if err != nil || root != "/dev/sda3" {
		t.Fatalf("%q %v", root, err)
	}
	if !strings.Contains(r.last(), "virt-inspector") || strings.Contains(r.last(), "virt-v2v") {
		t.Errorf("the choice must come from an inspection:\n%s", r.last())
	}
	s, _ = newSession(func(string) (string, error) { return suseXML("/dev/sda3", "/dev/sda5"), nil })
	if _, err := s.ChooseRoot(context.Background(), []string{"sdb"}); help.CodeOf(err) != "guest-multi-boot" {
		t.Fatalf("err = %v", err)
	}
}

func TestStartInPlacePassesRootOnlyWhenChosen(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, false, "/dev/sda3"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "--root /dev/sda3") {
		t.Errorf("script lacks the root option:\n%s", r.last())
	}
	s, r = newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.last(), "--root") {
		t.Errorf("no root was chosen, so no option:\n%s", r.last())
	}
}

func TestStartInPlaceRefusesAnUnsafeRoot(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, false, "/dev/sda3 $(reboot)"); err == nil {
		t.Fatal("a root with a space or shell text must be refused")
	}
}

func TestStartConvertPassesRootOnlyWhenChosen(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	spec := ConvertSpec{Name: "n", SourceDevs: []string{"sdb"}, TargetDevs: []string{"vdc"}, Root: "/dev/sda3"}
	if err := s.StartConvert(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "V2V_OPTS='--root /dev/sda3'") {
		t.Errorf("script lacks the root option:\n%s", r.last())
	}
}

// fakeRemoteGuestfish stands in for guestfish in remote-control mode: --listen prints the variable the shell evals, and
// each --remote command is recorded. It answers the mount point list and the serial console result.
func fakeRemoteGuestfish(t *testing.T) (bin, rec string) {
	t.Helper()
	return fakeRemoteGuestfishMounts(t, `/boot: /dev/sda2\n/: /dev/sda3\n/boot/efi: /dev/sda1\n`)
}

// fakeRemoteGuestfishMounts is fakeRemoteGuestfish with the mount point list the guest reports (printf format).
func fakeRemoteGuestfishMounts(t *testing.T, mounts string) (bin, rec string) {
	t.Helper()
	bin = t.TempDir()
	rec = filepath.Join(bin, "gf.txt")
	body := `#!/bin/sh
printf '%s\n' "$*" >> '` + rec + `'
case "$1" in
--listen) echo "GUESTFISH_PID=1; export GUESTFISH_PID" ;;
--remote)
  case "$*" in
  *inspect-get-mountpoints*) printf '` + mounts + `' ;;
  *"cat /var/lib/v2v/serial-console.result"*) echo VVR_SERIAL_CONSOLE=already ;;
  esac ;;
esac
`
	if err := writeStub(filepath.Join(bin, "guestfish"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, rec
}

func TestFixGuestWithAChosenRootRunsThroughGuestfishNotVirtCustomize(t *testing.T) {
	t.Parallel()
	net := guestnet.Result{Write: []guestnet.File{{Path: guestnet.RenameRulePath, Mode: 0o644, Data: []byte("r\n")}}}
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{ResetRegistration: "sles", Root: "/dev/sda3", Net: net}); err != nil {
		t.Fatal(err)
	}
	bin, args := fakeVirtCustomize(t)
	gbin, rec := fakeRemoteGuestfish(t)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+gbin+":"+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(args); err == nil {
		t.Error("virt-customize has no option to choose a root and must not run for a guest with a chosen root")
	}
	b, _ := os.ReadFile(rec)
	got := string(b)
	for _, want := range []string{
		"--listen", "-a /dev/vdb",
		"--remote -- mount /dev/sda3 /\n",
		"--remote -- mount /dev/sda2 /boot\n",
		"--remote -- mount /dev/sda1 /boot/efi\n",
		"--remote -- upload /tmp/vvr-guest-fix.sh /tmp/vvr-guest-fix.sh\n",
		"--remote -- sh RESET_REGISTRATION='sles' sh /tmp/vvr-guest-fix.sh\n",
		"--remote -- rm-rf /tmp/vvr-guest-fix.sh\n",
		"--remote -- chmod 0644 " + guestnet.RenameRulePath + "\n",
		"--remote -- -selinux-relabel",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("guestfish record lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "mount /dev/sda3 /\n") > strings.Index(got, "mount /dev/sda2 /boot\n") || strings.Index(got, "mount /dev/sda2 /boot\n") > strings.Index(got, "mount /dev/sda1 /boot/efi") {
		t.Errorf("the root must be mounted before /boot, and /boot before /boot/efi:\n%s", got)
	}
	if strings.Index(got, "sh RESET_REGISTRATION") > strings.Index(got, "cat /var/lib/v2v/serial-console.result") {
		t.Errorf("the serial console result is read after the fix runs:\n%s", got)
	}
}

func TestFixGuestWithNoChosenRootStillUsesVirtCustomizeOnly(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err != nil {
		t.Fatal(err)
	}
	bin, args := fakeVirtCustomize(t)
	gbin, rec := fakeRemoteGuestfish(t)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+gbin+":"+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(args); err != nil {
		t.Error("virt-customize must run for a guest with one root")
	}
	if _, err := os.Stat(rec); err == nil {
		t.Error("guestfish must not run for a guest with one root")
	}
	if strings.Contains(r.last(), "--root") {
		t.Error("virt-customize has no --root option")
	}
}

func TestFixGuestRefusesAnUnsafeRoot(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Root: "/dev/sda3'; reboot; '"}); err == nil {
		t.Fatal("an unsafe root must be refused")
	}
}

// fakeGuestfish records its arguments and standard input, and prints one line per command so the script's tail works.
func fakeGuestfish(t *testing.T) (bin, rec string) {
	t.Helper()
	bin = t.TempDir()
	rec = filepath.Join(bin, "rec.txt")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + rec + "'\ncat >> '" + rec + "'\n"
	if err := writeStub(filepath.Join(bin, "guestfish"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, rec
}

func runReadScript(t *testing.T, script string) string {
	t.Helper()
	bin, rec := fakeGuestfish(t)
	// the fake leaves no tar behind, so the script stops after the launch; the record is what is read
	// the script works in /scratch on the worker; the test gives it a folder of its own
	cmd := exec.Command("bash", "-c", strings.ReplaceAll(script, "/scratch", t.TempDir()))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	_, _ = cmd.CombinedOutput()
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadGuestNetMountsTheChosenRootInsteadOfInspecting(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "cloud-init false\nfiles\n", nil })
	if _, err := s.ReadGuestNet(context.Background(), "vdb", "/dev/sda3"); err != nil {
		t.Fatal(err)
	}
	got := runReadScript(t, r.last())
	if strings.Contains(got, "\n-i\n") || !strings.Contains(got, "run\nmount-ro /dev/sda3 /\n") {
		t.Errorf("guestfish must mount the chosen root, not inspect:\n%s", got)
	}
	s, r = newSession(func(string) (string, error) { return "cloud-init false\nfiles\n", nil })
	if _, err := s.ReadGuestNet(context.Background(), "vdb", ""); err != nil {
		t.Fatal(err)
	}
	if got := runReadScript(t, r.last()); !strings.Contains(got, "\n-i\n") || strings.Contains(got, "mount-ro") {
		t.Errorf("with no chosen root guestfish inspects as before:\n%s", got)
	}
}

func TestReadGuestNetMountsABtrfsSubvolumeRoot(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "cloud-init false\nfiles\n", nil })
	if _, err := s.ReadGuestNet(context.Background(), "vdb", "btrfsvol:/dev/sda3/@"); err != nil {
		t.Fatal(err)
	}
	if got := runReadScript(t, r.last()); !strings.Contains(got, "mount-vfs ro,subvol=@ btrfs /dev/sda3 /\n") {
		t.Errorf("guestfish must mount the subvolume:\n%s", got)
	}
}

// A guest whose mount point list ends with / (or starts with it) must not fail the mount loop: the loop's own exit
// status leaked out of a pipeline under pipefail and stopped the script for every SUSE guest.
func TestFixGuestWithAChosenRootSucceedsWhateverPlaceTheRootMountPointHasInTheList(t *testing.T) {
	t.Parallel()
	for name, mounts := range map[string]string{
		"root last":  `/boot: /dev/sda2\n/boot/efi: /dev/sda1\n/: /dev/sda3\n`,
		"root first": `/: /dev/sda3\n/boot: /dev/sda2\n/boot/efi: /dev/sda1\n`,
		"root only":  `/: /dev/sda3\n`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, r := newSession(func(string) (string, error) { return "", nil })
			if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{ResetRegistration: "sles", Root: "/dev/sda3"}); err != nil {
				t.Fatal(err)
			}
			bin, _ := fakeVirtCustomize(t)
			gbin, rec := fakeRemoteGuestfishMounts(t, mounts)
			cmd := exec.Command("bash", "-c", r.last())
			cmd.Env = append(os.Environ(), "PATH="+gbin+":"+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, out)
			}
			b, _ := os.ReadFile(rec)
			got := string(b)
			if strings.Count(got, "--remote -- mount ") != strings.Count(mounts, `\n`) {
				t.Errorf("%s: wrong mounts:\n%s", name, got)
			}
			if strings.Contains(mounts, "/boot") && strings.Index(got, "mount /dev/sda2 /boot\n") > strings.Index(got, "mount /dev/sda1 /boot/efi") {
				t.Errorf("%s: /boot must be mounted before /boot/efi:\n%s", name, got)
			}
			if !strings.Contains(got, "--remote -- sh RESET_REGISTRATION='sles'") {
				t.Errorf("%s: the fix did not run:\n%s", name, got)
			}
		})
	}
}
