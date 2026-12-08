// Copied from veeam-vpc-restore@14e0e58 internal/plan/plan.go; changed: Propose is ProposeVeeam and writes a cold Veeam plan with the backup in its own block; the plan type is this repo's; Validate's Veeam rules are in Check (checkVeeam); the vSphere-only rules, the VSI and worker disk limits, the operating system and Secure Boot rules are not copied.

package plan

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	bytesPerGiB = int64(1) << 30

	// minRestoredDiskBytes: smaller disks are helper disks, such as a 368 KiB cloud-init config disk in an agent
	// backup (P-11), and are not moved.
	minRestoredDiskBytes = bytesPerGiB
	// minWindowsBootGB: the stock Windows images need a 100 GB boot volume (P-02, P-04).
	minWindowsBootGB = 100
)

// Backup names the backup a Veeam plan moves and what VBR says about it.
type Backup struct {
	// Machine is the machine's name in VBR.
	Machine string `yaml:"machine" json:"machine"`
	// RestorePoint names the restore point to move.
	RestorePoint RestorePoint `yaml:"restorePoint" json:"restorePoint"`
	// BootDiskBasis says why a disk was chosen as the boot disk, or why none was.
	BootDiskBasis string `yaml:"bootDiskBasis,omitempty" json:"bootDiskBasis,omitempty"`
	// IgnoredDisks names the backup's disks that are left out because they are under 1 GiB, such as a cloud-init
	// configuration disk.
	IgnoredDisks []string `yaml:"ignoredDisks,omitempty" json:"ignoredDisks,omitempty"`
	// Malware holds your reason for moving a restore point that VBR marks Suspicious or Infected.
	Malware Malware `yaml:"malware,omitempty" json:"malware,omitempty"`
}

// RestorePoint names the point to move and what VBR says about it.
type RestorePoint struct {
	// ID is the restore point's id in VBR.
	ID string `yaml:"id" json:"id"`
	// Type is the kind of restore point VBR reports, such as Increment or Full.
	Type string `yaml:"type,omitempty" json:"type,omitempty"`
	// MalwareStatus is what VBR reports: Clean, Suspicious or Infected. A Suspicious or Infected point needs
	// backup.malware.reason.
	MalwareStatus string `yaml:"malwareStatus,omitempty" json:"malwareStatus,omitempty"`
	// Scanned is true when VBR scanned the point: its malware status is Clean, Infected or Suspicious, or an
	// antivirus scan finished with a verdict.
	Scanned bool `yaml:"scanned" json:"scanned"`
}

// Malware carries the person's reason for moving a Suspicious or Infected point.
type Malware struct {
	// Reason is why you are moving a restore point that VBR marks Suspicious or Infected. The move is refused
	// without it.
	Reason string `yaml:"reason,omitempty" json:"reason,omitempty"`
}

// RestorePointInfo is what VBR reports about the restore point.
type RestorePointInfo struct {
	ID, Name, Type, GuestOSFamily, MalwareStatus string
	Scanned                                      bool
}

// SourceDisk is one disk of the restore point. Its Name is VBR's name for the disk.
type SourceDisk struct {
	Name      string
	SizeBytes int64
}

// Choices are the VPC settings the person picked.
type Choices struct {
	Region, Zone, ResourceGroup, VPC, Subnet, IP string
	// Name is the new server's name; empty means the machine's name with -restored added.
	// BootDisk is the name of the disk the person says is the boot disk; empty leaves the choice to chooseBoot.
	Name, BootDisk              string
	SecurityGroups              []string
	Profile, StockImage, SSHKey string
	// Firmware is bios or efi when the person says what the backup boots with; empty means not known, because VBR's
	// REST API does not report it.
	Firmware string
	Worker   Worker
	// Licence is ibm or keep; empty means ibm. AcceptDoubleCharge is copied to the plan as it is.
	Licence            string
	AcceptDoubleCharge bool
}

