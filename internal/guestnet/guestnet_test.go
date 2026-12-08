package guestnet

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	macA = "00:50:56:ab:cd:ef"
	macB = "00:50:56:ab:cd:01"
)

var macRE = regexp.MustCompile(`(?i)[0-9a-f]{2}(:[0-9a-f]{2}){5}`)

func file(path string, mode int64, data string) File {
	return File{Path: path, Mode: mode, Data: []byte(data)}
}

// guest makes a Guest from files, listing every MAC string in them as the worker does.
func guest(cloudInit bool, files ...File) Guest {
	g := Guest{Files: files, CloudInitInstalled: cloudInit}
	for _, f := range files {
		for _, m := range macRE.FindAllString(string(f.Data), -1) {
			g.Refs = append(g.Refs, MACRef{Path: f.Path, MAC: m})
		}
	}
	return g
}

func find(files []File, path string) (File, bool) {
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return File{}, false
}

func mustFind(t *testing.T, files []File, path string) File {
	t.Helper()
	f, ok := find(files, path)
	if !ok {
		t.Fatalf("%s is not in %v", path, paths(files))
	}
	return f
}

func paths(files []File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func noteCodes(r Result) []string {
	var out []string
	for _, n := range r.Notes {
		out = append(out, n.Code)
	}
	return out
}

func hasNote(r Result, code string) bool {
	for _, c := range noteCodes(r) {
		if c == code {
			return true
		}
	}
	return false
}

// apply makes the guest the files would leave behind.
func apply(g Guest, r Result) Guest {
	byPath := map[string]File{}
	for _, f := range g.Files {
		byPath[f.Path] = f
	}
	for _, f := range r.Write {
		byPath[f.Path] = f
	}
	for _, p := range r.Remove {
		delete(byPath, p)
	}
	var files []File
	for _, f := range byPath {
		files = append(files, f)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return guest(g.CloudInitInstalled, files...)
}

func empty(r Result) bool {
	return len(r.Write) == 0 && len(r.Backup) == 0 && len(r.Remove) == 0 && len(r.Notes) == 0
}

const ifcfgDHCP = "DEVICE=eth0\nBOOTPROTO=dhcp\nHWADDR=00:50:56:AB:CD:EF\nONBOOT=yes\n"

func TestOnlyCarriedCardIsRebound(t *testing.T) {
	g := guest(false,
		file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, "DEVICE=eth0\nHWADDR="+macA+"\nBOOTPROTO=dhcp\n"),
		file("/etc/sysconfig/network-scripts/ifcfg-eth1", 0o644, "DEVICE=eth1\nHWADDR="+macB+"\nBOOTPROTO=dhcp\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA, macB}, Carried: macA})
	if _, ok := find(r.Write, "/etc/sysconfig/network-scripts/ifcfg-eth1"); ok {
		t.Fatal("the second card's file was rewritten")
	}
	got := mustFind(t, r.Write, "/etc/sysconfig/network-scripts/ifcfg-eth0")
	if strings.Contains(string(got.Data), "HWADDR") {
		t.Fatalf("%s", got.Data)
	}
	if !hasNote(r, "note-nics-left") {
		t.Fatalf("%v", noteCodes(r))
	}
	rule := mustFind(t, r.Write, RenameRulePath)
	if !strings.Contains(string(rule.Data), `NAME="eth0"`) || strings.Contains(string(rule.Data), "eth1") {
		t.Fatalf("%s", rule.Data)
	}
}

func TestVeeamOneMACIsCarried(t *testing.T) {
	g := guest(false, file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, ifcfgDHCP))
	r := Rewrite(g, Input{})
	got := mustFind(t, r.Write, "/etc/sysconfig/network-scripts/ifcfg-eth0")
	if strings.Contains(string(got.Data), "HWADDR") {
		t.Fatalf("%s", got.Data)
	}
	mustFind(t, r.Write, RenameRulePath)
}

func TestVeeamSeveralMACsRebindNothingButRemoveForcedMACs(t *testing.T) {
	const eth0, eth1 = "/etc/sysconfig/network-scripts/ifcfg-eth0", "/etc/sysconfig/network-scripts/ifcfg-eth1"
	g := guest(false,
		file(eth0, 0o644, ifcfgDHCP+"MACADDR=02:00:00:00:00:09\n"),
		file(eth1, 0o644, "DEVICE=eth1\nHWADDR="+macB+"\n"),
		file(np, 0o600, "network:\n  ethernets:\n    e: [unclosed\n"),
		file("/etc/myapp/licence.conf", 0o644, "mac = "+macA+"\n"))
	r := Rewrite(g, Input{})
	got := string(mustFind(t, r.Write, eth0).Data)
	if strings.Contains(got, "MACADDR") || !strings.Contains(got, "HWADDR=00:50:56:AB:CD:EF") {
		t.Fatalf("only the forced MAC goes, HWADDR stays: %q", got)
	}
	if _, ok := find(r.Write, eth1); ok {
		t.Fatal("eth1 was changed")
	}
	if _, ok := find(r.Write, RenameRulePath); ok || len(r.Remove) != 0 {
		t.Fatalf("%+v", r)
	}
	if string(mustFind(t, r.Backup, BackupDir+eth0).Data) != ifcfgDHCP+"MACADDR=02:00:00:00:00:09\n" {
		t.Fatal("original not kept")
	}
	for _, c := range []string{"note-mac-carried-unknown", "note-mac-set-removed", "note-netplan-unreadable", "note-mac-other-files"} {
		if !hasNote(r, c) {
			t.Errorf("missing %s: %v", c, noteCodes(r))
		}
	}
	for _, n := range r.Notes {
		if n.Code == "note-mac-carried-unknown" && (!strings.Contains(n.Message, macA) || !strings.Contains(n.Message, macB)) {
			t.Fatalf("%s", n.Message)
		}
	}
}

func TestMACCaseAndQuotes(t *testing.T) {
	g := guest(false, file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, "DEVICE=\"eth0\"\nHWADDR=\"00:50:56:AB:CD:EF\"\nBOOTPROTO=dhcp\n"))
	r := Rewrite(g, Input{OldMACs: []string{"00:50:56:AB:CD:EF"}, Carried: macA})
	got := mustFind(t, r.Write, "/etc/sysconfig/network-scripts/ifcfg-eth0")
	if strings.Contains(string(got.Data), "HWADDR") {
		t.Fatalf("%s", got.Data)
	}
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) {
		t.Fatal("name not taken from a quoted DEVICE")
	}
}

