package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
)

func tarGz(t *testing.T, files []guestnet.File) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(f.Path, "/"), Mode: f.Mode, Size: int64(len(f.Data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(f.Data)
	}
	tw.Close()
	gz.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func untarB64(t *testing.T, b64 string) map[string]*tar.Header {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]*tar.Header{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			got[h.Name] = h
		}
	}
}

func TestGuestNetSelectOnFakeEtc(t *testing.T) {
	t.Parallel()
	etc := t.TempDir()
	writeFile(t, etc, "netplan/50-cloud-init.yaml", "network:\n  ethernets:\n    eth0:\n      match:\n        macaddress: 00:50:56:AB:CD:EF\n")
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\nHWADDR=\"00:50:56:ab:cd:ef\"\n")
	writeFile(t, etc, "licence/app.lic", "host=00:50:56:ab:cd:ef\n")
	writeFile(t, etc, "hosts", "127.0.0.1 localhost\n")
	os.Chmod(filepath.Join(etc, "netplan/50-cloud-init.yaml"), 0o600)
	os.Chmod(filepath.Join(etc, "sysconfig/network-scripts/ifcfg-eth0"), 0o644)
	sel, err := scripts.ReadFile("scripts/guest-net-select.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(sel))
	cmd.Env = append(os.Environ(), "ETC="+etc)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var macs []string
	files := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "mac ") {
			macs = append(macs, l)
		}
		if l == "files" {
			files = i
		}
	}
	for _, want := range []string{"mac /etc/netplan/50-cloud-init.yaml 00:50:56:AB:CD:EF", `mac /etc/sysconfig/network-scripts/ifcfg-eth0 00:50:56:ab:cd:ef`, "mac /etc/licence/app.lic 00:50:56:ab:cd:ef"} {
		found := false
		for _, m := range macs {
			found = found || m == want
		}
		if !found {
			t.Errorf("missing %q in %q", want, macs)
		}
	}
	if len(macs) != 3 {
		t.Errorf("mac lines = %q", macs)
	}
	if files < 0 || files != len(lines)-2 {
		t.Fatalf("want the files line then one tar line:\n%s", out)
	}
	got := untarB64(t, lines[files+1])
	if h := got["etc/netplan/50-cloud-init.yaml"]; h == nil || h.Mode&0o777 != 0o600 {
		t.Errorf("netplan file: %+v", h)
	}
	if h := got["etc/sysconfig/network-scripts/ifcfg-eth0"]; h == nil || h.Mode&0o777 != 0o644 {
		t.Errorf("ifcfg file: %+v", h)
	}
	if len(got) != 2 {
		t.Errorf("tar holds %d files, want the netplan and ifcfg files only", len(got))
	}
}

const readOutput = "cloud-init true\n" +
	"link /etc/systemd/system/cloud-init.target.wants/cloud-init-local.service true\n" +
	"link /etc/systemd/system/multi-user.target.wants/cloud-init.service false\n" +
	"masked /etc/systemd/system/cloud-init.target\n" +
	"mac /etc/netplan/50.yaml 00:50:56:AB:CD:EF\n" +
	"mac /etc/licence/app.lic 00:50:56:ab:cd:ef\n" +
	"files\n"

