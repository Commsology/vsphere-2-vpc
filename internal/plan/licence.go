// Copied from veeam-vpc-restore@14e0e58 internal/plan/licence.go; changed: removed LicenceNotes and GuestOSOfPlan (the plan command comes later), added LicencedOS, import path.

package plan

import (
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Licence choices for a Windows, RHEL or SLES guest (spec 5.7, issue 76).
const (
	LicenceIBM  = "ibm"
	LicenceKeep = "keep"
)

// The guest operating systems IBM VPC sells a licence for, as GuestOS values. GuestOther is every other
// guest, which has no licence choice.
const (
	GuestWindows = "windows"
	GuestRHEL    = "rhel"
	GuestSLES    = "sles"
	GuestOther   = "other"
)

const byolPage = "https://cloud.ibm.com/docs/vpc?topic=vpc-byol-vpc-about"

// LicenceMode is the guest's licence choice; an empty choice means ibm.
func (g Guest) LicenceMode() string {
	if g.Licence == "" {
		return LicenceIBM
	}
	return g.Licence
}

// imageLicence classifies what VPC reports as an image's operating system (family and name together, as
// vpc.Client.ImageOS returns it) as one of the licensed operating systems or GuestOther, and says whether
// it is a BYOL image (its operating system name ends in -byol).
func imageLicence(osName string) (os string, byol bool) {
	l := strings.ToLower(osName)
	byol = strings.Contains(l, "byol")
	switch {
	case strings.Contains(l, "windows"):
		return GuestWindows, byol
	case strings.Contains(l, "red hat") || strings.Contains(l, " red-") || strings.Contains(l, "rhel"):
		return GuestRHEL, byol
	case strings.Contains(l, "suse") || strings.Contains(l, "sles"):
		return GuestSLES, byol
	}
	return GuestOther, byol
}

var guestNames = map[string]string{GuestWindows: "Windows Server", GuestRHEL: "Red Hat Enterprise Linux", GuestSLES: "SUSE Linux Enterprise Server"}

// CheckLicenceImage applies the spec 5.7 rules to a guest operating system (a GuestOS value) and the step 4
// image's operating system as VPC reports it. It returns an error when the pair is refused and a warning when
// it is allowed but costs the operator money twice. A Windows guest on a non-Windows image is not judged here:
// StockImageWarning already warns about it.
func CheckLicenceImage(licence string, acceptDoubleCharge bool, guest, imageOS string) (warning *help.Message, err error) {
	if licence != LicenceIBM && licence != LicenceKeep {
		return nil, help.Errorf("licence-value-invalid", licence)
	}
	name, licensed := guestNames[guest]
	if !licensed {
		return nil, nil
	}
	img, byol := imageLicence(imageOS)
	switch licence {
	case LicenceIBM:
		switch {
		case img == guest && !byol:
			return nil, nil
		case img == guest && byol:
			return nil, help.Errorf("licence-ibm-needs-stock-image-not-byol", name, byolPage)
		case guest == GuestWindows && img == GuestOther:
			return nil, nil
		}
		return nil, help.Errorf("licence-ibm-needs-stock-image", name, strings.TrimSpace(imageOS), byolPage)
	default: // keep
		stockOfLicensed := !byol && img != GuestOther
		if !stockOfLicensed {
			return nil, nil
		}
		who := "IBM's " + guestNames[img] + " stock image"
		if acceptDoubleCharge {
			m := help.New("licence-keep-double-charge-accepted", who)
			return &m, nil
		}
		return nil, help.Errorf("licence-keep-double-charge-refused", who, byolPage)
	}
}

// LicencedOS is the licensed operating system a guest's name says: Windows from the family, Red Hat or SUSE from
// the OS name vCenter reports, and GuestOther for every other guest. A cold move has no presented disks to
// inspect, so the plan's OS name is what the licence rule (spec 5.7) goes by.
func LicencedOS(g Guest) string {
	if g.IsWindows() {
		return GuestWindows
	}
	os, _ := imageLicence(g.OS)
	if os == GuestWindows {
		return GuestOther
	}
	return os
}

// StockImageWarning is the warning for a Windows plan whose stock image is not a Windows image, and false when it
// is. osName is what VPC reports as the image's operating system.
func StockImageWarning(image, osName string) (help.Message, bool) {
	if strings.Contains(strings.ToLower(osName), "windows") {
		return help.Message{}, false
	}
	return help.New("stock-image-not-windows", image, osName), true
}
