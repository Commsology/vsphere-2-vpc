package guestnet

import (
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// vpcDataSources are the cloud-init data source names a VSI in VPC uses. A guest whose datasource_list leaves all
// of them out would find no settings at first boot.
var vpcDataSources = []string{"IBMCloud", "ConfigDrive"}

// Files guest-fix.sh deletes, so they do not count as a switch that turns cloud-init's networking off.
var deletedByGuestFix = map[string]bool{
	"/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg":              true,
	"/etc/cloud/cloud.cfg.d/subiquity-disable-cloudinit-networking.cfg": true,
}

// cloudInitUnits are the cloud-init services that set up the network: the local stage writes the network settings,
// and the network stage is named cloud-init.service, or cloud-init-network.service and cloud-init-main.service in
// newer releases.
var cloudInitUnits = []string{"cloud-init-local.service", "cloud-init.service", "cloud-init-network.service", "cloud-init-main.service"}

// cloudInitWants are the folders where enabling a cloud-init unit puts its link.
var cloudInitWants = []string{"cloud-init.target.wants", "multi-user.target.wants", "sysinit.target.wants"}

const systemdEtc = "/etc/systemd/system/"

// CloudInitProbes are the guest paths the worker checks for a symbolic link, in the guest: each unit in each wants
// folder, which means the unit is enabled. The worker reports the ones that are links in Guest.Links. They are
// only recorded (note-cloud-init-state): the paths are not yet checked on a real guest, so a missing link is no
// evidence that cloud-init is off.
var CloudInitProbes = cloudInitProbes()

// CloudInitMaskPaths are the paths of the units and cloud-init.target straight in /etc/systemd/system. A link there
// to /dev/null masks the unit; a link elsewhere may be an alias and is not a mask. The worker reports the masked
// ones in Guest.Masked.
var CloudInitMaskPaths = cloudInitMaskPaths()

func cloudInitProbes() []string {
	var out []string
	for _, w := range cloudInitWants {
		for _, u := range cloudInitUnits {
			out = append(out, systemdEtc+w+"/"+u)
		}
	}
	return out
}

func cloudInitMaskPaths() []string {
	var out []string
	for _, u := range append(append([]string(nil), cloudInitUnits...), "cloud-init.target") {
		out = append(out, systemdEtc+u)
	}
	return out
}

// cloudInitLive says whether cloud-init will set up the network at the new server's first boot.
func cloudInitLive(g Guest) bool {
	live, _ := cloudInitCheck(g)
	return live
}

// CloudInitState is the note that records what the read found about cloud-init, and the enable links it saw, so a
// proving run can check the reading against a real guest.
func CloudInitState(g Guest) help.Message {
	live, why := cloudInitCheck(g)
	state := "does not set up the network"
	if live {
		state = "sets up the network"
	}
	links := "none"
	if len(g.Links) > 0 {
		links = strings.Join(g.Links, ", ")
	}
	return help.New("note-cloud-init-state", state, why, links)
}

// cloudInitCheck says whether cloud-init will set up the network at the new server's first boot, and why. It counts
// as live when it is installed and nothing in the guest is evidence that it is off: a masked unit, the file
// /etc/cloud/cloud-init.disabled, cloud-init=disabled on the kernel command line, networking switched off in a
// setting that guest-fix.sh keeps, or a data source list without VPC's. A unit that is merely not enabled is no
// such evidence (spec D57). A file that cannot be parsed counts as off.
func cloudInitCheck(g Guest) (bool, string) {
	if !g.CloudInitInstalled {
		return false, "it is not installed (no /usr/bin/cloud-init)"
	}
	if len(g.Masked) > 0 {
		return false, "masked in systemd: " + strings.Join(g.Masked, ", ")
	}
	var cfgs []File
	for _, f := range g.Files {
		if f.Path == "/etc/cloud/cloud-init.disabled" {
			return false, "the file /etc/cloud/cloud-init.disabled exists"
		}
		if f.Path == "/etc/default/grub" && strings.Contains(string(f.Data), "cloud-init=disabled") {
			return false, "cloud-init=disabled is on the kernel command line in /etc/default/grub"
		}
		if f.Path == "/etc/cloud/cloud.cfg" || (path.Dir(f.Path) == "/etc/cloud/cloud.cfg.d" && strings.HasSuffix(f.Path, ".cfg") && !deletedByGuestFix[f.Path]) {
			cfgs = append(cfgs, f)
		}
	}
	// cloud-init reads cloud.cfg first, then cloud.cfg.d in name order; a later datasource_list wins.
	sort.Slice(cfgs, func(i, j int) bool {
		if (cfgs[i].Path == "/etc/cloud/cloud.cfg") != (cfgs[j].Path == "/etc/cloud/cloud.cfg") {
			return cfgs[i].Path == "/etc/cloud/cloud.cfg"
		}
		return cfgs[i].Path < cfgs[j].Path
	})
	var list []any
	listFrom := ""
	for _, f := range cfgs {
		var doc map[string]any
		if err := yaml.Unmarshal(f.Data, &doc); err != nil {
			return false, f.Path + " cannot be read as YAML"
		}
		if n, ok := doc["network"].(map[string]any); ok && n["config"] == "disabled" {
			return false, "networking is switched off in " + f.Path
		}
		if l, ok := doc["datasource_list"].([]any); ok {
			list, listFrom = l, f.Path
		}
	}
	if listFrom != "" && !hasVPCDataSource(list) {
		return false, "the data source list in " + listFrom + " leaves out VPC's"
	}
	return true, "it is installed and nothing in the guest turns it off"
}

func hasVPCDataSource(list []any) bool {
	for _, d := range list {
		for _, v := range vpcDataSources {
			if s, ok := d.(string); ok && strings.EqualFold(s, v) {
				return true
			}
		}
	}
	return false
}