func TestReadGuestNetParsesOutput(t *testing.T) {
	t.Parallel()
	b64 := tarGz(t, []guestnet.File{{Path: "/etc/netplan/50.yaml", Mode: 0o600, Data: []byte("network: {}\n")}})
	s, _ := newSession(func(string) (string, error) { return readOutput + b64 + "\n", nil })
	g, err := s.ReadGuestNet(context.Background(), "vdb", "")
	if err != nil {
		t.Fatal(err)
	}
	if !g.CloudInitInstalled {
		t.Error("cloud-init is installed")
	}
	if len(g.Links) != 1 || g.Links[0] != "/etc/systemd/system/cloud-init.target.wants/cloud-init-local.service" {
		t.Errorf("links = %q", g.Links)
	}
	if len(g.Masked) != 1 || g.Masked[0] != "/etc/systemd/system/cloud-init.target" {
		t.Errorf("masked = %q", g.Masked)
	}
	if len(g.Refs) != 2 || g.Refs[0] != (guestnet.MACRef{Path: "/etc/netplan/50.yaml", MAC: "00:50:56:ab:cd:ef"}) || g.Refs[1].Path != "/etc/licence/app.lic" {
		t.Errorf("refs = %+v", g.Refs)
	}
	if len(g.Files) != 1 || g.Files[0].Path != "/etc/netplan/50.yaml" || g.Files[0].Mode != 0o600 || string(g.Files[0].Data) != "network: {}\n" {
		t.Errorf("files = %+v", g.Files)
	}
	s, _ = newSession(func(string) (string, error) { return "cloud-init false\nfiles\n\n", nil })
	g, err = s.ReadGuestNet(context.Background(), "vdb", "")
	if err != nil || g.CloudInitInstalled || len(g.Files) != 0 || len(g.Refs) != 0 {
		t.Errorf("%+v %v", g, err)
	}
	s, _ = newSession(func(string) (string, error) { return "nonsense\n", nil })
	if _, err := s.ReadGuestNet(context.Background(), "vdb", ""); err == nil {
		t.Error("output without the files line must be an error")
	}
}

func TestReadGuestNetPassesBootDev(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "cloud-init false\nfiles\n", nil })
	if _, err := s.ReadGuestNet(context.Background(), "vdb", ""); err != nil {
		t.Fatal(err)
	}
	got := r.last()
	for _, want := range []string{"BOOT_DEV='/dev/vdb'", "SELECT_SCRIPT='", "guestfish --ro", "tar-out /etc", "is-file /usr/bin/cloud-init", "/scratch/v2v-etc", "is-symlink"} {
		if !strings.Contains(got, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	// The links are probed in guestfish, before the copy of /etc loses its links.
	if !strings.Contains(got, "PROBES='"+strings.Join(guestnet.CloudInitProbes, " ")+"'") {
		t.Errorf("the probes are not passed to the script")
	}
	if !strings.Contains(got, "MASKS='"+strings.Join(guestnet.CloudInitMaskPaths, " ")+"'") || !strings.Contains(got, "/dev/null") {
		t.Errorf("the mask paths are not passed to the script, or it does not check for /dev/null")
	}
	// The masks are read from the copy before its links are deleted.
	if i, j := strings.Index(got, "/dev/null"), strings.Index(got, "find /scratch/v2v-etc -type l -delete"); i < 0 || j < 0 || i > j {
		t.Errorf("masks must be read before the links are deleted")
	}
	for _, bad := range []string{"virt-customize", "guestfish --rw", "mount "} {
		if strings.Contains(got, bad) {
			t.Errorf("the read must write nothing; script has %q", bad)
		}
	}
}

// fakeVirtCustomize puts a virt-customize on PATH that records one argument per line.
func fakeVirtCustomize(t *testing.T) (bin, argsFile string) {
	t.Helper()
	bin = t.TempDir()
	argsFile = filepath.Join(bin, "args.txt")
	body := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + argsFile + "'\n"
	if err := writeStub(filepath.Join(bin, "virt-customize"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile
}

// runFixGuestScript runs the script a session sent, with the fake virt-customize first on PATH, and returns the
// virt-customize arguments.
func runFixGuestScript(t *testing.T, script string) []string {
	t.Helper()
	bin, argsFile := fakeVirtCustomize(t)
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func indexOf(args []string, want string) int {
	for i, a := range args {
		if a == want {
			return i
		}
	}
	return -1
}

func TestFixGuestWithoutNetIsAsBefore(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{ResetRegistration: "sles"}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	want := []string{"-a", "/dev/vdb", "--upload", "/tmp/vvr-guest-fix.sh:/tmp/vvr-guest-fix.sh",
		"--run-command", "RESET_REGISTRATION='sles' sh /tmp/vvr-guest-fix.sh", "--delete", "/tmp/vvr-guest-fix.sh"}
	if strings.Join(args, "\n") != strings.Join(want, "\n") {
		t.Errorf("args = %q\nwant   %q", args, want)
	}
}

func TestGuestsNamingNoMACGetTheOldCommand(t *testing.T) {
	t.Parallel()
	files := []guestnet.File{
		{Path: "/etc/netplan/50-cloud-init.yaml", Mode: 0o600, Data: []byte("network:\n  version: 2\n  ethernets:\n    ens192:\n      dhcp4: true\n")},
		{Path: "/etc/sysconfig/network-scripts/ifcfg-eth0", Mode: 0o644, Data: []byte("DEVICE=eth0\nBOOTPROTO=dhcp\n")},
	}
	enabled := []string{"/etc/systemd/system/cloud-init.target.wants/cloud-init-local.service"}
	guests := map[string]guestnet.Guest{
		"no cloud-init":     {Files: files},
		"cloud-init masked": {Files: files, CloudInitInstalled: true, Masked: []string{"/etc/systemd/system/cloud-init.target"}},
		"cloud-init live":   {Files: files, CloudInitInstalled: true, Links: enabled},
		"no enable links":   {Files: files, CloudInitInstalled: true},
	}
	want := []string{"-a", "/dev/vdb", "--upload", "/tmp/vvr-guest-fix.sh:/tmp/vvr-guest-fix.sh",
		"--run-command", "RESET_REGISTRATION='' sh /tmp/vvr-guest-fix.sh", "--delete", "/tmp/vvr-guest-fix.sh"}
	for name, g := range guests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, in := range []guestnet.Input{{OldMACs: []string{"00:50:56:ab:cd:ef"}, Carried: "00:50:56:ab:cd:ef"}, {}} {
				s, r := newSession(func(string) (string, error) { return "", nil })
				if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: guestnet.Rewrite(g, in)}); err != nil {
					t.Fatal(err)
				}
				if args := runFixGuestScript(t, r.last()); strings.Join(args, "\n") != strings.Join(want, "\n") {
					t.Errorf("%s: args = %q\nwant   %q", name, args, want)
				}
			}
		})
	}
}

