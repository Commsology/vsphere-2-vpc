// Package guestos says which operating system and major version a guest runs, and which IBM stock image matches it.
// The stock image sets the licence VPC bills, so the system and the major version must both match (spec D89).
package guestos

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// OS is an operating system and its major version. System is one of the ids in the table below, and Version is
// "22.04" for Ubuntu, the year for Windows Server, and the major number for the rest (a SUSE service pack is not a
// separate version). The zero value means the operating system is not known.
type OS struct {
	System, Version string
}

// system is one row of the table of operating systems the tool moves.
type system struct {
	id, name string
	// versions are the versions the tool has proved and allows.
	versions []string
	// stockFrom is the oldest version VPC has a stock image for. An older version is refused as having no stock image
	// instead of as not proved. It is empty when the tool makes no such claim.
	stockFrom string
	// image matches the name of an IBM stock image of the system; its groups join with dots to the version.
	image *regexp.Regexp
	// bareMetal holds, for each version a bare metal proving run has booted, how the guest gets the network card
	// driver (spec section 5, D137). A version not in it is not allowed on bare metal; a proving run adds one value.
	bareMetal map[string]DriverRule
}

// DriverRule says how a guest's own kernel gets the driver of a bare metal server's network card (spec section 5).
type DriverRule string

// The driver rules. A guest not allowed on bare metal has none.
const (
	// InKernel: the distribution's kernel carries the driver.
	InKernel DriverRule = "in-kernel"
	// SameKernel: the driver is a package of the guest's running kernel version.
	SameKernel DriverRule = "same-kernel"
	// NewerKernel: only a newer kernel from the vendor carries the driver.
	NewerKernel DriverRule = "newer-kernel"
	// Refused: no way to get the driver is allowed.
	Refused DriverRule = "refused"
)

// systems is the table of spec section 1. Anything not in it, and any version of these below stockFrom, has no stock
// image in VPC (tested in eu-de, 27 Nov 2026).
var systems = []system{
	{"ubuntu", "Ubuntu", []string{"22.04", "24.04"}, "", regexp.MustCompile(`^ibm-ubuntu-(\d+)-(\d+)`), map[string]DriverRule{"22.04": SameKernel, "24.04": SameKernel}},
	{"rhel", "Red Hat Enterprise Linux", []string{"8", "9"}, "8", regexp.MustCompile(`^ibm-redhat-(\d+)`), map[string]DriverRule{"9": InKernel}},
	{"rocky", "Rocky Linux", []string{"8", "9", "10"}, "", regexp.MustCompile(`^ibm-rocky-linux-(\d+)`), map[string]DriverRule{"9": InKernel}},
	{"debian", "Debian", []string{"12", "13"}, "12", regexp.MustCompile(`^ibm-debian-(\d+)`), map[string]DriverRule{"12": NewerKernel}},
	{"centos-stream", "CentOS Stream", []string{"9", "10"}, "9", regexp.MustCompile(`^ibm-centos-stream-(\d+)`), nil},
	{"sles", "SUSE Linux Enterprise Server", []string{"15", "16"}, "15", regexp.MustCompile(`^ibm-sles-(\d+)`), nil},
	{"windows-server", "Windows Server", []string{"2016", "2019", "2022", "2025"}, "2016", regexp.MustCompile(`^ibm-windows-server-(\d{4})`), nil},
}

// BareMetalRule is the driver rule of a guest that a bare metal proving run has booted, and false for any other
// operating system or version.
func BareMetalRule(o OS) (DriverRule, bool) {
	s, ok := lookup(o.System)
	if !ok {
		return "", false
	}
	r, ok := s.bareMetal[o.Version]
	return r, ok
}

// BareMetalProved lists the operating systems a bare metal proving run has booted, in words, for refusal messages.
func BareMetalProved() string {
	var parts []string
	for _, s := range systems {
		var v []string
		for _, ver := range s.versions {
			if _, ok := s.bareMetal[ver]; ok {
				v = append(v, ver)
			}
		}
		if len(v) > 0 {
			parts = append(parts, s.name+" "+joinWords(v))
		}
	}
	return strings.Join(parts, "; ")
}

// otherNames are systems the tool recognises but has no stock image for.
var otherNames = map[string]string{"fedora": "Fedora", "centos-linux": "CentOS Linux"}

func lookup(id string) (system, bool) {
	for _, s := range systems {
		if s.id == id {
			return s, true
		}
	}
	return system{}, false
}

// String names the operating system in plain words, for messages.
func (o OS) String() string {
	if o.System == "" {
		return "an unknown operating system"
	}
	name := o.System
	if s, ok := lookup(o.System); ok {
		name = s.name
	} else if n, ok := otherNames[o.System]; ok {
		name = n
	}
	return strings.TrimSpace(name + " " + o.Version)
}

// Same says whether two operating systems are known and are the same system at the same major version.
func Same(a, b OS) bool {
	return a.System != "" && a.Version != "" && a == b
}

// supportedList is the table in words, for the refusal messages.
func supportedList() string {
	var parts []string
	for _, s := range systems {
		parts = append(parts, s.name+" "+joinWords(s.versions))
	}
	return strings.Join(parts, "; ")
}

