package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	goodSHA   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	signedURL = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRET123"
)

func goodOVAPlan() Plan {
	return Plan{
		Version: 1,
		Kind:    SourceOVA,
		VM:      Source{Name: "web01"},
		OVA:     &OVA{URL: signedURL, SHA256: goodSHA, TotalFileBytes: 20 * gib},
		Guest:   Guest{Family: "linux", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "bios"},
		Target: Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "vpc", Subnet: "sn", IP: "10.1.0.20",
			Name: "web01", Profile: "bx2-2x8", StockImage: "ibm-ubuntu-24-04-5-minimal-amd64-2"},
		Worker: Worker{Profile: "bx2-4x16", Image: "ibm-ubuntu-24-04-5-minimal-amd64-2", BootGB: 50},
		Disks: []Disk{
			{Name: "disk1.vmdk", SizeBytes: 40 * gib, Role: RoleBoot, CapacityGB: 40, VolumeProfile: "general-purpose"},
			{Name: "disk2.vmdk", SizeBytes: 20 * gib, Role: RoleData, CapacityGB: 20, VolumeProfile: "general-purpose"},
		},
		Mode: ModeCold,
	}
}

func ovaCodes(errs []error) []string {
	var c []string
	for _, e := range errs {
		c = append(c, help.CodeOf(e))
	}
	return c
}

func TestOVAPlanChecks(t *testing.T) {
	if errs := goodOVAPlan().Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("a good OVA plan was refused: %v", errs)
	}
	for name, tc := range map[string]struct {
		edit func(*Plan)
		code string
	}{
		"no ova":       {func(p *Plan) { p.OVA = nil }, "plan-no-ova"},
		"no url":       {func(p *Plan) { p.OVA.URL = "" }, "plan-no-ova"},
		"http":         {func(p *Plan) { p.OVA.URL = "http://s3.example/a.ova?X-Amz-Signature=SECRET123" }, "plan-ova-url-not-https"},
		"short sha":    {func(p *Plan) { p.OVA.SHA256 = "abc" }, "plan-ova-sha256-invalid"},
		"no ip":        {func(p *Plan) { p.Target.IP = "" }, "plan-ova-needs-ip"},
		"warm":         {func(p *Plan) { p.Mode = ModeWarm }, "plan-ova-cold-only"},
		"names a vm":   {func(p *Plan) { p.VM.MoRef = "vm-9" }, "plan-ova-names-vm"},
		"names backup": {func(p *Plan) { p.Backup = &Backup{} }, "plan-ova-names-backup"},
		"over scratch": {func(p *Plan) { p.OVA.TotalFileBytes = 300 * gib }, "plan-ova-over-scratch"},
		"set scratch":  {func(p *Plan) { p.Worker.ScratchGB = 10 }, "plan-ova-over-scratch"},
		"efi gen2":     {func(p *Plan) { p.Guest.Firmware = "efi" }, "plan-efi-needs-gen3"},
		"no boot":      {func(p *Plan) { p.Disks[0].Role = RoleData }, "boot-disk-count"},
	} {
		p := goodOVAPlan()
		tc.edit(&p)
		errs := p.Check("10.1.0.0/24")
		found := false
		for _, e := range errs {
			found = found || help.CodeOf(e) == tc.code
			if strings.Contains(e.Error(), "SECRET123") {
				t.Errorf("%s: a refusal carries the URL's query: %v", name, e)
			}
		}
		if !found {
			t.Errorf("%s: want %s, got %v", name, tc.code, ovaCodes(errs))
		}
	}
}

func TestOVAScratchDefaultsAndRaises(t *testing.T) {
	p := goodOVAPlan()
	p.OVA.TotalFileBytes = 150 * gib
	if errs := p.Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("150 GiB is under the default scratch size of %d GiB: %v", DefaultScratchGB, errs)
	}
	p.Worker.ScratchGB = 500
	p.OVA.TotalFileBytes = 400 * gib
	if errs := p.Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("400 GiB is under worker.scratchGB 500: %v", errs)
	}
	if (Worker{}).ScratchLimitBytes() != int64(DefaultScratchGB)*gib || (Worker{ScratchGB: 7}).ScratchLimitBytes() != 7*gib {
		t.Fatal("ScratchLimitBytes")
	}
}

