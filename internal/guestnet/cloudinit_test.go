package guestnet

import (
	"path"
	"strings"
	"testing"
)

func TestCloudInitLiveDetection(t *testing.T) {
	const flow = "network: {config: disabled}\n"
	const block = "# mine\nnetwork:\n  config: disabled\n"
	cases := []struct {
		name  string
		files []File
		inst  bool
		live  bool
	}{
		{"installed, no switch", nil, true, true},
		{"not installed", nil, false, false},
		{"flow style disable", []File{file("/etc/cloud/cloud.cfg.d/50-mine.cfg", 0o644, flow)}, true, false},
		{"block style disable", []File{file("/etc/cloud/cloud.cfg.d/50-mine.cfg", 0o644, block)}, true, false},
		{"disable in cloud.cfg", []File{file("/etc/cloud/cloud.cfg", 0o644, block)}, true, false},
		{"only the subiquity file", []File{file("/etc/cloud/cloud.cfg.d/subiquity-disable-cloudinit-networking.cfg", 0o644, flow)}, true, true},
		{"only the 99 file", []File{file("/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg", 0o644, block)}, true, true},
		{"cloud-init.disabled", []File{file("/etc/cloud/cloud-init.disabled", 0o644, "")}, true, false},
		{"VMware list", []File{file("/etc/cloud/cloud.cfg.d/90_dpkg.cfg", 0o644, "datasource_list: [VMware, None]\n")}, true, false},
		{"OVF block list", []File{file("/etc/cloud/cloud.cfg", 0o644, "datasource_list:\n  - OVF\n")}, true, false},
		{"list with VPC", []File{file("/etc/cloud/cloud.cfg.d/90_dpkg.cfg", 0o644, "datasource_list: [VMware, "+vpcDataSources[0]+", None]\n")}, true, true},
		{"unparseable", []File{file("/etc/cloud/cloud.cfg.d/50-bad.cfg", 0o644, "network: [unclosed\n")}, true, false},
		{"network config enabled", []File{file("/etc/cloud/cloud.cfg.d/50-on.cfg", 0o644, "network:\n  config: enabled\n")}, true, true},
		{"disabled on the kernel command line", []File{file("/etc/default/grub", 0o644, "GRUB_CMDLINE_LINUX=\"quiet cloud-init=disabled\"\n")}, true, false},
	}
	for _, c := range cases {
		g := Guest{Files: c.files, CloudInitInstalled: c.inst}
		if got := cloudInitLive(g); got != c.live {
			t.Errorf("%s: live = %v, want %v", c.name, got, c.live)
		}
	}
}

// enabledLinks is what the read finds on an Ubuntu guest whose cloud-init units are enabled.
var enabledLinks = []string{"/etc/systemd/system/cloud-init.target.wants/cloud-init-local.service", "/etc/systemd/system/cloud-init.target.wants/cloud-init.service"}

func TestCloudInitLiveUnlessExplicitlyOff(t *testing.T) {
	cases := []struct {
		name   string
		links  []string
		masked []string
		live   bool
	}{
		{"enable links found", enabledLinks, nil, true},
		// The link paths are not yet checked on a real guest, so their absence is no evidence (a guest turned off
		// only by systemctl disable is treated as live).
		{"no enable links found", nil, nil, true},
		{"a unit masked", enabledLinks, []string{"/etc/systemd/system/cloud-init-local.service"}, false},
		{"the target masked, no links", nil, []string{"/etc/systemd/system/cloud-init.target"}, false},
	}
	for _, c := range cases {
		g := Guest{CloudInitInstalled: true, Links: c.links, Masked: c.masked}
		if got := cloudInitLive(g); got != c.live {
			t.Errorf("%s: live = %v, want %v", c.name, got, c.live)
		}
	}
	for _, l := range append(append([]string(nil), enabledLinks...), "/etc/systemd/system/multi-user.target.wants/cloud-init-local.service") {
		if !contains(CloudInitProbes, l) {
			t.Errorf("%s is not probed", l)
		}
	}
	// A link straight in /etc/systemd/system may be an alias, not a mask; only a link to /dev/null masks.
	for _, l := range CloudInitProbes {
		if path.Dir(l) == "/etc/systemd/system" {
			t.Errorf("%s is probed as enabling", l)
		}
	}
	for _, l := range []string{"/etc/systemd/system/cloud-init.target", "/etc/systemd/system/cloud-init-local.service"} {
		if !contains(CloudInitMaskPaths, l) {
			t.Errorf("%s is not checked for a mask", l)
		}
	}
}

func TestCloudInitStateNoteNamesTheEvidence(t *testing.T) {
	cases := []struct {
		name string
		g    Guest
		want []string
	}{
		{"live with links", Guest{CloudInitInstalled: true, Links: enabledLinks}, []string{"sets up the network", "nothing in the guest turns it off", enabledLinks[0], enabledLinks[1]}},
		{"live without links", Guest{CloudInitInstalled: true}, []string{"sets up the network", "enable links found in the guest: none"}},
		{"not installed", Guest{}, []string{"does not set up the network", "not installed"}},
		{"masked", Guest{CloudInitInstalled: true, Masked: []string{"/etc/systemd/system/cloud-init.target"}}, []string{"does not set up the network", "masked", "/etc/systemd/system/cloud-init.target"}},
		{"disabled file", Guest{CloudInitInstalled: true, Files: []File{file("/etc/cloud/cloud-init.disabled", 0o644, "")}}, []string{"does not set up the network", "/etc/cloud/cloud-init.disabled"}},
		{"kernel command line", Guest{CloudInitInstalled: true, Files: []File{file("/etc/default/grub", 0o644, "GRUB_CMDLINE_LINUX=\"cloud-init=disabled\"\n")}}, []string{"does not set up the network", "cloud-init=disabled", "/etc/default/grub"}},
		{"network off", Guest{CloudInitInstalled: true, Files: []File{file("/etc/cloud/cloud.cfg.d/50-mine.cfg", 0o644, "network: {config: disabled}\n")}}, []string{"does not set up the network", "/etc/cloud/cloud.cfg.d/50-mine.cfg"}},
	}
	for _, c := range cases {
		m := CloudInitState(c.g)
		if m.Code != "note-cloud-init-state" {
			t.Fatalf("%s: code %s", c.name, m.Code)
		}
		for _, w := range c.want {
			if !strings.Contains(m.Message, w) {
				t.Errorf("%s: %q lacks %q", c.name, m.Message, w)
			}
		}
	}
}
