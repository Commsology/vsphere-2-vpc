package plan

import (
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
)

// OCPV names the OpenShift Virtualization VM an OCPV plan moves. A plan never holds a token: the cluster's address and
// token are in v2vd's settings.
type OCPV struct {
	// Namespace and VM are the names of the VirtualMachine, each a DNS-1123 label.
	Namespace string `yaml:"namespace" json:"namespace"`
	VM        string `yaml:"vm" json:"vm"`
	// StopSource lets the tool stop the VM if it is running, and start it again when the move is cancelled or falls back.
	// Without it a running VM is refused.
	StopSource bool `yaml:"stopSource,omitempty" json:"stopSource,omitempty"`
}

// checkOCPV is the part of Check that only an OpenShift Virtualization plan is held to.
func (p Plan) checkOCPV() []error {
	var errs []error
	if p.Mode != ModeCold {
		errs = append(errs, help.Errorf("plan-ocpv-cold-only"))
	}
	if p.VM.MoRef != "" {
		errs = append(errs, help.Errorf("plan-ocpv-names-vm"))
	}
	if p.Backup != nil || p.OVA != nil || p.HyperV != nil {
		errs = append(errs, help.Errorf("plan-ocpv-names-other-source"))
	}
	if p.OCPV == nil || ocpv.ValidName("namespace", p.OCPV.Namespace) != nil || ocpv.ValidName("VM", p.OCPV.VM) != nil {
		errs = append(errs, help.Errorf("plan-no-ocpv"))
	}
	if p.Target.IP == "" {
		errs = append(errs, help.Errorf("plan-ocpv-needs-ip"))
	}
	return append(errs, p.checkFileSourceGuest()...)
}

// ocpvWarnings is what a person should know about an OpenShift Virtualization plan that is not refused.
func (p Plan) ocpvWarnings() []help.Message {
	var warns []help.Message
	if p.Target.IP != "" {
		warns = append(warns, help.New("plan-ocpv-address-unchecked", p.Target.IP))
	}
	if p.OCPV != nil && p.OCPV.StopSource {
		warns = append(warns, help.New("plan-ocpv-stops-source", p.OCPV.VM, p.OCPV.Namespace))
	}
	return append(warns, help.New("plan-mac-changes", p.sourceMACs()))
}
