package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const bmResult = "var/lib/v2v/bm-fix.result"

// runBMFix runs guest-fix.sh against root as a bare metal move does, and returns the serial console result.
func runBMFix(t *testing.T, root, tools, log, state string, bm bool) string {
	t.Helper()
	script, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root, "PATH="+tools+":/usr/bin:/bin", "FAKE_LOG="+log, "FAKE_GRUBBY_STATE="+state)
	if bm {
		cmd.Env = append(cmd.Env, "BARE_METAL=1")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(readOr(filepath.Join(root, serialResult)))
}

func bmFile(root, rel string) string { return readOr(filepath.Join(root, rel)) }

func TestBareMetalSerialConsoleIsTtyS1(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub")
	out := runBMFix(t, root, tools, log, state, true)
	if out != "VVR_SERIAL_CONSOLE=enabled" {
		t.Errorf("result %q", out)
	}
	e := effectiveCmdline(t, root)
	if !strings.Contains(e, "console=tty0 console=ttyS1,115200n8") || strings.Contains(e, "ttyS0") || !strings.Contains(e, "quiet splash") {
		t.Errorf("kernel line %q", e)
	}
	if l, err := os.Readlink(filepath.Join(root, "etc/systemd/system/getty.target.wants/serial-getty@ttyS1.service")); err != nil || l != "/"+getty {
		t.Errorf("getty link = %q, %v", l, err)
	}
	if fileExists(root, gettyLink) {
		t.Error("ttyS0 getty must not be enabled on bare metal")
	}
}

func TestBareMetalAddsTtyS1EvenWhenTheGuestHasTtyS0(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "console=tty0 console=ttyS0,115200")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if e := effectiveCmdline(t, root); !strings.Contains(e, "console=ttyS1,115200n8") {
		t.Errorf("kernel line %q", e)
	}
}

// grubSetting sources the guest's defaults file and prints one variable.
func grubSetting(t *testing.T, root, name string) string {
	t.Helper()
	out, err := exec.Command("sh", "-c", `. "$1/etc/default/grub"; eval "printf %s \"\${$2-}\""`, "_", root, name).CombinedOutput()
	if err != nil {
		t.Fatalf("defaults file does not source: %v\n%s", err, out)
	}
	return string(out)
}

