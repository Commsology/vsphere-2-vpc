package moves

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// euDeImages are stock image names as eu-de lists them (27 Nov 2026), with the worker's Ubuntu 24.04 among them.
var euDeImages = []string{
	"ibm-rocky-linux-10-2-minimal-amd64-4", "ibm-rocky-linux-9-8-minimal-amd64-3", "ibm-rocky-linux-8-10-minimal-amd64-16",
	"ibm-debian-12-15-minimal-amd64-2", "ibm-debian-13-7-minimal-amd64-2", "ibm-centos-stream-9-amd64-19", "ibm-centos-stream-10-amd64-13",
	"ibm-sles-16-amd64-7", "ibm-sles-15-7-amd64-10", "ibm-sles-15-6-amd64-6", "ibm-redhat-8-10-minimal-amd64-20",
	"ibm-redhat-9-8-minimal-amd64-5", "ibm-redhat-10-2-minimal-amd64-3", "ibm-ubuntu-22-04-5-minimal-amd64-21",
	"ibm-ubuntu-24-04-5-minimal-amd64-3", "ibm-windows-server-2016-full-standard-amd64-49", "ibm-windows-server-2016-core-amd64-46",
	"ibm-windows-server-2019-full-standard-amd64-49", "ibm-windows-server-2019-full-sqlsvr-2019-amd64-41",
	"ibm-windows-server-2022-full-standard-amd64-43", "ibm-windows-server-2025-full-standard-amd64-19",
}

// guestSource is the fake vCenter source with a chosen guest operating system as vCenter and VMware Tools report it.
type guestSource struct {
	*fakeSource
	id, config, tools string
}

func (g *guestSource) Describe(ctx context.Context, m string) (source.VMInfo, error) {
	info, err := g.fakeSource.Describe(ctx, m)
	info.GuestID, info.GuestOS, info.ToolsGuestName = g.id, g.config, g.tools
	return info, err
}

func proposeGuest(t *testing.T, id, config, tools, stockImage string) (plan.Plan, error) {
	t.Helper()
	h := newHarness(t)
	h.vpc.images = nil
	for _, n := range euDeImages {
		h.vpc.images = append(h.vpc.images, vpc.Image{Name: n})
	}
	d := h.deps()
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &guestSource{fakeSource: &fakeSource{}, id: id, config: config, tools: tools}, nil
	}
	req := proposeRequest()
	req.StockImage = stockImage
	p, _, err := d.Propose(context.Background(), req)
	return p, err
}

func TestProposePicksTheImageOfEachSupportedGuest(t *testing.T) {
	tests := []struct{ name, id, config, tools, image string }{
		{"ubuntu 22.04", "ubuntu64Guest", "Ubuntu Linux (64-bit)", "Ubuntu 22.04.5 LTS", "ibm-ubuntu-22-04-5-minimal-amd64-21"},
		{"ubuntu 24.04", "ubuntu64Guest", "Ubuntu Linux (64-bit)", "Ubuntu 24.04.3 LTS", "ibm-ubuntu-24-04-5-minimal-amd64-3"},
		{"rhel 8", "rhel8_64Guest", "Red Hat Enterprise Linux 8 (64-bit)", "", "ibm-redhat-8-10-minimal-amd64-20"},
		{"rhel 9", "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", "", "ibm-redhat-9-8-minimal-amd64-5"},
		{"rocky 8", "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 8.10 (Green Obsidian)", "ibm-rocky-linux-8-10-minimal-amd64-16"},
		{"rocky 9", "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 9.8 (Blue Onyx)", "ibm-rocky-linux-9-8-minimal-amd64-3"},
		{"rocky 10", "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 10.2 (Red Quartz)", "ibm-rocky-linux-10-2-minimal-amd64-4"},
		{"debian 12", "debian12_64Guest", "Debian GNU/Linux 12 (64-bit)", "", "ibm-debian-12-15-minimal-amd64-2"},
		{"debian 13", "debian12_64Guest", "", "Debian GNU/Linux 13 (trixie)", "ibm-debian-13-7-minimal-amd64-2"},
		{"centos stream 9", "centos9_64Guest", "CentOS 9 (64-bit)", "", "ibm-centos-stream-9-amd64-19"},
		{"centos stream 10", "centos10_64Guest", "", "", "ibm-centos-stream-10-amd64-13"},
		{"sles 15", "sles15_64Guest", "SUSE Linux Enterprise 15 (64-bit)", "SUSE Linux Enterprise Server 15 SP7", "ibm-sles-15-7-amd64-10"},
		{"sles 16", "sles16_64Guest", "", "", "ibm-sles-16-amd64-7"},
		{"windows 2016", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", "Microsoft Windows Server 2016 Standard", "ibm-windows-server-2016-full-standard-amd64-49"},
		{"windows 2019 reported as 2016 or later", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", "Microsoft Windows Server 2019 Standard", "ibm-windows-server-2019-full-standard-amd64-49"},
		{"windows 2022", "windows2019srvNext_64Guest", "", "", "ibm-windows-server-2022-full-standard-amd64-43"},
		{"windows 2025", "windows2022srvNext_64Guest", "", "", "ibm-windows-server-2025-full-standard-amd64-19"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := proposeGuest(t, tt.id, tt.config, tt.tools, "")
			if err != nil {
				t.Fatal(err)
			}
			if p.Target.StockImage != tt.image {
				t.Errorf("stock image %q, want %q", p.Target.StockImage, tt.image)
			}
			if p.Worker.Image != "ibm-ubuntu-24-04-5-minimal-amd64-3" {
				t.Errorf("worker image %q", p.Worker.Image)
			}
		})
	}
}

func TestProposeRefusesAGuestWithNoStockImage(t *testing.T) {
	tests := []struct{ name, id, config, tools string }{
		{"centos 7", "centos7_64Guest", "CentOS 7 (64-bit)", ""},
		{"fedora", "fedora64Guest", "Red Hat Fedora (64-bit)", ""},
		{"debian 11", "debian11_64Guest", "Debian GNU/Linux 11 (64-bit)", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := proposeGuest(t, tt.id, tt.config, tt.tools, ""); help.CodeOf(err) != "guest-os-no-stock-image" {
				t.Fatalf("want guest-os-no-stock-image: %v", err)
			}
		})
	}
}