func TestFixGuestUploadsBeforeRunCommand(t *testing.T) {
	t.Parallel()
	net := guestnet.Result{
		Write: []guestnet.File{
			{Path: "/etc/sysconfig/network-scripts/ifcfg-eth0", Mode: 0o644, Data: []byte("DEVICE=eth0\n")},
			{Path: guestnet.RenameRulePath, Mode: 0o644, Data: []byte("rule\n")},
			{Path: "/etc/netplan/50.yaml", Mode: 0o600, Data: []byte("network: {}\n")},
		},
		Backup: []guestnet.File{{Path: guestnet.BackupDir + "/etc/sysconfig/network-scripts/ifcfg-eth0", Mode: 0o644, Data: []byte("old\n")}},
		Remove: []string{"/etc/NetworkManager/system-connections/old.nmconnection"},
	}
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: net}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	run := indexOf(args, "--run-command")
	if run < 0 {
		t.Fatalf("no --run-command in %q", args)
	}
	for _, want := range []string{
		"--mkdir", guestnet.BackupDir + "/etc/sysconfig/network-scripts",
		"--chmod", "0600:/etc/netplan/50.yaml", "0644:/etc/sysconfig/network-scripts/ifcfg-eth0", "0644:" + guestnet.BackupDir + "/etc/sysconfig/network-scripts/ifcfg-eth0",
		"--delete", "/etc/NetworkManager/system-connections/old.nmconnection",
	} {
		i := indexOf(args, want)
		if i < 0 || i > run {
			t.Errorf("%q must be present before --run-command (at %d, run at %d) in %q", want, i, run, args)
		}
	}
	uploads := 0
	for i, a := range args {
		if a == "--upload" && i < run {
			uploads++
			if strings.HasSuffix(args[i+1], ":/tmp/vvr-guest-fix.sh") {
				uploads--
			}
		}
	}
	firstBackup, firstRewrite := -1, -1
	for i, a := range args {
		if a == "--upload" && strings.HasSuffix(args[i+1], ":"+guestnet.BackupDir+"/etc/sysconfig/network-scripts/ifcfg-eth0") {
			firstBackup = i
		}
		if a == "--upload" && strings.HasSuffix(args[i+1], ":/etc/netplan/50.yaml") {
			firstRewrite = i
		}
	}
	if firstBackup < 0 || firstBackup > firstRewrite {
		t.Errorf("backups must be uploaded before the rewrites: %q", args)
	}
	for _, d := range []string{"/etc/netplan", "/etc/udev/rules.d", "/etc/sysconfig/network-scripts"} {
		if i := indexOf(args, d); i < 1 || args[i-1] != "--mkdir" || i > run {
			t.Errorf("the folder of an upload, %s, must be made before --run-command: %q", d, args)
		}
	}
	if uploads != 4 {
		t.Errorf("%d network uploads before --run-command, want 4 (one per file): %q", uploads, args)
	}
	if indexOf(args, "--selinux-relabel") < run {
		t.Errorf("--selinux-relabel must be present, after the other options: %q", args)
	}
	if args[len(args)-1] != "--selinux-relabel" {
		t.Errorf("--selinux-relabel must come last: %q", args)
	}
	if args[run+1] != "RESET_REGISTRATION='' sh /tmp/vvr-guest-fix.sh" {
		t.Errorf("run-command = %q", args[run+1])
	}
}

