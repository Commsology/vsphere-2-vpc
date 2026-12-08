package sources

import (
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

// The readers below take the settings of one source from a view (Set.Env) or, where no set is held, from the
// environment itself, with the messages and codes v2v has always given. They are here so that no code outside this
// package reads a source's variables, and each kind's certificate given inline (caPem) is added from the source.

// govcNames are the vCenter variables, in the order a missing one is reported.
var govcNames = []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"}

// VCenterLogin is the vCenter login getenv holds: the address as set (a host name or a full address), the user, the
// password and the thumbprint. The first that is empty is cli-credential-missing, naming it.
func VCenterLogin(getenv func(string) string) (url, user, password, thumbprint string, err error) {
	v := make([]string, len(govcNames))
	for i, n := range govcNames {
		if v[i] = getenv(n); v[i] == "" {
			return "", "", "", "", help.Errorf("cli-credential-missing", n)
		}
	}
	return v[0], v[1], v[2], v[3], nil
}

// CheckLegacyVCenter refuses a vSphere plan's vcenterAddr that is not the address of the vCenter getenv holds, for a
// process that holds no set of sources, by the rule Resolve applies (source-address-mismatch). With no vCenter address
// set there is nothing to compare, and the missing setting is reported where it is read.
func CheckLegacyVCenter(getenv func(string) string, vcenterAddr string) error {
	have := NormalizeAddress(getenv(govcNames[0]))
	want := NormalizeAddress(vcenterAddr)
	if have == "" || want == "" || have == want {
		return nil
	}
	return help.Errorf("source-address-mismatch", string(VCenter), have, "plan's vm.vcenter", want)
}

// VCenterSet says whether any vCenter variable getenv holds has a value. A group with none set is not configured; a
// group with some set is configured, and VCenterLogin names what is missing.
func VCenterSet(getenv func(string) string) bool {
	for _, n := range govcNames {
		if strings.TrimSpace(getenv(n)) != "" {
			return true
		}
	}
	return false
}

// VBRConfig is the VBR settings getenv holds, with src's inline certificate. set is false when none is set.
func VBRConfig(getenv func(string) string, src Source) (cfg vbr.Config, set bool, err error) {
	cfg, set, err = vbr.ConfigFromEnv(getenv)
	cfg.CAPEM = src.CAPEM
	return cfg, set, err
}

// HyperVConfig is the Hyper-V settings getenv holds, with src's inline certificate. set is false when none is set.
func HyperVConfig(getenv func(string) string, src Source) (cfg hyperv.Config, set bool, err error) {
	cfg, set, err = hyperv.ConfigFromEnv(getenv)
	cfg.CAPEM = src.CAPEM
	return cfg, set, err
}

// OCPVConfig is the OpenShift Virtualization settings getenv holds, with src's inline certificate. set is false when
// none is set.
func OCPVConfig(getenv func(string) string, src Source) (cfg ocpv.Config, set bool, err error) {
	cfg, set, err = ocpv.ConfigFromEnv(getenv)
	cfg.CAPEM = src.CAPEM
	return cfg, set, err
}

// ClassicConfig is the Classic settings getenv holds, with src's address and inline certificate when it has them. set is
// false when none is set.
func ClassicConfig(getenv func(string) string, src Source) (cfg classic.Config, set bool, err error) {
	cfg, set, err = classic.ConfigFromEnv(getenv)
	if src.URL != "" {
		cfg.URL = src.URL
	}
	cfg.CAPEM = src.CAPEM
	return cfg, set, err
}
