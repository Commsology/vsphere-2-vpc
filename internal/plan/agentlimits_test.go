package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func messageCodes(ms []help.Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Code)
	}
	return out
}

func hasCodeIn(codes []string, want string) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}

func TestAWindowsServerOlderThan2016IsRefusedForTheAgent(t *testing.T) {
	for year, want := range map[string]bool{"2008": true, "2012": true, "2016": false, "2022": false} {
		p := goodAgentPlan(SourceClassicVSI)
		p.Guest = Guest{Family: "windows", OSSystem: "windows-server", OSVersion: year, Firmware: "bios"}
		got := hasCodeIn(codes(p.Check("10.250.0.0/24")), "agent-windows-too-old")
		if got != want {
			t.Errorf("windows server %s: agent-windows-too-old = %v, want %v", year, got, want)
		}
	}
}

func TestAnOldDistributionIsWarnedThatItsKernelHasNoTrackerBeforeTheAgentIsInstalled(t *testing.T) {
	for _, tc := range []struct {
		system, version string
		want            bool
	}{
		{"centos-linux", "7", true}, {"rhel", "7", true}, {"rhel", "8", true}, {"rocky", "8", true},
		{"ubuntu", "18.04", true}, {"ubuntu", "20.04", true}, {"debian", "11", true},
		{"rhel", "9", false}, {"rocky", "9", false}, {"ubuntu", "22.04", false}, {"ubuntu", "24.04", false}, {"debian", "12", false},
		{"sles", "15", false}, {"", "", false},
	} {
		p := goodAgentPlan(SourceClassicVSI)
		p.Guest.OSSystem, p.Guest.OSVersion = tc.system, tc.version
		got := hasCodeIn(messageCodes(p.Warnings()), "agent-no-tracker")
		if got != tc.want {
			t.Errorf("%s %s: agent-no-tracker = %v, want %v", tc.system, tc.version, got, tc.want)
		}
	}
	cold := goodClassicPlan(SourceClassicVSI)
	cold.Guest.OSSystem, cold.Guest.OSVersion = "centos-linux", "7"
	if hasCodeIn(messageCodes(cold.Warnings()), "agent-no-tracker") {
		t.Error("a cold plan has no agent and must not carry the agent's warning")
	}
}

func TestThePlanWarningSaysTheKernelIsReadWhenTheAgentConnects(t *testing.T) {
	p := goodAgentPlan(SourceClassicVSI)
	p.Guest.OSSystem, p.Guest.OSVersion = "rhel", "8"
	for _, m := range p.Warnings() {
		if m.Code == "agent-no-tracker" {
			if !strings.Contains(m.Message, "Red Hat Enterprise Linux 8") || !strings.Contains(m.Message, "expected") {
				t.Fatalf("%s", m.Message)
			}
			return
		}
	}
	t.Fatal("no warning")
}

func TestTheAgentsFactsDecideTheWarningsAndRefusals(t *testing.T) {
	hook := func(p *Plan) {
		p.Agent = &AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 10, WatchdogMinutes: 5, PreCutoverHook: "/usr/local/bin/stop-db"}
	}
	for name, tc := range map[string]struct {
		edit     func(*Plan)
		facts    guestlink.SystemFacts
		refusals []string
		warnings []string
	}{
		"healthy":                         {nil, guestlink.SystemFacts{Kernel: "6.8.0"}, nil, nil},
		"old kernel":                      {nil, guestlink.SystemFacts{Kernel: "3.10.0", NoTracker: "kernel 3.10 is older than 5.14"}, nil, []string{"agent-no-tracker"}},
		"lockdown":                        {nil, guestlink.SystemFacts{Kernel: "6.8.0", NoTracker: "kernel lockdown is in confidentiality mode"}, nil, []string{"agent-no-tracker"}},
		"hung task panic":                 {nil, guestlink.SystemFacts{Kernel: "6.8.0", HungTaskPanic: true}, []string{"agent-freeze-panic"}, nil},
		"unfreezable":                     {nil, guestlink.SystemFacts{Kernel: "6.8.0", Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}}}, []string{"agent-unfreezable"}, nil},
		"unfreezable but stopped by hook": {hook, guestlink.SystemFacts{Kernel: "6.8.0", Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}}}, nil, nil},
		"quiesce off": {func(p *Plan) {
			off := false
			p.Agent = &AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 10, WatchdogMinutes: 5, Quiesce: &off}
		}, guestlink.SystemFacts{Kernel: "6.8.0", HungTaskPanic: true, Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}}}, nil, nil},
		"hook does not excuse the panic": {hook, guestlink.SystemFacts{Kernel: "6.8.0", HungTaskPanic: true}, []string{"agent-freeze-panic"}, nil},
	} {
		p := goodAgentPlan(SourceClassicVSI)
		if tc.edit != nil {
			tc.edit(&p)
		}
		errs, warns := p.CheckAgentSystem(tc.facts)
		if got := codes(errs); strings.Join(got, ",") != strings.Join(tc.refusals, ",") {
			t.Errorf("%s: refusals %v, want %v", name, got, tc.refusals)
		}
		if got := messageCodes(warns); strings.Join(got, ",") != strings.Join(tc.warnings, ",") {
			t.Errorf("%s: warnings %v, want %v", name, got, tc.warnings)
		}
	}
}

func TestTheRefusalsNameWhatToChange(t *testing.T) {
	p := goodAgentPlan(SourceClassicVSI)
	errs, _ := p.CheckAgentSystem(guestlink.SystemFacts{Kernel: "6.8.0", HungTaskPanic: true,
		Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}, {Path: "/srv", FSType: "ntfs"}}})
	text := ""
	for _, e := range errs {
		text += e.Error() + "\n"
	}
	for _, want := range []string{"/data", "zfs", "/srv", "preCutoverHook", "kernel.hung_task_panic", "sysctl"} {
		if !strings.Contains(text, want) {
			t.Errorf("the refusals do not say %q: %s", want, text)
		}
	}
}