// joinWords writes "a, b and c".
func joinWords(w []string) string {
	if len(w) < 2 {
		return strings.Join(w, "")
	}
	return strings.Join(w[:len(w)-1], ", ") + " and " + w[len(w)-1]
}

var (
	bitsRE        = regexp.MustCompile(`\s*\(\d+-bit\)`)
	guestSuffixRE = regexp.MustCompile(`_?(?:64)?guest$`)
	slesRE        = regexp.MustCompile(`(?:sles|suse linux enterprise)\D*(\d+)`)
	rhelRE        = regexp.MustCompile(`(?:rhel|red hat enterprise linux)\D*(\d+)`)
	rockyRE       = regexp.MustCompile(`rocky\D*(\d+)`)
	debianRE      = regexp.MustCompile(`debian\D*(\d+)`)
	ubuntuRE      = regexp.MustCompile(`ubuntu\D*(\d+\.\d+)`)
	centosRE      = regexp.MustCompile(`centos(?: stream| linux)?\D*(\d+)`)
	serverYearRE  = regexp.MustCompile(`windows server (\d{4})( or later)?`)
	srvIDRE       = regexp.MustCompile(`windows(\d{4})srv(next)?`)
	classicWinRE  = regexp.MustCompile(`windows (\d{4}) (?:full|core)\b`)
	oldServerIDRE = regexp.MustCompile(`windows(\d)server`)
)

// nextServerYear is the Windows Server a vCenter "srvNext" guest type stands for: windows2019srvNext is 2022 and
// windows2022srvNext is 2025.
var nextServerYear = map[string]string{"2019": "2022", "2022": "2025"}

// oldServerYear is the Windows Server of the vCenter guest types windows7Server and windows8Server. windows9Server is
// "2016 or later", which names no year.
var oldServerYear = map[string]string{"7": "2008", "8": "2012"}

