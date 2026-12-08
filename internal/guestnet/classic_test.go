package guestnet

import (
	"strings"
	"testing"
)

const (
	privA = "06:11:22:33:44:01"
	privB = "06:11:22:33:44:02"
	pubA  = "06:11:22:33:44:03"
	pubB  = "06:11:22:33:44:04"
	other = "06:11:22:33:44:99"
)

var classicIn = ClassicInput{Private: []string{privA, privB}, Public: []string{pubA, pubB}}

// Strings that must not survive in any file written for a Classic guest.
var classicLeftovers = []string{"161.26.", "166.8.", "10.0.0.0/8", "10.215.86.65", "169.57.", "gateway4", "addresses", "routes", "address1", "route1", "GATEWAY", "IPADDR", "HWADDR", "macaddress", "mac-address"}

func noLeftovers(t *testing.T, r Result) {
	t.Helper()
	for _, f := range r.Write {
		for _, s := range classicLeftovers {
			if strings.Contains(string(f.Data), s) {
				t.Fatalf("%s still holds %q:\n%s", f.Path, s, f.Data)
			}
		}
	}
}

func assertBackedUp(t *testing.T, g Guest, r Result, paths ...string) {
	t.Helper()
	for _, p := range paths {
		orig := mustFind(t, g.Files, p)
		if string(mustFind(t, r.Backup, BackupDir+p).Data) != string(orig.Data) {
			t.Fatalf("original of %s not kept", p)
		}
	}
}

const classicNetplanFile = `network:
  version: 2
  ethernets:
    eth0:
      match:
        macaddress: ` + privA + `
      set-name: eth0
      addresses:
      - 10.215.86.115/26
      routes:
      - to: 10.0.0.0/8
        via: 10.215.86.65
      - to: 161.26.0.0/16
        via: 10.215.86.65
      - to: 166.8.0.0/14
        via: 10.215.86.65
      nameservers:
        addresses: [10.0.80.11]
    eth1:
      match:
        macaddress: ` + pubA + `
      set-name: eth1
      addresses:
      - 169.57.1.2/29
      gateway4: 169.57.1.1
`

const cnp = "/etc/netplan/50-cloud-init.yaml"

func TestClassicNetplanPrivateCardBecomesDHCPAndPublicCardGoes(t *testing.T) {
	g := guest(false, file(cnp, 0o600, classicNetplanFile))
	r := RewriteClassic(g, classicIn)
	got := mustFind(t, r.Write, cnp)
	want := "network:\n  version: 2\n  ethernets:\n    eth0:\n      match:\n        name: eth0\n      dhcp4: true\n"
	if string(got.Data) != want || got.Mode != 0o600 {
		t.Fatalf("%q mode %o", got.Data, got.Mode)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, cnp)
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) {
		t.Fatal("the new card is not named as the private card was")
	}
	if !hasNote(r, "note-classic-net-rewritten") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestClassicNetplanFileOfOnlyThePublicCardIsRemoved(t *testing.T) {
	const pubFile = "/etc/netplan/60-public.yaml"
	pub := "network:\n  version: 2\n  ethernets:\n    eth1:\n      match:\n        macaddress: " + pubA + "\n      set-name: eth1\n      gateway4: 169.57.1.1\n"
	priv := "network:\n  version: 2\n  ethernets:\n    eth0:\n      match:\n        macaddress: " + privA + "\n      set-name: eth0\n      addresses: [10.215.86.115/26]\n"
	g := guest(false, file("/etc/netplan/01-private.yaml", 0o644, priv), file(pubFile, 0o644, pub))
	r := RewriteClassic(g, classicIn)
	if len(r.Remove) != 1 || r.Remove[0] != pubFile {
		t.Fatalf("%v", r.Remove)
	}
	assertBackedUp(t, g, r, pubFile, "/etc/netplan/01-private.yaml")
}

