package plan

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// minAgentWindowsYear is the oldest Windows Server the agent runs on (spec 8.1: Go supports Windows Server 2016 and later).
const minAgentWindowsYear = 2016

// checkAgentWindowsAge refuses a Windows Server older than 2016. The plan knows the year from the Classic API.
func (p Plan) checkAgentWindowsAge() []error {
	if p.Guest.OSSystem != "windows-server" {
		return nil
	}
	if year, err := strconv.Atoi(p.Guest.OSVersion); err == nil && year < minAgentWindowsYear {
		return []error{help.Errorf("agent-windows-too-old", p.Guest.OSVersion)}
	}
	return nil
}

// oldKernelBelow lists, for each system whose releases the tool reads, the first release that ships kernel 5.14 or later. A
// release below it ships an older kernel (RHEL 8 has 4.18, Ubuntu 20.04 has 5.4, Debian 11 has 5.10). This is what the plan
// can say before the agent is installed; only the agent can read the kernel that is really running (a newer one may be
// installed), so the message says the warning is expected.
var oldKernelBelow = map[string]float64{
	"centos-linux":  100,
	"centos-stream": 9,
	"rhel":          9,
	"rocky":         9,
	"almalinux":     9,
	"ubuntu":        22.04,
	"debian":        12,
}

// agentLimitWarnings are the warnings of an agent plan that need no knowledge of the running system.
func (p Plan) agentLimitWarnings() []help.Message {
	if !p.IsAgent() || p.Guest.IsWindows() {
		return nil
	}
	below, ok := oldKernelBelow[p.Guest.OSSystem]
	if !ok {
		return nil
	}
	v, err := strconv.ParseFloat(p.Guest.OSVersion, 64)
	if err != nil || v >= below {
		return nil
	}
	name := guestos.OS{System: p.Guest.OSSystem, Version: p.Guest.OSVersion}.String()
	return []help.Message{help.New("agent-no-tracker",
		fmt.Sprintf("%s ships a kernel older than 5.14; this is expected from the operating system, and the tool says what it found when the agent connects, before the first copy", name))}
}

// CheckAgentSystem decides what the facts the agent read from the running system mean for the plan: the refusals, which end the
// move before the first copy, and the warnings. The facts come from OpCheck, which the tool sends when the agent first
// connects; the plan cannot know them before, because the Classic API gives the operating system and not its kernel, lockdown
// mode, kernel settings or mounted filesystems.
//
// With quiesce off nothing is frozen, so a filesystem that cannot be frozen and a hung-task panic do not matter. A
// preCutoverHook that stops the application accepts the filesystems that cannot be frozen; it does not excuse a hung-task
// panic, because the freeze still happens for the filesystems that can be frozen.
func (p Plan) CheckAgentSystem(f guestlink.SystemFacts) ([]error, []help.Message) {
	var errs []error
	var warns []help.Message
	if f.NoTracker != "" {
		warns = append(warns, help.New("agent-no-tracker", f.NoTracker))
	}
	a := p.AgentSettings()
	if !a.QuiesceOn() {
		return errs, warns
	}
	if f.HungTaskPanic {
		errs = append(errs, help.Errorf("agent-freeze-panic"))
	}
	if len(f.Unfreezable) > 0 && a.PreCutoverHook == "" {
		var parts []string
		for _, u := range f.Unfreezable {
			parts = append(parts, fmt.Sprintf("%s (%s)", u.Path, u.FSType))
		}
		errs = append(errs, help.Errorf("agent-unfreezable", strings.Join(parts, ", ")))
	}
	return errs, warns
}
