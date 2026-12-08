package plan

import (
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// HyperV names the Hyper-V VM a Hyper-V plan moves. A plan never holds a credential: the host's login is in v2vd's settings.
type HyperV struct {
	// VM is the VM's name on the host, which the tool uses to find it.
	VM string `yaml:"vm" json:"vm"`
	// Host is the Hyper-V host's name, from HYPERV_URL when the plan was made.
	Host string `yaml:"host,omitempty" json:"host,omitempty"`
	// StopSource lets the tool shut down the VM if it is running, and start it again when the move is cancelled or falls back.
	// Without it a running VM is refused.
	StopSource bool `yaml:"stopSource,omitempty" json:"stopSource,omitempty"`
	// AllowTurnOff lets the tool turn the VM off, as if by its power switch, when the guest has not shut down in time. It only applies with StopSource.
	AllowTurnOff bool `yaml:"allowTurnOff,omitempty" json:"allowTurnOff,omitempty"`
}

// checkHyperV is the part of Check that only a Hyper-V plan is held to.
func (p Plan) checkHyperV() []error {
	var errs []error
	if p.Mode != ModeCold {
		errs = append(errs, help.Errorf("plan-hyperv-cold-only"))
	}
	if p.VM.MoRef != "" {
		errs = append(errs, help.Errorf("plan-hyperv-names-vm"))
	}
	if p.Backup != nil || p.OVA != nil {
		errs = append(errs, help.Errorf("plan-hyperv-names-other-source"))
	}
	if p.HyperV == nil || strings.TrimSpace(p.HyperV.VM) == "" {
		errs = append(errs, help.Errorf("plan-no-hyperv"))
	} else if p.HyperV.AllowTurnOff && !p.HyperV.StopSource {
		errs = append(errs, help.Errorf("plan-hyperv-turnoff-needs-stop"))
	}
	if p.Target.IP == "" {
		errs = append(errs, help.Errorf("plan-hyperv-needs-ip"))
	}
	return append(errs, p.checkFileSourceGuest()...)
}

// hypervWarnings is what a person should know about a Hyper-V plan that is not refused.
func (p Plan) hypervWarnings() []help.Message {
	var warns []help.Message
	if p.Target.IP != "" {
		warns = append(warns, help.New("plan-hyperv-address-unchecked", p.Target.IP))
	}
	if p.HyperV != nil && p.HyperV.StopSource {
		how := "if the guest does not shut down in time the move fails and leaves the VM as it is"
		if p.HyperV.AllowTurnOff {
			how = "if the guest does not shut down in time the VM is turned off, which can lose data the guest has not written"
		}
		warns = append(warns, help.New("plan-hyperv-stops-source", p.HyperV.VM, p.HyperV.Host, how))
	}
	return append(warns, help.New("plan-mac-changes", "not recorded in a Hyper-V plan"))
}

// stopsHyperVSource is whether this is a Hyper-V plan that lets the tool stop the VM, so a move of it has a stop.
func (p Plan) stopsHyperVSource() bool {
	return p.SourceKind() == SourceHyperV && p.HyperV != nil && p.HyperV.StopSource
}
