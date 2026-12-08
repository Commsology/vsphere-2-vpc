package guestnet

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const np = "/etc/netplan/50-cloud-init.yaml"

func netplanGuest(cloudInit bool, body string) Guest {
	return guest(cloudInit, file(np, 0o600, body))
}

func TestNetplanMatchSetNameRebound(t *testing.T) {
	body := "# generated\nnetwork:\n  version: 2\n  ethernets:\n    lan0:\n      match:\n        macaddress: " + macA + "\n      set-name: lan0\n      dhcp4: true\n"
	r := Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, np).Data)
	if strings.Contains(got, "set-name") || strings.Contains(got, "macaddress") || !strings.Contains(got, "# generated") {
		t.Fatalf("%s", got)
	}
	var doc struct {
		Network struct {
			Ethernets map[string]struct {
				Match map[string]string `yaml:"match"`
			} `yaml:"ethernets"`
		} `yaml:"network"`
	}
	if err := yaml.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if m := doc.Network.Ethernets["lan0"].Match; len(m) != 1 || m["name"] != "lan0" {
		t.Fatalf("match = %v\n%s", m, got)
	}
	if !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="lan0"`) {
		t.Fatal("no rename rule")
	}
	if !hasNote(r, "note-mac-rebound") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestNetplanMatchWithoutSetNameUsesDriver(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: " + macA + "\n      dhcp4: true\n"
	r := Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, np).Data)
	if !strings.Contains(got, "driver: virtio_net") || strings.Contains(got, "macaddress") {
		t.Fatalf("%s", got)
	}
	if _, ok := find(r.Write, RenameRulePath); ok {
		t.Fatal("no old name, so no rename rule")
	}
}

func TestNetplanSetMACRemoved(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    ens3:\n      dhcp4: true\n      macaddress: 02:00:00:00:00:99\n"
	r := Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, np).Data)
	if strings.Contains(got, "macaddress") || !strings.Contains(got, "dhcp4: true") {
		t.Fatalf("%s", got)
	}
	// Under match, macaddress is a selector and a card that is not carried is left alone.
	body = "network:\n  version: 2\n  ethernets:\n    e1:\n      match:\n        macaddress: " + macB + "\n      dhcp4: true\n"
	r = Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA, macB}, Carried: macA})
	if len(r.Write) != 0 {
		t.Fatalf("%+v", r.Write)
	}
}

func TestNetplanFlowStyle(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    ens192: {match: {macaddress: \"" + strings.ToUpper(macA) + "\"}, set-name: eth0, dhcp4: true}\n"
	r := Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, np).Data)
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	if strings.Contains(got, "set-name") || strings.Contains(strings.ToLower(got), "macaddress") || !strings.Contains(got, "name: eth0") {
		t.Fatalf("%s", got)
	}
}

func TestNetplanUnreadableLeftAlone(t *testing.T) {
	body := "network:\n  ethernets:\n    e: [unclosed\n      macaddress: " + macA + "\n"
	g := netplanGuest(false, body)
	r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Write) != 0 || len(r.Remove) != 0 || len(r.Backup) != 0 {
		t.Fatalf("%+v", r)
	}
	if !hasNote(r, "note-netplan-unreadable") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestNetplanCloudInitLiveRemovesCard(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: " + macA + "\n      set-name: eth0\n      dhcp4: true\n    ens224:\n      match:\n        macaddress: " + macB + "\n      dhcp4: true\n"
	r := Rewrite(netplanGuest(true, body), Input{OldMACs: []string{macA, macB}, Carried: macA})
	got := string(mustFind(t, r.Write, np).Data)
	if strings.Contains(got, "ens192") || !strings.Contains(got, "ens224") || !strings.Contains(got, macB) {
		t.Fatalf("%s", got)
	}
	if !hasNote(r, "note-mac-cloud-init") {
		t.Fatalf("%v", noteCodes(r))
	}
	// One card only: the file goes.
	one := "network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: " + macA + "\n      dhcp4: true\n"
	r = Rewrite(netplanGuest(true, one), Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 1 || r.Remove[0] != np || len(r.Write) != 0 {
		t.Fatalf("%+v", r)
	}
	mustFind(t, r.Backup, BackupDir+np)
}

func TestNetplanSeveralDocumentsLeftAlone(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    e:\n      match:\n        macaddress: " + macA + "\n---\nnetwork:\n  version: 2\n"
	r := Rewrite(netplanGuest(false, body), Input{OldMACs: []string{macA}, Carried: macA})
	if _, ok := find(r.Write, np); ok || len(r.Remove) != 0 || !hasNote(r, "note-netplan-unreadable") {
		t.Fatalf("%+v", r)
	}
}

func TestCloudInitLiveWritesNoRenameRule(t *testing.T) {
	// cloud-init's fallback settings on a VMware Ubuntu guest pin the card by MAC address and name it.
	body := "network:\n  version: 2\n  ethernets:\n    ens192:\n      match:\n        macaddress: " + macA + "\n      set-name: ens192\n      dhcp4: true\n"
	for _, in := range []Input{{OldMACs: []string{macA}, Carried: macA}, {}} {
		r := Rewrite(netplanGuest(true, body), in)
		if _, ok := find(r.Write, RenameRulePath); ok {
			t.Fatalf("cloud-init names the card when it sets up the network, so no rename rule: %+v", r.Write)
		}
		if len(r.Remove) != 1 || r.Remove[0] != np || !hasNote(r, "note-mac-cloud-init") || hasNote(r, "note-mac-rebound") {
			t.Fatalf("%+v %v", r, noteCodes(r))
		}
	}
}

func TestCloudInitLiveKeepsACardABridgeNames(t *testing.T) {
	body := "network:\n  version: 2\n  ethernets:\n    lan:\n      match:\n        macaddress: " + macA + "\n      set-name: lan0\n  bridges:\n    br0:\n      interfaces: [lan]\n      dhcp4: true\n"
	r := Rewrite(netplanGuest(true, body), Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 0 {
		t.Fatalf("netplan refuses a bridge that names a card no file defines: %+v", r)
	}
	got := string(mustFind(t, r.Write, np).Data)
	var doc struct {
		Network struct {
			Ethernets map[string]struct {
				Match map[string]string `yaml:"match"`
			} `yaml:"ethernets"`
			Bridges map[string]struct {
				Interfaces []string `yaml:"interfaces"`
			} `yaml:"bridges"`
		} `yaml:"network"`
	}
	if err := yaml.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if m := doc.Network.Ethernets["lan"].Match; len(m) != 1 || m["name"] != "lan0" || strings.Contains(got, "set-name") {
		t.Fatalf("the card is rebound by name: %s", got)
	}
	if b := doc.Network.Bridges["br0"].Interfaces; len(b) != 1 || b[0] != "lan" {
		t.Fatalf("%s", got)
	}
	if _, ok := find(r.Write, RenameRulePath); ok {
		t.Fatal("cloud-init sets up the network, so no rename rule")
	}
	if !hasNote(r, "note-mac-netplan-member") || hasNote(r, "note-mac-cloud-init") || hasNote(r, "note-mac-set-removed") || hasNote(r, "note-mac-other-files") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func TestCloudInitLiveKeepsBondAndVLANMembersInOtherFiles(t *testing.T) {
	cards := "network:\n  version: 2\n  ethernets:\n    e0:\n      match:\n        macaddress: " + macA + "\n      set-name: eth0\n"
	for _, other := range []string{
		"network:\n  version: 2\n  bonds:\n    bond0:\n      interfaces: [e0]\n",
		"network:\n  version: 2\n  vlans:\n    vlan10:\n      id: 10\n      link: e0\n",
	} {
		g := guest(true, file(np, 0o600, cards), file("/etc/netplan/60-other.yaml", 0o600, other))
		r := Rewrite(g, Input{OldMACs: []string{macA}, Carried: macA})
		if len(r.Remove) != 0 || !strings.Contains(string(mustFind(t, r.Write, np).Data), "name: eth0") || !hasNote(r, "note-mac-netplan-member") {
			t.Fatalf("%s: %+v %v", other, r, noteCodes(r))
		}
	}
}

func TestCloudInitLiveMemberWithoutANameMatchesNoNewCard(t *testing.T) {
	// With no old name and no rename rule, a driver match would make a second definition of cloud-init's card.
	body := "network:\n  version: 2\n  ethernets:\n    lan:\n      match:\n        macaddress: " + macA + "\n  bridges:\n    br0:\n      interfaces: [lan]\n      dhcp4: true\n"
	r := Rewrite(netplanGuest(true, body), Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 0 || len(r.Write) != 0 || strings.Contains(fmtResult(r), "virtio_net") {
		t.Fatalf("the card stays as it was: %+v", r)
	}
	if !hasNote(r, "note-mac-netplan-member") || hasNote(r, "note-mac-other-files") {
		t.Fatalf("%v", noteCodes(r))
	}
}

func fmtResult(r Result) string {
	var b strings.Builder
	for _, f := range r.Write {
		b.Write(f.Data)
	}
	return b.String()
}
