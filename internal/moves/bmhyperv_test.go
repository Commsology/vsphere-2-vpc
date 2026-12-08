package moves

import (
	"context"
	"slices"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// bmHyperVHarness is hvHarness with a VPC client that has the bare metal calls.
func bmHyperVHarness(vm hyperv.VM) (*harness, *fakeHyperV, *bmVPC, Deps) {
	h, f, d := hvHarness(vm)
	b := newBMVPC()
	b.fakeVPC = h.vpc
	d.NewVPC = func(string, string) (VPC, error) { return b, nil }
	return h, f, b, d
}

// ubuntuVM is a Hyper-V VM that runs Ubuntu 24.04 and reports it through the integration services.
func ubuntuVM() hyperv.VM {
	vm := linuxVM()
	vm.State, vm.GuestOSName, vm.GuestOSMajor, vm.GuestOSVersion = "Running", "Ubuntu", "24.04", "6.8.0-40-generic"
	return vm
}

func bmHyperVRequest() ProposeRequest {
	req := hvRequest()
	req.TargetKind, req.Profile, req.StockImage, req.StopSource = plan.TargetBareMetal, bmProfile, "", true
	return req
}

func TestProposeHyperVOntoBareMetalFillsTheServerImageAndMapsEachDiskToADriveByName(t *testing.T) {
	_, _, b, d := bmHyperVHarness(ubuntuVM())
	p, warns, err := d.Propose(context.Background(), bmHyperVRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceHyperV || !p.Target.IsBareMetal() || p.Target.Profile != bmProfile || p.Target.StockImage != bmUbuntu || p.Target.BareMetal == nil {
		t.Fatalf("plan %+v target %+v", p.Kind, p.Target)
	}
	want := []plan.BareMetalDisk{{Disk: "web01.vhdx", Drive: 0, DriveGB: 480}, {Disk: "data.vhd", Drive: 1, DriveGB: 3200}}
	if !slices.Equal(p.Target.BareMetal.Disks, want) {
		t.Fatalf("disks %+v, want %+v", p.Target.BareMetal.Disks, want)
	}
	// the guest facts the bare metal rules read come from the host
	if p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" || p.Guest.Firmware != "efi" || p.Mode != plan.ModeCold || !p.HyperV.StopSource {
		t.Fatalf("guest %+v hyperv %+v", p.Guest, p.HyperV)
	}
	if _, ok := warning(warns, "note-bm-cost"); !ok {
		t.Errorf("no cost note in %v", warns)
	}
	if !slices.Contains(b.zonesAsked, "eu-de-3") {
		t.Errorf("capacity in the subnet's zone was not asked: %v", b.zonesAsked)
	}
}

func TestProposeHyperVOntoBareMetalWithNoProfileListsTheProfilesWithCapacity(t *testing.T) {
	_, _, _, d := bmHyperVHarness(ubuntuVM())
	req := bmHyperVRequest()
	req.Profile = ""
	_, _, err := d.Propose(context.Background(), req)
	m := refusal(t, err, "bm-profile-required")
	mustContain(t, m.Message, "eu-de-3", bmProfile)
}

func TestProposeHyperVOntoBareMetalIsColdOnly(t *testing.T) {
	_, _, _, d := bmHyperVHarness(ubuntuVM())
	req := bmHyperVRequest()
	req.Warm = true
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "move-warm-needs-vsphere" {
		t.Fatalf("got %v", err)
	}
}

// A generation 1 VM boots by BIOS, which no bare metal server starts (the rule of bm-no-efi-partition): it is refused when
// the plan is made, before the VM is stopped for a copy the check step would refuse.
func TestProposeHyperVOntoBareMetalRefusesAGenerationOneGuest(t *testing.T) {
	vm := ubuntuVM()
	vm.Generation = 1
	_, _, _, d := bmHyperVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmHyperVRequest())
	refusal(t, err, "bm-no-efi-partition")
}

func TestProposeHyperVOntoBareMetalRefusesAWindowsGuest(t *testing.T) {
	vm := ubuntuVM()
	vm.GuestOSName, vm.GuestOSMajor = "Windows Server 2022 Standard", "10"
	_, _, _, d := bmHyperVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmHyperVRequest())
	refusal(t, err, "bm-windows-not-supported")
}

// A guest version the tool has not proved at all is refused as it is for a virtual server; one it has proved for a virtual
// server only is refused by the bare metal rule when the plan is checked (plan tests, bm-guest-not-proved).
func TestProposeHyperVOntoBareMetalRefusesAGuestVersionTheToolHasNotProved(t *testing.T) {
	vm := ubuntuVM()
	vm.GuestOSMajor = "18.04"
	_, _, _, d := bmHyperVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmHyperVRequest())
	if help.CodeOf(err) != "guest-os-not-proved" {
		t.Fatalf("%v", err)
	}
}

// A stopped VM reports no guest, so the plan asks for the stock image of the guest, as a plan onto a virtual server does.
func TestProposeHyperVOntoBareMetalOfAStoppedVMNamesTheGuestByItsStockImage(t *testing.T) {
	_, _, _, d := bmHyperVHarness(linuxVM())
	req := bmHyperVRequest()
	_, _, err := d.Propose(context.Background(), req)
	if !hasCode(hvCodes(err), "hyperv-guest-os-unknown") {
		t.Fatalf("%v", err)
	}
	req.StockImage = bmUbuntu
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" || p.Target.StockImage != bmUbuntu {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeHyperVOntoBareMetalRefusesACheckpointedVMAndStillNamesEveryReason(t *testing.T) {
	vm := ubuntuVM()
	vm.HasCheckpoints = true
	vm.Generation = 1
	_, _, _, d := bmHyperVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmHyperVRequest())
	codes := hvCodes(err)
	if !hasCode(codes, "hyperv-checkpoints") || !hasCode(codes, "bm-no-efi-partition") {
		t.Fatalf("codes %v", codes)
	}
}

func TestABareMetalOptionOnAHyperVPlanForAVirtualServerIsRefused(t *testing.T) {
	_, _, _, d := bmHyperVHarness(ubuntuVM())
	req := hvRequest()
	req.NICDriver = plan.NICNewerKernel
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
}

// A Hyper-V plan onto a virtual server is made as before, with no bare metal call.
func TestProposeHyperVOntoAVirtualServerIsUnchanged(t *testing.T) {
	_, _, b, d := bmHyperVHarness(linuxVM())
	p, _, err := d.Propose(context.Background(), hvRequest())
	if err != nil || p.Target.IsBareMetal() || p.Target.BareMetal != nil || len(b.zonesAsked) != 0 {
		t.Fatalf("%v target %+v asked %v", err, p.Target, b.zonesAsked)
	}
}

// The plan of a Hyper-V move onto bare metal is checked again at move start.
func TestCheckPlanPassesAProposedHyperVBareMetalPlanAndRefusesOneWithNoProfile(t *testing.T) {
	_, _, _, d := bmHyperVHarness(ubuntuVM())
	d.Store = store.NewFileStore(t.TempDir())
	p, _, err := d.Propose(context.Background(), bmHyperVRequest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("a proposed plan was refused at start: %v", err)
	}
	p.Target.Profile = ""
	_, err = d.CheckPlan(context.Background(), p)
	refusal(t, err, "bm-profile-required")
}
