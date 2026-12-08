package moves

import (
	"context"
	"slices"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// bmOCPVHarness is ocDeps with a VPC client that has the bare metal calls.
func bmOCPVHarness(vm ocpv.VM) (*fakeOCPV, *bmVPC, Deps) {
	f, d := ocDeps(vm)
	b := newBMVPC()
	b.fakeVPC = &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}}
	d.NewVPC = func(string, string) (VPC, error) { return b, nil }
	return f, b, d
}

// ocUbuntuVM is a running OpenShift VM that runs Ubuntu 24.04 and reports it through the guest agent.
func ocUbuntuVM() ocpv.VM {
	vm := ocVM()
	vm.Status, vm.HasInstance, vm.GuestID, vm.GuestVersionID, vm.GuestName, vm.GuestPrettyName = "Running", true, "ubuntu", "24.04", "Ubuntu", "Ubuntu 24.04 LTS"
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	return vm
}

func bmOCPVRequest() ProposeRequest {
	req := ocRequest()
	req.TargetKind, req.Profile, req.StockImage, req.StopSource = plan.TargetBareMetal, bmProfile, "", true
	return req
}

func TestProposeOCPVOntoBareMetalFillsTheServerImageAndMapsEachDiskToADriveByName(t *testing.T) {
	_, b, d := bmOCPVHarness(ocUbuntuVM())
	p, warns, err := d.Propose(context.Background(), bmOCPVRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceOCPV || !p.Target.IsBareMetal() || p.Target.Profile != bmProfile || p.Target.StockImage != bmUbuntu || p.Target.BareMetal == nil {
		t.Fatalf("plan %+v target %+v", p.Kind, p.Target)
	}
	// in the VM's order of disks: the data disk is listed first, and the boot disk still goes to the boot drive
	want := []plan.BareMetalDisk{{Disk: "data", Drive: 1, DriveGB: 3200}, {Disk: "rootdisk", Drive: 0, DriveGB: 480}}
	if !slices.Equal(p.Target.BareMetal.Disks, want) {
		t.Fatalf("disks %+v, want %+v", p.Target.BareMetal.Disks, want)
	}
	// the guest facts the bare metal rules read come from the cluster
	if p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" || p.Guest.Firmware != "efi" || p.Mode != plan.ModeCold || !p.OCPV.StopSource {
		t.Fatalf("guest %+v ocpv %+v", p.Guest, p.OCPV)
	}
	if _, ok := warning(warns, "note-bm-cost"); !ok {
		t.Errorf("no cost note in %v", warns)
	}
	if !slices.Contains(b.zonesAsked, "eu-de-3") {
		t.Errorf("capacity in the subnet's zone was not asked: %v", b.zonesAsked)
	}
}

func TestProposeOCPVOntoBareMetalWithNoProfileListsTheProfilesWithCapacity(t *testing.T) {
	_, _, d := bmOCPVHarness(ocUbuntuVM())
	req := bmOCPVRequest()
	req.Profile = ""
	_, _, err := d.Propose(context.Background(), req)
	m := refusal(t, err, "bm-profile-required")
	mustContain(t, m.Message, "eu-de-3", bmProfile)
}

func TestProposeOCPVOntoBareMetalIsColdOnly(t *testing.T) {
	_, _, d := bmOCPVHarness(ocUbuntuVM())
	req := bmOCPVRequest()
	req.Warm = true
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "move-warm-needs-vsphere" {
		t.Fatalf("got %v", err)
	}
}

// A VM that boots by BIOS is refused when the plan is made, before the VM is stopped for a copy the check step would
// refuse (the rule of bm-no-efi-partition).
func TestProposeOCPVOntoBareMetalRefusesABIOSGuest(t *testing.T) {
	vm := ocUbuntuVM()
	vm.Firmware = "bios"
	_, _, d := bmOCPVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmOCPVRequest())
	refusal(t, err, "bm-no-efi-partition")
}

func TestProposeOCPVOntoBareMetalRefusesAWindowsGuest(t *testing.T) {
	vm := ocUbuntuVM()
	vm.GuestID, vm.GuestVersionID, vm.GuestPrettyName = "mswindows", "2022", "Windows Server 2022 Standard"
	_, _, d := bmOCPVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmOCPVRequest())
	refusal(t, err, "bm-windows-not-supported")
}

