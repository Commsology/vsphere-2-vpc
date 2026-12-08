package plan

import (
	"fmt"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Limits and defaults of the agent settings (spec docs/specs/2026-12-04-warm-agent.md, 7.1 and D255, D258).
const (
	defaultAgentFinalPassSeconds     = 60
	minAgentFinalPassSeconds         = 1
	defaultAgentStreamIntervalSecond = 10
	minAgentStreamIntervalSeconds    = 1
	defaultAgentWatchdogMinutes      = 5
	minAgentWatchdogMinutes          = 1
)

// AgentSettings are the settings of a move through an agent inside the guest.
type AgentSettings struct {
	// FinalPassSeconds is the longest the final pass may be predicted to take for the switchover to stop the source: the
	// limit of the existing catch-up rule, which for agent moves is 60 seconds, not 5 minutes. 1 or more.
	FinalPassSeconds int `yaml:"finalPassSeconds" json:"finalPassSeconds"`
	// StreamIntervalSeconds is the time between passes while the source runs. 1 or more.
	StreamIntervalSeconds int `yaml:"streamIntervalSeconds" json:"streamIntervalSeconds"`
	// WatchdogMinutes is how long the worker may take to confirm the final pass before the agent thaws and unfences the
	// source and the switchover is abandoned. 1 or more.
	WatchdogMinutes int `yaml:"watchdogMinutes" json:"watchdogMinutes"`
	// Fence drops all inbound traffic to the source, except the worker link and the tool's own control path, for the final
	// pass. Nil is on.
	Fence *bool `yaml:"fence,omitempty" json:"fence,omitempty"`
	// Quiesce runs PreCutoverHook and freezes the filesystems for the final pass. Nil is on.
	Quiesce *bool `yaml:"quiesce,omitempty" json:"quiesce,omitempty"`
	// PreCutoverHook is a program already on the source that the agent runs before the final pass, for example one that
	// stops the database service. Empty runs none.
	PreCutoverHook string `yaml:"preCutoverHook,omitempty" json:"preCutoverHook,omitempty"`
}

// FenceOn is whether the source is fenced for the final pass.
func (a AgentSettings) FenceOn() bool { return a.Fence == nil || *a.Fence }

// QuiesceOn is whether the source is quiesced for the final pass.
func (a AgentSettings) QuiesceOn() bool { return a.Quiesce == nil || *a.Quiesce }

// IsAgent is whether the plan is a warm move through an agent inside the guest.
func (p Plan) IsAgent() bool { return p.SourceMode == SourceModeAgent }

// AgentSettings are the plan's agent settings with every zero value replaced by its default. A plan that is not an agent
// plan gets the defaults too.
func (p Plan) AgentSettings() AgentSettings {
	var a AgentSettings
	if p.Agent != nil {
		a = *p.Agent
	} else {
		a = AgentSettings{FinalPassSeconds: defaultAgentFinalPassSeconds, StreamIntervalSeconds: defaultAgentStreamIntervalSecond, WatchdogMinutes: defaultAgentWatchdogMinutes}
	}
	return a
}

// check refuses a setting outside its range. A zero value written in a plan is out of range: only a missing agent block
// takes the defaults.
func (a AgentSettings) check() []error {
	var errs []error
	bound := func(name string, v, lo int) {
		if v < lo {
			errs = append(errs, help.Errorf("plan-agent-setting-out-of-range", name, v, fmt.Sprintf("%d or more", lo)))
		}
	}
	bound("finalPassSeconds", a.FinalPassSeconds, minAgentFinalPassSeconds)
	bound("streamIntervalSeconds", a.StreamIntervalSeconds, minAgentStreamIntervalSeconds)
	bound("watchdogMinutes", a.WatchdogMinutes, minAgentWatchdogMinutes)
	return errs
}

// checkSourceMode refuses a source mode that is unknown or that the plan's kind does not have, and an agent plan that the
// engine cannot move safely: it needs a warm move onto a virtual server, and not a Windows machine, whose agent is not
// built. It returns nil when the source mode is fine.
func (p Plan) checkSourceMode() []error {
	switch p.SourceMode {
	case "":
		if p.Agent != nil {
			return []error{help.Errorf("plan-agent-settings-need-agent-mode")}
		}
		return nil
	case SourceModeAgent:
	default:
		return []error{help.Errorf("plan-source-mode-unknown", p.SourceMode)}
	}
	if !p.IsClassic() {
		return []error{help.Errorf("plan-agent-source-kind", p.SourceKind())}
	}
	var errs []error
	if p.Mode != ModeWarm {
		errs = append(errs, help.Errorf("plan-agent-needs-warm"))
	}
	if p.Target.IsBareMetal() {
		errs = append(errs, help.Errorf("plan-agent-bare-metal-target"))
	}
	if p.Guest.IsWindows() || p.Guest.OSSystem == "windows-server" {
		errs = append(errs, help.Errorf("plan-agent-windows-not-built"))
	}
	errs = append(errs, p.checkAgentWindowsAge()...)
	if p.Agent != nil {
		errs = append(errs, p.Agent.check()...)
	}
	return errs
}
