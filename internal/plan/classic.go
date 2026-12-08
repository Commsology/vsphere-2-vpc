package plan

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Classic names the Classic server a classic-vsi or classic-bm plan moves, and shows what the Classic API reported about it
// when the plan was written. A plan never holds the Classic key or the server's root password: the key is in v2vd's
// settings, and the password is never read into a plan.
type Classic struct {
	// ID is the server's Classic id, the number the Classic API names it by. It is what the move uses, not the host name.
	ID int `yaml:"id" json:"id"`
	// Hostname is the server's full name, as Classic reports it.
	Hostname   string `yaml:"hostname,omitempty" json:"hostname,omitempty"`
	Datacenter string `yaml:"datacenter,omitempty" json:"datacenter,omitempty"`
	Cores      int    `yaml:"cores,omitempty" json:"cores,omitempty"`
	MemoryMB   int    `yaml:"memoryMB,omitempty" json:"memoryMB,omitempty"`
	// OS is Classic's description of the operating system.
	OS string `yaml:"os,omitempty" json:"os,omitempty"`
	// PrivateIP and PublicIP are the server's primary addresses on the Classic networks; PrivateVLAN and PublicVLAN are
	// the numbers of their VLANs.
	PrivateIP   string `yaml:"privateIP,omitempty" json:"privateIP,omitempty"`
	PublicIP    string `yaml:"publicIP,omitempty" json:"publicIP,omitempty"`
	PrivateVLAN int    `yaml:"privateVLAN,omitempty" json:"privateVLAN,omitempty"`
	PublicVLAN  int    `yaml:"publicVLAN,omitempty" json:"publicVLAN,omitempty"`
	// PortRedundancy is true when the server has more than one network port on its private side, a bond.
	PortRedundancy bool `yaml:"portRedundancy,omitempty" json:"portRedundancy,omitempty"`
	// NetworkStorage is the Classic Block and File Storage the server may reach. It is not moved.
	NetworkStorage []ClassicStorage `yaml:"networkStorage,omitempty" json:"networkStorage,omitempty"`
	// PowerState is "on", "off" or "other" when the plan was written.
	PowerState string `yaml:"powerState,omitempty" json:"powerState,omitempty"`
	// AcceptNetworkStorageLeft says the engineer knows the Classic Block and File Storage in NetworkStorage stays in
	// Classic and is not moved. A plan with attached storage is refused without it.
	AcceptNetworkStorageLeft bool `yaml:"acceptNetworkStorageLeft,omitempty" json:"acceptNetworkStorageLeft,omitempty"`
	// ReadWay says how the move reads the server's disks: "rescue" (or empty) from IBM's rescue system, or "image" by capturing
	// an image template of every disk and exporting it to Object Storage (spec 5.5, way I). The plan chooses it, never the
	// tool while it runs. Only a virtual server can be read by image.
	ReadWay string `yaml:"readWay,omitempty" json:"readWay,omitempty"`
	// KeepAddress is a request to keep the server's Classic address on the new server. Classic addresses cannot move to
	// VPC, so a plan that sets it is refused; the field exists so that the refusal can say why.
	KeepAddress bool `yaml:"keepAddress,omitempty" json:"keepAddress,omitempty"`
}

// The ways a Classic plan reads the server's disks (Classic.ReadWay).
const (
	ReadWayRescue = "rescue"
	ReadWayImage  = "image"
)

// ReadsByImage says whether the plan reads the disks by image capture and export (way I) and not from the rescue system.
func (c Classic) ReadsByImage() bool { return c.ReadWay == ReadWayImage }

// ClassicStorage is one attached Classic Block or File Storage volume.
type ClassicStorage struct {
	// Kind is "block" or "file".
	Kind       string `yaml:"kind" json:"kind"`
	ID         int    `yaml:"id" json:"id"`
	Name       string `yaml:"name,omitempty" json:"name,omitempty"`
	CapacityGB int    `yaml:"capacityGB,omitempty" json:"capacityGB,omitempty"`
}