func TestBareMetalGrubMenuOnSerialUnit1ForFiveSeconds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// IBM's own image hides the menu
	writeFile(t, root, "etc/default/grub", "GRUB_TIMEOUT_STYLE=hidden\nGRUB_TIMEOUT=0\nGRUB_TERMINAL=console\nGRUB_CMDLINE_LINUX=\"\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	for k, v := range map[string]string{
		"GRUB_TERMINAL":       "console serial",
		"GRUB_SERIAL_COMMAND": "serial --unit=1 --speed=115200",
		"GRUB_TIMEOUT":        "5",
		"GRUB_TIMEOUT_STYLE":  "menu",
	} {
		if got := grubSetting(t, root, k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if strings.TrimSpace(readOr(log)) != "update-grub" {
		t.Errorf("the menu settings only take effect after one regeneration: %q", readOr(log))
	}
}

func TestBareMetalGrubMenuIsRegeneratedOnAGrubbyGuest(t *testing.T) {
	t.Parallel()
	root := rockyGuest(t)
	tools, log, state := fakeBootTools(t, "grubby", "grub2-mkconfig")
	os.WriteFile(state, []byte("ro quiet\n"), 0o644)
	writeFile(t, root, "boot/grub2/grub.cfg", "# old\n")
	runBMFix(t, root, tools, log, state, true)
	calls := readOr(log)
	if !strings.Contains(calls, "grubby --update-kernel=ALL --args=console=tty0 console=ttyS1,115200n8") {
		t.Errorf("calls: %q", calls)
	}
	if !strings.Contains(calls, "grub2-mkconfig -o /boot/grub2/grub.cfg") {
		t.Errorf("grubby does not write the terminal settings; the config must be regenerated: %q", calls)
	}
	if grubSetting(t, root, "GRUB_TERMINAL") != "console serial" {
		t.Error("GRUB_TERMINAL not set")
	}
}

func TestBareMetalSecondRunChangesNothingMore(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	first := bmFile(root, "etc/default/grub")
	runBMFix(t, root, tools, log, state, true)
	if second := bmFile(root, "etc/default/grub"); second != first {
		t.Errorf("a second run changed the defaults file:\n%s\n---\n%s", first, second)
	}
}

func espGuest(t *testing.T) string {
	root := ubuntuGuest(t, "")
	writeFile(t, root, "boot/efi/EFI/debian/shimx64.efi", "SHIM")
	writeFile(t, root, "boot/efi/EFI/debian/grubx64.efi", "GRUB")
	writeFile(t, root, "boot/efi/EFI/debian/grub.cfg", "search --fs-uuid\n")
	return root
}

func TestBareMetalFallbackLoaderIsTheGuestsOwnShimAndGrub(t *testing.T) {
	t.Parallel()
	root := espGuest(t)
	tools, log, state := fakeBootTools(t, "update-grub", "efibootmgr")
	runBMFix(t, root, tools, log, state, true)
	for rel, want := range map[string]string{
		"boot/efi/EFI/BOOT/BOOTX64.EFI": "SHIM",
		"boot/efi/EFI/BOOT/grubx64.efi": "GRUB",
		"boot/efi/EFI/BOOT/grub.cfg":    "search --fs-uuid\n",
	} {
		if got := bmFile(root, rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if strings.Contains(readOr(log), "efibootmgr") {
		t.Error("no boot entry is written (S-286)")
	}
	if !strings.Contains(bmFile(root, bmResult), "VVR_BM_LOADER=copied\n") {
		t.Errorf("result:\n%s", bmFile(root, bmResult))
	}
}

func TestBareMetalFallbackLoaderLeavesAnExistingOneAlone(t *testing.T) {
	t.Parallel()
	root := espGuest(t)
	writeFile(t, root, "boot/efi/EFI/BOOT/BOOTX64.EFI", "THEIRS")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if got := bmFile(root, "boot/efi/EFI/BOOT/BOOTX64.EFI"); got != "THEIRS" {
		t.Errorf("loader changed to %q", got)
	}
	if fileExists(root, "boot/efi/EFI/BOOT/grubx64.efi") {
		t.Error("nothing else is copied when the fallback loader is there")
	}
	if !strings.Contains(bmFile(root, bmResult), "VVR_BM_LOADER=present\n") {
		t.Errorf("result:\n%s", bmFile(root, bmResult))
	}
}

func TestBareMetalFallbackLoaderWithoutShimUsesGrubAlone(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, "boot/efi/EFI/debian/grubx64.efi", "GRUB")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if got := bmFile(root, "boot/efi/EFI/BOOT/BOOTX64.EFI"); got != "GRUB" {
		t.Errorf("loader = %q", got)
	}
}

func TestBareMetalNoLoaderFilesIsAFailure(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, "boot/efi/EFI/debian/other.efi", "x")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if r := bmFile(root, bmResult); !strings.Contains(r, "VVR_BM_LOADER=failed:") {
		t.Errorf("result:\n%s", r)
	}
}

func TestBareMetalNoEspMountedIsSkipped(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if r := bmFile(root, bmResult); !strings.Contains(r, "VVR_BM_LOADER=skipped:") {
		t.Errorf("result:\n%s", r)
	}
}

func netplanGuest(t *testing.T) string {
	root := espGuest(t)
	writeFile(t, root, "etc/netplan/50-cloud-init.yaml", `network:
  version: 2
  ethernets:
    ens192:
      match:
        macaddress: 00:50:56:2b:11:28
      set-name: ens192
      macaddress: 00:50:56:2b:11:28
      addresses: [10.1.2.3/24]
      routes:
        - to: default
          via: 10.1.2.1
`)
	writeFile(t, root, "etc/cloud/cloud.cfg.d/99-disable-network-config.cfg", "stale\n")
	return root
}

func TestBareMetalNetplanDefinitionMatchesByNameNotMAC(t *testing.T) {
	t.Parallel()
	root := netplanGuest(t)
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	got := bmFile(root, "etc/netplan/60-v2v-bm.yaml")
	for _, want := range []string{"name: \"en*\"", "dhcp4: true", "version: 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("netplan file lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"macaddress", "10.1.2.3", "set-name"} {
		if strings.Contains(got, bad) {
			t.Errorf("netplan file has %q:\n%s", bad, got)
		}
	}
	if fileExists(root, "etc/netplan/50-cloud-init.yaml") {
		t.Error("the source's definition, which forces its MAC address, must not stay (D58)")
	}
	if !strings.Contains(bmFile(root, "var/lib/v2v/net-backup-bm/etc/netplan/50-cloud-init.yaml"), "00:50:56:2b:11:28") {
		t.Error("the original is not kept")
	}
	if !strings.Contains(bmFile(root, bmResult), "VVR_BM_NET=netplan\n") {
		t.Errorf("result:\n%s", bmFile(root, bmResult))
	}
}

func TestBareMetalTurnsCloudInitNetworkOff(t *testing.T) {
	t.Parallel()
	root := netplanGuest(t)
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if got := bmFile(root, "etc/cloud/cloud.cfg.d/99-disable-network-config.cfg"); !strings.Contains(got, "network: {config: disabled}") {
		t.Errorf("cloud-init network config = %q", got)
	}
}

func TestBareMetalNetworkManagerDefinition(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, "etc/NetworkManager/system-connections/ens192.nmconnection", "[connection]\nid=ens192\n[ethernet]\ncloned-mac-address=00:50:56:2b:11:28\n[ipv4]\nmethod=manual\naddresses=10.1.2.3/24\n")
	writeFile(t, root, "etc/sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\nHWADDR=00:50:56:2b:11:28\nMACADDR=00:50:56:2b:11:28\nBOOTPROTO=none\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	got := bmFile(root, "etc/NetworkManager/system-connections/v2v-bm.nmconnection")
	for _, want := range []string{"match-device=interface-name:en*", "method=auto", "type=ethernet"} {
		if !strings.Contains(got, want) {
			t.Errorf("keyfile lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "mac") {
		t.Errorf("keyfile names a MAC address:\n%s", got)
	}
	if fileExists(root, "etc/NetworkManager/system-connections/ens192.nmconnection") || fileExists(root, "etc/sysconfig/network-scripts/ifcfg-eth0") {
		t.Error("the source's definitions must not stay")
	}
	if fi, err := os.Stat(filepath.Join(root, "etc/NetworkManager/system-connections/v2v-bm.nmconnection")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("keyfile mode %v %v (NetworkManager ignores a keyfile others can read)", fi, err)
	}
	if !strings.Contains(bmFile(root, bmResult), "VVR_BM_NET=networkmanager\n") {
		t.Errorf("result:\n%s", bmFile(root, bmResult))
	}
}

func TestBareMetalNetworkdDefinition(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, "usr/lib/systemd/system/systemd-networkd.service", "[Unit]\n")
	writeFile(t, root, "etc/systemd/network/10-old.network", "[Match]\nMACAddress=00:50:56:2b:11:28\n[Network]\nAddress=10.1.2.3/24\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	got := bmFile(root, "etc/systemd/network/60-v2v-bm.network")
	if !strings.Contains(got, "Name=en*") || !strings.Contains(got, "DHCP=yes") || strings.Contains(got, "MACAddress") {
		t.Errorf("networkd file:\n%s", got)
	}
	if fileExists(root, "etc/systemd/network/10-old.network") {
		t.Error("old definition stays")
	}
}

func TestBareMetalUnknownNetworkManagerIsAFailure(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if r := bmFile(root, bmResult); !strings.Contains(r, "VVR_BM_NET=failed:") {
		t.Errorf("result:\n%s", r)
	}
}

// A virtual server move runs none of the bare metal fixes.
func TestVirtualServerMoveGetsNoBareMetalFix(t *testing.T) {
	t.Parallel()
	root := netplanGuest(t)
	writeFile(t, root, "etc/NetworkManager/system-connections/a.nmconnection", "[ipv4]\nmethod=auto\n")
	tools, log, state := fakeBootTools(t, "update-grub", "efibootmgr")
	runBMFix(t, root, tools, log, state, false)
	e := effectiveCmdline(t, root)
	if !strings.Contains(e, "console=ttyS0,115200") || strings.Contains(e, "ttyS1") {
		t.Errorf("kernel line %q", e)
	}
	for _, rel := range []string{
		bmResult, "etc/netplan/60-v2v-bm.yaml", "boot/efi/EFI/BOOT/BOOTX64.EFI", "var/lib/v2v/net-backup-bm",
		"etc/NetworkManager/system-connections/v2v-bm.nmconnection", "etc/cloud/cloud.cfg.d/99-disable-network-config.cfg",
	} {
		if fileExists(root, rel) {
			t.Errorf("%s exists after a virtual server fix", rel)
		}
	}
	if !fileExists(root, "etc/netplan/50-cloud-init.yaml") {
		t.Error("virtual server fix removed a netplan file")
	}
	if g := bmFile(root, "etc/default/grub"); strings.Contains(g, "GRUB_TERMINAL") || strings.Contains(g, "GRUB_TIMEOUT") {
		t.Errorf("virtual server fix changed the GRUB menu:\n%s", g)
	}
	if strings.TrimSpace(readOr(log)) != "update-grub" {
		t.Errorf("calls: %q", readOr(log))
	}
}

func TestFixGuestBareMetalSetsTheModeInTheScript(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	if got := args[indexOf(args, "--run-command")+1]; got != "BARE_METAL=1 RESET_REGISTRATION='' sh /tmp/vvr-guest-fix.sh" {
		t.Errorf("run-command = %q", got)
	}
}

func TestFixGuestBareMetalFailsOnNetworkOrLoaderFailure(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"VVR_BM_NET=failed:no network manager", "VVR_BM_LOADER=failed:no loader files"} {
		s, _ := newSession(func(string) (string, error) { return line + "\n", nil })
		_, err := s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true})
		if err == nil || !strings.Contains(err.Error(), strings.SplitN(line, "failed:", 2)[1]) {
			t.Errorf("%s: err = %v", line, err)
		}
	}
	// a virtual server move never reads these lines
	s, _ := newSession(func(string) (string, error) { return "VVR_BM_NET=failed:x\n", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err != nil {
		t.Errorf("virtual server err = %v", err)
	}
}

// fixGuestOutput runs the script FixGuest sends with a virt-customize that does nothing and a virt-cat that answers
// for the bare metal result file only, and returns what the script printed.
func fixGuestOutput(t *testing.T, script string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range map[string]string{
		"virt-customize": "#!/bin/sh\nexit 0\n",
		"virt-cat":       "#!/bin/sh\nfor a; do last=$a; done\ncase \"$last\" in */bm-fix.result) printf 'VVR_BM_LOADER=copied\\nVVR_BM_NET=netplan\\n' ;; *) exit 1 ;; esac\n",
	} {
		if err := writeStub(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

func TestFixGuestScriptReadsTheBareMetalResultBackOnlyForBareMetal(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{BareMetal: true}); err != nil {
		t.Fatal(err)
	}
	if out := fixGuestOutput(t, r.last()); !strings.Contains(out, "VVR_BM_LOADER=copied") || !strings.Contains(out, "VVR_BM_NET=netplan") {
		t.Errorf("bare metal output %q", out)
	}
	s, r = newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err != nil {
		t.Fatal(err)
	}
	if out := fixGuestOutput(t, r.last()); strings.Contains(out, "VVR_BM_") {
		t.Errorf("virtual server output %q", out)
	}
}

func debianIfupdownGuest(t *testing.T) string {
	root := ubuntuGuest(t, "")
	// bookworm ships the systemd-networkd unit even when ifupdown is what the guest uses
	writeFile(t, root, "usr/lib/systemd/system/systemd-networkd.service", "[Unit]\n")
	writeFile(t, root, "etc/network/interfaces", "# generated\nsource /etc/network/interfaces.d/*\nauto lo\niface lo inet loopback\n\nauto ens192\niface ens192 inet static\n  address 10.1.2.3/24\n  gateway 10.1.2.1\n  hwaddress ether 00:50:56:2b:11:28\n")
	writeFile(t, root, "etc/network/interfaces.d/extra", "auto ens224\niface ens224 inet dhcp\n")
	return root
}

func TestBareMetalIfupdownGuestGetsNetworkdByName(t *testing.T) {
	t.Parallel()
	root := debianIfupdownGuest(t)
	writeFile(t, root, "usr/lib/systemd/system/systemd-networkd.socket", "[Unit]\n")
	writeFile(t, root, "usr/lib/systemd/system/systemd-networkd-wait-online.service", "[Unit]\n")
	writeFile(t, root, "etc/resolv.conf", "nameserver 10.1.2.1\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	got := bmFile(root, "etc/systemd/network/60-v2v-bm.network")
	if !strings.Contains(got, "Name=en*") || !strings.Contains(got, "DHCP=yes") || strings.Contains(got, "MACAddress") {
		t.Errorf("networkd file:\n%s", got)
	}
	if fileExists(root, "etc/network/interfaces.d/v2v-bm") {
		t.Error("no ifupdown stanza with a pattern is written")
	}
	for rel, target := range map[string]string{
		"etc/systemd/system/multi-user.target.wants/systemd-networkd.service":                 "/usr/lib/systemd/system/systemd-networkd.service",
		"etc/systemd/system/sockets.target.wants/systemd-networkd.socket":                     "/usr/lib/systemd/system/systemd-networkd.socket",
		"etc/systemd/system/network-online.target.wants/systemd-networkd-wait-online.service": "/usr/lib/systemd/system/systemd-networkd-wait-online.service",
	} {
		if l, err := os.Readlink(filepath.Join(root, rel)); err != nil || l != target {
			t.Errorf("%s -> %q, %v", rel, l, err)
		}
	}
	if fileExists(root, "etc/systemd/system/multi-user.target.wants/systemd-resolved.service") {
		t.Error("resolved is enabled only when the guest has it")
	}
	if bmFile(root, "etc/resolv.conf") != "nameserver 10.1.2.1\n" {
		t.Error("resolv.conf changed without resolved")
	}
	main := bmFile(root, "etc/network/interfaces")
	if !strings.Contains(main, "source /etc/network/interfaces.d/*") || !strings.Contains(main, "iface lo inet loopback") {
		t.Errorf("interfaces must keep lo and the include:\n%s", main)
	}
	for _, bad := range []string{"ens192", "hwaddress", "10.1.2.3"} {
		if strings.Contains(main, bad) {
			t.Errorf("the source's stanza stays in interfaces: %q\n%s", bad, main)
		}
	}
	if fileExists(root, "etc/network/interfaces.d/extra") {
		t.Error("another source stanza file stays")
	}
	if !strings.Contains(bmFile(root, "var/lib/v2v/net-backup-bm/etc/network/interfaces"), "hwaddress ether") ||
		!fileExists(root, "var/lib/v2v/net-backup-bm/etc/network/interfaces.d/extra") {
		t.Error("the originals are not kept")
	}
	if !strings.Contains(bmFile(root, bmResult), "VVR_BM_NET=ifupdown\n") {
		t.Errorf("result:\n%s", bmFile(root, bmResult))
	}
}

func TestBareMetalIfupdownGuestWithResolvedUsesItsStub(t *testing.T) {
	t.Parallel()
	root := debianIfupdownGuest(t)
	writeFile(t, root, "usr/lib/systemd/system/systemd-resolved.service", "[Unit]\n")
	writeFile(t, root, "etc/resolv.conf", "nameserver 10.1.2.1\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if _, err := os.Readlink(filepath.Join(root, "etc/systemd/system/multi-user.target.wants/systemd-resolved.service")); err != nil {
		t.Error("resolved not enabled")
	}
	if l, err := os.Readlink(filepath.Join(root, "etc/resolv.conf")); err != nil || l != "/run/systemd/resolve/stub-resolv.conf" {
		t.Errorf("resolv.conf -> %q, %v", l, err)
	}
	if bmFile(root, "var/lib/v2v/net-backup-bm/etc/resolv.conf") != "nameserver 10.1.2.1\n" {
		t.Error("original resolv.conf not kept")
	}
}

// probeBM runs guest-fix.sh in probe mode and returns what it printed.
func probeBM(t *testing.T, root string) string {
	t.Helper()
	script, _ := scripts.ReadFile("scripts/guest-fix.sh")
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root, "BM_PROBE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func tree(t *testing.T, root string) string {
	out, err := exec.Command("sh", "-c", `cd "$1" && find . | sort && find . -type f -exec cksum {} +  | sort`, "_", root).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestBareMetalProbeNamesTheNetworkToolAndWritesNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		root func() string
		want string
	}{
		"netplan":  {func() string { return netplanGuest(t) }, "VVR_BM_NET_TOOL=netplan"},
		"ifupdown": {func() string { return debianIfupdownGuest(t) }, "VVR_BM_NET_TOOL=ifupdown"},
		"networkmanager": {func() string {
			r := ubuntuGuest(t, "")
			writeFile(t, r, "etc/NetworkManager/NetworkManager.conf", "x")
			return r
		}, "VVR_BM_NET_TOOL=networkmanager"},
		"wicked (SLES)": {func() string {
			r := ubuntuGuest(t, "")
			writeFile(t, r, "usr/sbin/wicked", "x")
			writeFile(t, r, "etc/sysconfig/network/ifcfg-eth0", "BOOTPROTO=dhcp\n")
			return r
		}, "VVR_BM_NET_TOOL=unsupported:"},
		"nothing": {func() string { return ubuntuGuest(t, "") }, "VVR_BM_NET_TOOL=unsupported:"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := c.root()
			before := tree(t, root)
			out := probeBM(t, root)
			if !strings.HasPrefix(out, c.want) || strings.Count(out, "\n") != 0 {
				t.Errorf("%s: probe printed %q, want %q", name, out, c.want)
			}
			if after := tree(t, root); after != before {
				t.Errorf("%s: the probe changed the guest", name)
			}
		})
	}
}

func TestBareMetalWickedGuestIsReportedUnsupportedByTheFix(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, "usr/sbin/wicked", "x")
	writeFile(t, root, "etc/sysconfig/network/ifcfg-eth0", "BOOTPROTO=dhcp\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runBMFix(t, root, tools, log, state, true)
	if r := bmFile(root, bmResult); !strings.Contains(r, "VVR_BM_NET=failed:") || !strings.Contains(r, "wicked") {
		t.Errorf("result:\n%s", r)
	}
	if !fileExists(root, "etc/sysconfig/network/ifcfg-eth0") {
		t.Error("an unsupported guest's definitions must be left as they were")
	}
}