func TestProposeAsksForTheVersionWhenOnlyTheSystemIsKnown(t *testing.T) {
	rocky := func(image string) (plan.Plan, error) {
		return proposeGuest(t, "rockylinux_64Guest", "Rocky Linux (64-bit)", "", image)
	}
	if _, err := rocky(""); help.CodeOf(err) != "guest-os-version-unknown" {
		t.Fatalf("want guest-os-version-unknown: %v", err)
	}
	p, err := rocky("ibm-rocky-linux-9-8-minimal-amd64-3")
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.StockImage != "ibm-rocky-linux-9-8-minimal-amd64-3" || p.Guest.OSSystem != "rocky" || p.Guest.OSVersion != "9" {
		t.Fatalf("image %q guest %+v", p.Target.StockImage, p.Guest)
	}
}

func TestProposeRefusesAStockImageOfAnotherSystemOrVersion(t *testing.T) {
	for _, image := range []string{"ibm-rocky-linux-10-2-minimal-amd64-4", "ibm-debian-12-15-minimal-amd64-2"} {
		_, err := proposeGuest(t, "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 9.8 (Blue Onyx)", image)
		if help.CodeOf(err) != "guest-os-image-mismatch" || !strings.Contains(err.Error(), image) || !strings.Contains(err.Error(), "Rocky Linux 9") {
			t.Fatalf("image %s: want guest-os-image-mismatch naming both: %v", image, err)
		}
	}
	// the image names the version only when vCenter does not know the system's version; another system is still a mismatch
	if _, err := proposeGuest(t, "rockylinux_64Guest", "Rocky Linux (64-bit)", "", "ibm-debian-12-15-minimal-amd64-2"); help.CodeOf(err) != "guest-os-image-mismatch" {
		t.Fatalf("want guest-os-image-mismatch: %v", err)
	}
}

func TestProposeRefusesAStockImageItCannotRead(t *testing.T) {
	if _, err := proposeGuest(t, "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 9.8 (Blue Onyx)", "my-golden-image"); help.CodeOf(err) != "guest-os-image-mismatch" {
		t.Fatalf("want guest-os-image-mismatch: %v", err)
	}
}

func TestProposeNamesNoImageWhenTheRegionHasNone(t *testing.T) {
	h := newHarness(t)
	h.vpc.images = []vpc.Image{{Name: "ibm-ubuntu-24-04-5-minimal-amd64-3"}}
	d := h.deps()
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &guestSource{fakeSource: &fakeSource{}, id: "debian12_64Guest"}, nil
	}
	if _, _, err := d.Propose(context.Background(), proposeRequest()); help.CodeOf(err) != "plan-no-image-found" || !strings.Contains(err.Error(), "Debian 12") {
		t.Fatalf("want plan-no-image-found naming Debian 12: %v", err)
	}
}

func TestPlanFileRecordsTheGuestSystemAndVersion(t *testing.T) {
	p, err := proposeGuest(t, "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Guest.OSSystem != "rhel" || p.Guest.OSVersion != "9" {
		t.Fatalf("guest %+v", p.Guest)
	}
	raw, err := plan.Marshal(p)
	if err != nil || !strings.Contains(string(raw), "osSystem: rhel") || !strings.Contains(string(raw), `osVersion: "9"`) {
		t.Fatalf("plan file does not record them: %v\n%s", err, raw)
	}
	back, err := plan.Parse(raw)
	if err != nil || back.Guest.OSSystem != "rhel" || back.Guest.OSVersion != "9" {
		t.Fatalf("parse: %+v %v", back.Guest, err)
	}
}

func TestAnOldPlanFileWithoutTheGuestSystemStillLoads(t *testing.T) {
	p, err := proposeGuest(t, "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", "", "")
	if err != nil {
		t.Fatal(err)
	}
	p.Guest.OSSystem, p.Guest.OSVersion = "", ""
	raw, err := plan.Marshal(p)
	if err != nil || strings.Contains(string(raw), "osSystem") {
		t.Fatalf("an empty system is written: %v", err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("old plan: %v", err)
	}
}