const classicNetplanBondFile = `network:
  version: 2
  ethernets:
    eth0:
      match: {macaddress: ` + privA + `}
      set-name: eth0
    eth2:
      match: {macaddress: ` + privB + `}
      set-name: eth2
    eth1:
      match: {macaddress: ` + pubA + `}
      set-name: eth1
    eth3:
      match: {macaddress: ` + pubB + `}
      set-name: eth3
  bonds:
    bond0:
      interfaces: [eth0, eth2]
      parameters: {mode: 802.3ad}
      addresses: [10.215.86.115/26]
      routes:
      - {to: 10.0.0.0/8, via: 10.215.86.65}
      - {to: 166.8.0.0/14, via: 10.215.86.65}
    bond1:
      interfaces: [eth1, eth3]
      addresses: [169.57.1.2/29]
      gateway4: 169.57.1.1
`

func TestClassicNetplanBondOfPrivatePortsBecomesOneCardUnderTheBondsName(t *testing.T) {
	g := guest(false, file(cnp, 0o644, classicNetplanBondFile))
	r := RewriteClassic(g, classicIn)
	want := "network:\n  version: 2\n  ethernets:\n    bond0:\n      match:\n        name: bond0\n      dhcp4: true\n"
	if got := string(mustFind(t, r.Write, cnp).Data); got != want {
		t.Fatalf("%q", got)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, cnp)
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="bond0"`) {
		t.Fatal("the new card is not named as the bond was")
	}
}

func TestClassicNetplanCardFoundByNameFromUdevRule(t *testing.T) {
	in := "network:\n  version: 2\n  ethernets:\n    em1:\n      addresses: [10.215.86.115/26]\n      gateway4: 10.215.86.65\n    em2:\n      addresses: [169.57.1.2/29]\n"
	udev := file("/etc/udev/rules.d/70-persistent-net.rules", 0o644,
		`SUBSYSTEM=="net", ATTR{address}=="`+privA+`", NAME="em1"`+"\n"+`SUBSYSTEM=="net", ATTR{address}=="`+pubA+`", NAME="em2"`+"\n")
	r := RewriteClassic(guest(false, file(cnp, 0o644, in), udev), classicIn)
	want := "network:\n  version: 2\n  ethernets:\n    em1:\n      match:\n        name: em1\n      dhcp4: true\n"
	if got := string(mustFind(t, r.Write, cnp).Data); got != want {
		t.Fatalf("%q", got)
	}
}

func TestClassicCloudInitLiveRemovesBothCardsAndWritesNothing(t *testing.T) {
	g := guest(true, file(cnp, 0o644, classicNetplanFile))
	r := RewriteClassic(g, classicIn)
	if len(r.Remove) != 1 || r.Remove[0] != cnp || len(r.Write) != 0 {
		t.Fatalf("%+v", r)
	}
	assertBackedUp(t, g, r, cnp)
	if !hasNote(r, "note-classic-net-rewritten") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestClassicLeavesACardThatIsNeitherPrivateNorPublic(t *testing.T) {
	in := classicNetplanFile + "    eth5:\n      match:\n        macaddress: " + other + "\n      addresses: [192.168.9.9/24]\n"
	r := RewriteClassic(guest(false, file(cnp, 0o644, in)), classicIn)
	got := string(mustFind(t, r.Write, cnp).Data)
	if !strings.Contains(got, "eth5:") || !strings.Contains(got, "192.168.9.9/24") {
		t.Fatalf("%s", got)
	}
}

func TestClassicWithNoPrivateCardInTheFilesChangesNothingAndWarns(t *testing.T) {
	in := "network:\n  version: 2\n  ethernets:\n    eth1:\n      match:\n        macaddress: " + pubA + "\n      addresses: [169.57.1.2/29]\n"
	r := RewriteClassic(guest(false, file(cnp, 0o644, in)), classicIn)
	if len(r.Write) != 0 || len(r.Remove) != 0 || len(r.Backup) != 0 {
		t.Fatalf("%+v", r)
	}
	if !hasNote(r, "note-classic-net-unchanged") {
		t.Fatalf("%v", noteCodes(r))
	}
}

const (
	ifc0 = "/etc/sysconfig/network-scripts/ifcfg-eth0"
	ifc1 = "/etc/sysconfig/network-scripts/ifcfg-eth1"
	ifc2 = "/etc/sysconfig/network-scripts/ifcfg-eth2"
	ifc3 = "/etc/sysconfig/network-scripts/ifcfg-eth3"
	ifB0 = "/etc/sysconfig/network-scripts/ifcfg-bond0"
	ifB1 = "/etc/sysconfig/network-scripts/ifcfg-bond1"
)

func TestClassicIfcfgPrivateCardBecomesDHCPAndPublicCardGoes(t *testing.T) {
	g := guest(false,
		file(ifc0, 0o644, "DEVICE=eth0\nBOOTPROTO=none\nHWADDR="+strings.ToUpper(privA)+"\nIPADDR=10.215.86.115\nPREFIX=26\nGATEWAY=10.215.86.65\nONBOOT=yes\n"),
		file(ifc1, 0o644, "DEVICE=eth1\nBOOTPROTO=none\nHWADDR="+pubA+"\nIPADDR=169.57.1.2\nPREFIX=29\nGATEWAY=169.57.1.1\nONBOOT=yes\n"))
	r := RewriteClassic(g, classicIn)
	if got := string(mustFind(t, r.Write, ifc0).Data); got != "DEVICE=eth0\nBOOTPROTO=dhcp\nONBOOT=yes\n" {
		t.Fatalf("%q", got)
	}
	if len(r.Remove) != 1 || r.Remove[0] != ifc1 {
		t.Fatalf("%v", r.Remove)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, ifc0, ifc1)
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="eth0"`) {
		t.Fatal("rule")
	}
}

