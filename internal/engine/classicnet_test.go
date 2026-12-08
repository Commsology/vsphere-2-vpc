package engine

import (
	"context"
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

const (
	clPrivMAC = "06:11:22:33:44:01"
	clPubMAC  = "06:11:22:33:44:03"
)

const clNetplan = `network:
  version: 2
  ethernets:
    eth0:
      match:
        macaddress: ` + clPrivMAC + `
      set-name: eth0
      addresses:
      - 10.215.86.115/26
      routes:
      - to: 10.0.0.0/8
        via: 10.215.86.65
    eth1:
      match:
        macaddress: ` + clPubMAC + `
      set-name: eth1
      addresses:
      - 169.57.1.2/28
      gateway4: 169.57.1.1
`

func netFixOf(t *testing.T, kind string) (guestnet.Result, guestnet.Guest, plan.Plan) {
	t.Helper()
	w, e := newWorld(t)
	g := guestnet.Guest{Files: []guestnet.File{{Path: "/etc/netplan/50-cloud-init.yaml", Mode: 0o644, Data: []byte(clNetplan)}}}
	w.worker.netGuest = g
	p := testPlan()
	p.Kind = kind
	p.VM.NICs = []plan.NIC{{Key: 0, Label: plan.ClassicPrivateLabel, MAC: clPrivMAC, Carried: true}, {Key: 1, Label: plan.ClassicPublicLabel, MAC: clPubMAC}}
	r := newRun(e, context.Background(), Options{}, "n1")
	r.kind = kind
	r.rec.Plan = p
	r.wk = w.worker
	res, err := r.netFix("vdb", "")
	if err != nil {
		t.Fatal(err)
	}
	return res, g, p
}

func TestNetFixOfAClassicGuestUsesTheClassicRewrite(t *testing.T) {
	for _, kind := range []string{plan.SourceClassicVSI, plan.SourceClassicBM} {
		res, g, p := netFixOf(t, kind)
		priv, pub := p.ClassicCardMACs()
		want := guestnet.RewriteClassic(g, guestnet.ClassicInput{Private: priv, Public: pub})
		if !reflect.DeepEqual(res.Write, want.Write) || !reflect.DeepEqual(res.Remove, want.Remove) {
			t.Errorf("%s: the Classic rewrite was not used:\n%+v\nwant\n%+v", kind, res, want)
		}
	}
}

func TestNetFixOfAnyOtherSourceStillUsesTheShippedRewrite(t *testing.T) {
	res, g, p := netFixOf(t, plan.SourceVSphere)
	var in guestnet.Input
	for _, n := range p.VM.NICs {
		in.OldMACs = append(in.OldMACs, n.MAC)
		if n.Carried {
			in.Carried = n.MAC
		}
	}
	want := guestnet.Rewrite(g, in)
	if !reflect.DeepEqual(res.Write, want.Write) || !reflect.DeepEqual(res.Remove, want.Remove) {
		t.Fatalf("a vSphere move must keep using Rewrite:\n%+v\nwant\n%+v", res, want)
	}
	classic := guestnet.RewriteClassic(g, func() guestnet.ClassicInput {
		a, b := p.ClassicCardMACs()
		return guestnet.ClassicInput{Private: a, Public: b}
	}())
	if reflect.DeepEqual(want.Write, classic.Write) {
		t.Fatal("the fixture does not tell the two rewrites apart")
	}
}
