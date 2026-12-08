// Package plan holds the move plan: the YAML file an engineer can edit, keep and replay, and the checks of
// spec section 9. It follows the pattern of the VBR helper's internal/plan/plan.go (veeam-vpc-restore@14e0e58)
// for Target, Worker and Disk, and is written fresh for the vSphere source.
package plan

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// Sources of a move.
const (
	SourceVSphere = "vsphere"
	SourceVeeam   = "veeam"
	SourceOVA     = "ova"
	SourceHyperV  = "hyperv"
	SourceOCPV    = "ocpv"
	// SourceClassicVSI and SourceClassicBM are a Classic virtual server and a Classic bare metal server.
	SourceClassicVSI = "classic-vsi"
	SourceClassicBM  = "classic-bm"
	// SourceModeAgent is the source mode of a warm move through an agent inside the guest.
	SourceModeAgent = "agent"
)

// Disk roles, modes and datastore types.
const (
	RoleBoot = "boot"
	RoleData = "data"

	ModeCold = "cold"
	ModeWarm = "warm"

	DatastoreVMFS = "vmfs"
	DatastoreNFS  = "nfs"
	DatastoreVSAN = "vsan"

	// maxDataDisks is the most data volumes a VSI takes (spec section 9).
	maxDataDisks = 12
)