// A guest version the tool has not proved at all is refused as it is for a virtual server; one it has proved for a virtual
// server only is refused by the bare metal rule when the plan is checked (plan tests, bm-guest-not-proved).
func TestProposeOCPVOntoBareMetalRefusesAGuestVersionTheToolHasNotProved(t *testing.T) {
	vm := ocUbuntuVM()
	vm.GuestVersionID = "18.04"
	_, _, d := bmOCPVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmOCPVRequest())
	if help.CodeOf(err) != "guest-os-not-proved" {
		t.Fatalf("%v", err)
	}
}

// A stopped VM reports no guest, so the plan asks for the stock image of the guest, as a plan onto a virtual server does.
func TestProposeOCPVOntoBareMetalOfAStoppedVMNamesTheGuestByItsStockImage(t *testing.T) {
	vm := ocVM()
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, _, d := bmOCPVHarness(vm)
	req := bmOCPVRequest()
	_, _, err := d.Propose(context.Background(), req)
	if !ocHas(ocCodes(err), "ocpv-guest-os-unknown") {
		t.Fatalf("%v", err)
	}
	req.StockImage = bmUbuntu
	p, _, err := d.Propose(context.Background(), req)
	if err != nil || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" || p.Target.StockImage != bmUbuntu {
		t.Fatalf("%v %+v", err, p.Guest)
	}
}

func TestProposeOCPVOntoBareMetalNamesEveryReasonAtOnce(t *testing.T) {
	vm := ocUbuntuVM()
	vm.Firmware = "bios"
	vm.Disks[0].Hotplug = true
	_, _, d := bmOCPVHarness(vm)
	_, _, err := d.Propose(context.Background(), bmOCPVRequest())
	codes := ocCodes(err)
	if !ocHas(codes, "ocpv-hotplug-volume") || !ocHas(codes, "bm-no-efi-partition") {
		t.Fatalf("codes %v", codes)
	}
}

func TestABareMetalOptionOnAnOCPVPlanForAVirtualServerIsRefused(t *testing.T) {
	_, _, d := bmOCPVHarness(ocUbuntuVM())
	req := ocRequest()
	req.StopSource = true
	req.NICDriver = plan.NICNewerKernel
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
}

// An OpenShift plan onto a virtual server is made as before, with no bare metal call.
func TestProposeOCPVOntoAVirtualServerIsUnchanged(t *testing.T) {
	vm := ocVM()
	vm.NICs[0].IPs = []string{"10.1.0.50"}
	_, b, d := bmOCPVHarness(vm)
	p, _, err := d.Propose(context.Background(), ocRequest())
	if err != nil || p.Target.IsBareMetal() || p.Target.BareMetal != nil || len(b.zonesAsked) != 0 {
		t.Fatalf("%v target %+v asked %v", err, p.Target, b.zonesAsked)
	}
}

// The plan of an OpenShift move onto bare metal is checked again at move start.
func TestCheckPlanPassesAProposedOCPVBareMetalPlanAndRefusesOneWithNoProfile(t *testing.T) {
	_, _, d := bmOCPVHarness(ocUbuntuVM())
	d.Store = store.NewFileStore(t.TempDir())
	p, _, err := d.Propose(context.Background(), bmOCPVRequest())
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

// The engine of an OpenShift move is given the bare metal calls its client has, so a plan for a bare metal server is not
// stopped at its first step with bm-not-available (the engines of the other sources are given them the same way).
func TestTheEngineOfAnOCPVMoveHasTheBareMetalCallsOfItsClient(t *testing.T) {
	st := store.NewFileStore(t.TempDir())
	f, _, d := bmOCPVHarness(ocUbuntuVM())
	p, _, err := d.Propose(context.Background(), bmOCPVRequest())
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := NewOCPVEngine(&engine.OCPVSource{Cluster: f}, newBMVPC(), st, nil).Move(context.Background(), p, engine.Options{})
	if rec.Outcome.FailedStep != "1-plan-check" || rec.Outcome.ErrorCode == "bm-not-available" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}
