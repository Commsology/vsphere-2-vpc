package plan

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
)

// DefaultScratchGB is the scratch space a worker has for an OVA when worker.scratchGB is not set: the volume the worker
// downloads the OVA onto before it writes the disks. An OVA larger than this is refused when the plan is made.
const DefaultScratchGB = 200

// MaxAutoScratchGB is the most scratch space a proposal sizes for itself from an OVA. A larger need is refused unless the
// request gives the size, because a descriptor and a file can claim sizes that would make a very costly volume.
// MaxScratchGB is the most VPC allows for a volume, which caps a size that is given.
const (
	MaxAutoScratchGB = 2000
	MaxScratchGB     = 16000
)

// OVA names the OVA file an OVA plan moves. A vSphere or Veeam plan has none.
type OVA struct {
	// URL is the https address the worker downloads the OVA from. Its query string is a secret (a pre-signed object
	// storage URL holds its signature there), so it is kept in this file and nowhere else.
	URL string `yaml:"url" json:"url"`
	// SHA256 is the SHA-256 of the OVA file, 64 hexadecimal characters. When set, the worker checks the download
	// against it.
	SHA256 string `yaml:"sha256,omitempty" json:"sha256,omitempty"`
	// TotalFileBytes is the size of the OVA file when the plan was made.
	TotalFileBytes int64 `yaml:"totalFileBytes,omitempty" json:"totalFileBytes,omitempty"`
	// LargestDiskBytes is the size of the largest disk file in the OVA when the plan was made. The worker holds that file
	// beside the OVA while it writes the disk, so the scratch space must hold both.
	LargestDiskBytes int64 `yaml:"largestDiskBytes,omitempty" json:"largestDiskBytes,omitempty"`
}

// Redacted is a copy of the plan that is safe to show: an OVA's URL has lost its query string, which is a secret. The
// plan file and what the engine reads keep the full URL; every place a plan leaves for display uses this copy.
func (p Plan) Redacted() Plan {
	if p.OVA != nil {
		o := *p.OVA
		o.URL = ova.SafeURL(o.URL)
		p.OVA = &o
	}
	return p
}

// WithOVAURL is the plan with the full URL of its OVA put back, when the plan holds that URL without its query: the form
// a person sees, and sends back. A plan with no OVA, or whose URL names another file, is returned as it is.
func (p Plan) WithOVAURL(full string) Plan {
	if p.OVA != nil && p.OVA.URL != full && p.OVA.URL == ova.SafeURL(full) {
		o := *p.OVA
		o.URL = full
		p.OVA = &o
	}
	return p
}

// WithSavedOVA returns a copy of p whose OVA section is the saved one, when p names the saved file by its address
// without the query. The checksum and sizes come back with the link, so an edited plan cannot keep the signed link
// while dropping or changing the integrity data made with it. A plan naming any other file is returned unchanged.
func (p Plan) WithSavedOVA(saved OVA) Plan {
	if p.OVA != nil && p.OVA.URL == ova.SafeURL(saved.URL) {
		o := saved
		p.OVA = &o
	}
	return p
}

// ScratchLimitBytes is the most the worker can hold of an OVA on its scratch volume.
func (w Worker) ScratchLimitBytes() int64 {
	gb := w.ScratchGB
	if gb == 0 {
		gb = DefaultScratchGB
	}
	return int64(gb) * bytesPerGiB
}

var sha256RE = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// CheckOVAURL refuses a URL that is not an https address or that carries a user name, password or fragment, and a SHA-256 that is not 64 hexadecimal characters. Neither
// refusal shows the URL's query.
func CheckOVAURL(rawURL, sha string) []error {
	var errs []error
	if rawURL == "" {
		return []error{help.Errorf("plan-no-ova")}
	}
	if u, err := url.Parse(rawURL); err != nil || u.Scheme != "https" || u.Host == "" {
		errs = append(errs, help.Errorf("plan-ova-url-not-https", ova.SafeURL(rawURL)))
	} else if ova.CarriesCredentials(rawURL) {
		errs = append(errs, help.Errorf("ova-url-refused", ova.SafeURL(rawURL)))
	}
	if sha != "" && !sha256RE.MatchString(sha) {
		errs = append(errs, help.Errorf("plan-ova-sha256-invalid", sha))
	}
	return errs
}

// checkOVA is the part of Check that only an OVA plan is held to.
func (p Plan) checkOVA() []error {
	var errs []error
	if p.Mode != ModeCold {
		errs = append(errs, help.Errorf("plan-ova-cold-only"))
	}
	if p.VM.MoRef != "" {
		errs = append(errs, help.Errorf("plan-ova-names-vm"))
	}
	if p.Backup != nil {
		errs = append(errs, help.Errorf("plan-ova-names-backup"))
	}
	if p.OVA == nil {
		errs = append(errs, help.Errorf("plan-no-ova"))
	} else {
		errs = append(errs, CheckOVAURL(p.OVA.URL, p.OVA.SHA256)...)
		if limit := p.Worker.ScratchLimitBytes(); ova.ScratchNeededBytes(p.OVA.TotalFileBytes, p.OVA.LargestDiskBytes) > limit {
			errs = append(errs, ova.OverScratch(ova.SafeURL(p.OVA.URL), p.OVA.TotalFileBytes, p.OVA.LargestDiskBytes, limit))
		}
	}
	if p.Worker.ScratchGB > MaxScratchGB {
		errs = append(errs, help.Errorf("plan-ova-scratch-over-max", p.Worker.ScratchGB, MaxScratchGB))
	}
	if p.Target.IP == "" {
		errs = append(errs, help.Errorf("plan-ova-needs-ip"))
	}
	return append(errs, p.checkFileSourceGuest()...)
}

// checkFileSourceGuest is the part of the check that an OVA plan and a Hyper-V plan share: both read a machine's disks as
// files, so the guest, the profile, the boot volume and the volumes are checked the same way.
func (p Plan) checkFileSourceGuest() []error {
	var errs []error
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
		switch d.Role {
		case RoleData:
			data++
		case RoleBoot:
			boots++
		}
		// a bare metal server has drives, not volumes: its drive sizes are checked by the bare metal check
		if !p.Target.IsBareMetal() {
			errs = append(errs, volumeLimits(d)...)
		}
	}
	if data > maxDataDisks && !p.Target.IsBareMetal() {
		errs = append(errs, help.Errorf("plan-data-disks-over-12", data))
	}
	if boots != 1 {
		errs = append(errs, help.Errorf("boot-disk-count", boots, diskList(p.Disks)))
	}
	switch p.Guest.Firmware {
	case "", "bios":
	case "efi":
		if !p.Target.IsBareMetal() && !isGen3(p.Target.Profile) {
			errs = append(errs, help.Errorf("plan-efi-needs-gen3", p.Target.Profile))
		}
	default:
		errs = append(errs, help.Errorf("plan-firmware-unknown", p.Guest.Firmware))
	}
	return errs
}

// ovaWarnings is what a person should know about an OVA plan that is not refused.
func (p Plan) ovaWarnings() []help.Message {
	var warns []help.Message
	if p.Target.IP != "" {
		warns = append(warns, help.New("plan-ova-address-unchecked", p.Target.IP))
	}
	return append(warns, help.New("plan-mac-changes", "not recorded in an OVA plan"))
}
