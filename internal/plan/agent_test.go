package plan

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func goodAgentPlan(kind string) Plan {
	p := goodClassicPlan(kind)
	p.Mode = ModeWarm
	p.SourceMode = SourceModeAgent
	if kind == SourceClassicBM {
		p.Target.BareMetal = nil
	}
	return p
}

func codes(errs []error) []string {
	var out []string
	for _, e := range errs {
		out = append(out, help.CodeOf(e))
	}
	return out
}

func TestAnAgentPlanForAClassicServerIsAccepted(t *testing.T) {
	for _, kind := range []string{SourceClassicVSI, SourceClassicBM} {
		if errs := goodAgentPlan(kind).Check("10.250.0.0/24"); len(errs) != 0 {
			t.Fatalf("a good %s agent plan was refused: %v", kind, errs)
		}
	}
}

func TestAgentModeRefusesWhatTheEngineCannotMoveSafely(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Plan)
		code string
	}{
		"cold":         {func(p *Plan) { p.Mode = ModeCold }, "plan-agent-needs-warm"},
		"unknown mode": {func(p *Plan) { p.SourceMode = "rescue-ish" }, "plan-source-mode-unknown"},
		"bare metal":   {func(p *Plan) { p.Target.Kind = "bare-metal" }, "plan-agent-bare-metal-target"},
		"windows":      {func(p *Plan) { p.Guest = Guest{Family: "windows", OSSystem: "windows-server", Firmware: "bios"} }, "plan-agent-windows-not-built"},
		"vsphere":      {func(p *Plan) { p.Kind = SourceVSphere }, "plan-agent-source-kind"},
		"final pass": {func(p *Plan) {
			p.Agent = &AgentSettings{FinalPassSeconds: 0, StreamIntervalSeconds: 10, WatchdogMinutes: 5}
		}, "plan-agent-setting-out-of-range"},
		"stream interval": {func(p *Plan) {
			p.Agent = &AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 0, WatchdogMinutes: 5}
		}, "plan-agent-setting-out-of-range"},
		"watchdog": {func(p *Plan) {
			p.Agent = &AgentSettings{FinalPassSeconds: 60, StreamIntervalSeconds: 10, WatchdogMinutes: 0}
		}, "plan-agent-setting-out-of-range"},
		"catch-up passes": {func(p *Plan) {
			p.Warm = &WarmSettings{IntervalMinutes: 10, FinalPassMinutes: 1, MaxCatchUpPasses: 99, StopWaitMinutes: 10}
		}, "plan-warm-setting-out-of-range"},
	} {
		p := goodAgentPlan(SourceClassicVSI)
		tc.edit(&p)
		found := false
		for _, e := range p.Check("10.250.0.0/24") {
			found = found || help.CodeOf(e) == tc.code
		}
		if !found {
			t.Errorf("%s: want %s, got %v", name, tc.code, codes(p.Check("10.250.0.0/24")))
		}
	}
}

func TestAWarmClassicPlanWithNoSourceModeIsStillRefused(t *testing.T) {
	p := goodClassicPlan(SourceClassicVSI)
	p.Mode = ModeWarm
	got := codes(p.Check("10.250.0.0/24"))
	if len(got) == 0 || got[0] != "plan-classic-cold-only" {
		t.Fatalf("got %v", got)
	}
}

func TestAgentSettingsDefaultsAreTheSpecs(t *testing.T) {
	a := goodAgentPlan(SourceClassicVSI).AgentSettings()
	if a.FinalPassSeconds != 60 || a.StreamIntervalSeconds != 10 || a.WatchdogMinutes != 5 || !a.FenceOn() || !a.QuiesceOn() || a.PreCutoverHook != "" {
		t.Fatalf("defaults %+v", a)
	}
	off := false
	p := goodAgentPlan(SourceClassicVSI)
	p.Agent = &AgentSettings{FinalPassSeconds: 30, StreamIntervalSeconds: 5, WatchdogMinutes: 2, Fence: &off, PreCutoverHook: "/usr/local/bin/stop-db"}
	a = p.AgentSettings()
	if a.FinalPassSeconds != 30 || a.StreamIntervalSeconds != 5 || a.WatchdogMinutes != 2 || a.FenceOn() || !a.QuiesceOn() || a.PreCutoverHook != "/usr/local/bin/stop-db" {
		t.Fatalf("set %+v", a)
	}
	if errs := p.Check("10.250.0.0/24"); len(errs) != 0 {
		t.Fatalf("settings in range were refused: %v", errs)
	}
}

func TestAgentPlanRoundTripsThroughYAML(t *testing.T) {
	off := false
	p := goodAgentPlan(SourceClassicVSI)
	p.Agent = &AgentSettings{FinalPassSeconds: 30, StreamIntervalSeconds: 5, WatchdogMinutes: 2, Quiesce: &off}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceMode != SourceModeAgent || !got.IsAgent() || got.Agent == nil || got.Agent.Quiesce == nil || *got.Agent.Quiesce || got.Agent.FinalPassSeconds != 30 {
		t.Fatalf("%+v", got.Agent)
	}
}

func TestOnlyAClassicAgentPlanIsAnAgentPlan(t *testing.T) {
	if goodClassicPlan(SourceClassicVSI).IsAgent() {
		t.Fatal("a plan with no source mode is not an agent plan")
	}
}