func TestClassicIfcfgBondOfPrivatePortsBecomesOneCardUnderTheBondsName(t *testing.T) {
	g := guest(false,
		file(ifB0, 0o644, "DEVICE=bond0\nTYPE=Bond\nBONDING_OPTS=\"mode=802.3ad miimon=100\"\nBOOTPROTO=none\nIPADDR=10.215.86.115\nPREFIX=26\nGATEWAY=10.215.86.65\nONBOOT=yes\n"),
		file(ifc0, 0o644, "DEVICE=eth0\nMASTER=bond0\nSLAVE=yes\nHWADDR="+privA+"\nONBOOT=yes\n"),
		file(ifc2, 0o644, "DEVICE=eth2\nMASTER=bond0\nSLAVE=yes\nHWADDR="+privB+"\nONBOOT=yes\n"),
		file(ifB1, 0o644, "DEVICE=bond1\nTYPE=Bond\nBONDING_OPTS=\"mode=802.3ad\"\nIPADDR=169.57.1.2\nGATEWAY=169.57.1.1\n"),
		file(ifc1, 0o644, "DEVICE=eth1\nMASTER=bond1\nSLAVE=yes\nHWADDR="+pubA+"\n"),
		file(ifc3, 0o644, "DEVICE=eth3\nMASTER=bond1\nSLAVE=yes\nHWADDR="+pubB+"\n"))
	r := RewriteClassic(g, classicIn)
	if got := string(mustFind(t, r.Write, ifB0).Data); got != "DEVICE=bond0\nBOOTPROTO=dhcp\nONBOOT=yes\n" {
		t.Fatalf("%q", got)
	}
	if strings.Join(r.Remove, " ") != strings.Join([]string{ifB1, ifc0, ifc1, ifc2, ifc3}, " ") {
		t.Fatalf("%v", r.Remove)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, ifB0, ifB1, ifc0, ifc1, ifc2, ifc3)
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="bond0"`) {
		t.Fatal("rule")
	}
}

const (
	nm0 = "/etc/NetworkManager/system-connections/System eth0.nmconnection"
	nm1 = "/etc/NetworkManager/system-connections/System eth1.nmconnection"
	nm2 = "/etc/NetworkManager/system-connections/System eth2.nmconnection"
	nmB = "/etc/NetworkManager/system-connections/bond0.nmconnection"
)

func TestClassicKeyfilePrivateCardBecomesDHCPAndPublicCardGoes(t *testing.T) {
	g := guest(false,
		file(nm0, 0o600, "[connection]\nid=System eth0\nuuid=1111\ntype=ethernet\ninterface-name=eth0\n\n[ethernet]\nmac-address="+strings.ToUpper(privA)+"\n\n[ipv4]\nmethod=manual\naddress1=10.215.86.115/26,10.215.86.65\nroute1=10.0.0.0/8,10.215.86.65\nroute2=161.26.0.0/16,10.215.86.65\n\n[ipv6]\nmethod=ignore\n"),
		file(nm1, 0o600, "[connection]\nid=System eth1\ntype=ethernet\ninterface-name=eth1\n\n[ethernet]\nmac-address="+pubA+"\n\n[ipv4]\nmethod=manual\naddress1=169.57.1.2/29,169.57.1.1\n"))
	r := RewriteClassic(g, classicIn)
	want := "[connection]\nid=System eth0\nuuid=1111\ntype=ethernet\ninterface-name=eth0\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=ignore\n"
	if got := mustFind(t, r.Write, nm0); string(got.Data) != want || got.Mode != 0o600 {
		t.Fatalf("%q mode %o", got.Data, got.Mode)
	}
	if len(r.Remove) != 1 || r.Remove[0] != nm1 {
		t.Fatalf("%v", r.Remove)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, nm0, nm1)
}

func TestClassicKeyfileBondOfPrivatePortsBecomesOneCardUnderTheBondsName(t *testing.T) {
	g := guest(false,
		file(nmB, 0o600, "[connection]\nid=bond0\nuuid=2222\ntype=bond\ninterface-name=bond0\n\n[bond]\nmode=802.3ad\n\n[ipv4]\nmethod=manual\naddress1=10.215.86.115/26,10.215.86.65\nroute1=166.8.0.0/14,10.215.86.65\n"),
		file(nm0, 0o600, "[connection]\nid=System eth0\ntype=ethernet\ninterface-name=eth0\nmaster=bond0\nslave-type=bond\n\n[ethernet]\nmac-address="+privA+"\n"),
		file(nm2, 0o600, "[connection]\nid=System eth2\ntype=ethernet\ninterface-name=eth2\nmaster=2222\nslave-type=bond\n\n[ethernet]\nmac-address="+privB+"\n"))
	r := RewriteClassic(g, classicIn)
	want := "[connection]\nid=bond0\nuuid=2222\ntype=ethernet\ninterface-name=bond0\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=ignore\n"
	if got := string(mustFind(t, r.Write, nmB).Data); got != want {
		t.Fatalf("%q", got)
	}
	if strings.Join(r.Remove, "|") != nm0+"|"+nm2 {
		t.Fatalf("%v", r.Remove)
	}
	noLeftovers(t, r)
	assertBackedUp(t, g, r, nmB, nm0, nm2)
}

func TestClassicWrittenFilesAreUnchangedByASecondRewriteOfTheirResult(t *testing.T) {
	g := guest(false, file(cnp, 0o644, classicNetplanFile))
	r := RewriteClassic(g, classicIn)
	again := RewriteClassic(apply(g, r), ClassicInput{Private: []string{privA}, Public: []string{pubA}})
	if len(again.Write) != 0 || len(again.Remove) != 0 {
		t.Fatalf("%+v", again)
	}
}

// Every source kind but the two Classic kinds goes through Rewrite, which leaves a second card and its gateway alone.
func TestRewriteLeavesTheSecondCardAndItsGatewayAlone(t *testing.T) {
	g := guest(false, file(cnp, 0o600, classicNetplanFile))
	r := RewriteClassic(g, classicIn)
	plain := Rewrite(g, Input{OldMACs: []string{privA, pubA}, Carried: privA})
	got := string(mustFind(t, plain.Write, cnp).Data)
	for _, s := range []string{"eth1:", "gateway4: 169.57.1.1", "161.26.0.0/16", "10.215.86.115/26"} {
		if !strings.Contains(got, s) {
			t.Fatalf("Rewrite changed %q: %s", s, got)
		}
	}
	if hasNote(plain, "note-classic-net-rewritten") || hasNote(r, "note-mac-rebound") {
		t.Fatalf("%v %v", noteCodes(plain), noteCodes(r))
	}
}