func match(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// serverYear is the year in "windows server 2019 standard", and "" for "windows server 2016 or later", which a
// Windows Server 2019 guest is also called.
func serverYear(s string) string {
	if m := serverYearRE.FindStringSubmatch(s); m != nil && m[2] == "" {
		return m[1]
	}
	return ""
}

// read takes one lower-case piece of what vCenter or VMware Tools reports and returns the system it names (which may
// be one the tool has no image for) and its version when the piece carries one.
func read(s string) (id, version string) {
	switch {
	case strings.Contains(s, "fedora"):
		return "fedora", ""
	case strings.Contains(s, "windows"):
		// Classic names a Windows Server "Windows 2022 FULL STD 64 bit", with no word "server".
		if m := classicWinRE.FindStringSubmatch(s); m != nil {
			return "windows-server", m[1]
		}
		if !strings.Contains(s, "server") && !strings.Contains(s, "srv") {
			return "windows-client", ""
		}
		if y := serverYear(s); y != "" {
			return "windows-server", y
		}
		if m := srvIDRE.FindStringSubmatch(s); m != nil {
			if m[2] != "" {
				return "windows-server", nextServerYear[m[1]]
			}
			return "windows-server", m[1]
		}
		return "windows-server", oldServerYear[match(oldServerIDRE, s)]
	case strings.Contains(s, "opensuse"):
		return "", ""
	case strings.Contains(s, "sles") || strings.Contains(s, "suse linux enterprise"):
		return "sles", match(slesRE, s)
	case strings.Contains(s, "rocky"):
		return "rocky", match(rockyRE, s)
	case strings.Contains(s, "centos"):
		v := match(centosRE, s)
		// A vCenter guest type such as centos9_64Guest is CentOS Stream; CentOS Linux ended at 8.
		if strings.Contains(s, "stream") || (!strings.Contains(s, "linux") && numbers(v)[0] >= 9) {
			return "centos-stream", v
		}
		return "centos-linux", v
	case strings.Contains(s, "rhel") || strings.Contains(s, "red hat"):
		return "rhel", match(rhelRE, s)
	case strings.Contains(s, "debian"):
		return "debian", match(debianRE, s)
	case strings.Contains(s, "ubuntu"):
		return "ubuntu", match(ubuntuRE, s)
	}
	return "", ""
}

// SystemOf is the system (an id of the table, or one the tool has no image for) that vCenter and VMware Tools name,
// whether or not they give its version. It is empty when they name none.
func SystemOf(guestID, configName, toolsName string) string {
	sys, _, _ := readVSphere(guestID, configName, toolsName)
	return sys
}

// readVSphere reads the system and version from the three things vCenter reports, and returns the first non-empty one
// as the text a refusal quotes.
func readVSphere(guestID, configName, toolsName string) (sys, version, reported string) {
	for _, s := range []string{toolsName, configName, guestID} {
		if reported = strings.TrimSpace(s); reported != "" {
			break
		}
	}
	id := strings.ToLower(strings.TrimSpace(guestID))
	pieces := []string{
		strings.TrimSpace(bitsRE.ReplaceAllString(strings.ToLower(toolsName), "")),
		guestSuffixRE.ReplaceAllString(id, ""),
		strings.TrimSpace(bitsRE.ReplaceAllString(strings.ToLower(configName), "")),
	}
	for _, p := range pieces {
		if p == "" {
			continue
		}
		s, v := read(p)
		if sys == "" {
			sys = s
		}
		if s == sys && version == "" {
			version = v
		}
	}
	return sys, version, reported
}

// FromVSphere reads the guest's operating system from what vCenter reports: the guest type id, the guest type's name
// and the name VMware Tools reports from inside the guest (empty when Tools has not run). The Tools name wins over
// the guest type, because it comes from the running guest. A system or version outside the table is refused.
func FromVSphere(guestID, configName, toolsName string) (OS, error) {
	sys, version, reported := readVSphere(guestID, configName, toolsName)
	info, ok := lookup(sys)
	if !ok {
		return OS{}, help.Errorf("guest-os-no-stock-image", reported, supportedList())
	}
	if version == "" {
		return OS{}, help.Errorf("guest-os-version-unknown", reported)
	}
	if info.stockFrom != "" && slices.Compare(numbers(version), numbers(info.stockFrom)) < 0 {
		return OS{}, help.Errorf("guest-os-no-stock-image", reported, supportedList())
	}
	if !slices.Contains(info.versions, version) {
		return OS{}, help.Errorf("guest-os-not-proved", reported, info.name, joinWords(info.versions))
	}
	return OS{sys, version}, nil
}

// numbers reads "22.04" as 22 and 4. A part that is not a number counts as 0.
func numbers(v string) []int {
	var n []int
	for _, p := range strings.Split(v, ".") {
		i, _ := strconv.Atoi(p)
		n = append(n, i)
	}
	return n
}

// FromImage reads the operating system and version from the name of an IBM stock image.
func FromImage(name string) (OS, bool) {
	l := strings.ToLower(name)
	for _, s := range systems {
		if m := s.image.FindStringSubmatch(l); m != nil {
			return OS{s.id, strings.Join(m[1:], ".")}, true
		}
	}
	return OS{}, false
}

// skipImage is the stock images that are not the plain licensed image the tool moves onto.
var skipImage = regexp.MustCompile(`byol|sap|hana|deep-learning|nvidia|-arm64|s390x`)

// plainWindows is the Windows Server images that bill only the operating system: Standard, full or core. Images with
// SQL Server or Datacenter bill more and are never chosen.
var plainWindows = regexp.MustCompile(`-(full-standard|core)-amd64`)

// imageRank orders two images of the same system and version: the numbers in the name before its architecture, then
// the full Windows image over the core one, then the build number at the end.
type imageRank struct {
	version []int
	full    bool
	build   int
}

func rankOf(lower string) imageRank {
	head, tail, _ := strings.Cut(lower, "amd64")
	var r imageRank
	for _, part := range strings.Split(head, "-") {
		if n, err := strconv.Atoi(part); err == nil {
			r.version = append(r.version, n)
		}
	}
	r.full = strings.Contains(head, "full-standard")
	r.build, _ = strconv.Atoi(strings.Trim(tail, "-"))
	return r
}

func (r imageRank) newerThan(o imageRank) bool {
	if c := slices.Compare(r.version, o.version); c != 0 {
		return c > 0
	}
	if r.full != o.full {
		return r.full
	}
	return r.build > o.build
}

// PickImage chooses, among the stock image names, the newest amd64 image of the operating system and major version.
// Version numbers are compared as numbers, so 10-2 is newer than 9-8. It returns false when no image fits.
func PickImage(names []string, want OS) (string, bool) {
	best := ""
	var bestRank imageRank
	for _, n := range names {
		l := strings.ToLower(n)
		if skipImage.MatchString(l) || !strings.Contains(l, "amd64") {
			continue
		}
		if got, ok := FromImage(n); !ok || !Same(got, want) {
			continue
		}
		if want.System == "windows-server" && !plainWindows.MatchString(l) {
			continue
		}
		if r := rankOf(l); best == "" || r.newerThan(bestRank) {
			best, bestRank = n, r
		}
	}
	return best, best != ""
}

// FromInspector reads the operating system virt-inspector found on the converted disk: its distribution name, its
// product name and its major version. Windows reports major 10 for every server from 2016 to 2025, so the product
// name gives the year. A distribution the table does not hold comes back under its own name.
func FromInspector(distro, product string, major int) OS {
	d := strings.ToLower(strings.TrimSpace(distro))
	p := strings.ToLower(product)
	switch d {
	case "windows":
		if y := serverYear(p); y != "" {
			return OS{"windows-server", y}
		}
		return OS{"windows", ""}
	case "ubuntu":
		return OS{"ubuntu", match(ubuntuRE, p)}
	case "centos":
		if strings.Contains(p, "stream") {
			return OS{"centos-stream", strconv.Itoa(major)}
		}
		return OS{"centos-linux", strconv.Itoa(major)}
	case "sled":
		d = "sles"
	}
	return OS{d, strconv.Itoa(major)}
}