// ProposeVeeam builds a cold Veeam plan from the restore point, its disks and the VPC choices.
// Disks under minRestoredDiskBytes are ignored. The boot disk is chosen by chooseBoot from what VBR
// reports about each disk; when no signal is reliable no disk is marked boot and BootDiskBasis says so.
func ProposeVeeam(rp RestorePointInfo, disks []SourceDisk, ch Choices) Plan {
	licence := ch.Licence
	if licence == "" {
		licence = LicenceIBM
	}
	name := ch.Name
	if name == "" {
		name = rp.Name + "-restored"
	}
	p := Plan{
		Version: 1,
		Kind:    SourceVeeam,
		Mode:    ModeCold,
		VM:      Source{Name: rp.Name},
		Backup: &Backup{
			Machine:      rp.Name,
			RestorePoint: RestorePoint{ID: rp.ID, Type: rp.Type, MalwareStatus: rp.MalwareStatus, Scanned: rp.Scanned},
		},
		Guest: Guest{Family: rp.GuestOSFamily, Firmware: ch.Firmware, Licence: licence, AcceptDoubleCharge: ch.AcceptDoubleCharge},
		Target: Target{
			Region: ch.Region, Zone: ch.Zone, ResourceGroup: ch.ResourceGroup, VPC: ch.VPC, Subnet: ch.Subnet, IP: ch.IP,
			SecurityGroups: ch.SecurityGroups, Name: name, Profile: ch.Profile,
			StockImage: ch.StockImage, SSHKey: ch.SSHKey,
		},
		Worker: ch.Worker,
	}
	var restorable []SourceDisk
	for _, d := range disks {
		if d.SizeBytes < minRestoredDiskBytes {
			p.Backup.IgnoredDisks = append(p.Backup.IgnoredDisks, d.Name)
			continue
		}
		restorable = append(restorable, d)
	}
	boot, basis := chooseBoot(restorable)
	if boot < 0 && ch.BootDisk == "" {
		boot, basis = defaultBootDisk(restorable, basis)
	}
	if ch.BootDisk != "" {
		for i, d := range restorable {
			if d.Name == ch.BootDisk {
				boot, basis = i, "chosen by the operator with --boot-disk"
			}
		}
	}
	p.Backup.BootDiskBasis = basis
	for i, d := range restorable {
		role := RoleData
		if i == boot {
			role = RoleBoot
		}
		gb := int((d.SizeBytes + bytesPerGiB - 1) / bytesPerGiB)
		if min := MinVolumeGB("general-purpose"); gb < min {
			gb = min
		}
		if role == RoleBoot && p.Guest.IsWindows() && gb < minWindowsBootGB {
			gb = minWindowsBootGB
		}
		p.Disks = append(p.Disks, Disk{Name: d.Name, SizeBytes: d.SizeBytes, Role: role, CapacityGB: gb, VolumeProfile: VolumeProfileFor(role, gb)})
	}
	return p
}

// BootDiskDefaultedBasis starts the basis of a boot disk that was chosen as the largest because nothing in VBR's disk
// list says which disk boots.
const BootDiskDefaultedBasis = "chosen as the largest disk by default"

// defaultBootDisk is the fallback when chooseBoot found no signal: the largest restorable disk, which holds the
// operating system in nearly every backup, with the reason chooseBoot could not decide kept in the basis. Disks that
// share the largest size cannot be told apart, so no disk is chosen then and the basis says why.
func defaultBootDisk(disks []SourceDisk, undetermined string) (int, string) {
	reason := strings.TrimPrefix(undetermined, "not determined: ")
	// when a signal matched two or more disks, the default chooses among those; otherwise among all
	candidates := make([]int, len(disks))
	for i := range disks {
		candidates[i] = i
	}
	for _, re := range []*regexp.Regexp{roleNameRE, controllerRE, agentBootRE} {
		var hit []int
		for i, d := range disks {
			if re.MatchString(d.Name) {
				hit = append(hit, i)
			}
		}
		if len(hit) >= 2 {
			candidates = hit
			break
		}
	}
	best, tied := -1, false
	for _, i := range candidates {
		d := disks[i]
		switch {
		case best < 0 || d.SizeBytes > disks[best].SizeBytes:
			best, tied = i, false
		case d.SizeBytes == disks[best].SizeBytes:
			tied = true
		}
	}
	if best < 0 {
		return -1, undetermined
	}
	if tied {
		return -1, undetermined + "; the largest disks are the same size, so size does not settle it either"
	}
	return best, BootDiskDefaultedBasis + ", because " + reason + "; give --boot-disk if another disk boots"
}