func TestOVAPlanWarnsTheAddressIsOnlyReserved(t *testing.T) {
	codes := warningCodes(goodOVAPlan())
	if !contains(codes, "plan-ova-address-unchecked") || contains(codes, "plan-veeam-address-unchecked") {
		t.Fatalf("warnings %v", codes)
	}
	for _, w := range goodOVAPlan().Warnings() {
		if strings.Contains(w.Message, "SECRET123") {
			t.Fatalf("a warning carries the URL's query: %s", w.Message)
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestOVASectionIsOmittedWhenEmptyAndRoundTrips(t *testing.T) {
	v := goodVeeamPlan()
	b, _ := Marshal(v)
	if strings.Contains(string(b), "ova:") || strings.Contains(string(b), "scratchGB") {
		t.Fatalf("a Veeam plan carries an ova block:\n%s", b)
	}
	b, err := Marshal(goodOVAPlan())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil || got.OVA == nil || got.OVA.URL != signedURL || got.OVA.SHA256 != goodSHA || got.SourceKind() != SourceOVA {
		t.Fatalf("%+v %v\n%s", got.OVA, err, b)
	}
}

func TestPlanSourceUnknownMentionsOVA(t *testing.T) {
	p := goodOVAPlan()
	p.Kind = "tape"
	errs := p.Check("10.1.0.0/24")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "ova") {
		t.Fatalf("%v", errs)
	}
}

func TestRedactedDropsTheQueryAndLeavesThePlanAlone(t *testing.T) {
	p := goodOVAPlan()
	r := p.Redacted()
	if r.OVA.URL != "https://s3.eu-de.example/bucket/web01.ova" || p.OVA.URL != signedURL {
		t.Fatalf("redacted %q original %q", r.OVA.URL, p.OVA.URL)
	}
	if b, _ := Marshal(r); strings.Contains(string(b), "SECRET123") {
		t.Fatalf("%s", b)
	}
	if back := r.WithOVAURL(signedURL); back.OVA.URL != signedURL {
		t.Fatalf("restored %q", back.OVA.URL)
	}
	if other := r.WithOVAURL("https://elsewhere.example/x.ova?a=b"); other.OVA.URL != r.OVA.URL {
		t.Fatalf("a different file's URL replaced it: %q", other.OVA.URL)
	}
	if v := goodVeeamPlan(); v.Redacted().OVA != nil {
		t.Fatal("a Veeam plan gained an OVA")
	}
}

func TestAnOVAURLWithCredentialsOrAFragmentIsRefused(t *testing.T) {
	for _, u := range []string{"https://alice:hunter2@s3.example/a.ova", "https://alice@s3.example/a.ova", "https://s3.example/a.ova?x=1#SECRET123", "https://s3.example/a.ova#"} {
		errs := CheckOVAURL(u, "")
		if len(errs) != 1 || help.CodeOf(errs[0]) != "ova-url-refused" {
			t.Errorf("%q: %v", u, errs)
			continue
		}
		for _, secret := range []string{"hunter2", "alice", "SECRET123"} {
			if strings.Contains(errs[0].Error(), secret) {
				t.Errorf("%q: the refusal shows %q: %v", u, secret, errs[0])
			}
		}
	}
	if errs := CheckOVAURL("https://s3.example/a.ova?sig=1", ""); len(errs) != 0 {
		t.Errorf("a query alone is allowed: %v", errs)
	}
}

func TestOVAScratchMustHoldTheFileItsLargestDiskAndTenPercent(t *testing.T) {
	p := goodOVAPlan()
	p.OVA.TotalFileBytes, p.OVA.LargestDiskBytes = 150*gib, 45*gib // 195 GiB and 10 per cent is 214.5, over 200
	errs := p.Check("10.1.0.0/24")
	if len(errs) != 1 || help.CodeOf(errs[0]) != "plan-ova-over-scratch" {
		t.Fatalf("%v", errs)
	}
	for _, want := range []string{"--worker-scratch-gb 220", "worker.scratchGB"} {
		if !strings.Contains(errs[0].Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, errs[0])
		}
	}
	p.Worker.ScratchGB = 220
	if errs := p.Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("220 GB holds it: %v", errs)
	}
}

func TestAnExplicitOVAScratchIsCappedAtTheVolumeMaximumAndTheAutomaticOneHasItsOwnBound(t *testing.T) {
	if MaxAutoScratchGB != 2000 || MaxScratchGB != 16000 {
		t.Fatalf("limits %d %d", MaxAutoScratchGB, MaxScratchGB)
	}
	p := goodOVAPlan()
	p.Worker.ScratchGB = 16000
	if errs := p.Check("10.1.0.0/24"); len(errs) != 0 {
		t.Fatalf("16000 GB is the VPC maximum and is allowed: %v", errs)
	}
	p.Worker.ScratchGB = 16001
	errs := p.Check("10.1.0.0/24")
	if len(errs) != 1 || help.CodeOf(errs[0]) != "plan-ova-scratch-over-max" {
		t.Fatalf("%v", errs)
	}
}

// An edited plan that gets its saved plan's full link back gets the saved checksum and sizes with it, so an edit
// cannot drop or change the integrity data tied to that link (security review of #253).
func TestWithSavedOVAKeepsTheSavedChecksumAndSizes(t *testing.T) {
	saved := OVA{URL: "https://s3.example/a.ova?sig=SECRET123", SHA256: strings.Repeat("a", 64), TotalFileBytes: 10, LargestDiskBytes: 5}
	edited := goodOVAPlan()
	edited.OVA = &OVA{URL: "https://s3.example/a.ova", SHA256: "", TotalFileBytes: 1}
	got := edited.WithSavedOVA(saved)
	if got.OVA == nil || *got.OVA != saved {
		t.Fatalf("got %+v, want the saved OVA section %+v", got.OVA, saved)
	}
	other := goodOVAPlan()
	other.OVA = &OVA{URL: "https://elsewhere.example/b.ova"}
	if got := other.WithSavedOVA(saved); got.OVA.URL != "https://elsewhere.example/b.ova" || got.OVA.SHA256 != "" {
		t.Fatalf("a plan naming another file took the saved section: %+v", got.OVA)
	}
}