func TestFixGuestOnlyRemovalsStillRelabels(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: guestnet.Result{Remove: []string{"/etc/udev/rules.d/70-x.rules"}}}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	if indexOf(args, "--selinux-relabel") < 0 || indexOf(args, "/etc/udev/rules.d/70-x.rules") < 0 || indexOf(args, "--mkdir") >= 0 {
		t.Errorf("args = %q", args)
	}
}

func TestFixGuestRefusesUnsafePath(t *testing.T) {
	t.Parallel()
	ok := guestnet.File{Path: "/etc/netplan/50.yaml", Mode: 0o600, Data: []byte("x")}
	for _, bad := range []string{"/etc/../root/x", "/root/x", "/etc/quo'te", "/etc/a;b", "etc/relative", "/etc/", "/etc/.", "/etc/a/", "/etc/a/./b", "/etc//x", "/etc/a/..", "/etc/new\nline", "/etc/tab\tx", "/etc/ x/.."} {
		for name, f := range map[string]GuestFix{
			"remove": {Net: guestnet.Result{Remove: []string{bad}}},
			"write":  {Net: guestnet.Result{Write: []guestnet.File{{Path: bad, Mode: 0o644, Data: []byte("x")}}}},
			"backup": {Net: guestnet.Result{Write: []guestnet.File{ok}, Backup: []guestnet.File{{Path: bad, Mode: 0o644}}}},
		} {
			s, r := newSession(func(string) (string, error) { return "", nil })
			if _, err := s.FixGuest(context.Background(), "vdb", f); err == nil {
				t.Errorf("%s %q: want an error", name, bad)
			}
			if len(r.scripts) != 0 {
				t.Errorf("%s %q: nothing may be run", name, bad)
			}
		}
	}
}

