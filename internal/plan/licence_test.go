// Copied from veeam-vpc-restore@14e0e58 internal/plan/licence_test.go; changed: only the licence-image and mode tests, plus LicencedOS.

package plan

import (
	"strings"
	"testing"
)

const (
	winStock  = "Windows Server windows-2022-amd64"
	winBYOL   = "Windows Server windows-2022-amd64-byol"
	rhelStock = "Red Hat Enterprise Linux red-9-amd64"
	rhelBYOL  = "Red Hat Enterprise Linux red-9-amd64-byol"
	slesStock = "SUSE Linux Enterprise Server sles-15-amd64"
	slesBYOL  = "SUSE Linux Enterprise Server sles-15-amd64-byol"
	ubuntu    = "Ubuntu Linux ubuntu-24-04-amd64"
	rocky     = "Rocky Linux rocky-linux-9-amd64"
)

func TestLicenceModeDefaultsToIBM(t *testing.T) {
	if got := (Guest{}).LicenceMode(); got != LicenceIBM {
		t.Fatalf("default = %q", got)
	}
	if got := (Guest{Licence: "keep"}).LicenceMode(); got != LicenceKeep {
		t.Fatalf("keep = %q", got)
	}
}

func TestCheckLicenceImage(t *testing.T) {
	cases := []struct {
		name      string
		licence   string
		accept    bool
		guest     string
		image     string
		wantErr   string
		wantWarns string
	}{
		{"windows ibm on stock", "ibm", false, GuestWindows, winStock, "", ""},
		{"windows ibm on byol is refused", "ibm", false, GuestWindows, winBYOL, "BYOL", ""},
		{"windows keep on byol", "keep", false, GuestWindows, winBYOL, "", ""},
		{"windows keep on stock is refused", "keep", false, GuestWindows, winStock, "acceptDoubleCharge", ""},
		{"windows keep on stock with acceptDoubleCharge", "keep", true, GuestWindows, winStock, "", "twice"},
		{"windows on a non-Windows image is left to the image warning", "ibm", false, GuestWindows, ubuntu, "", ""},
		{"rhel ibm on rhel stock", "ibm", false, GuestRHEL, rhelStock, "", ""},
		{"rhel ibm on ubuntu is refused", "ibm", false, GuestRHEL, ubuntu, "Red Hat", ""},
		{"rhel ibm on rhel byol is refused", "ibm", false, GuestRHEL, rhelBYOL, "BYOL", ""},
		{"rhel keep on byol", "keep", false, GuestRHEL, rhelBYOL, "", ""},
		{"rhel keep on rocky", "keep", false, GuestRHEL, rocky, "", ""},
		{"rhel keep on ubuntu", "keep", false, GuestRHEL, ubuntu, "", ""},
		{"rhel keep on rhel stock is refused", "keep", false, GuestRHEL, rhelStock, "acceptDoubleCharge", ""},
		{"rhel keep on rhel stock accepted", "keep", true, GuestRHEL, rhelStock, "", "twice"},
		{"rhel keep on sles stock is refused", "keep", false, GuestRHEL, slesStock, "acceptDoubleCharge", ""},
		{"sles ibm on sles stock", "ibm", false, GuestSLES, slesStock, "", ""},
		{"sles ibm on rocky is refused", "ibm", false, GuestSLES, rocky, "SUSE", ""},
		{"sles keep on byol", "keep", false, GuestSLES, slesBYOL, "", ""},
		{"sles keep on sles stock is refused", "keep", false, GuestSLES, slesStock, "acceptDoubleCharge", ""},
		{"ubuntu guest has no choice", "ibm", false, GuestOther, rhelStock, "", ""},
		{"unknown licence value", "free", false, GuestRHEL, rhelStock, "licence", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			warn, err := CheckLicenceImage(c.licence, c.accept, c.guest, c.image)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("want pass, got %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("want error containing %q, got %v", c.wantErr, err)
			}
			if c.wantWarns == "" && warn != nil {
				t.Fatalf("unexpected warning %q", warn.Message)
			}
			if c.wantWarns != "" && (warn == nil || !strings.Contains(warn.Message, c.wantWarns)) {
				t.Fatalf("warning = %v, want %q", warn, c.wantWarns)
			}
		})
	}
}

func TestLicencedOSReadsTheFamilyFromTheGuestName(t *testing.T) {
	cases := []struct {
		g    Guest
		want string
	}{
		{Guest{Family: "windows", OS: "Microsoft Windows Server 2022 (64-bit)"}, GuestWindows},
		{Guest{Family: "linux", OS: "Red Hat Enterprise Linux 9 (64-bit)"}, GuestRHEL},
		{Guest{Family: "linux", OS: "SUSE Linux Enterprise 15 (64-bit)"}, GuestSLES},
		{Guest{Family: "linux", OS: "Ubuntu Linux (64-bit)"}, GuestOther},
		{Guest{Family: "linux"}, GuestOther},
	}
	for _, c := range cases {
		if got := LicencedOS(c.g); got != c.want {
			t.Errorf("%+v: got %q want %q", c.g, got, c.want)
		}
	}
	if !(Guest{Family: "Windows"}).IsWindows() || (Guest{Family: "linux"}).IsWindows() {
		t.Fatal("IsWindows")
	}
}