// ResolveBootDisk turns what the person gave for the boot disk into the name of one of the disks the plan
// moves. The spec is a disk name, "largest", or a 1-based position in the list the refusals print. A disk under
// minRestoredDiskBytes is not moved, so it is neither a choice nor counted in a position. An exact name wins over
// a position, so a disk that is literally named "2" can still be chosen. Anything else is refused with the list.
func ResolveBootDisk(spec string, disks []SourceDisk) (string, error) {
	var restorable []Disk
	for _, d := range disks {
		if d.SizeBytes >= minRestoredDiskBytes {
			restorable = append(restorable, Disk{Name: d.Name, SizeBytes: d.SizeBytes})
		}
	}
	for _, d := range restorable {
		if d.Name == spec {
			return d.Name, nil
		}
	}
	if spec == "largest" && len(restorable) > 0 {
		best, tied := 0, false
		for i, d := range restorable[1:] {
			switch {
			case d.SizeBytes > restorable[best].SizeBytes:
				best, tied = i+1, false
			case d.SizeBytes == restorable[best].SizeBytes:
				tied = true
			}
		}
		if tied {
			return "", help.Errorf("boot-disk-largest-tied", diskList(restorable))
		}
		return restorable[best].Name, nil
	}
	if n, err := strconv.Atoi(spec); err == nil && n >= 1 && n <= len(restorable) {
		return restorable[n-1].Name, nil
	}
	return "", help.Errorf("boot-disk-unknown", spec, diskList(restorable))
}

// diskList names each disk with its position and size, for a message that asks the person to choose one. The
// position is what --boot-disk takes.
func diskList(disks []Disk) string {
	names := make([]string, len(disks))
	for i, d := range disks {
		names[i] = fmt.Sprintf("%d) %s (%d GiB)", i+1, d.Name, (d.SizeBytes+bytesPerGiB-1)/bytesPerGiB)
	}
	return strings.Join(names, ", ")
}

// Kinds of disk in a Veeam Agent backup, by the name VBR gives it.
const (
	// DiskPartitioned: named by a braced GUID, which VBR does for a disk with a partition table.
	DiskPartitioned = "partitioned"
	// DiskWhole: named DEV__<device>, a disk with no partition table (the file system fills it).
	DiskWhole = "whole"
)

// AgentDiskKind returns DiskPartitioned, DiskWhole, or "" for a name that follows neither pattern.
func AgentDiskKind(name string) string {
	switch {
	case agentBootRE.MatchString(name):
		return DiskPartitioned
	case agentDataRE.MatchString(name):
		return DiskWhole
	}
	return ""
}

var (
	roleNameRE   = regexp.MustCompile(`(?i)(^|[^a-z0-9])(root|boot|system|os)([^a-z0-9]|$)`)
	controllerRE = regexp.MustCompile(`(?i)(^|[^a-z0-9])(scsi|ide|sata|nvme)0:0([^0-9]|$)`)
	agentBootRE  = regexp.MustCompile(`^\{[0-9a-fA-F-]{36}\}$`)
	agentDataRE  = regexp.MustCompile(`^DEV__`)
)

