package plan

import (
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

func TestCheckRefusesNonSDPBootVolumeOver250GB(t *testing.T) {
	p := validPlan()
	p.Disks[0].CapacityGB, p.Disks[0].SizeBytes = 300, 300<<30
	if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-boot-over-250-needs-sdp") {
		t.Fatalf("a 300 GB boot volume on general-purpose must be refused: %v", errs)
	}
	p.Disks[0].VolumeProfile = "sdp"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("a 300 GB sdp boot volume is allowed: %v", errs)
	}
	p.Disks[0].CapacityGB, p.Disks[0].VolumeProfile = 250, "general-purpose"
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("exactly 250 GB is allowed on any profile: %v", errs)
	}
}

func TestCheckAllowsLargeDataVolumeOnGeneralPurpose(t *testing.T) {
	p := validPlan()
	p.Disks = append(p.Disks, Disk{Key: 2001, Name: "disk1", Role: RoleData, CapacityGB: 600, VolumeProfile: "general-purpose", Datastore: "nfs1", DatastoreType: "nfs"})
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("the 250 GB limit is for boot volumes only: %v", errs)
	}
}

func TestVolumeProfileForProposesSDPOnlyForBigBootDisks(t *testing.T) {
	if got := VolumeProfileFor(RoleBoot, 251); got != "sdp" {
		t.Fatalf("boot 251 GB: %q", got)
	}
	if got := VolumeProfileFor(RoleBoot, 250); got != "general-purpose" {
		t.Fatalf("boot 250 GB: %q", got)
	}
	if got := VolumeProfileFor(RoleData, 900); got != "general-purpose" {
		t.Fatalf("data 900 GB: %q", got)
	}
}

func profiles() []vpc.Profile {
	return []vpc.Profile{
		{Name: "bx2-2x8", Family: "balanced"}, {Name: "bx2-4x16", Family: "balanced"},
		{Name: "bx3d-8x40", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}, {Name: "bx3d-2x10", Family: "balanced"},
		{Name: "cx3d-4x10", Family: "compute"}, {Name: "mx3d-2x20", Family: "memory"},
		{Name: "gx3-16x80x1l4", Family: "gpu"},
	}
}

func TestProposeProfileEFIPicksSmallestGen3(t *testing.T) {
	got, err := ProposeProfile(profiles(), 3, 8*1024, "efi")
	if err != nil || got != "cx3d-4x10" {
		t.Fatalf("got %q, %v; want cx3d-4x10 (4 vCPU is the smallest gen-3 size with 3 vCPU; cx3d-4x10 has the least memory that covers 8 GB)", got, err)
	}
	got, _ = ProposeProfile(profiles(), 2, 16*1024, "efi")
	if got != "mx3d-2x20" {
		t.Fatalf("got %q; want mx3d-2x20", got)
	}
}

func TestProposeProfileBIOSPrefersGen3ThenFallsBackToGen2(t *testing.T) {
	if got, _ := ProposeProfile(profiles(), 2, 8*1024, "bios"); got != "bx3d-2x10" {
		t.Fatalf("got %q", got)
	}
	// nothing gen-3 is large enough: gen-2 is the answer for a BIOS source
	ps := []vpc.Profile{{Name: "bx2-2x8", Family: "balanced"}, {Name: "bx2-16x64", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}}
	if got, _ := ProposeProfile(ps, 8, 32*1024, "bios"); got != "bx2-16x64" {
		t.Fatalf("got %q", got)
	}
}

func TestProposeProfileEFIWithNoGen3ProfileIsAnError(t *testing.T) {
	ps := []vpc.Profile{{Name: "bx2-16x64", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}}
	if _, err := ProposeProfile(ps, 8, 32*1024, "efi"); err == nil {
		t.Fatal("an EFI source needs a gen-3 profile; none is big enough")
	}
}

func TestProposeProfileIgnoresGPUAndUnparsableNames(t *testing.T) {
	ps := []vpc.Profile{{Name: "gx3-2x20x1l4", Family: "gpu"}, {Name: "weird", Family: "balanced"}, {Name: "bx3d-2x10", Family: "balanced"}}
	if got, _ := ProposeProfile(ps, 1, 1024, "efi"); got != "bx3d-2x10" {
		t.Fatalf("got %q", got)
	}
}

func TestMinVolumeGBIsTenForTieredAndGeneralPurposeProfiles(t *testing.T) {
	for _, p := range []string{"general-purpose", "5iops-tier", "10iops-tier", "custom"} {
		if got := MinVolumeGB(p); got != 10 {
			t.Errorf("%s: %d", p, got)
		}
	}
	if got := MinVolumeGB("sdp"); got != 1 {
		t.Errorf("sdp: %d", got)
	}
	if got := MinVolumeGB("unknown-profile"); got != 0 {
		t.Errorf("an unknown profile has no known minimum: %d", got)
	}
}

func TestCheckRefusesAVolumeBelowItsProfileMinimum(t *testing.T) {
	p := validPlan()
	p.Disks = append(p.Disks, Disk{Key: 2001, Name: "disk1", Role: RoleData, CapacityGB: 5, VolumeProfile: "general-purpose", Datastore: "nfs1", DatastoreType: "nfs"})
	errs := p.Check(subnetCIDR)
	if !hasCode(errs, "plan-volume-below-profile-minimum") {
		t.Fatalf("a 5 GB general-purpose volume must be refused: %v", errs)
	}
	for _, want := range []string{"disk1", "5 GB", "general-purpose", "10"} {
		if !strings.Contains(errors.Join(errs...).Error(), want) {
			t.Errorf("message lacks %q: %v", want, errs)
		}
	}
	p.Disks[1].CapacityGB = 10
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("10 GB is allowed: %v", errs)
	}
}

// A Veeam backup that boots by BIOS may hold a GPT disk with only a BIOS boot partition, which a third-generation
// profile does not boot (helper finding P-05), so its profile is second generation when one fits (#140).
func TestProposeBIOSProfilePrefersGen2ThenFallsBackToGen3(t *testing.T) {
	if got, err := ProposeBIOSProfile(profiles(), 2, 8*1024); err != nil || !strings.HasPrefix(got, "bx2") && !strings.HasPrefix(got, "cx2") && !strings.HasPrefix(got, "mx2") {
		t.Fatalf("got %q, %v; want a second-generation profile", got, err)
	}
	ps := []vpc.Profile{{Name: "bx2-2x8", Family: "balanced"}, {Name: "bx3d-8x40", Family: "balanced"}}
	if got, _ := ProposeBIOSProfile(ps, 8, 32*1024); got != "bx3d-8x40" {
		t.Fatalf("got %q; want gen-3 when no gen-2 profile is large enough", got)
	}
}