func TestModeKept(t *testing.T) {
	g := guest(false,
		file("/etc/netplan/50-cloud-init.yaml", 0o600, "network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: "+macA+"\n      set-name: ens192\n      dhcp4: true\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if got := mustFind(t, r.Write, "/etc/netplan/50-cloud-init.yaml"); got.Mode != 0o600 {
		t.Fatalf("mode %o", got.Mode)
	}
	if got := mustFind(t, r.Write, RenameRulePath); got.Mode != 0o644 {
		t.Fatalf("rule mode %o", got.Mode)
	}
}

func TestBackupHoldsOriginals(t *testing.T) {
	orig := "DEVICE=eth0\nHWADDR=" + macA + "\n"
	g := guest(false, file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o640, orig))
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	b := mustFind(t, r.Backup, BackupDir+"/etc/sysconfig/network-scripts/ifcfg-eth0")
	if string(b.Data) != orig || b.Mode != 0o640 {
		t.Fatalf("%+v", b)
	}
	if _, ok := find(r.Backup, BackupDir+RenameRulePath); ok {
		t.Fatal("a new file has no original to keep")
	}
}

func TestRewriteTwiceChangesNothing(t *testing.T) {
	g := guest(false,
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `SUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="`+macA+`", NAME="eth0"`+"\n"),
		file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, ifcfgDHCP),
		file("/etc/netplan/01.yaml", 0o600, "network:\n  version: 2\n  ethernets:\n    e:\n      match:\n        macaddress: "+macA+"\n      dhcp4: true\n"))
	for _, in := range []Input{{OldMACs: []string{macA}, Carried: macA}, {}} {
		first := Rewrite(g, in)
		if len(first.Write) == 0 {
			t.Fatal("first pass wrote nothing")
		}
		second := Rewrite(apply(g, first), in)
		if !empty(second) {
			t.Fatalf("second pass: %+v", second)
		}
	}
}