// chooseBoot returns the index of the boot disk among the restorable disks, or -1, and the basis for the choice.
// VBR's disk list carries only a name, a uid and a capacity (no boot flag), and its order is not reliable
// (B-16). A signal counts only when exactly one disk shows it. In order:
//  1. one restorable disk;
//  2. exactly one disk named for a role (root, boot, system, os);
//  3. exactly one disk at controller position 0:0 (scsi0:0, ide0:0, sata0:0, nvme0:0);
//  4. Veeam Agent backups: exactly one disk named by a braced GUID while every other disk is named DEV__*.
func chooseBoot(disks []SourceDisk) (int, string) {
	if len(disks) == 1 {
		return 0, "the only restorable disk"
	}
	signals := []struct {
		basis string
		match func(SourceDisk, []SourceDisk) bool
	}{
		{"its name marks it as the root, boot or system disk", func(d SourceDisk, _ []SourceDisk) bool { return roleNameRE.MatchString(d.Name) }},
		{"its controller position is 0:0", func(d SourceDisk, _ []SourceDisk) bool { return controllerRE.MatchString(d.Name) }},
		{"Veeam Agent backup: the one disk named by a GUID, the others being DEV__ disks", func(d SourceDisk, all []SourceDisk) bool {
			if !agentBootRE.MatchString(d.Name) {
				return false
			}
			for _, o := range all {
				if o.Name != d.Name && !agentDataRE.MatchString(o.Name) {
					return false
				}
			}
			return true
		}},
	}
	for _, s := range signals {
		hit := -1
		n := 0
		for i, d := range disks {
			if s.match(d, disks) {
				hit = i
				n++
			}
		}
		if n == 1 {
			return hit, "chosen because " + s.basis
		}
	}
	guidNamed := 0
	for _, d := range disks {
		if agentBootRE.MatchString(d.Name) {
			guidNamed++
		}
	}
	if guidNamed > 1 {
		return -1, "not determined: more than one disk is named by a GUID. In a Veeam Agent backup every disk with a partition table is named that way, not only the boot disk, so the name cannot settle it"
	}
	return -1, "not determined: VBR does not say which disk is the boot disk and no disk name or controller position settles it"
}

// Boot layouts, named for the partitions the source boot disk holds (spec 5.2 step 3).
var bootLayouts = map[string]bool{"mbr": true, "gpt-bios-efi": true, "gpt-bios": true, "gpt-efi": true}

// ProfileFamily returns "gen2", "gen3", "flex", "gpu" or "" for a profile name.
func ProfileFamily(profile string) string {
	prefix, _, _ := strings.Cut(profile, "-")
	if strings.HasPrefix(prefix, "gx") {
		return "gpu"
	}
	rest := ""
	if len(prefix) > 2 {
		rest = prefix[2:] // after the two-letter class: bx, cx, mx
	}
	switch {
	case strings.HasPrefix(rest, "2"):
		return "gen2"
	case strings.HasPrefix(rest, "3"):
		return "gen3"
	case strings.HasPrefix(rest, "f"):
		return "flex"
	}
	return ""
}

// CheckBootLayout applies the P-05 table: which profile families boot which boot layout.
func CheckBootLayout(layout, profile string) error {
	if !bootLayouts[layout] {
		return help.Errorf("boot-layout-unrecognised", layout)
	}
	fam := ProfileFamily(profile)
	switch {
	case layout == "gpt-bios" && (fam == "gen3" || fam == "flex"):
		return help.Errorf("boot-layout-bios-on-uefi-profile", profile)
	case layout == "gpt-efi" && fam == "gen2":
		return help.Errorf("boot-layout-efi-on-bios-profile", profile)
	}
	return nil
}

