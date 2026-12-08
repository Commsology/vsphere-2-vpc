package plan

import (
	"fmt"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Target kinds.
const (
	TargetVSI       = "vsi"
	TargetBareMetal = "bare-metal"
)

// What the tool may do when the guest's kernel lacks the network card driver (spec 3.2, D124).
const (
	NICSameKernel  = "same-kernel"
	NICNewerKernel = "newer-kernel"
	NICRefuse      = "refuse"
)

// What the tool does with a guest that boots by BIOS only (spec 3.7, D126).
const (
	BiosRefuse  = "refuse"
	BiosConvert = "convert"
)

const (
	defaultKeepFailedHours = 2
	MaxKeepFailedHours     = 24

	// driveGBBytes is a drive's size in the unit its maker uses: 480 GB is 480 x 10^9 bytes, which is 447 GiB.
	driveGBBytes = int64(1_000_000_000)
)

// BareMetalTarget is the part of a plan that only a bare metal server has (spec 3.2).
type BareMetalTarget struct {
	// Disks maps each source disk to a server drive, in the source's order.
	Disks []BareMetalDisk `yaml:"disks,omitempty" json:"disks,omitempty"`
	// NICDriver is same-kernel (the default), newer-kernel or refuse.
	NICDriver string `yaml:"nicDriver,omitempty" json:"nicDriver,omitempty"`
	// KeepFailedHours is how long a server that failed its confirm step is kept before the tool deletes it. Nil means
	// the default, 2; 0 deletes it at once; the most is 24.
	KeepFailedHours *int `yaml:"keepFailedHours,omitempty" json:"keepFailedHours,omitempty"`
	// BiosToUEFI is refuse (the default) or convert, which is not built yet.
	BiosToUEFI string `yaml:"biosToUefi,omitempty" json:"biosToUefi,omitempty"`
	// ReuseServer names an existing bare metal server, by name or id, that the move reinitializes instead of ordering a
	// new one (spec 16). The tool never deletes it.
	ReuseServer string `yaml:"reuseServer,omitempty" json:"reuseServer,omitempty"`
	// ReuseServerID is the id of the server ReuseServer named when the plan was checked. The move reuses only the server
	// with this id, so a name that comes to mean another server is refused.
	ReuseServerID string `yaml:"reuseServerId,omitempty" json:"reuseServerId,omitempty"`
	// ConfirmWipe says the engineer knows the move wipes the drives of ReuseServer although this tool did not make it:
	// a server whose name does not start with v2v- or that is not in the plan's resource group is refused without it.
	ConfirmWipe bool `yaml:"confirmWipe,omitempty" json:"confirmWipe,omitempty"`
}

// BareMetalDisk puts one source disk on one drive of the server.
type BareMetalDisk struct {
	// Disk is the source disk's name (Disk.Name), which the drive mapping goes by. A plan saved before this field existed
	// names the disk by DiskKey only; Parse fills Disk from it, and Maps still reads such an entry by key.
	Disk string `yaml:"disk,omitempty" json:"disk,omitempty"`
	// DiskKey is the source disk's device key (Disk.Key). A vSphere plan still carries it; other kinds have no device key.
	DiskKey int32 `yaml:"diskKey,omitempty" json:"diskKey,omitempty"`
	// Drive is 0 for the boot drive and 1 or more for a secondary drive, in the order the profile lists them.
	Drive int `yaml:"drive" json:"drive"`
	// DriveGB is the drive's size in GB as the profile lists it. 0 means not known yet, and the size is not checked.
	DriveGB int `yaml:"driveGB,omitempty" json:"driveGB,omitempty"`
}

// Maps says whether this entry is the drive of disk d: by name when the entry has one, and by device key for an entry
// saved with a key only.
func (m BareMetalDisk) Maps(d Disk) bool {
	if m.Disk != "" {
		return m.Disk == d.Name
	}
	return m.DiskKey == d.Key
}

// Label is what to call the entry's disk in a message: the name, or the key of an entry that has none.
func (m BareMetalDisk) Label() string {
	if m.Disk != "" {
		return m.Disk
	}
	return fmt.Sprintf("with key %d", m.DiskKey)
}

// migrateDiskNames gives an entry saved with a device key only the name of the plan disk that has the key. An entry whose
// key matches no disk, or more than one, is left as it is; the plan check refuses it.
func (p *Plan) migrateDiskNames() {
	if p.Target.BareMetal == nil {
		return
	}
	for i, m := range p.Target.BareMetal.Disks {
		if m.Disk != "" {
			continue
		}
		var found []string
		for _, d := range p.Disks {
			if d.Key == m.DiskKey {
				found = append(found, d.Name)
			}
		}
		if len(found) == 1 {
			p.Target.BareMetal.Disks[i].Disk = found[0]
		}
	}
}

// bareMetalSources is every source kind a bare metal target may take. It is the one place that limits a bare metal
// move to a kind of source: adding a kind here lifts the limit for it and nothing else.
var bareMetalSources = map[string]bool{SourceVSphere: true, SourceOVA: true, SourceHyperV: true, SourceOCPV: true}

// BareMetalSourceList names the source kinds a bare metal target takes, in order, for a refusal.
func BareMetalSourceList() string {
	var kinds []string
	for k := range bareMetalSources {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ", ")
}

// BareMetalSource says whether a move from this kind of source may go onto a bare metal server.
func BareMetalSource(kind string) bool { return bareMetalSources[kind] }

// IsBareMetal says whether the target is a bare metal server.
func (t Target) IsBareMetal() bool { return t.Kind == TargetBareMetal }

// ReusedServer is the name or id of the existing bare metal server the move reinitializes, or empty when the move orders
// a new one (spec 16).
func (t Target) ReusedServer() string {
	if t.BareMetal == nil || !t.IsBareMetal() {
		return ""
	}
	return t.BareMetal.ReuseServer
}

// ReusesServer says whether the move reinitializes an existing bare metal server instead of ordering one.
func (t Target) ReusesServer() bool { return t.ReusedServer() != "" }

// IsVSI says whether the target is a virtual server, which is what a plan with no kind asks for.
func (t Target) IsVSI() bool { return t.Kind == "" || t.Kind == TargetVSI }

// NICDriverMode is the plan's network card driver setting, same-kernel when it names none.
func (b BareMetalTarget) NICDriverMode() string {
	if b.NICDriver == "" {
		return NICSameKernel
	}
	return b.NICDriver
}

// BiosToUEFIMode is the plan's BIOS setting, refuse when it names none.
func (b BareMetalTarget) BiosToUEFIMode() string {
	if b.BiosToUEFI == "" {
		return BiosRefuse
	}
	return b.BiosToUEFI
}

// KeepFailed is how many hours a failed server is kept: the plan's value, or 2.
func (b BareMetalTarget) KeepFailed() int {
	if b.KeepFailedHours == nil {
		return defaultKeepFailedHours
	}
	return *b.KeepFailedHours
}

// bareMetalGuest is the guest's system and version as the plan holds them.
func (g Guest) bareMetalGuest() guestos.OS {
	return guestos.OS{System: g.OSSystem, Version: g.OSVersion}
}

// BareMetalOrderImage is the system and major version of the IBM image a bare metal server for this guest is ordered
// with (spec 3.3, D121): the guest's own image for a RHEL or SLES guest with licence ibm, so IBM bills that licence,
// and Ubuntu 24.04 for every other guest, since the guest is written over the image.
func BareMetalOrderImage(g Guest) guestos.OS {
	own := g.bareMetalGuest()
	if (own.System == "rhel" || own.System == "sles") && g.LicenceMode() == LicenceIBM {
		return own
	}
	return guestos.OS{System: "ubuntu", Version: "24.04"}
}

// checkTarget applies the checks of spec 3.4 that need no call to the cloud, and the target kind's own.
func (p Plan) checkTarget() []error {
	switch {
	case p.Target.IsBareMetal():
		return p.checkBareMetal()
	case p.Target.IsVSI():
		if p.Target.BareMetal != nil {
			return []error{help.Errorf("bm-block-on-vsi-target")}
		}
		return nil
	}
	return []error{help.Errorf("plan-target-kind-unknown", p.Target.Kind)}
}

func (p Plan) checkBareMetal() []error {
	var errs []error
	if !BareMetalSource(p.SourceKind()) {
		errs = append(errs, help.Errorf("bm-source-not-vsphere", p.SourceKind(), BareMetalSourceList()))
	}
	bm := p.Target.BareMetal
	if bm == nil {
		bm = &BareMetalTarget{}
	}
	errs = append(errs, p.checkBareMetalGuest(*bm)...)
	if len(p.Guest.DiskKeys) > 0 {
		errs = append(errs, help.Errorf("bm-encrypted-not-proved"))
	}
	if p.Target.SecureBoot {
		errs = append(errs, help.Errorf("bm-secure-boot-not-proved"))
	}
	errs = append(errs, bm.checkSettings()...)
	errs = append(errs, p.checkBareMetalDrives(*bm)...)
	errs = append(errs, p.checkBareMetalLicence()...)
	return errs
}

// checkBareMetalGuest refuses a guest that no bare metal run has booted, and one whose network card driver the plan
// does not allow the tool to get (spec section 5).
func (p Plan) checkBareMetalGuest(bm BareMetalTarget) []error {
	g := p.Guest.bareMetalGuest()
	if p.Guest.IsWindows() || g.System == "windows-server" {
		return []error{help.Errorf("bm-windows-not-supported")}
	}
	rule, ok := guestos.BareMetalRule(g)
	if !ok {
		return []error{help.Errorf("bm-guest-not-proved", g, guestos.BareMetalProved())}
	}
	mode := bm.NICDriverMode()
	switch {
	case rule == guestos.SameKernel && mode == NICRefuse, rule == guestos.Refused:
		return []error{help.Errorf("bm-nic-driver-missing", g, mode)}
	case rule == guestos.NewerKernel && mode != NICNewerKernel:
		return []error{help.Errorf("bm-nic-driver-needs-newer-kernel", g, mode)}
	}
	return nil
}

func (b BareMetalTarget) checkSettings() []error {
	var errs []error
	unknown := func(name, value string, allowed ...string) {
		errs = append(errs, help.Errorf("bm-setting-value-unknown", name, value, strings.Join(allowed, ", ")))
	}
	switch b.NICDriverMode() {
	case NICSameKernel, NICNewerKernel, NICRefuse:
	default:
		unknown("nicDriver", b.NICDriver, NICSameKernel, NICNewerKernel, NICRefuse)
	}
	switch b.BiosToUEFIMode() {
	case BiosRefuse:
	case BiosConvert:
		errs = append(errs, help.Errorf("bm-bios-to-uefi-not-built"))
	default:
		unknown("biosToUefi", b.BiosToUEFI, BiosRefuse, BiosConvert)
	}
	if h := b.KeepFailed(); h < 0 || h > MaxKeepFailedHours {
		errs = append(errs, help.Errorf("bm-keep-failed-hours-out-of-range", h))
	}
	return errs
}

// checkBareMetalDrives gives each source disk its own drive, and checks the disk fits it from the drive sizes the plan
// holds.
func (p Plan) checkBareMetalDrives(bm BareMetalTarget) []error {
	var errs []error
	used := map[int]string{}
	names := map[string]bool{}
	for _, d := range p.Disks {
		if names[d.Name] {
			errs = append(errs, help.Errorf("bm-disk-name-duplicate", d.Name))
			continue
		}
		names[d.Name] = true
		var drive *BareMetalDisk
		for i := range bm.Disks {
			if bm.Disks[i].Maps(d) {
				drive = &bm.Disks[i]
				break
			}
		}
		if drive == nil {
			errs = append(errs, help.Errorf("bm-too-few-drives", d.Name, "no drive is chosen for it"))
			continue
		}
		boot := d.Role == RoleBoot
		switch {
		case boot && drive.Drive != 0:
			errs = append(errs, help.Errorf("bm-too-few-drives", d.Name, "the boot disk must go to drive 0"))
			continue
		case !boot && drive.Drive == 0:
			errs = append(errs, help.Errorf("bm-too-few-drives", d.Name, "a data disk cannot go to the boot drive"))
			continue
		case used[drive.Drive] != "":
			errs = append(errs, help.Errorf("bm-too-few-drives", d.Name, fmt.Sprintf("drive %d already holds disk %s", drive.Drive, used[drive.Drive])))
			continue
		}
		used[drive.Drive] = d.Name
		size := d.SizeBytes
		if size == 0 {
			size = int64(d.CapacityGB) << 30
		}
		if drive.DriveGB > 0 && size > int64(drive.DriveGB)*driveGBBytes {
			code := "bm-data-disk-too-large"
			if boot {
				code = "bm-boot-disk-too-large"
			}
			errs = append(errs, help.Errorf(code, d.Name, size>>30, int64(drive.DriveGB)*driveGBBytes>>30, drive.DriveGB))
		}
	}
	return errs
}

// licenceImage reads the plan's stock image as an IBM image name. It says false when the plan names no image yet or
// names one the tool cannot read, which the checks that call the cloud judge instead.
func (p Plan) licenceImage() (os guestos.OS, byol, ok bool) {
	os, ok = guestos.FromImage(p.Target.StockImage)
	return os, strings.Contains(strings.ToLower(p.Target.StockImage), "byol"), ok
}

// checkBareMetalLicence applies the licence rule of spec 3.3 to the stock image the plan names.
func (p Plan) checkBareMetalLicence() []error {
	mode := p.Guest.LicenceMode()
	if mode != LicenceIBM && mode != LicenceKeep {
		return []error{help.Errorf("licence-value-invalid", mode)}
	}
	img, byol, ok := p.licenceImage()
	if !ok {
		return nil
	}
	want := BareMetalOrderImage(p.Guest)
	switch {
	case mode == LicenceIBM && want.System != "ubuntu":
		switch {
		case byol:
			return []error{help.Errorf("licence-ibm-needs-stock-image-not-byol", want, byolPage)}
		case !guestos.Same(img, want):
			return []error{help.Errorf("licence-ibm-needs-stock-image", want, p.Target.StockImage, byolPage)}
		}
	case mode == LicenceKeep && (img.System == "rhel" || img.System == "sles") && !byol:
		if !p.Guest.AcceptDoubleCharge {
			return []error{help.Errorf("licence-keep-double-charge-refused", "IBM's "+img.String()+" stock image", byolPage)}
		}
	}
	return nil
}

// bareMetalWarnings is what a person should know about a bare metal plan that is not refused.
func (p Plan) bareMetalWarnings() []help.Message {
	if !p.Target.IsBareMetal() {
		return nil
	}
	warns := []help.Message{help.New("note-bm-storage-unmanaged"), help.New("note-bm-no-tags")}
	if img, byol, ok := p.licenceImage(); ok && p.Guest.LicenceMode() == LicenceKeep && p.Guest.AcceptDoubleCharge &&
		(img.System == "rhel" || img.System == "sles") && !byol {
		warns = append(warns, help.New("licence-keep-double-charge-accepted", "IBM's "+img.String()+" stock image"))
	}
	return warns
}