func TestRewriteThenGuestFixEndsAsDHCP(t *testing.T) {
	t.Parallel()
	const mac = "00:50:56:ab:cd:ef"
	root := t.TempDir()
	ifcfg := "DEVICE=eth0\nBOOTPROTO=static\nHWADDR=\"00:50:56:AB:CD:EF\"\nIPADDR=10.0.0.5\nNETMASK=255.255.255.0\nONBOOT=yes\n"
	writeFile(t, root, "etc/sysconfig/network-scripts/ifcfg-eth0", ifcfg)
	g := guestnet.Guest{
		Files: []guestnet.File{{Path: "/etc/sysconfig/network-scripts/ifcfg-eth0", Mode: 0o644, Data: []byte(ifcfg)}},
		Refs:  []guestnet.MACRef{{Path: "/etc/sysconfig/network-scripts/ifcfg-eth0", MAC: mac}},
	}
	res := guestnet.Rewrite(g, guestnet.Input{OldMACs: []string{mac}, Carried: mac})
	if len(res.Write) == 0 {
		t.Fatalf("nothing rewritten: %+v", res)
	}
	for _, f := range res.Write {
		writeFile(t, root, f.Path, string(f.Data))
	}
	for _, p := range res.Remove {
		os.Remove(filepath.Join(root, p))
	}
	runGuestFix(t, root, "")
	b, err := os.ReadFile(filepath.Join(root, "etc/sysconfig/network-scripts/ifcfg-eth0"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, "BOOTPROTO=dhcp") || strings.Contains(got, "HWADDR") || strings.Contains(got, "IPADDR") || !strings.Contains(got, "DEVICE=eth0") {
		t.Errorf("ifcfg after the rewrite and the guest fixes:\n%s", got)
	}
	rule, err := os.ReadFile(filepath.Join(root, guestnet.RenameRulePath))
	if err != nil || !strings.Contains(string(rule), `NAME="eth0"`) {
		t.Errorf("rename rule: %q %v", rule, err)
	}
}

func TestSafeGuestPathNamesAndLimits(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"/etc/sysconfig/network-scripts/ifcfg-eth0..orig", "/etc/NetworkManager/system-connections/System eth0.nmconnection", guestnet.BackupDir + "/etc/netplan/50.yaml"} {
		if !safeGuestPath(ok) {
			t.Errorf("%q must be accepted", ok)
		}
	}
}

