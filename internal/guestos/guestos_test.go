package guestos

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestFromVSphereReadsEverySupportedSystemAndVersion(t *testing.T) {
	tests := []struct {
		name                       string
		guestID, configName, tools string
		want                       OS
	}{
		{"ubuntu 22.04 from tools", "ubuntu64Guest", "Ubuntu Linux (64-bit)", "Ubuntu 22.04.5 LTS", OS{"ubuntu", "22.04"}},
		{"ubuntu 24.04 from tools", "ubuntu64Guest", "Ubuntu Linux (64-bit)", "Ubuntu 24.04.3 LTS", OS{"ubuntu", "24.04"}},
		{"rhel 9 from id", "rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", "", OS{"rhel", "9"}},
		{"rhel 8 from tools", "rhel8_64Guest", "", "Red Hat Enterprise Linux 8.10 (Ootpa)", OS{"rhel", "8"}},
		{"rhel from config alone", "", "Red Hat Enterprise Linux 9 (64-bit)", "", OS{"rhel", "9"}},
		{"rocky 9 from tools", "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 9.8 (Blue Onyx)", OS{"rocky", "9"}},
		{"rocky 10 from tools", "rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 10.2 (Red Quartz)", OS{"rocky", "10"}},
		{"rocky 8 with a RHEL guest id", "rhel8_64Guest", "Red Hat Enterprise Linux 8 (64-bit)", "Rocky Linux 8.10 (Green Obsidian)", OS{"rocky", "8"}},
		{"debian 12 from id", "debian12_64Guest", "Debian GNU/Linux 12 (64-bit)", "", OS{"debian", "12"}},
		{"debian 13 from tools", "debian12_64Guest", "", "Debian GNU/Linux 13 (trixie)", OS{"debian", "13"}},
		{"centos stream 9 from id", "centos9_64Guest", "CentOS 9 (64-bit)", "", OS{"centos-stream", "9"}},
		{"centos stream 9 from tools", "centos9_64Guest", "", "CentOS Stream 9", OS{"centos-stream", "9"}},
		{"centos stream 10 from id", "centos10_64Guest", "", "", OS{"centos-stream", "10"}},
		{"sles 15 from id", "sles15_64Guest", "SUSE Linux Enterprise 15 (64-bit)", "", OS{"sles", "15"}},
		{"sles 15 service pack is the same version", "sles15_64Guest", "", "SUSE Linux Enterprise Server 15 SP7", OS{"sles", "15"}},
		{"sles 16 from id", "sles16_64Guest", "", "", OS{"sles", "16"}},
		{"windows 2019 from id", "windows2019srv_64Guest", "Microsoft Windows Server 2019 (64-bit)", "", OS{"windows-server", "2019"}},
		{"windows 2022 from the next id", "windows2019srvNext_64Guest", "", "", OS{"windows-server", "2022"}},
		{"windows 2025 from the next id", "windows2022srvNext_64Guest", "", "", OS{"windows-server", "2025"}},
		{"windows 2016 from tools", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", "Microsoft Windows Server 2016 Standard", OS{"windows-server", "2016"}},
		{"windows 2019 reported as 2016 or later", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", "Microsoft Windows Server 2019 Standard", OS{"windows-server", "2019"}},
		{"windows 2025 from tools", "windows2022srvNext_64Guest", "", "Microsoft Windows Server 2025 Datacenter", OS{"windows-server", "2025"}},
		{"windows 2022 as Classic names it", "", "", "Microsoft Windows 2022 FULL STD 64 bit 2022 FULL STD x64", OS{"windows-server", "2022"}},
		{"windows 2019 as Classic names it", "", "", "Microsoft Windows 2019 FULL STD 64 bit 2019 FULL STD x64", OS{"windows-server", "2019"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromVSphere(tt.guestID, tt.configName, tt.tools)
			if err != nil {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFromVSphereRefusesWhatVPCHasNoStockImageFor(t *testing.T) {
	tests := []struct {
		name                       string
		guestID, configName, tools string
		mention                    string
	}{
		{"rhel 7", "rhel7_64Guest", "Red Hat Enterprise Linux 7 (64-bit)", "", "Red Hat Enterprise Linux 7"},
		{"rhel 7 from tools", "rhel7_64Guest", "", "Red Hat Enterprise Linux Server 7.9 (Maipo)", "Red Hat Enterprise Linux Server 7.9"},
		{"centos 7 by id", "centos7_64Guest", "CentOS 7 (64-bit)", "", "CentOS 7"},
		{"centos 6 or older by id", "centos64Guest", "CentOS 4/5/6/7 (64-bit)", "", "CentOS"},
		{"centos linux 7 from tools", "centos7_64Guest", "", "CentOS Linux 7 (Core)", "CentOS Linux 7"},
		{"centos stream 8", "centos8_64Guest", "", "CentOS Stream 8", "CentOS Stream 8"},
		{"debian 11", "debian11_64Guest", "Debian GNU/Linux 11 (64-bit)", "", "Debian GNU/Linux 11"},
		{"sles 12", "sles12_64Guest", "SUSE Linux Enterprise 12 (64-bit)", "", "SUSE Linux Enterprise 12"},
		{"windows 2012 r2", "windows8Server64Guest", "Microsoft Windows Server 2012 (64-bit)", "Microsoft Windows Server 2012 R2 Standard", "Microsoft Windows Server 2012 R2"},
		{"windows 2012 by id", "windows8Server64Guest", "Microsoft Windows Server 2012 (64-bit)", "", "Microsoft Windows Server 2012"},
		{"windows client", "windows11_64Guest", "Microsoft Windows 11 (64-bit)", "", "Microsoft Windows 11"},
		{"fedora by id", "fedora64Guest", "Red Hat Fedora (64-bit)", "", "Red Hat Fedora"},
		{"fedora by tools", "otherLinux64Guest", "Other Linux (64-bit)", "Fedora Linux 40 (Server Edition)", "Fedora Linux 40"},
		{"alma", "almalinux_64Guest", "AlmaLinux (64-bit)", "AlmaLinux 9.4 (Seafoam Ocelot)", "AlmaLinux 9.4"},
		{"opensuse", "opensuse64Guest", "SUSE openSUSE (64-bit)", "", "SUSE openSUSE"},
		{"other linux", "otherLinux64Guest", "Other Linux (64-bit)", "", "Other Linux"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromVSphere(tt.guestID, tt.configName, tt.tools)
			if code := help.CodeOf(err); code != "guest-os-no-stock-image" {
				t.Fatalf("code %q (err %v, os %+v), want guest-os-no-stock-image", code, err, got)
			}
			if !strings.Contains(err.Error(), tt.mention) {
				t.Errorf("message %q does not name %q as reported", err, tt.mention)
			}
		})
	}
}

func TestFromVSphereRefusesAVersionInTheTableOnlyForItsSystem(t *testing.T) {
	tests := []struct {
		name                       string
		guestID, configName, tools string
		mention                    string
	}{
		{"ubuntu 20.04", "ubuntu64Guest", "", "Ubuntu 20.04.6 LTS", "Ubuntu 20.04.6"},
		{"ubuntu 25.04", "ubuntu64Guest", "", "Ubuntu 25.04", "Ubuntu 25.04"},
		{"rhel 10", "rhel10_64Guest", "Red Hat Enterprise Linux 10 (64-bit)", "", "Red Hat Enterprise Linux 10"},
		{"rocky 7", "rockylinux_64Guest", "", "Rocky Linux 7.9", "Rocky Linux 7.9"},
		{"debian 14", "debian14_64Guest", "Debian GNU/Linux 14 (64-bit)", "", "Debian GNU/Linux 14"},
		{"centos stream 11", "centos11_64Guest", "", "CentOS Stream 11", "CentOS Stream 11"},
		{"sles 17", "sles17_64Guest", "SUSE Linux Enterprise 17 (64-bit)", "", "SUSE Linux Enterprise 17"},
		{"windows 2028", "windows2022srvNext_64Guest", "", "Microsoft Windows Server 2028 Standard", "Microsoft Windows Server 2028"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromVSphere(tt.guestID, tt.configName, tt.tools)
			if code := help.CodeOf(err); code != "guest-os-not-proved" {
				t.Fatalf("code %q (err %v, os %+v), want guest-os-not-proved", code, err, got)
			}
			if !strings.Contains(err.Error(), tt.mention) {
				t.Errorf("message %q does not name %q as reported", err, tt.mention)
			}
		})
	}
}

func TestFromVSphereRefusesAGuestWhoseVersionNobodyReported(t *testing.T) {
	tests := []struct {
		name                       string
		guestID, configName, tools string
	}{
		{"rocky with no tools name", "rockylinux_64Guest", "Rocky Linux (64-bit)", ""},
		{"windows 2016 or later with no tools name", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", ""},
		{"ubuntu with no tools name", "ubuntu64Guest", "Ubuntu Linux (64-bit)", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromVSphere(tt.guestID, tt.configName, tt.tools)
			if code := help.CodeOf(err); code != "guest-os-version-unknown" {
				t.Fatalf("code %q (err %v, os %+v), want guest-os-version-unknown", code, err, got)
			}
			if !strings.Contains(err.Error(), "--stock-image") {
				t.Errorf("message %q does not tell the operator to give --stock-image", err)
			}
		})
	}
}

func TestFromVSphereFallsBackToTheGuestIDWhenToolsGivesNoVersion(t *testing.T) {
	got, err := FromVSphere("debian12_64Guest", "", "Debian GNU/Linux trixie/sid")
	if err != nil || got != (OS{"debian", "12"}) {
		t.Fatalf("got %+v, %v; want Debian 12", got, err)
	}
}

func TestFromImageReadsTheStockImageNames(t *testing.T) {
	tests := []struct {
		name string
		want OS
	}{
		{"ibm-ubuntu-22-04-5-minimal-amd64-1", OS{"ubuntu", "22.04"}},
		{"ibm-ubuntu-24-04-amd64-1", OS{"ubuntu", "24.04"}},
		{"ibm-ubuntu-24-04-3-minimal-amd64-2", OS{"ubuntu", "24.04"}},
		{"ibm-redhat-9-6-minimal-amd64-3", OS{"rhel", "9"}},
		{"ibm-redhat-8-10-minimal-amd64-5", OS{"rhel", "8"}},
		{"ibm-rocky-linux-10-2-minimal-amd64-4", OS{"rocky", "10"}},
		{"ibm-rocky-linux-9-8-minimal-amd64-3", OS{"rocky", "9"}},
		{"ibm-debian-12-15-minimal-amd64-2", OS{"debian", "12"}},
		{"ibm-debian-13-7-minimal-amd64-2", OS{"debian", "13"}},
		{"ibm-centos-stream-9-amd64-19", OS{"centos-stream", "9"}},
		{"ibm-centos-stream-10-amd64-13", OS{"centos-stream", "10"}},
		{"ibm-sles-15-7-amd64-10", OS{"sles", "15"}},
		{"ibm-sles-16-amd64-7", OS{"sles", "16"}},
		{"ibm-windows-server-2016-full-standard-amd64-49", OS{"windows-server", "2016"}},
		{"ibm-windows-server-2016-core-amd64-46", OS{"windows-server", "2016"}},
		{"ibm-windows-server-2022-amd64-1", OS{"windows-server", "2022"}},
		{"ibm-windows-server-2025-full-standard-amd64-19", OS{"windows-server", "2025"}},
	}
	for _, tt := range tests {
		got, ok := FromImage(tt.name)
		if !ok || got != tt.want {
			t.Errorf("FromImage(%q) = %+v, %v; want %+v", tt.name, got, ok, tt.want)
		}
	}
	for _, name := range []string{"my-own-image", "ibm-api-key", "ibm-redhat-ai-nvidia-amd64-1", ""} {
		if got, ok := FromImage(name); ok {
			t.Errorf("FromImage(%q) = %+v, true; want false", name, got)
		}
	}
}

func TestPickImageChoosesTheNewestImageOfTheSameSystemAndVersion(t *testing.T) {
	names := []string{
		"ibm-rocky-linux-9-8-minimal-amd64-3", "ibm-rocky-linux-10-2-minimal-amd64-4", "ibm-rocky-linux-10-1-minimal-amd64-9", "ibm-rocky-linux-8-10-minimal-amd64-2",
		"ibm-sles-15-6-amd64-12", "ibm-sles-15-7-amd64-10", "ibm-sles-16-amd64-7", "ibm-sles-15-7-sap-amd64-3",
		"ibm-centos-stream-9-amd64-19", "ibm-centos-stream-10-amd64-13", "ibm-centos-stream-10-amd64-9",
		"ibm-debian-12-15-minimal-amd64-2", "ibm-debian-12-9-minimal-amd64-14", "ibm-debian-13-7-minimal-amd64-2",
		"ibm-windows-server-2016-core-amd64-60", "ibm-windows-server-2016-full-standard-amd64-49", "ibm-windows-server-2019-full-standard-amd64-30", "ibm-windows-server-2022-full-standard-amd64-43",
		"ibm-ubuntu-24-04-3-minimal-amd64-2", "ibm-ubuntu-24-04-5-minimal-amd64-2", "ibm-ubuntu-22-04-5-minimal-amd64-1", "ibm-ubuntu-24-04-5-minimal-arm64-9",
		"ibm-redhat-9-6-minimal-amd64-3", "ibm-redhat-9-4-minimal-amd64-11", "ibm-redhat-9-4-byol-amd64-1", "ibm-redhat-8-10-minimal-amd64-5",
	}
	tests := []struct {
		os   OS
		want string
	}{
		{OS{"rocky", "10"}, "ibm-rocky-linux-10-2-minimal-amd64-4"},
		{OS{"rocky", "9"}, "ibm-rocky-linux-9-8-minimal-amd64-3"},
		{OS{"sles", "15"}, "ibm-sles-15-7-amd64-10"},
		{OS{"sles", "16"}, "ibm-sles-16-amd64-7"},
		{OS{"centos-stream", "10"}, "ibm-centos-stream-10-amd64-13"},
		{OS{"debian", "12"}, "ibm-debian-12-15-minimal-amd64-2"},
		{OS{"windows-server", "2019"}, "ibm-windows-server-2019-full-standard-amd64-30"},
		{OS{"windows-server", "2016"}, "ibm-windows-server-2016-full-standard-amd64-49"},
		{OS{"ubuntu", "24.04"}, "ibm-ubuntu-24-04-5-minimal-amd64-2"},
		{OS{"ubuntu", "22.04"}, "ibm-ubuntu-22-04-5-minimal-amd64-1"},
		{OS{"rhel", "9"}, "ibm-redhat-9-6-minimal-amd64-3"},
	}
	for _, tt := range tests {
		got, ok := PickImage(names, tt.os)
		if !ok || got != tt.want {
			t.Errorf("PickImage for %+v = %q, %v; want %q", tt.os, got, ok, tt.want)
		}
	}
}

func TestPickImageTakesTheHigherBuildOfTheSameVersion(t *testing.T) {
	got, ok := PickImage([]string{"ibm-centos-stream-9-amd64-9", "ibm-centos-stream-9-amd64-19"}, OS{"centos-stream", "9"})
	if !ok || got != "ibm-centos-stream-9-amd64-19" {
		t.Errorf("got %q, %v; want build 19 (19 is higher than 9 as a number)", got, ok)
	}
}

func TestPickImageFindsNothingForAVersionWithNoImage(t *testing.T) {
	names := []string{"ibm-rocky-linux-9-8-minimal-amd64-3", "ibm-sles-15-7-sap-amd64-3", "ibm-redhat-9-4-byol-amd64-1", "ibm-ubuntu-24-04-5-minimal-arm64-9", "ibm-debian-13-7-minimal-s390x-1"}
	for _, o := range []OS{{"rocky", "10"}, {"sles", "15"}, {"rhel", "9"}, {"ubuntu", "24.04"}, {"debian", "13"}, {}} {
		if got, ok := PickImage(names, o); ok {
			t.Errorf("PickImage for %+v = %q; want none", o, got)
		}
	}
}

func TestFromInspectorReadsVirtInspectorOutput(t *testing.T) {
	tests := []struct {
		distro, product string
		major           int
		want            OS
	}{
		{"centos", "CentOS Stream 9", 9, OS{"centos-stream", "9"}},
		{"centos", "CentOS Stream 10", 10, OS{"centos-stream", "10"}},
		{"centos", "CentOS Linux 7 (Core)", 7, OS{"centos-linux", "7"}},
		{"rocky", "Rocky Linux 9.8 (Blue Onyx)", 9, OS{"rocky", "9"}},
		{"rhel", "Red Hat Enterprise Linux 9.6 (Plow)", 9, OS{"rhel", "9"}},
		{"debian", "Debian GNU/Linux 12 (bookworm)", 12, OS{"debian", "12"}},
		{"sles", "SUSE Linux Enterprise Server 15 SP7", 15, OS{"sles", "15"}},
		{"sled", "SUSE Linux Enterprise Desktop 15 SP6", 15, OS{"sles", "15"}},
		{"ubuntu", "Ubuntu 22.04.5 LTS", 22, OS{"ubuntu", "22.04"}},
		{"ubuntu", "Ubuntu 24.04.3 LTS", 24, OS{"ubuntu", "24.04"}},
		{"windows", "Windows Server 2016 Standard", 10, OS{"windows-server", "2016"}},
		{"windows", "Windows Server 2022 Datacenter", 10, OS{"windows-server", "2022"}},
		{"windows", "Windows Server 2012 R2 Standard", 6, OS{"windows-server", "2012"}},
		{"fedora", "Fedora Linux 40", 40, OS{"fedora", "40"}},
	}
	for _, tt := range tests {
		if got := FromInspector(tt.distro, tt.product, tt.major); got != tt.want {
			t.Errorf("FromInspector(%q, %q, %d) = %+v; want %+v", tt.distro, tt.product, tt.major, got, tt.want)
		}
	}
	if got := FromInspector("windows", "Windows 10 Pro", 10); (got != OS{"windows", ""}) {
		t.Errorf("a Windows client is %+v; want Windows with no version", got)
	}
}

func TestSameComparesSystemAndMajorVersion(t *testing.T) {
	tests := []struct {
		a, b OS
		want bool
	}{
		{OS{"rocky", "9"}, OS{"rocky", "9"}, true},
		{OS{"rocky", "9"}, OS{"rocky", "10"}, false},
		{OS{"rocky", "9"}, OS{"rhel", "9"}, false},
		{OS{"sles", "15"}, OS{"sles", "15"}, true},
		{OS{"windows-server", "2019"}, OS{"windows-server", "2016"}, false},
		{OS{}, OS{}, false},
		{OS{"windows", ""}, OS{"windows", ""}, false},
	}
	for _, tt := range tests {
		if got := Same(tt.a, tt.b); got != tt.want {
			t.Errorf("Same(%+v, %+v) = %v; want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestStringNamesTheSystemAndVersionInPlainWords(t *testing.T) {
	tests := []struct {
		os   OS
		want string
	}{
		{OS{"rocky", "9"}, "Rocky Linux 9"},
		{OS{"windows-server", "2019"}, "Windows Server 2019"},
		{OS{"centos-stream", "10"}, "CentOS Stream 10"},
		{OS{"centos-linux", "7"}, "CentOS Linux 7"},
		{OS{"sles", "15"}, "SUSE Linux Enterprise Server 15"},
		{OS{"windows", ""}, "windows"},
		{OS{}, "an unknown operating system"},
	}
	for _, tt := range tests {
		if got := tt.os.String(); got != tt.want {
			t.Errorf("%+v.String() = %q; want %q", tt.os, got, tt.want)
		}
	}
}

// A Windows image with SQL Server or Datacenter bills more than the operating system, so only the Standard full
// image, or failing that the core one, is chosen (the eu-de names of 27 Nov 2026).
func TestPickImageChoosesOnlyThePlainWindowsServerImage(t *testing.T) {
	names := []string{"ibm-windows-server-2019-core-amd64-45", "ibm-windows-server-2019-full-sqlsvr-2019-amd64-41",
		"ibm-windows-server-2019-full-standard-amd64-49", "ibm-windows-server-2025-full-datacenter-amd64-7",
		"ibm-windows-server-2025-full-standard-amd64-19", "ibm-windows-server-2022-full-sqlsvr-2022-amd64-3"}
	tests := []struct {
		os   OS
		want string
		ok   bool
	}{
		{OS{"windows-server", "2019"}, "ibm-windows-server-2019-full-standard-amd64-49", true},
		{OS{"windows-server", "2025"}, "ibm-windows-server-2025-full-standard-amd64-19", true},
		{OS{"windows-server", "2022"}, "", false},
	}
	for _, tt := range tests {
		got, ok := PickImage(names, tt.os)
		if got != tt.want || ok != tt.ok {
			t.Errorf("PickImage for %+v = %q, %v; want %q, %v", tt.os, got, ok, tt.want, tt.ok)
		}
	}
}

func TestSystemOfNamesTheSystemWithoutAVersion(t *testing.T) {
	if got := SystemOf("rockylinux_64Guest", "Rocky Linux (64-bit)", ""); got != "rocky" {
		t.Errorf("got %q, want rocky", got)
	}
	if got := SystemOf("", "", ""); got != "" {
		t.Errorf("got %q, want nothing", got)
	}
}

// The pretty names vCenter's detailed guest data gave for the B-11 sources (27 Nov 2026) read as their own version,
// even where the guest type and short name say another (#229).
func TestFromVSphereReadsDetailedGuestPrettyNames(t *testing.T) {
	tests := []struct {
		id, config, pretty string
		want               OS
	}{
		{"centos9_64Guest", "CentOS 9 (64-bit)", "CentOS Stream 10 (Coughlan)", OS{"centos-stream", "10"}},
		{"rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 10.3 (Red Quartz)", OS{"rocky", "10"}},
		{"rockylinux_64Guest", "Rocky Linux (64-bit)", "Rocky Linux 8.10 (Green Obsidian)", OS{"rocky", "8"}},
		{"debian12_64Guest", "Debian GNU/Linux 12 (64-bit)", "Debian GNU/Linux 13 (trixie)", OS{"debian", "13"}},
		{"sles15_64Guest", "SUSE Linux Enterprise 15 (64-bit)", "SUSE Linux Enterprise Server 15 SP7", OS{"sles", "15"}},
		{"ubuntu64Guest", "Ubuntu Linux (64-bit)", "Ubuntu 22.04.5 LTS", OS{"ubuntu", "22.04"}},
		{"windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)", "Windows Server 2016, 64-bit (Build 14393.2214)", OS{"windows-server", "2016"}},
	}
	for _, tt := range tests {
		got, err := FromVSphere(tt.id, tt.config, tt.pretty)
		if err != nil || got != tt.want {
			t.Errorf("FromVSphere(%q, %q, %q) = %+v, %v; want %+v", tt.id, tt.config, tt.pretty, got, err, tt.want)
		}
	}
}

// An OVA's vmw:osType is a vCenter guest id, so it reads through the same table (OVA plan, Task 1).
func TestFromVSphereReadsOVFOSTypes(t *testing.T) {
	for _, tc := range []struct {
		osType, description string
		want                OS
		code                string
	}{
		{"rhel9_64Guest", "Red Hat Enterprise Linux 9 (64-bit)", OS{"rhel", "9"}, ""},
		{"windows2019srv_64Guest", "Microsoft Windows Server 2019 (64-bit)", OS{"windows-server", "2019"}, ""},
		{"ubuntu64Guest", "Ubuntu Linux (64-bit)", OS{}, "guest-os-version-unknown"},
		{"otherGuest64", "Other (64-bit)", OS{}, "guest-os-no-stock-image"},
	} {
		got, err := FromVSphere(tc.osType, tc.description, "")
		if got != tc.want || help.CodeOf(err) != tc.code {
			t.Errorf("%s: got %v, %v; want %v, %q", tc.osType, got, err, tc.want, tc.code)
		}
	}
}

func TestBareMetalDriverRuleOfEachProvedGuest(t *testing.T) {
	cases := []struct {
		os   OS
		want DriverRule
	}{
		{OS{"ubuntu", "22.04"}, SameKernel},
		{OS{"ubuntu", "24.04"}, SameKernel},
		{OS{"debian", "12"}, NewerKernel},
		{OS{"rhel", "9"}, InKernel},
		{OS{"rocky", "9"}, InKernel},
	}
	for _, c := range cases {
		got, ok := BareMetalRule(c.os)
		if !ok || got != c.want {
			t.Errorf("%v: got %q, %v; want %q", c.os, got, ok, c.want)
		}
	}
}

func TestBareMetalDoesNotProveWhatNoRunHasBooted(t *testing.T) {
	for _, o := range []OS{{"debian", "13"}, {"rhel", "10"}, {"rhel", "8"}, {"rocky", "8"}, {"rocky", "10"}, {"centos-stream", "9"}, {"sles", "15"}, {"sles", "16"}, {"windows-server", "2022"}, {}} {
		if r, ok := BareMetalRule(o); ok {
			t.Errorf("%v is proved with rule %q", o, r)
		}
	}
}

func TestBareMetalProvedListsOnlyProvedVersions(t *testing.T) {
	want := "Ubuntu 22.04 and 24.04; Red Hat Enterprise Linux 9; Rocky Linux 9; Debian 12"
	if got := BareMetalProved(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
