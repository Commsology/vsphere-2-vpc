package guestnet

import (
	"strings"
	"testing"
)

func TestUdevNameIsTheOldName(t *testing.T) {
	const p = "/etc/udev/rules.d/70-persistent-net.rules"
	rules := "# net\nSUBSYSTEM==\"net\", ACTION==\"add\", DRIVERS==\"?*\", ATTR{address}==\"" + strings.ToUpper(macA) + "\", ATTR{type}==\"1\", KERNEL==\"eth*\", NAME=\"eth0\"\n"
	r := Rewrite(guest(false, file(p, 0o644, rules)), Input{OldMACs: []string{macA}, Carried: macA})
	rule := mustFind(t, r.Write, RenameRulePath)
	want := "SUBSYSTEM==\"net\", ACTION==\"add\", DRIVERS==\"virtio_net\", NAME=\"eth0\"\n"
	if string(rule.Data) != want {
		t.Fatalf("%q", rule.Data)
	}
	if _, ok := find(r.Write, p); ok || len(r.Remove) != 0 {
		t.Fatalf("persistent-net rules must be left to guest-fix.sh: %+v", r)
	}
	if len(r.Backup) != 0 {
		t.Fatalf("%+v", r.Backup)
	}
}

func TestDifferentNamesFirstWins(t *testing.T) {
	g := guest(false,
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `ATTR{address}=="`+macA+`", NAME="eth0"`+"\n"),
		file("/etc/sysconfig/network-scripts/ifcfg-lan1", 0o644, "DEVICE=lan1\nHWADDR="+macA+"\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) || !hasNote(r, "note-mac-names-differ") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestRenameRuleNotRewrittenWhenSame(t *testing.T) {
	g := guest(false,
		file(RenameRulePath, 0o644, "SUBSYSTEM==\"net\", ACTION==\"add\", DRIVERS==\"virtio_net\", NAME=\"eth0\"\n"),
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `ATTR{address}=="`+macA+`", NAME="eth0"`+"\n"))
	if r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA}); len(r.Write) != 0 || len(r.Backup) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestVeeamStaleUdevEntryAloneRebindsNothing(t *testing.T) {
	g := guest(false,
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `SUBSYSTEM=="net", ATTR{address}=="`+macB+`", NAME="eth0"`+"\n"),
		file("/etc/netplan/01.yaml", 0o600, "network:\n  version: 2\n  ethernets:\n    all:\n      match:\n        name: \"en*\"\n      dhcp4: true\n"))
	r := Rewrite(g, Input{})
	if !empty(r) {
		t.Fatalf("a persistent-net entry is often stale and must not pick the card on a Veeam move: %+v", r)
	}
}

func TestVeeamUdevEntriesAreNotCountedAsCards(t *testing.T) {
	const eth0 = "/etc/sysconfig/network-scripts/ifcfg-eth0"
	g := guest(false,
		file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `SUBSYSTEM=="net", ATTR{address}=="`+macB+`", NAME="eth1"`+"\n"+`SUBSYSTEM=="net", ATTR{address}=="`+macA+`", NAME="eth0"`+"\n"),
		file(eth0, 0o644, ifcfgDHCP))
	r := Rewrite(g, Input{})
	if hasNote(r, "note-mac-carried-unknown") {
		t.Fatalf("%v", noteCodes(r))
	}
	if strings.Contains(string(mustFind(t, r.Write, eth0).Data), "HWADDR") {
		t.Fatal("the ifcfg card is carried")
	}
	// The udev entry still gives the old name once the carried address is known.
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) {
		t.Fatal("no rule")
	}
}