func TestFixGuestKeyfileNameWithSpaces(t *testing.T) {
	t.Parallel()
	const p = "/etc/NetworkManager/system-connections/System eth0.nmconnection"
	net := guestnet.Result{
		Write:  []guestnet.File{{Path: p, Mode: 0o600, Data: []byte("[ethernet]\n")}},
		Backup: []guestnet.File{{Path: guestnet.BackupDir + p, Mode: 0o600, Data: []byte("old\n")}},
		Remove: []string{p, "/etc/udev/rules.d/70-x.rules"},
	}
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: net}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	for _, want := range []string{"0600:" + p, "0600:" + guestnet.BackupDir + p, "/etc/NetworkManager/system-connections", p, "/etc/udev/rules.d/70-x.rules"} {
		if indexOf(args, want) < 0 {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	found := false
	for _, a := range args {
		found = found || strings.HasSuffix(a, ":"+p)
	}
	if !found {
		t.Errorf("no upload of the keyfile: %q", args)
	}
}

func TestGuestNetSelectIgnoresGuestSymlinks(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	writeFile(t, outside, "secret.yaml", "worker secret 00:11:22:33:44:55\n")
	writeFile(t, outside, "ifcfg-eth9", "worker secret HWADDR=00:11:22:33:44:55\n")
	etc := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(etc, "netplan")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\n")
	if err := os.Symlink(filepath.Join(outside, "ifcfg-eth9"), filepath.Join(etc, "sysconfig/network-scripts/ifcfg-eth9")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(etc, "udev")); err != nil {
		t.Fatal(err)
	}
	out := runSelect(t, etc)
	if strings.Contains(out, "00:11:22:33:44:55") {
		t.Errorf("a guest symlink was followed:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	got := untarB64(t, lines[len(lines)-1])
	if len(got) != 1 || got["etc/sysconfig/network-scripts/ifcfg-eth0"] == nil {
		t.Errorf("tar = %v", got)
	}
}

func TestGuestNetSelectCopiesGrubDefaults(t *testing.T) {
	t.Parallel()
	etc := t.TempDir()
	writeFile(t, etc, "default/grub", "GRUB_CMDLINE_LINUX=\"cloud-init=disabled\"\n")
	out := runSelect(t, etc)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if untarB64(t, lines[len(lines)-1])["etc/default/grub"] == nil {
		t.Error("/etc/default/grub is not in the tar, so a kernel command line that turns cloud-init off is not seen")
	}
}

func TestGuestNetSelectSkipsBigFiles(t *testing.T) {
	t.Parallel()
	etc := t.TempDir()
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\n")
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-big", "HWADDR=00:50:56:ab:cd:ef\n"+strings.Repeat("#\n", 600*1024))
	out := runSelect(t, etc)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	got := untarB64(t, lines[len(lines)-1])
	if len(got) != 1 || strings.Contains(out, "ifcfg-big 00:") {
		t.Errorf("a file over 1 MiB must be skipped: %v\n%.200s", got, out)
	}
}

func TestGuestNetSelectKeepsSpacedKeyfile(t *testing.T) {
	t.Parallel()
	etc := t.TempDir()
	writeFile(t, etc, "NetworkManager/system-connections/System eth0.nmconnection", "[ethernet]\nmac-address=00:50:56:AB:CD:EF\n")
	out := runSelect(t, etc)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] != "mac /etc/NetworkManager/system-connections/System eth0.nmconnection 00:50:56:AB:CD:EF" {
		t.Errorf("lines = %q", lines)
	}
	if untarB64(t, lines[len(lines)-1])["etc/NetworkManager/system-connections/System eth0.nmconnection"] == nil {
		t.Error("the spaced keyfile is not in the tar")
	}
	g, err := parseGuestNet("cloud-init false\n" + out)
	if err != nil || len(g.Files) != 1 || g.Files[0].Path != "/etc/NetworkManager/system-connections/System eth0.nmconnection" || len(g.Refs) != 1 {
		t.Errorf("%+v %v", g, err)
	}
}

func runSelect(t *testing.T, etc string) string { return runSelectIn(t, etc, "") }

func runSelectIn(t *testing.T, etc, dir string) string {
	t.Helper()
	sel, err := scripts.ReadFile("scripts/guest-net-select.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(sel))
	cmd.Env = append(os.Environ(), "ETC="+etc)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

func TestGuestNetSelectIgnoresNewlineNames(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	writeFile(t, work, "secret.txt", "worker file 00:11:22:33:44:55\n")
	etc := t.TempDir()
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\n")
	// find prints this name on two lines; the second is "secret.txt", a file in the worker's working folder.
	writeFile(t, etc, "sysconfig/network-scripts/ifcfg-x\nsecret.txt", "x\n")
	out := runSelectIn(t, etc, work)
	if strings.Contains(out, "00:11:22:33:44:55") || strings.Contains(out, "secret.txt") {
		t.Errorf("a newline in a guest file name made the script read a worker file:\n%.300s", out)
	}
}

func TestReadGuestNetDeletesControlCharacterNames(t *testing.T) {
	t.Parallel()
	body, _ := scripts.ReadFile("scripts/guest-net-read.sh")
	if !strings.Contains(string(body), "[[:cntrl:]]") {
		t.Error("the read script must delete names with control characters after unpacking")
	}
}

func TestFixGuestOnlyNewFilesIsQuiet(t *testing.T) {
	t.Parallel()
	net := guestnet.Result{Write: []guestnet.File{{Path: guestnet.RenameRulePath, Mode: 0o644, Data: []byte("r\n")}}}
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: net}); err != nil {
		t.Fatal(err)
	}
	bin, _ := fakeVirtCustomize(t)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	out, err := cmd.CombinedOutput()
	// the one line is the serial console result, which the fake guest cannot give back
	if err != nil || !strings.HasPrefix(string(out), "VVR_SERIAL_CONSOLE=") || strings.Count(string(out), "\n") != 1 {
		t.Errorf("err = %v, output = %q", err, out)
	}
}

func TestReadGuestNetLimits(t *testing.T) {
	t.Parallel()
	big := bytes.Repeat([]byte("a"), maxGuestFile+1)
	cases := map[string][]guestnet.File{
		"one file over the limit": {{Path: "/etc/netplan/50.yaml", Mode: 0o600, Data: big}},
	}
	var many []guestnet.File
	for i := 0; i < maxGuestFiles+1; i++ {
		many = append(many, guestnet.File{Path: "/etc/netplan/" + strings.Repeat("a", 3) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676)) + ".yaml", Mode: 0o600, Data: []byte("x")})
	}
	cases["too many files"] = many
	var total []guestnet.File
	for i := 0; i < maxGuestTotal/maxGuestFile+2; i++ {
		total = append(total, guestnet.File{Path: "/etc/netplan/t" + string(rune('a'+i)) + ".yaml", Mode: 0o600, Data: bytes.Repeat([]byte("b"), maxGuestFile)})
	}
	cases["total over the limit"] = total
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newSession(func(string) (string, error) { return "cloud-init false\nfiles\n" + tarGz(t, files) + "\n", nil })
			_, err := s.ReadGuestNet(context.Background(), "vdb", "")
			if !errors.Is(err, ErrGuestNetLimit) {
				t.Errorf("%s: err = %v", name, err)
			}
		})
	}
}