// Plan is one move.
type Plan struct {
	// Version is the plan file format. It is 1.
	Version int `yaml:"version" json:"version"`
	// Kind is where the move reads the machine from: "vsphere", "veeam", "ova", "hyperv", "ocpv", "classic-vsi" or "classic-bm". A plan with no source is a vSphere plan.
	Kind string `yaml:"source,omitempty" json:"source,omitempty"`
	// SourceName names the source the plan reads from, of the kind Kind says, when it is not the default source of that
	// kind; a plan for the default names none, so it reads as it did before sources were named. An OVA plan ignores it.
	SourceName string `yaml:"sourceName,omitempty" json:"sourceName,omitempty"`
	// VM identifies the source machine in vCenter.
	VM Source `yaml:"vm" json:"vm"`
	// Guest describes the source's operating system. Family is "linux" or "windows"; Firmware is "bios" or "efi".
	Guest Guest `yaml:"guest" json:"guest"`
	// Target describes the server to create.
	Target Target `yaml:"target" json:"target"`
	// Worker describes the temporary server that copies and converts the disks.
	Worker Worker `yaml:"worker" json:"worker"`
	// Disks lists the source disks to copy.
	Disks []Disk `yaml:"disks" json:"disks"`
	// Mode is "cold" (the source is powered off) or "warm" (the source keeps running while its disks are copied).
	Mode string `yaml:"mode" json:"mode"`
	// Warm holds the copy settings of a warm move. Nil in a warm plan means the defaults.
	Warm *WarmSettings `yaml:"warm,omitempty" json:"warm,omitempty"`
	// SourceMode is how the move reads the machine when its source kind has more than one way: empty is the kind's own
	// way, and "agent" is a warm move through an agent inside the guest (docs/specs/2026-12-04-warm-agent.md).
	SourceMode string `yaml:"sourceMode,omitempty" json:"sourceMode,omitempty"`
	// Agent holds the settings of an agent move. Nil in an agent plan means the defaults.
	Agent *AgentSettings `yaml:"agent,omitempty" json:"agent,omitempty"`
	// Backup names the backup a Veeam plan moves. A vSphere plan has none.
	Backup *Backup `yaml:"backup,omitempty" json:"backup,omitempty"`
	// OVA names the OVA file an OVA plan moves. A vSphere or Veeam plan has none.
	OVA *OVA `yaml:"ova,omitempty" json:"ova,omitempty"`
	// HyperV names the Hyper-V VM a Hyper-V plan moves. Other plans have none.
	HyperV *HyperV `yaml:"hyperv,omitempty" json:"hyperv,omitempty"`
	// OCPV names the OpenShift Virtualization VM an OCPV plan moves. Other plans have none.
	OCPV *OCPV `yaml:"ocpv,omitempty" json:"ocpv,omitempty"`
	// Classic names the Classic server a classic-vsi or classic-bm plan moves. Other plans have none.
	Classic *Classic `yaml:"classic,omitempty" json:"classic,omitempty"`
	// Hooks names the installed hooks to run at set points of the move. Nil means none.
	Hooks *Hooks `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	// Mapping names the saved mapping the plan took values from, so a reader sees where they came from.
	Mapping string `yaml:"mapping,omitempty" json:"mapping,omitempty"`
}

// Limits and defaults of the warm settings.
const (
	defaultWarmIntervalMinutes  = 60
	minWarmIntervalMinutes      = 10
	defaultWarmFinalPassMinutes = 5
	minWarmFinalPassMinutes     = 1
	defaultWarmCatchUpPasses    = 8
	minWarmCatchUpPasses        = 1
	maxWarmCatchUpPasses        = 20
	defaultWarmStopWaitMinutes  = 10
	minWarmStopWaitMinutes      = 1
	maxWarmStopWaitMinutes      = 120
)

// WarmSettings are the copy settings of a warm move.
type WarmSettings struct {
	// IntervalMinutes is the time between background copy passes while the source runs. 10 or more.
	IntervalMinutes int `yaml:"intervalMinutes" json:"intervalMinutes"`
	// FinalPassMinutes is the longest the last pass, run after the source stops, is expected to take. 1 or more.
	FinalPassMinutes int `yaml:"finalPassMinutes" json:"finalPassMinutes"`
	// MaxCatchUpPasses is how many catch-up passes a switchover makes, trying to make the last pass short. If the
	// last pass is still too long after them, the switchover is abandoned without stopping the source, and the
	// timed copies carry on (D32). 1 to 20.
	MaxCatchUpPasses int `yaml:"maxCatchUpPasses" json:"maxCatchUpPasses"`
	// StopWaitMinutes is how long a clean shutdown of the source may take before it is powered off. 1 to 120.
	StopWaitMinutes int `yaml:"stopWaitMinutes" json:"stopWaitMinutes"`
}

// WithDefaults returns the settings with every zero value replaced by its default.
func (w WarmSettings) WithDefaults() WarmSettings {
	if w.IntervalMinutes == 0 {
		w.IntervalMinutes = defaultWarmIntervalMinutes
	}
	if w.FinalPassMinutes == 0 {
		w.FinalPassMinutes = defaultWarmFinalPassMinutes
	}
	if w.MaxCatchUpPasses == 0 {
		w.MaxCatchUpPasses = defaultWarmCatchUpPasses
	}
	if w.StopWaitMinutes == 0 {
		w.StopWaitMinutes = defaultWarmStopWaitMinutes
	}
	return w
}

// check refuses a setting outside its range. A zero value written in a plan is out of range: only a missing warm
// block takes the defaults.
func (w WarmSettings) check() []error {
	var errs []error
	bound := func(name string, v, lo, hi int) {
		if v < lo || (hi > 0 && v > hi) {
			rng := fmt.Sprintf("%d or more", lo)
			if hi > 0 {
				rng = fmt.Sprintf("%d to %d", lo, hi)
			}
			errs = append(errs, help.Errorf("plan-warm-setting-out-of-range", name, v, rng))
		}
	}
	bound("intervalMinutes", w.IntervalMinutes, minWarmIntervalMinutes, 0)
	bound("finalPassMinutes", w.FinalPassMinutes, minWarmFinalPassMinutes, 0)
	bound("maxCatchUpPasses", w.MaxCatchUpPasses, minWarmCatchUpPasses, maxWarmCatchUpPasses)
	bound("stopWaitMinutes", w.StopWaitMinutes, minWarmStopWaitMinutes, maxWarmStopWaitMinutes)
	return errs
}

// SourceKind is where the plan's machine comes from. A plan that names no source reads as vSphere.
func (p Plan) SourceKind() string {
	if p.Kind == "" {
		return SourceVSphere
	}
	return p.Kind
}

// Source is the vCenter and VM identity. In a Veeam plan only Name is set: the name the new server's machine had.
type Source struct {
	VCenter string `yaml:"vcenter" json:"vcenter"`
	MoRef   string `yaml:"moref" json:"moref"`
	Name    string `yaml:"name" json:"name"`
	Folder  string `yaml:"folder,omitempty" json:"folder,omitempty"`
	// NICs are the source's network cards. The card marked Carried is the one the new server's card replaces.
	NICs []NIC `yaml:"nics,omitempty" json:"nics,omitempty"`
}

// NIC is one network card of the source VM.
type NIC struct {
	Key   int32  `yaml:"key" json:"key"`
	Label string `yaml:"label" json:"label"`
	// MAC is the card's MAC address, lower case with colons.
	MAC string `yaml:"mac" json:"mac"`
	// IPs are the addresses VMware Tools reports on the card; empty when Tools is not running.
	IPs []string `yaml:"ips,omitempty" json:"ips,omitempty"`
	// Carried marks the card the new server's one card replaces.
	Carried bool `yaml:"carried,omitempty" json:"carried,omitempty"`
}

// MarkCarried returns a copy of nics with the MACs in lower case and exactly one card marked Carried: the one whose
// IPs hold ip, else the one with the lowest Key. No cards in, none out.
func MarkCarried(nics []NIC, ip string) []NIC {
	if nics == nil {
		return nil
	}
	out := make([]NIC, len(nics))
	pick, lowest := -1, 0
	for i, n := range nics {
		n.MAC = strings.ToLower(n.MAC)
		n.Carried = false
		out[i] = n
		if n.Key < out[lowest].Key {
			lowest = i
		}
		if pick < 0 && ip != "" {
			for _, have := range n.IPs {
				if have == ip {
					pick = i
					break
				}
			}
		}
	}
	if pick < 0 {
		pick = lowest
	}
	out[pick].Carried = true
	return out
}

// Guest describes the source's operating system.
type Guest struct {
	Family string `yaml:"family" json:"family"`
	OS     string `yaml:"os,omitempty" json:"os,omitempty"`
	// OSSystem and OSVersion are the operating system and major version the plan was made for, as the tool reads them
	// (rocky 9, ubuntu 24.04, windows-server 2019). A plan made before the tool read them has neither.
	OSSystem  string `yaml:"osSystem,omitempty" json:"osSystem,omitempty"`
	OSVersion string `yaml:"osVersion,omitempty" json:"osVersion,omitempty"`
	// Firmware is bios or efi. A Veeam plan holds it only when you gave it with --firmware, because VBR's REST API does
	// not say a backup's firmware; empty means not known. An efi backup needs a third-generation profile.
	Firmware string `yaml:"firmware" json:"firmware"`
	Licence  string `yaml:"licence,omitempty" json:"licence,omitempty"`
	// ToolsRunning is whether VMware Tools was running in the guest when the plan was made. A warm move stops the
	// guest through Tools.
	ToolsRunning bool `yaml:"toolsRunning,omitempty" json:"toolsRunning,omitempty"`
	// AcceptDoubleCharge lets licence keep run on IBM's stock image of the guest's operating system, so IBM
	// charges for a licence the guest already holds.
	AcceptDoubleCharge bool `yaml:"acceptDoubleCharge,omitempty" json:"acceptDoubleCharge,omitempty"`
	// BootLayout is mbr, gpt-bios-efi, gpt-bios or gpt-efi. Veeam plans only; when empty, the worker reads it from
	// the boot disk.
	BootLayout string `yaml:"bootLayout,omitempty" json:"bootLayout,omitempty"`
	// DiskKeys says where the move reads the key of each encrypted disk (spec section 14.4). The plan holds the
	// reference, never the key.
	DiskKeys []DiskKey `yaml:"diskKeys,omitempty" json:"diskKeys,omitempty"`
	// BitLockerAfterMove is keep or suspend; empty means keep. See bitlockeraftermove.go.
	BitLockerAfterMove string `yaml:"bitlockerAfterMove,omitempty" json:"bitlockerAfterMove,omitempty"`
}

// IsWindows reports whether the guest is a Windows guest.
func (g Guest) IsWindows() bool { return strings.EqualFold(g.Family, "windows") }

// Target describes the VSI to create.
type Target struct {
	// Kind is "vsi" (a virtual server, the default for a plan with no kind) or "bare-metal". See baremetal.go.
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
	// BareMetal holds the settings of a bare metal target. Nil for a virtual server.
	BareMetal      *BareMetalTarget `yaml:"bareMetal,omitempty" json:"bareMetal,omitempty"`
	Region         string           `yaml:"region" json:"region"`
	Zone           string           `yaml:"zone" json:"zone"`
	ResourceGroup  string           `yaml:"resourceGroup" json:"resourceGroup"`
	VPC            string           `yaml:"vpc" json:"vpc"`
	Subnet         string           `yaml:"subnet" json:"subnet"`
	IP             string           `yaml:"ip,omitempty" json:"ip,omitempty"`
	SecurityGroups []string         `yaml:"securityGroups,omitempty" json:"securityGroups,omitempty"`
	Name           string           `yaml:"name" json:"name"`
	Profile        string           `yaml:"profile" json:"profile"`
	StockImage     string           `yaml:"stockImage" json:"stockImage"`
	SSHKey         string           `yaml:"sshKey,omitempty" json:"sshKey,omitempty"`
	SecureBoot     bool             `yaml:"secureBoot" json:"secureBoot"`
	// SecureBootConfirmed says that you checked that the guest's boot chain is signed. A Veeam plan with secureBoot needs it.
	SecureBootConfirmed bool `yaml:"secureBootConfirmed,omitempty" json:"secureBootConfirmed,omitempty"`
	// Tags are user tags put on every IBM Cloud resource the move creates: "key:value" or a plain label.
	Tags []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Worker describes the temporary copy server.
type Worker struct {
	Profile        string   `yaml:"profile" json:"profile"`
	Image          string   `yaml:"image" json:"image"`
	BootGB         int      `yaml:"bootGB" json:"bootGB"`
	Prebuilt       bool     `yaml:"prebuilt,omitempty" json:"prebuilt,omitempty"`
	SecurityGroups []string `yaml:"securityGroups,omitempty" json:"securityGroups,omitempty"`
	// VolumeBandwidthMbps is the worker's share of its bandwidth for volumes, 500 to 7,500. 0 lets the tool choose.
	VolumeBandwidthMbps int `yaml:"volumeBandwidthMbps,omitempty" json:"volumeBandwidthMbps,omitempty"`
	// ScratchGB is the scratch space the worker has to download an OVA onto, in GB. 0 means DefaultScratchGB (200).
	// An OVA plan whose file is larger is refused.
	ScratchGB int `yaml:"scratchGB,omitempty" json:"scratchGB,omitempty"`
}

// Disk is one source disk and the volume it becomes.
type Disk struct {
	// Key is the disk's device key in vCenter.
	Key           int32  `yaml:"key" json:"key"`
	Name          string `yaml:"name" json:"name"`
	SizeBytes     int64  `yaml:"sizeBytes" json:"sizeBytes"`
	Role          string `yaml:"role" json:"role"`
	CapacityGB    int    `yaml:"capacityGB" json:"capacityGB"`
	VolumeProfile string `yaml:"volumeProfile" json:"volumeProfile"`
	Datastore     string `yaml:"datastore" json:"datastore"`
	DatastoreType string `yaml:"datastoreType" json:"datastoreType"`
	// SourcePath is the disk's file below HYPERV_SHARE, with forward slashes, in a Hyper-V plan. Other plans have none.
	SourcePath string `yaml:"sourcePath,omitempty" json:"sourcePath,omitempty"`
}

// Marshal writes a plan as YAML.
func Marshal(p Plan) ([]byte, error) { return yaml.Marshal(p) }

// Parse reads a plan, refusing fields it does not know.
func Parse(b []byte) (Plan, error) {
	var p Plan
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return Plan{}, help.Errorf("plan-file-unreadable", err)
	}
	p.migrateDiskNames()
	return p, nil
}

// Load reads a plan file.
func Load(path string) (Plan, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Plan{}, help.Errorf("plan-file-unreadable", err)
	}
	return Parse(b)
}

// gen3RE matches the profile families of the third generation: the family letters, then the digit 3
// (bx3d, cx3d, mx3d, gx3). bx2, cx2 and mx2 are second generation (VBR helper P-05).
var gen3RE = regexp.MustCompile(`^[a-z]+3[a-z]*-`)

func isGen3(profile string) bool { return gen3RE.MatchString(profile) }

// Check applies the limits of spec section 9 that a plan can be checked for without calling vCenter. subnetCIDR
// is the range of the target subnet, read from VPC. It returns every refusal, not only the first.
func (p Plan) Check(subnetCIDR string) []error {
	errs := p.checkSourceMode()
	switch p.SourceKind() {
	case SourceVSphere:
		errs = append(errs, p.checkVSphere()...)
	case SourceVeeam:
		errs = append(errs, p.checkVeeam()...)
	case SourceOVA:
		errs = append(errs, p.checkOVA()...)
	case SourceHyperV:
		errs = append(errs, p.checkHyperV()...)
	case SourceOCPV:
		errs = append(errs, p.checkOCPV()...)
	case SourceClassicVSI, SourceClassicBM:
		errs = append(errs, p.checkClassic(subnetCIDR)...)
	default:
		return []error{help.Errorf("plan-source-unknown", p.Kind)}
	}
	errs = append(errs, p.checkTarget()...)
	errs = append(errs, p.checkDiskKeys()...)
	errs = append(errs, p.checkBitLockerAfterMove()...)
	for _, t := range p.Target.Tags {
		if !validTag(t) {
			errs = append(errs, help.Errorf("plan-bad-tag", t))
		}
	}
	if p.Target.IP != "" {
		if err := vpc.CheckFixedIP(p.Target.IP, vpc.SubnetAddresses{Name: p.Target.Subnet, CIDR: subnetCIDR}); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// checkVSphere is the part of Check that only a vSphere plan is held to.
func (p Plan) checkVSphere() []error {
	var errs []error
	switch p.Mode {
	case ModeCold:
	case ModeWarm:
		if p.Warm != nil {
			errs = append(errs, p.Warm.check()...)
		}
		if p.Guest.IsWindows() && !p.Guest.ToolsRunning {
			errs = append(errs, help.Errorf("plan-warm-windows-needs-tools", p.VM.Name))
		}
	default:
		errs = append(errs, help.Errorf("plan-mode-unknown", p.Mode))
	}
	data := 0
	for _, d := range p.Disks {
		if d.Role == RoleData {
			data++
		}
		if !p.Target.IsBareMetal() {
			errs = append(errs, volumeLimits(d)...)
		}
		if d.DatastoreType == DatastoreVSAN {
			errs = append(errs, help.Errorf("plan-datastore-vsan", d.Name, d.Datastore))
		}
	}
	if data > maxDataDisks && !p.Target.IsBareMetal() {
		errs = append(errs, help.Errorf("plan-data-disks-over-12", data))
	}
	if p.Guest.Firmware == "efi" && !p.Target.IsBareMetal() && !isGen3(p.Target.Profile) {
		errs = append(errs, help.Errorf("plan-efi-needs-gen3", p.Target.Profile))
	}
	if p.Backup != nil {
		errs = append(errs, help.Errorf("plan-vsphere-names-backup"))
	}
	if n := p.carriedCount(); len(p.VM.NICs) > 0 && n != 1 {
		errs = append(errs, help.Errorf("plan-nics-carried-not-one", n, len(p.VM.NICs)))
	}
	return errs
}

// carriedCount is how many of the plan's cards are marked carried. An engineer may edit the mark (D62).
func (p Plan) carriedCount() int {
	n := 0
	for _, c := range p.VM.NICs {
		if c.Carried {
			n++
		}
	}
	return n
}

// volumeLimits are the limits of one disk's volume that the VPC sets, whichever source the disk is from.
func volumeLimits(d Disk) []error {
	var errs []error
	if d.Role == RoleBoot && d.CapacityGB > maxNonSDPBootGB && d.VolumeProfile != "sdp" {
		errs = append(errs, help.Errorf("plan-boot-over-250-needs-sdp", d.Name, d.CapacityGB, d.VolumeProfile))
	}
	if min := MinVolumeGB(d.VolumeProfile); d.CapacityGB < min {
		errs = append(errs, help.Errorf("plan-volume-below-profile-minimum", d.Name, d.CapacityGB, d.VolumeProfile, min, min))
	}
	return errs
}

// Warnings returns what a person should know about a plan that is not refused.
func (p Plan) Warnings() []help.Message {
	return append(append(p.moveWarnings(), p.diskKeyWarnings()...), p.bareMetalWarnings()...)
}

func (p Plan) moveWarnings() []help.Message {
	switch p.SourceKind() {
	case SourceVeeam:
		return p.veeamWarnings()
	case SourceOVA:
		return p.ovaWarnings()
	case SourceHyperV:
		return p.hypervWarnings()
	case SourceOCPV:
		return p.ocpvWarnings()
	case SourceClassicVSI, SourceClassicBM:
		return append(p.classicWarnings(), help.New("plan-mac-changes", p.sourceMACs()))
	}
	var warns []help.Message
	if p.Mode == ModeWarm && !p.Guest.IsWindows() && !p.Guest.ToolsRunning {
		warns = append(warns, help.New("plan-warm-linux-without-tools", p.VM.Name))
	}
	// Check refuses a plan whose cards are not marked with exactly one carried, so the warning names no card then.
	if len(p.VM.NICs) > 1 && p.carriedCount() == 1 {
		var carried, others []string
		for _, n := range p.VM.NICs {
			if n.Carried {
				carried = append(carried, n.Label)
			} else {
				others = append(others, n.Label)
			}
		}
		warns = append(warns, help.New("plan-nics-not-carried", p.VM.Name, len(p.VM.NICs), strings.Join(carried, ", "), strings.Join(others, ", ")))
	}
	return append(warns, help.New("plan-mac-changes", p.sourceMACs()))
}

// sourceMACs names the source's MAC addresses for the plan-mac-changes warning.
func (p Plan) sourceMACs() string {
	var macs []string
	for _, n := range p.VM.NICs {
		macs = append(macs, n.MAC)
	}
	if len(macs) == 0 {
		return "not recorded in this plan"
	}
	return strings.Join(macs, ", ")
}

// tagRE is IBM Cloud's rule for a user tag: at most 128 of A-Z a-z 0-9 space _ . - :, and not blank.
var tagRE = regexp.MustCompile(`^[A-Za-z0-9 _.\-:]{1,128}$`)

// validTag accepts a plain label or "key:value". A "key:value" tag needs both a key and a value, because the
// tagging service treats the text before the first colon as the key.
func validTag(t string) bool {
	if !tagRE.MatchString(t) || strings.TrimSpace(t) == "" {
		return false
	}
	if i := strings.Index(t, ":"); i >= 0 {
		return i > 0 && i < len(t)-1
	}
	return true
}