// checkClassic is the part of Check that only a Classic plan is held to.
func (p Plan) checkClassic(subnetCIDR string) []error {
	var errs []error
	switch {
	case p.IsAgent():
		if p.Warm != nil {
			errs = append(errs, p.Warm.check()...)
		}
	case p.Mode != ModeCold:
		errs = append(errs, help.Errorf("plan-classic-cold-only"))
	}
	if p.VM.MoRef != "" {
		errs = append(errs, help.Errorf("plan-classic-names-vm"))
	}
	if p.Backup != nil || p.OVA != nil || p.HyperV != nil || p.OCPV != nil {
		errs = append(errs, help.Errorf("plan-classic-names-other-source"))
	}
	if p.Classic == nil || p.Classic.ID <= 0 {
		errs = append(errs, help.Errorf("plan-no-classic"))
	}
	errs = append(errs, p.checkFileSourceGuest()...)
	if p.Classic == nil {
		return errs
	}
	switch {
	case p.IsAgent():
		// an agent move reads the running server, not its rescue system
	case p.Classic.ReadWay != "" && p.Classic.ReadWay != ReadWayRescue && p.Classic.ReadWay != ReadWayImage:
		errs = append(errs, help.Errorf("classic-read-way-unknown", p.Classic.ReadWay))
	case p.Classic.ReadsByImage():
		errs = append(errs, p.checkClassicImage()...)
	default:
		errs = append(errs, p.checkClassicRescue()...)
	}
	if len(p.Classic.NetworkStorage) > 0 && !p.Classic.AcceptNetworkStorageLeft {
		errs = append(errs, help.Errorf("classic-network-storage", p.Classic.storageText()))
	}
	errs = append(errs, p.checkClassicAddress(subnetCIDR)...)
	if p.Target.IsBareMetal() && p.Guest.Firmware != "efi" && (p.Target.BareMetal == nil || p.Target.BareMetal.BiosToUEFIMode() == BiosRefuse) {
		// a Classic server boots by BIOS (spike S-503), and no bare metal server starts a BIOS guest unless the tool converts it
		errs = append(errs, help.Errorf("bm-no-efi-partition"))
	}
	return errs
}

// checkClassicRescue refuses a server whose disks cannot be read from Classic's rescue system, which is the only way a
// plan reads them (spec 5.4). Only Linux is proved: rescue is refused for a Windows virtual server (finding S-503) and
// not run for a Windows bare metal server.
func (p Plan) checkClassicRescue() []error {
	if !p.Guest.IsWindows() && p.Guest.OSSystem != "windows-server" {
		return nil
	}
	offer := "a Windows bare metal server has no other way to be read, so it cannot move with this tool yet"
	if p.SourceKind() == SourceClassicVSI {
		offer = "set classic.readWay: image in the plan, which reads a Windows virtual server by capturing an image of its disks and exporting it to Object Storage (way I)"
	}
	return []error{help.Errorf("classic-rescue-not-proved", p.Classic.Hostname, offer)}
}

// checkClassicImage holds a plan that reads by image capture to what way I needs: a virtual server, and a scratch volume on
// the worker that holds the largest disk, because the worker downloads one exported disk at a time before it converts it.
// The exported file stores no more than the disk's size, so the disk's size is the safe figure.
func (p Plan) checkClassicImage() []error {
	if p.SourceKind() != SourceClassicVSI {
		return []error{help.Errorf("classic-image-vsi-only", p.Classic.Hostname)}
	}
	var largest int64
	for _, d := range p.Disks {
		size := d.SizeBytes
		if size == 0 {
			size = int64(d.CapacityGB) << 30
		}
		largest = max(largest, size)
	}
	if limit := p.Worker.ScratchLimitBytes(); largest > limit {
		return []error{help.Errorf("classic-image-over-scratch", largest>>30, limit>>30)}
	}
	return nil
}

// classicBlocks are the address blocks IBM Cloud keeps for Classic: a VPC connected to Classic must not use them (spec
// 3.1 item 16). The longer of the two lists IBM gives is kept.
var classicBlocks = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/14"), netip.MustParsePrefix("10.200.0.0/14"),
	netip.MustParsePrefix("10.198.0.0/15"), netip.MustParsePrefix("10.254.0.0/16"),
}

// checkClassicAddress refuses a plan that asks to keep a Classic address, and a new server whose address is in
// Classic's blocks. The new server's address is the plan's target.ip, or the subnet's range when the plan names none.
func (p Plan) checkClassicAddress(subnetCIDR string) []error {
	c := p.Classic
	ip := p.Target.IP
	if c.KeepAddress || (ip != "" && (ip == c.PrivateIP || ip == c.PublicIP)) {
		return []error{help.Errorf("classic-address-cannot-move", c.PrivateIP, c.PublicIP)}
	}
	var where netip.Prefix
	if addr, err := netip.ParseAddr(ip); err == nil {
		where = netip.PrefixFrom(addr, addr.BitLen())
	} else if pfx, err := netip.ParsePrefix(subnetCIDR); err == nil {
		where = pfx
	} else {
		return nil
	}
	for _, b := range classicBlocks {
		if b.Overlaps(where) {
			return []error{help.Errorf("classic-address-in-classic-blocks", where)}
		}
	}
	return nil
}

// storageText lists the attached volumes for a message.
func (c Classic) storageText() string {
	var out []string
	for _, s := range c.NetworkStorage {
		out = append(out, fmt.Sprintf("%s volume %d %s, %d GB", s.Kind, s.ID, s.Name, s.CapacityGB))
	}
	return strings.Join(out, "; ")
}