func TestReadGuestNetRemovesTheCopyOfEtc(t *testing.T) {
	t.Parallel()
	body, err := scripts.ReadFile("scripts/guest-net-read.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"trap", "rm -rf /scratch/v2v-etc", "find /scratch/v2v-etc -type l -delete"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("read script lacks %q", want)
		}
	}
	if !strings.Contains(string(body), "EXIT") {
		t.Error("the copy must be removed on error too (trap on EXIT)")
	}
}

// B-8 gap 1: a rewrite that only removes a file writes its backup under /var and nothing under /etc.
func TestFixGuestWithOnlyBackupsUploadsThem(t *testing.T) {
	t.Parallel()
	backup := guestnet.BackupDir + "/etc/sysconfig/network-scripts/ifcfg-ens192"
	net := guestnet.Result{
		Backup: []guestnet.File{{Path: backup, Mode: 0o644, Data: []byte("old\n")}},
		Remove: []string{"/etc/sysconfig/network-scripts/ifcfg-ens192"},
	}
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{Net: net}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	for _, want := range []string{"--upload", "0644:" + backup, "--delete", "/etc/sysconfig/network-scripts/ifcfg-ens192", "--run-command"} {
		if indexOf(args, want) < 0 {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
}

// A Classic rewrite's files and removals are accepted by the worker's path rules, keyfiles with a space in the name included.
func TestNetEnvAcceptsAClassicRewrite(t *testing.T) {
	const priv, pub = "06:11:22:33:44:01", "06:11:22:33:44:02"
	g := guestnet.Guest{Files: []guestnet.File{
		{Path: "/etc/NetworkManager/system-connections/System eth0.nmconnection", Mode: 0o600, Data: []byte("[connection]\nid=System eth0\ntype=ethernet\ninterface-name=eth0\n\n[ethernet]\nmac-address=" + priv + "\n\n[ipv4]\nmethod=manual\naddress1=10.1.1.5/26,10.1.1.1\n")},
		{Path: "/etc/NetworkManager/system-connections/System eth1.nmconnection", Mode: 0o600, Data: []byte("[connection]\nid=System eth1\ntype=ethernet\ninterface-name=eth1\n\n[ethernet]\nmac-address=" + pub + "\n")},
	}}
	r := guestnet.RewriteClassic(g, guestnet.ClassicInput{Private: []string{priv}, Public: []string{pub}})
	tarB64, remove, err := netEnv(r)
	if err != nil {
		t.Fatal(err)
	}
	if tarB64 == "" || remove != "/etc/NetworkManager/system-connections/System eth1.nmconnection" {
		t.Fatalf("%q", remove)
	}
}
