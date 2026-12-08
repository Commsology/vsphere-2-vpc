package guestnet

import (
	"strings"
	"testing"
)

const kf = "/etc/NetworkManager/system-connections/ens192.nmconnection"

func TestKeyfileAutoWithMAC(t *testing.T) {
	in := "[connection]\nid=ens192\ntype=ethernet\n\n[ethernet]\nmac-address=00:50:56:AB:CD:EF\n\n[ipv4]\nmethod=auto\n"
	udev := file("/etc/udev/rules.d/70-persistent-net.rules", 0o644, `ATTR{address}=="`+macA+`", NAME="ens192"`+"\n")
	r := Rewrite(guest(false, file(kf, 0o600, in), udev), Input{OldMACs: []string{macA}, Carried: macA})
	got := mustFind(t, r.Write, kf)
	want := "[connection]\nid=ens192\ntype=ethernet\ninterface-name=ens192\n\n[ethernet]\n\n[ipv4]\nmethod=auto\n"
	if string(got.Data) != want || got.Mode != 0o600 {
		t.Fatalf("%q mode %o", got.Data, got.Mode)
	}
}

func TestKeyfileNameFromInterfaceName(t *testing.T) {
	in := "[connection]\nid=x\ninterface-name=ens192\n\n[ethernet]\nmac-address=" + macA + "\n"
	r := Rewrite(guest(false, file(kf, 0o600, in)), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, kf).Data)
	if strings.Count(got, "interface-name=") != 1 || !strings.Contains(string(mustFind(t, r.Write, RenameRulePath).Data), `NAME="ens192"`) {
		t.Fatalf("%s", got)
	}
}

func TestKeyfileClonedMACRemoved(t *testing.T) {
	in := "[connection]\nid=ens192\n\n[ethernet]\ncloned-mac-address=02:00:00:00:00:77\n\n[ipv4]\nmethod=auto\n"
	r := Rewrite(guest(false, file(kf, 0o600, in)), Input{OldMACs: []string{macA}, Carried: macA})
	got := string(mustFind(t, r.Write, kf).Data)
	if strings.Contains(got, "cloned-mac-address") || !strings.Contains(got, "method=auto") {
		t.Fatalf("%s", got)
	}
}

func TestKeyfileCloudInitLiveRemovesFile(t *testing.T) {
	in := "[connection]\nid=ens192\n\n[ethernet]\nmac-address=" + macA + "\n\n[ipv4]\nmethod=auto\n"
	r := Rewrite(guest(true, file(kf, 0o600, in)), Input{OldMACs: []string{macA}, Carried: macA})
	if len(r.Remove) != 1 || r.Remove[0] != kf {
		t.Fatalf("%+v", r)
	}
}
