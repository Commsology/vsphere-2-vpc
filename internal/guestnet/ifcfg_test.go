package guestnet

import (
	"strings"
	"testing"
)

const ifc = "/etc/sysconfig/network-scripts/ifcfg-eth0"

func TestIfcfgDHCPWithHWADDR(t *testing.T) {
	r := Rewrite(guest(false, file(ifc, 0o644, ifcfgDHCP)), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, ifc).Data)
	if got != "DEVICE=eth0\nBOOTPROTO=dhcp\nONBOOT=yes\n" {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) {
		t.Fatal("rule")
	}
}

func TestIfcfgStaticWithHWADDR(t *testing.T) {
	in := "DEVICE=eth0\nBOOTPROTO=none\nIPADDR=10.0.0.5\nPREFIX=24\nHWADDR=" + macA + "\n"
	r := Rewrite(guest(false, file(ifc, 0o644, in)), Input{OldMACs: []string{macA}, Carried: macA})
	if got := string(mustFind(t, r.Write, ifc).Data); got != "DEVICE=eth0\nBOOTPROTO=none\nIPADDR=10.0.0.5\nPREFIX=24\n" {
		t.Fatalf("%q", got)
	}
}

func TestIfcfgMACADDRAndLLADDRRemoved(t *testing.T) {
	const suse = "/etc/sysconfig/network/ifcfg-eth1"
	g := guest(false,
		file(ifc, 0o644, "DEVICE=eth0\nMACADDR=02:00:00:00:00:01\nBOOTPROTO=dhcp\n"),
		file(suse, 0o600, "BOOTPROTO='dhcp'\nLLADDR='02:00:00:00:00:02'\nSTARTMODE='auto'\n"))
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if got := string(mustFind(t, r.Write, ifc).Data); got != "DEVICE=eth0\nBOOTPROTO=dhcp\n" {
		t.Fatalf("%q", got)
	}
	if got := mustFind(t, r.Write, suse); string(got.Data) != "BOOTPROTO='dhcp'\nSTARTMODE='auto'\n" || got.Mode != 0o600 {
		t.Fatalf("%+v", got)
	}
}

func TestIfcfgCloudInitLiveRemovesFile(t *testing.T) {
	r := Rewrite(guest(true, file(ifc, 0o644, ifcfgDHCP)), Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 1 || r.Remove[0] != ifc || len(r.Write) != 0 {
		t.Fatalf("%+v", r)
	}
	if string(mustFind(t, r.Backup, BackupDir+ifc).Data) != ifcfgDHCP {
		t.Fatal("original not kept")
	}
	if !hasNote(r, "note-mac-cloud-init") || hasNote(r, "note-mac-rebound") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestIfcfgNameFromFileSuffix(t *testing.T) {
	r := Rewrite(guest(false, file("/etc/sysconfig/network-scripts/ifcfg-em1", 0o644, "HWADDR="+macA+"\nBOOTPROTO=dhcp\n")), Input{OldMACs: []string{macA}, Carried: macA})
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="em1"`) {
		t.Fatalf("%s", mustFind(t, r.Write, RenameRulePath).Data)
	}
}