// The two copy rates of spec 5.7, in MB per second: the wall time of the first proving run (B-20) and the best rate seen
// (S-354). Both were measured on paths inside VPC, not from a Classic rescue system.
const (
	classicSlowRate = 64
	classicFastRate = 224
)

// The two rates of way I, in MB per second, from the one run of it (finding S-515): Classic's export of an image to Object
// Storage (about 56 MiB/s) and the worker's download from Object Storage (about 50 MB/s, limited by the worker's volume).
const (
	classicImageExportRate = 56
	classicImageReadRate   = 50
)

// classicWarnings are the notes every Classic plan carries: the Classic server keeps billing, and it is off for the whole
// copy, for a time worked out from the disk sizes.
func (p Plan) classicWarnings() []help.Message {
	if p.Classic == nil {
		return nil
	}
	return append(append(p.classicCostWarnings(), windowsClassicNotes(p)...), p.agentLimitWarnings()...)
}

// windowsClassicNotes tell of what a Windows guest from Classic finds on VPC (D274, tested in the spike S-515): the
// Administrator password of the new server is a new one, which only the RSA key given at creation can read, and the clock may
// start hours ahead; and the confirm step reaches the new server on remote desktop or WinRM, so its security groups must allow it.
func windowsClassicNotes(p Plan) []help.Message {
	if !p.Guest.IsWindows() && p.Guest.OSSystem != "windows-server" {
		return nil
	}
	key := p.Target.SSHKey
	if key == "" {
		key = "the key given for the new server"
	}
	groups := "the VPC's default security group"
	if len(p.Target.SecurityGroups) > 0 {
		groups = "the security group " + strings.Join(p.Target.SecurityGroups, " and ")
	}
	return []help.Message{
		help.New("note-classic-windows-password", p.Classic.Hostname, key),
		help.New("note-classic-windows-clock", p.Classic.Hostname),
		help.New("note-classic-windows-reach", p.Classic.Hostname, groups),
	}
}

func (p Plan) classicCostWarnings() []help.Message {
	var bytes int64
	for _, d := range p.Disks {
		size := d.SizeBytes
		if size == 0 {
			size = int64(d.CapacityGB) << 30
		}
		bytes += size
	}
	if p.IsAgent() {
		return []help.Message{
			help.New("note-classic-double-licence", p.Classic.Hostname),
			help.New("note-classic-agent-stop", p.Classic.Hostname, sizeText(bytes)),
		}
	}
	if p.Classic.ReadsByImage() {
		return []help.Message{
			help.New("note-classic-double-licence", p.Classic.Hostname),
			help.New("note-classic-image-write-loss", p.Classic.Hostname),
			help.New("note-classic-image-stop", p.Classic.Hostname, sizeText(bytes), copyTime(bytes, classicImageExportRate), copyTime(bytes, classicImageReadRate)),
			help.New("note-classic-image-cost", p.Classic.Hostname),
		}
	}
	return []help.Message{
		help.New("note-classic-double-licence", p.Classic.Hostname),
		help.New("note-classic-cold-stop", p.Classic.Hostname, sizeText(bytes), copyTime(bytes, classicSlowRate), copyTime(bytes, classicFastRate)),
	}
}

// sizeText is a disk total in decimal units, the units of the rates.
func sizeText(bytes int64) string {
	if bytes >= 1_000_000_000_000 {
		return fmt.Sprintf("%.1f TB", float64(bytes)/1e12)
	}
	return fmt.Sprintf("%.0f GB", float64(bytes)/1e9)
}

// copyTime is the time to copy bytes at rate MB per second: minutes below two hours, hours above.
func copyTime(bytes int64, rate int) string {
	minutes := float64(bytes) / (float64(rate) * 1e6) / 60
	if minutes < 120 {
		if n := int(minutes + 0.5); n != 1 {
			return fmt.Sprintf("%d minutes", n)
		}
		return "1 minute"
	}
	return fmt.Sprintf("%.1f hours", minutes/60)
}

// IsClassic says whether a plan reads its machine from Classic.
func (p Plan) IsClassic() bool {
	k := p.SourceKind()
	return k == SourceClassicVSI || k == SourceClassicBM
}

// The labels the plan gives a Classic server's cards. The plan records which cards are private and which are public as
// this label, with each card's MAC address, and the guest's network rewrite finds the cards by MAC address.
const (
	ClassicPrivateLabel = "private"
	ClassicPublicLabel  = "public"
)

// ClassicCardMACs returns the MAC addresses of the plan's private and public cards, in lower case and plan order.
func (p Plan) ClassicCardMACs() (private, public []string) {
	for _, n := range p.VM.NICs {
		switch n.Label {
		case ClassicPrivateLabel:
			private = append(private, strings.ToLower(n.MAC))
		case ClassicPublicLabel:
			public = append(public, strings.ToLower(n.MAC))
		}
	}
	return private, public
}