func TestOtherFilesListed(t *testing.T) {
	g := guest(false,
		file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, ifcfgDHCP),
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `SUBSYSTEM=="net", ATTR{address}=="`+macA+`", NAME="eth0"`+"\n"),
		file("/etc/myapp/licence.conf", 0o644, "mac = "+macA+"\n"),
		file("/etc/firewall/rules", 0o644, "allow "+macB+"\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA, macB}, Carried: macA})
	var found bool
	for _, n := range r.Notes {
		if n.Code == "note-mac-other-files" {
			found = true
			if !strings.Contains(n.Message, "/etc/myapp/licence.conf") || !strings.Contains(n.Message, "/etc/firewall/rules") {
				t.Fatalf("%s", n.Message)
			}
			if strings.Contains(n.Message, "ifcfg-eth0") || strings.Contains(n.Message, "70-persistent-net") {
				t.Fatalf("a changed or script-deleted file is listed: %s", n.Message)
			}
		}
	}
	if !found {
		t.Fatalf("%v", noteCodes(r))
	}
	// A MAC that is not old is not listed.
	r = Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	for _, n := range r.Notes {
		if n.Code == "note-mac-other-files" && strings.Contains(n.Message, "/etc/firewall/rules") {
			t.Fatalf("%s", n.Message)
		}
	}
}

func TestNothingToRewrite(t *testing.T) {
	g := guest(true, file("/etc/netplan/50-cloud-init.yaml", 0o600, "network:\n  version: 2\n  ethernets:\n    ens3:\n      dhcp4: true\n"),
		file("/etc/cloud/cloud.cfg", 0o644, "users:\n  - default\n"))
	if r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA}); !empty(r) {
		t.Fatalf("%+v", r)
	}
	if r := Rewrite(g, Input{}); !empty(r) {
		t.Fatalf("%+v", r)
	}
}

func TestMACSettingLineOnANonCarriedCardIsRemovedAndNoted(t *testing.T) {
	// A MAC-setting line on a card that is not carried is still removed (it would cut the server off).
	g := guest(false, file("/etc/sysconfig/network-scripts/ifcfg-eth1", 0o644, "DEVICE=eth1\nMACADDR="+macB+"\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if got := mustFind(t, r.Write, "/etc/sysconfig/network-scripts/ifcfg-eth1"); strings.Contains(string(got.Data), "MACADDR") {
		t.Fatalf("%s", got.Data)
	}
	if !hasNote(r, "note-mac-set-removed") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestDisabledCloudInitKeepsTheGuestsFile(t *testing.T) {
	const eth0 = "/etc/sysconfig/network-scripts/ifcfg-eth0"
	g := Guest{CloudInitInstalled: true, Masked: []string{"/etc/systemd/system/cloud-init.service"},
		Files: []File{file(eth0, 0o644, "DEVICE=eth0\nBOOTPROTO=static\nIPADDR=10.0.0.5\nHWADDR="+macA+"\n")}}
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 0 {
		t.Fatalf("a masked cloud-init never brings the card up, so the guest's file must stay: %+v", r)
	}
	if got := string(mustFind(t, r.Write, eth0).Data); strings.Contains(got, "HWADDR") || !strings.Contains(got, "IPADDR") {
		t.Fatalf("%s", got)
	}
	if !hasNote(r, "note-mac-rebound") || hasNote(r, "note-mac-cloud-init") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestCarriedUnknownNoteSaysForcedMACsStillGo(t *testing.T) {
	g := guest(false,
		file("/etc/sysconfig/network-scripts/ifcfg-eth0", 0o644, ifcfgDHCP+"MACADDR=02:00:00:00:00:09\n"),
		file("/etc/sysconfig/network-scripts/ifcfg-eth1", 0o644, "DEVICE=eth1\nHWADDR="+macB+"\n"))
	for _, n := range Rewrite(g, Input{}).Notes {
		if n.Code == "note-mac-carried-unknown" {
			if strings.Contains(n.Message, "none were changed") || !strings.Contains(n.Message, "no card was rebound") || !strings.Contains(n.Message, "force a MAC address") {
				t.Fatalf("%s", n.Message)
			}
			return
		}
	}
	t.Fatal("no note-mac-carried-unknown")
}
