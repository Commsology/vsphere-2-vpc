package plan

import (
	"reflect"
	"strings"
	"testing"
)

func TestMarkCarriedByAddressThenLowestKey(t *testing.T) {
	two := []NIC{
		{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:AB:CD:01", IPs: []string{"192.168.1.5"}},
		{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:AB:CD:02", IPs: []string{"10.0.0.10", "fe80::1"}},
	}
	got := MarkCarried(two, "10.0.0.10")
	if got[0].Carried || !got[1].Carried {
		t.Fatalf("target IP is on the second card: %+v", got)
	}
	if got[0].MAC != "00:50:56:ab:cd:01" || got[1].MAC != "00:50:56:ab:cd:02" {
		t.Fatalf("MACs are not lower-cased: %+v", got)
	}
	if two[0].MAC != "00:50:56:AB:CD:01" || two[1].Carried {
		t.Fatalf("the input was changed: %+v", two)
	}
	for _, ip := range []string{"", "10.9.9.9"} {
		got = MarkCarried([]NIC{two[1], two[0]}, ip)
		if got[0].Carried || !got[1].Carried || got[1].Key != 4000 {
			t.Fatalf("no match (%q) must carry key 4000: %+v", ip, got)
		}
	}
	if MarkCarried(nil, "10.0.0.10") != nil {
		t.Fatal("nil in must be nil out")
	}
}

func TestEveryPlanWarnsMACChanges(t *testing.T) {
	has := func(t *testing.T, p Plan, want ...string) {
		t.Helper()
		got := warningCodes(p)
		for _, w := range want {
			if !hasWarning(p, w) {
				t.Fatalf("want %s in %v", w, got)
			}
		}
		n := 0
		for _, c := range got {
			if c == "plan-mac-changes" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("plan-mac-changes appears %d times in %v", n, got)
		}
	}
	cold := validPlan()
	cold.Guest.Family = "linux"
	has(t, cold, "plan-mac-changes")
	if m := warningByCode(cold, "plan-mac-changes"); !strings.Contains(m, "software licensed to a MAC address must be licensed again") {
		t.Fatalf("text: %s", m)
	}

	warm := warmPlan()
	warm.Guest.ToolsRunning = false
	has(t, warm, "plan-warm-linux-without-tools", "plan-mac-changes")

	win := validPlan()
	win.Guest.Family = "windows"
	win.Guest.Firmware = "efi"
	has(t, win, "plan-mac-changes")

	withNIC := validPlan()
	withNIC.VM.NICs = MarkCarried([]NIC{{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:AB:CD:01"}}, "")
	if m := warningByCode(withNIC, "plan-mac-changes"); !strings.Contains(m, "00:50:56:ab:cd:01") {
		t.Fatalf("does not name the source's MAC: %s", m)
	}

	vee := goodVeeamPlan()
	has(t, vee, "plan-mac-changes")
	if m := warningByCode(vee, "plan-mac-changes"); !strings.Contains(m, "not reported by VBR") {
		t.Fatalf("Veeam text: %s", m)
	}
}

func TestTwoCardsWarnNotCarried(t *testing.T) {
	p := validPlan()
	p.VM.NICs = MarkCarried([]NIC{
		{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:ab:cd:01", IPs: []string{"192.168.1.5"}},
		{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:ab:cd:02", IPs: []string{"10.0.0.10"}},
	}, p.Target.IP)
	m := warningByCode(p, "plan-nics-not-carried")
	for _, want := range []string{"web1", "2 network cards", "Network adapter 2", "Network adapter 1"} {
		if !strings.Contains(m, want) {
			t.Fatalf("warning lacks %q: %s", want, m)
		}
	}
	p.VM.NICs = p.VM.NICs[1:]
	if hasWarning(p, "plan-nics-not-carried") {
		t.Fatal("warns with one card")
	}
}

func TestNICsMarshalOnlyWhenPresent(t *testing.T) {
	p := validPlan()
	p.VM.NICs = []NIC{{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:ab:cd:01", IPs: []string{"10.0.0.10"}, Carried: true}}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil || !reflect.DeepEqual(got.VM.NICs, p.VM.NICs) {
		t.Fatalf("round trip: %+v %v\n%s", got.VM.NICs, err, b)
	}
}

func TestCheckRefusesUnlessOneCardCarried(t *testing.T) {
	two := []NIC{
		{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:ab:cd:01"},
		{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:ab:cd:02"},
	}
	p := validPlan()
	p.VM.NICs = append([]NIC(nil), two...)
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-nics-carried-not-one") {
		t.Fatalf("no carried card not refused: %v", errs)
	}
	if hasWarning(p, "plan-nics-not-carried") {
		t.Fatal("the warning names a carried card the plan does not have")
	}
	p.VM.NICs[0].Carried, p.VM.NICs[1].Carried = true, true
	errs := p.Check(subnetCIDR)
	if !hasCode(errs, "plan-nics-carried-not-one") {
		t.Fatalf("two carried cards not refused: %v", errs)
	}
	if !strings.Contains(errs[0].Error(), "2") {
		t.Fatalf("%v", errs[0])
	}
	if hasWarning(p, "plan-nics-not-carried") {
		t.Fatal("the warning trusts two carried cards")
	}
	p.VM.NICs[0].Carried = false
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("one carried card refused: %v", errs)
	}
	p.VM.NICs = nil
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("a plan with no cards recorded is refused: %v", errs)
	}
}