// checkVeeam is the part of Check that only a Veeam plan is held to. VBR's REST API reports no firmware, so the rule
// that an EFI source needs a third-generation profile applies only when guest.firmware was given; guest.bootLayout,
// when set, is checked as well.
func (p Plan) checkVeeam() []error {
	var errs []error
	if p.Mode != ModeCold {
		errs = append(errs, help.Errorf("plan-veeam-cold-only"))
	}
	if p.VM.MoRef != "" {
		errs = append(errs, help.Errorf("plan-veeam-names-vm"))
	}
	if p.Backup == nil || p.Backup.RestorePoint.ID == "" {
		errs = append(errs, help.Errorf("plan-no-restore-point"))
	}
	if !strings.EqualFold(p.Guest.Family, "linux") && !p.Guest.IsWindows() {
		errs = append(errs, help.Errorf("guest-family-unsupported", p.Guest.Family))
	}
	if ProfileFamily(p.Target.Profile) == "gpu" {
		errs = append(errs, help.Errorf("profile-gpu", p.Target.Profile))
	}
	if p.Target.SecureBoot && !p.Target.SecureBootConfirmed {
		errs = append(errs, help.Errorf("secure-boot-unconfirmed"))
	}
	data, boots := 0, 0
	for _, d := range p.Disks {
		if d.Key != 0 || d.Datastore != "" {
			errs = append(errs, help.Errorf("plan-veeam-disk-from-vcenter", d.Name))
		}
		switch d.Role {
		case RoleData:
			data++
		case RoleBoot:
			boots++
		}
		errs = append(errs, volumeLimits(d)...)
	}
	if data > maxDataDisks {
		errs = append(errs, help.Errorf("plan-data-disks-over-12", data))
	}
	if boots != 1 {
		if basis := p.bootDiskBasis(); basis != "" && boots == 0 {
			errs = append(errs, help.Errorf("boot-disk-count-undetermined", boots, basis, diskList(p.Disks)))
		} else {
			errs = append(errs, help.Errorf("boot-disk-count", boots, diskList(p.Disks)))
		}
	}
	if p.Guest.BootLayout != "" {
		if err := CheckBootLayout(p.Guest.BootLayout, p.Target.Profile); err != nil {
			errs = append(errs, err)
		}
	}
	switch p.Guest.Firmware {
	case "", "bios":
	case "efi":
		if !isGen3(p.Target.Profile) {
			errs = append(errs, help.Errorf("plan-efi-needs-gen3", p.Target.Profile))
		}
	default:
		errs = append(errs, help.Errorf("plan-firmware-unknown", p.Guest.Firmware))
	}
	if p.Backup != nil {
		switch p.Backup.RestorePoint.MalwareStatus {
		case "Suspicious", "Infected":
			if strings.TrimSpace(p.Backup.Malware.Reason) == "" {
				errs = append(errs, help.Errorf("malware-reason-required", p.Backup.RestorePoint.MalwareStatus))
			}
		}
	}
	return errs
}

func (p Plan) bootDiskBasis() string {
	if p.Backup == nil {
		return ""
	}
	return p.Backup.BootDiskBasis
}

// veeamWarnings is what a person should know about a Veeam plan that is not refused.
func (p Plan) veeamWarnings() []help.Message {
	var warns []help.Message
	if p.Backup != nil {
		switch p.Backup.RestorePoint.MalwareStatus {
		case "Suspicious", "Infected":
			if strings.TrimSpace(p.Backup.Malware.Reason) != "" {
				warns = append(warns, help.New("malware-restore-anyway", p.Backup.RestorePoint.MalwareStatus, p.Backup.Malware.Reason))
			}
		}
		if !p.Backup.RestorePoint.Scanned {
			warns = append(warns, help.New("restore-point-unscanned"))
		}
		if strings.HasPrefix(p.Backup.BootDiskBasis, BootDiskDefaultedBasis) {
			warns = append(warns, help.New("plan-veeam-boot-disk-defaulted", p.Backup.BootDiskBasis))
		}
	}
	if p.Guest.Firmware == "" && p.Guest.BootLayout == "" {
		if isGen3(p.Target.Profile) {
			warns = append(warns, help.New("plan-veeam-firmware-unknown-gen3", p.Target.Profile))
		} else {
			warns = append(warns, help.New("plan-veeam-firmware-unknown", p.Target.Profile))
		}
	}
	if p.Guest.Firmware == "bios" && isGen3(p.Target.Profile) {
		warns = append(warns, help.New("plan-veeam-bios-on-gen3", p.Target.Profile))
	}
	if p.Warm != nil {
		warns = append(warns, help.New("plan-veeam-warm-ignored"))
	}
	for _, d := range p.Disks {
		if d.DatastoreType != "" {
			warns = append(warns, help.New("plan-veeam-datastore-type-ignored", d.Name, d.DatastoreType))
		}
	}
	if p.Target.IP != "" {
		warns = append(warns, help.New("plan-veeam-address-unchecked", p.Target.IP))
	}
	return append(warns, help.New("plan-mac-changes", "not reported by VBR"))
}
