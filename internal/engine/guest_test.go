// Copied from veeam-vpc-restore@14e0e58 internal/engine/licence_test.go, winguest_test.go, speed_test.go, layoutfirst_test.go
// and engine_test.go; changed: Move instead of Restore, the worker fake of this repo, Linux licence read from the plan's OS
// name (no presented disks to inspect), no overlays, no I/O samples, no per-volume record, the record's Outcome and Warnings.

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const (
	imgWinStock  = "Windows Server windows-2022-amd64"
	imgWinName   = "ibm-windows-server-2022-full-standard-amd64-43"
	imgWinBYOL   = "Windows Server windows-2022-amd64-byol"
	imgRHELStock = "Red Hat Enterprise Linux red-9-amd64"
	imgRHELBYOL  = "Red Hat Enterprise Linux red-9-amd64-byol"
	imgSLESStock = "SUSE Linux Enterprise Server sles-15-amd64"
	imgUbuntu    = "Ubuntu Linux ubuntu-24-04-amd64"
	imgRocky     = "Rocky Linux rocky-linux-9-amd64"

	osRHEL = "Red Hat Enterprise Linux 9 (64-bit)"
	osSLES = "SUSE Linux Enterprise 15 (64-bit)"
)

func moveOK(t *testing.T, w *world, e *Engine, p plan.Plan) store.Record {
	t.Helper()
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	return rec
}

// ---- licence (spec 5.7) ----

func TestWindowsKeepOnStockImageIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	p := windowsPlan()
	p.Guest.Licence = "keep"
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || !strings.Contains(err.Error(), "acceptDoubleCharge") {
		t.Fatalf("err = %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != stepPlan {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	for _, c := range w.calls {
		if strings.HasPrefix(c, "Create") {
			t.Fatalf("nothing may be created before the refusal: %v", w.calls)
		}
	}
}

func TestWindowsKeepOnBYOLImageRuns(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinBYOL
	p := windowsPlan()
	p.Guest.Licence = "keep"
	moveOK(t, w, e, p)
	if w.worker.fixWinLicence != "keep" {
		t.Fatalf("the Windows fix must get the choice: %q", w.worker.fixWinLicence)
	}
}

func TestWindowsDefaultIsIBMAndNeedsAStockImage(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinBYOL
	if _, err := e.Move(context.Background(), windowsPlan(), Options{}); err == nil || !strings.Contains(err.Error(), "BYOL") {
		t.Fatalf("ibm on a BYOL image must be refused: %v", err)
	}
	w, e = newWorld(t)
	w.vpc.imageOS = imgWinStock
	moveOK(t, w, e, windowsPlan())
	if w.worker.fixWinLicence != "ibm" {
		t.Fatalf("licence %q", w.worker.fixWinLicence)
	}
}

func TestWindowsKeepOnStockWithAcceptDoubleCharge(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	p := windowsPlan()
	p.Guest.Licence, p.Guest.AcceptDoubleCharge = "keep", true
	rec := moveOK(t, w, e, p)
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "charged twice") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func linuxPlanOf(os, licence string) plan.Plan {
	p := testPlan()
	p.Guest.OS, p.Guest.Licence = os, licence
	return p
}

func TestRHELGuestOnTheWrongImageIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	cases := []struct{ name, licence, image, want string }{
		{"ibm on Ubuntu", "ibm", imgUbuntu, "Red Hat"},
		{"ibm on a BYOL image", "ibm", imgRHELBYOL, "BYOL"},
		{"keep on IBM's stock RHEL", "keep", imgRHELStock, "acceptDoubleCharge"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.imageOS = c.image
			rec, err := e.Move(context.Background(), linuxPlanOf(osRHEL, c.licence), Options{})
			if err == nil || !strings.Contains(err.Error(), c.want) || rec.Outcome.FailedStep != stepPlan {
				t.Fatalf("err = %v, step %s", err, rec.Outcome.FailedStep)
			}
			if w.count("CreateKey") != 0 || w.count("Prepare") != 0 {
				t.Errorf("something ran after the licence check refused the move: %v", w.calls)
			}
		})
	}
}

func TestRHELGuestOnIBMStockImageLeavesItsRegistrationToIBMsScript(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgRHELStock
	moveOK(t, w, e, linuxPlanOf(osRHEL, ""))
	if w.worker.fixReset != "" {
		t.Errorf("IBM's first-boot script replaces a Red Hat registration itself (B-76), so nothing is removed offline: reset = %q", w.worker.fixReset)
	}
}

func TestRHELKeepOnBYOLAndOnRockyLeavesTheRegistration(t *testing.T) {
	for _, img := range []string{imgRHELBYOL, imgRocky, imgUbuntu} {
		w, e := newWorld(t)
		w.vpc.imageOS = img
		moveOK(t, w, e, linuxPlanOf(osRHEL, "keep"))
		if w.worker.fixReset != "" {
			t.Errorf("%s: keep must not reset, reset = %q", img, w.worker.fixReset)
		}
	}
}

func TestSLESGuestRules(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgSLESStock
	moveOK(t, w, e, linuxPlanOf(osSLES, ""))
	if w.worker.fixReset != "sles" {
		t.Fatalf("reset=%q", w.worker.fixReset)
	}
	w, e = newWorld(t)
	w.vpc.imageOS = imgUbuntu
	if _, err := e.Move(context.Background(), linuxPlanOf(osSLES, ""), Options{}); err == nil || !strings.Contains(err.Error(), "SUSE") {
		t.Fatalf("ibm on Ubuntu must be refused for a SLES guest: %v", err)
	}
}

func TestFreeDistributionGuestHasNoChoiceAndNoImageLookup(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if w.count("ImageOS") != 0 || w.worker.fixReset != "" {
		t.Errorf("lookups=%d reset=%q", w.count("ImageOS"), w.worker.fixReset)
	}
	_, e = newWorld(t)
	if _, err := e.Move(context.Background(), linuxPlanOf("Ubuntu Linux", "free"), Options{}); err == nil || help.CodeOf(err) != "licence-value-invalid" {
		t.Fatalf("an unknown licence value must be refused: %v", err)
	}
}

// ---- Windows guest ----

// recordingVPC remembers what the engine asked the VPC for, on top of the usual fake.
type recordingVPC struct {
	*fakeVPC
	workerUserData string
	keyPub         string
}

func (r *recordingVPC) CreateKey(ctx context.Context, p vpc.Placement, name, pub string) (string, error) {
	r.keyPub = pub
	return r.fakeVPC.CreateKey(ctx, p, name, pub)
}

func (r *recordingVPC) CreateWorker(ctx context.Context, s vpc.WorkerSpec) (vpc.Instance, error) {
	r.workerUserData = s.UserData
	return r.fakeVPC.CreateWorker(ctx, s)
}

func TestWindowsHappyPathRunsTheWindowsWorkerSteps(t *testing.T) {
	w, e := newWorld(t)
	rec := moveOK(t, w, e, windowsPlan())
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	mustBefore(t, w, "StartInPlace", "FixWindowsGuest")
	mustBefore(t, w, "FixWindowsGuest", "Flush")
	if w.count("FixGuest") != 0 {
		t.Error("the Linux guest fix must not run for Windows")
	}
	wk := w.worker
	if !wk.inPlaceWindows || len(wk.fixWinDevs) != 2 || wk.fixWinDevs[0] != wk.inPlaceDevs[0] {
		t.Errorf("windows %v fix devices %v must be the target volumes, boot first (%v)", wk.inPlaceWindows, wk.fixWinDevs, wk.inPlaceDevs)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestWindowsAndLinuxWorkersGetTheirOwnUserDataAndKey(t *testing.T) {
	w, e := newWorld(t)
	rv := &recordingVPC{fakeVPC: w.vpc}
	e.d.VPC = rv
	moveOK(t, w, e, windowsPlan())
	if rv.workerUserData != worker.WindowsUserData() || !strings.HasPrefix(rv.keyPub, "ssh-rsa") {
		t.Errorf("a Windows move needs the Windows user data and an RSA key: %q", rv.keyPub)
	}
	if w.vpc.targetSpec.KeyName != "winkey" || w.vpc.stockSpec.Image != imgWinName {
		t.Errorf("target %+v stock %+v", w.vpc.targetSpec, w.vpc.stockSpec)
	}
	w, e = newWorld(t)
	rv = &recordingVPC{fakeVPC: w.vpc}
	e.d.VPC = rv
	moveOK(t, w, e, testPlan())
	if rv.workerUserData != worker.UserData() || !strings.HasPrefix(rv.keyPub, "ssh-ed25519") {
		t.Errorf("Linux user data or key changed: %q", rv.keyPub)
	}
	w, e = newWorld(t)
	rv = &recordingVPC{fakeVPC: w.vpc}
	e.d.VPC = rv
	p := windowsPlan()
	p.Worker.Prebuilt = true
	moveOK(t, w, e, p)
	if rv.workerUserData != worker.PrebuiltUserData(true) {
		t.Error("a prebuilt Windows worker gets the prebuilt Windows user data")
	}
}

func windowsProbe(w *world, e *Engine) {
	e.d.Probe = func(ctx context.Context, addr string) error {
		w.log("Probe:" + addr)
		if strings.HasSuffix(addr, ":5985") {
			return w.probeErr
		}
		return errors.New("closed")
	}
}

func TestWindowsConfirmWaitsForRDPOrWinRM(t *testing.T) {
	w, e := newWorld(t)
	windowsProbe(w, e)
	moveOK(t, w, e, windowsPlan())
	if w.count("Probe:10.0.0.77:3389") == 0 || w.count("Probe:10.0.0.77:5985") == 0 {
		t.Fatalf("both ports must be tried: %v", w.calls)
	}
	if w.count("Probe:10.0.0.77:22") != 0 {
		t.Error("Windows must not be probed on the SSH port")
	}
}

func TestWindowsConfirmFailsWhenNeitherPortAnswers(t *testing.T) {
	w, e := newWorld(t)
	windowsProbe(w, e)
	w.probeErr = errors.New("closed")
	rec, err := e.Move(context.Background(), windowsPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != stepConfirm || !strings.Contains(err.Error(), "3389") || !strings.Contains(err.Error(), "5985") {
		t.Fatalf("err = %v, outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("a target that does not answer falls back: %+v", rec.Outcome)
	}
}

func TestWindowsNeedsNoLoginPromptOnTheConsole(t *testing.T) {
	w, e := newWorld(t)
	w.console = ""
	rec := moveOK(t, w, e, windowsPlan())
	for _, n := range rec.Notes {
		if strings.Contains(n, "login prompt") {
			t.Errorf("Windows writes little to the serial console; no note expected: %q", n)
		}
	}
}

// A Linux server that answers, with no login prompt on the console, is a success with no note (#115).
func TestLinuxWithoutLoginPromptSucceedsWithoutANote(t *testing.T) {
	w, e := newWorld(t)
	w.console = "booting..."
	rec := moveOK(t, w, e, testPlan())
	if strings.Contains(strings.Join(rec.Notes, "|"), "login prompt") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestWindowsFixNotesReachTheRecord(t *testing.T) {
	w, e := newWorld(t)
	w.worker.winNotes = []help.Message{help.New("note-licence-linux-free", "x")}
	rec := moveOK(t, w, e, windowsPlan())
	if !strings.Contains(strings.Join(rec.Notes, "|"), "Licence: none to pay") {
		t.Fatalf("notes = %v", rec.Notes)
	}
}

func TestWindowsPlanNeedsTheNamedRSAKeyInVPC(t *testing.T) {
	cases := []struct {
		name    string
		missing bool
		kind    string
		code    string
	}{{"missing", true, "", "ssh-key-not-found"}, {"ed25519", false, "ed25519", "ssh-key-not-rsa"}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.keyMissing, w.vpc.keyKind = c.missing, c.kind
			rec, err := e.Move(context.Background(), windowsPlan(), Options{})
			if err == nil || help.CodeOf(err) != c.code || rec.Outcome.FailedStep != stepPlan {
				t.Fatalf("err %v code %q", err, help.CodeOf(err))
			}
			if w.count("CreateKey") != 0 {
				t.Fatal("nothing may be created")
			}
		})
	}
}

func TestWindowsStockImageWarningComesFromVPCNotTheName(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = "Ubuntu Linux ubuntu-24-04-amd64"
	rec := moveOK(t, w, e, windowsPlan())
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "not a Windows Server image") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

// ---- speed: the copy profile, lowering and the worker's volume share ----

func TestTieredVolumesAreMadeOn10IOPSTierAndLoweredWhileAttached(t *testing.T) {
	w, e := newWorld(t)
	rec := moveOK(t, w, e, testPlan())
	if got := w.vpc.stockSpec.Boot.Profile; got != "10iops-tier" {
		t.Fatalf("boot volume created on %s", got)
	}
	if got := w.vpc.stockSpec.Data[0].Profile; got != "10iops-tier" {
		t.Fatalf("data volume created on %s", got)
	}
	mustBefore(t, w, "Flush", "SetVolumeProfile:general-purpose")
	mustBefore(t, w, "SetVolumeProfile:general-purpose", "WaitVolumeAvailable")
	mustBefore(t, w, "WaitVolumeAvailable", "DetachVolume")
	if v := w.vpc.byName("v2v-t-r1-boot"); v == nil || v.profile != "general-purpose" {
		t.Fatalf("final boot volume: %+v", v)
	}
	if len(rec.Warnings) != 0 {
		t.Fatalf("warnings: %v", rec.Warnings)
	}
}

func TestSDPVolumesAreRaisedThenLowered(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Disks[0].VolumeProfile = "sdp"
	moveOK(t, w, e, p)
	if got := w.vpc.stockSpec.Boot; got.Profile != "sdp" || got.IOPS != 5000 || got.BandwidthMbps != 4096 {
		t.Fatalf("boot spec %+v", got)
	}
	mustBefore(t, w, "SetVolumeIOPS", "SetVolumeBandwidth")
	if v := w.vpc.byName("v2v-t-r1-boot"); v.iops != 3000 || v.bwMbps != 1000 {
		t.Fatalf("final sdp volume %+v", v)
	}
}

func TestAFailedLoweringIsAWarningAndTheMoveGoesOn(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.refuseProfileFor = "v2v-t-r1-boot"
	rec := moveOK(t, w, e, testPlan())
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "stays on 10iops-tier") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestTheWorkerGetsAVolumeShareOfItsBandwidth(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if got := w.vpc.workerSpec.TotalVolumeBandwidthMbps; got != 6000 {
		t.Fatalf("share %d, want 6000 on a profile with 8000", got)
	}
	w, e = newWorld(t)
	p := testPlan()
	p.Worker.VolumeBandwidthMbps = 5000
	moveOK(t, w, e, p)
	if got := w.vpc.workerSpec.TotalVolumeBandwidthMbps; got != 5000 {
		t.Fatalf("share %d, want the plan's 5000", got)
	}
}

func TestAShareThatLeavesTheNetworkTooLittleStopsStep2BeforeAnythingIsCreated(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Worker.VolumeBandwidthMbps = 7600
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "worker-bandwidth-out-of-range" || rec.Outcome.FailedStep != stepWorker {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateKey") != 0 || w.count("CreateWorker") != 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestWhenTheProfileBandwidthCannotBeReadTheWorkerKeepsVPCsDefault(t *testing.T) {
	w, e := newWorld(t)
	w.fail["InstanceProfileBandwidth"] = errors.New("no")
	rec := moveOK(t, w, e, testPlan())
	if w.vpc.workerSpec.TotalVolumeBandwidthMbps != 0 || !strings.Contains(strings.Join(rec.Warnings, "|"), "left at VPC's default") {
		t.Fatalf("spec %+v warnings %v", w.vpc.workerSpec, rec.Warnings)
	}
}

// ---- step 1 refusals ----

func TestAnEFISourceOnASecondGenerationProfileIsRefusedBeforeAnyResourceIsCreated(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.Firmware = "efi"
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || help.CodeOf(err) != "plan-efi-needs-gen3" || rec.Outcome.FailedStep != stepPlan {
		t.Fatalf("err %v code %q", err, help.CodeOf(err))
	}
	for _, c := range []string{"CreateKey", "CreateWorker", "CreateStockInstance"} {
		if w.count(c) != 0 {
			t.Fatalf("%s ran: %v", c, w.calls)
		}
	}
	p.Target.Profile = "bx3d-2x10"
	w, e = newWorld(t)
	moveOK(t, w, e, p)
}

func TestAVMThatNoLongerMatchesThePlanIsRefused(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.Disks[0].CapacityBytes = 40 * gib
	_, err := e.Move(context.Background(), testPlan(), Options{})
	if help.CodeOf(err) != "plan-vm-changed" || w.count("CreateKey") != 0 {
		t.Fatalf("err %v calls %v", err, w.calls)
	}
}

func TestAFixedAddressVPCWouldRefuseStopsTheMoveInStepOne(t *testing.T) {
	cases := []struct {
		name, ip, code string
		reserved       []vpc.ReservedIP
	}{
		{"outside the subnet", "10.9.9.9", "ip-outside-subnet", nil},
		{"network address", "10.0.0.0", "ip-is-network-address", nil},
		{"held by a reserved IP", "10.0.0.25", "ip-held-by-reserved-ip", []vpc.ReservedIP{{Address: "10.0.0.25", Name: "x", Holder: "network interface of server y"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.subnet = vpc.SubnetAddresses{Name: "sn", CIDR: "10.0.0.0/24", Reserved: c.reserved}
			p := testPlan()
			p.Target.IP = c.ip
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || rec.Outcome.FailedStep != stepPlan || rec.Outcome.ErrorCode != c.code {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			if w.count("CreateKey") != 0 {
				t.Fatal("nothing may be created")
			}
		})
	}
}

func TestAPlanWithNoFixedAddressChecksTheSubnetOnlyForTheWorkerAndOnlyTheTargetGetsTheAddress(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if w.count("SubnetAddresses") != 1 {
		t.Fatalf("no fixed address: the worker's address is the only lookup: %v", w.calls)
	}
	w, e = newWorld(t)
	p := testPlan()
	p.Target.IP = "10.0.0.25"
	moveOK(t, w, e, p)
	if w.count("SubnetAddresses") != 2 || w.vpc.targetSpec.Placement.ReservedIPID == "" {
		t.Fatalf("lookups %d target %+v", w.count("SubnetAddresses"), w.vpc.targetSpec.Placement)
	}
}

func TestAnImageVPCWouldRefuseStopsTheMoveInStepOne(t *testing.T) {
	cases := []struct {
		name, status, code string
	}{{"missing", "missing", "image-not-found"}, {"not available", "deprecated", "image-not-available"}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.imageStatus = map[string]string{"ubuntu-img": c.status}
			rec, err := e.Move(context.Background(), testPlan(), Options{})
			if err == nil || rec.Outcome.FailedStep != stepPlan || help.CodeOf(err) != c.code {
				t.Fatalf("err %v code %q", err, help.CodeOf(err))
			}
		})
	}
}

func TestEveryStepHasADefaultCodeInTheTable(t *testing.T) {
	for _, s := range []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepSnapshot, stepCopy, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish} {
		code := stepFailedCode[s]
		if _, ok := help.Lookup(code); !ok {
			t.Errorf("step %s: code %q is not in the table", s, code)
		}
	}
}

func TestOptionsIDNamesTheMoveAndOnRecordSeesEveryChange(t *testing.T) {
	w, e := newWorld(t)
	var seen []store.Record
	rec, err := e.Move(context.Background(), testPlan(), Options{ID: "custom1", OnRecord: func(r store.Record) { seen = append(seen, r) }})
	if err != nil || rec.ID != "custom1" || w.vpc.byName("v2v-t-custom1-boot") == nil {
		t.Fatalf("%v %s", err, rec.ID)
	}
	if len(seen) < 11 || seen[len(seen)-1].Outcome.Status != store.StatusSucceeded {
		t.Fatalf("saw %d records", len(seen))
	}
	if saved, _ := w.st.LoadRecord("custom1"); saved.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("saved record %+v", saved.Outcome)
	}
}

// A server that answers on SSH is a success; a console with no login prompt on it says nothing about the move (#115).
// Only a console that could not be read is noted, and never with an empty error printed as "<nil>" (#63).
func TestNoLoginPromptIsNotNotedWhenTheServerAnswers(t *testing.T) {
	w, e := newWorld(t)
	w.console = "booting..."
	rec := moveOK(t, w, e, testPlan())
	for _, n := range rec.Notes {
		// the guest check's note and the notes that say a volume's tail was cleared are expected
		if !strings.Contains(n, "matching the stock image") && !strings.Contains(n, "the volume was cleared after the data of disk") {
			t.Fatalf("notes %v", rec.Notes)
		}
	}
}

func TestUnreadableConsoleIsNotedWithItsError(t *testing.T) {
	w, e := newWorld(t)
	w.consoleErr = errors.New("dial refused")
	rec := moveOK(t, w, e, testPlan())
	notes := strings.Join(rec.Notes, "|")
	if !strings.Contains(notes, "dial refused") || strings.Contains(notes, "nil") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestConsoleUnreadableNoteNamesTheConsoleError(t *testing.T) {
	got := help.New("note-console-unreadable", errors.New("dial refused"), "10.0.0.5:22").Message
	if !strings.Contains(got, "dial refused") || !strings.Contains(got, "could not be read") {
		t.Fatalf("%q", got)
	}
}

// ---- guest network settings tied to the source's MAC address (spec 14.5) ----

const (
	macA = "00:50:56:aa:bb:01"
	macB = "00:50:56:ab:cd:0b"
)

func ifcfgGuest(mac string) guestnet.Guest {
	path := "/etc/sysconfig/network-scripts/ifcfg-eth0"
	return guestnet.Guest{
		Files: []guestnet.File{{Path: path, Mode: 0o644, Data: []byte("DEVICE=eth0\nHWADDR=" + mac + "\nBOOTPROTO=dhcp\nONBOOT=yes\n")}},
		Refs:  []guestnet.MACRef{{Path: path, MAC: mac}},
	}
}

func oneCardInfo(w *world, mac string) {
	w.source.info.NICs = []vsphere.NIC{{Key: 4000, Label: "Network adapter 1", MAC: strings.ToUpper(mac)}}
}

func plannedCard(mac string, key int32, carried bool) plan.NIC {
	return plan.NIC{Key: key, Label: "Network adapter", MAC: mac, Carried: carried}
}

func writes(r guestnet.Result, path string) bool {
	for _, f := range r.Write {
		if f.Path == path {
			return true
		}
	}
	return false
}

func TestColdLinuxRewritesBeforeFix(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	w.worker.netGuest = ifcfgGuest(macA)
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
	moveOK(t, w, e, p)
	mustBefore(t, w, "ReadGuestNet", "FixGuest")
	if w.count("ReadGuestNet") != 1 || w.count("FixGuest") != 1 {
		t.Fatalf("calls: %v", w.calls)
	}
	if got := w.worker.netReadDevs; len(got) != 1 || got[0] != w.worker.fixDev {
		t.Errorf("read %v, fix on %q: both are the boot volume", got, w.worker.fixDev)
	}
	if !writes(w.worker.fixNet, guestnet.RenameRulePath) {
		t.Errorf("FixGuest must get the rewrite's changes: %+v", w.worker.fixNet)
	}
}

func TestWarmLinuxRewrites(t *testing.T) {
	ww := newWarmWorld(t)
	oneCardInfo(ww.world, macA)
	ww.worker.netGuest = ifcfgGuest(macA)
	ww.src.onSnapshot = func(k int) {
		if k == 2 {
			ww.request(t, "switchover")
		}
	}
	p := warmPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
	rec, err := ww.run(t, p, Options{})
	mustOK(t, ww, rec, err)
	mustBefore(t, ww.world, "ReadGuestNet", "FixGuest")
	if ww.count("ReadGuestNet") != 1 || !writes(ww.worker.fixNet, guestnet.RenameRulePath) {
		t.Fatalf("reads %d, net %+v", ww.count("ReadGuestNet"), ww.worker.fixNet)
	}
}

func TestWindowsMoveReadsNoGuestNet(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.imageOS = imgWinStock
	oneCardInfo(w, macA)
	moveOK(t, w, e, windowsPlan())
	if w.count("ReadGuestNet") != 0 {
		t.Errorf("vSphere Windows: %v", w.calls)
	}
	vp := veeamWindowsPlan()
	vw, ve := newVeeamWorld(t, vp)
	vw.vpc.imageOS = imgWinStock
	if _, err := ve.Move(context.Background(), vp, Options{}); err != nil {
		t.Fatalf("move: %v", err)
	}
	if vw.count("ReadGuestNet") != 0 {
		t.Errorf("Veeam Windows: %v", vw.calls)
	}
}

func TestStepOneRecordsLiveNICs(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macB)
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
	rec := moveOK(t, w, e, p)
	got := rec.Plan.VM.NICs
	if len(got) != 1 || got[0].MAC != macB || !got[0].Carried {
		t.Fatalf("record cards %+v: want the live MAC, carried", got)
	}
	if !hasMessage(rec.Notes, "note-nics-changed") {
		t.Errorf("notes %v", rec.Notes)
	}
}

func TestStepOneKeepsPlannedCarriedCard(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.NICs = []vsphere.NIC{{Key: 4000, Label: "Network adapter 1", MAC: macA}, {Key: 4001, Label: "Network adapter 2", MAC: macB}}
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, false), plannedCard(macB, 4001, true)}
	rec := moveOK(t, w, e, p)
	for _, n := range rec.Plan.VM.NICs {
		if n.Carried != (n.Key == 4001) {
			t.Fatalf("the plan's choice of card 4001 must stay: %+v", rec.Plan.VM.NICs)
		}
	}
	if hasMessage(rec.Notes, "note-nics-changed") || hasMessage(rec.Notes, "note-carried-nic-gone") {
		t.Errorf("nothing changed, so no note: %v", rec.Notes)
	}
}

func TestCarriedCardGoneFallsBack(t *testing.T) {
	w, e := newWorld(t)
	w.source.info.NICs = []vsphere.NIC{{Key: 4000, Label: "Network adapter 1", MAC: macA}}
	p := testPlan()
	p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, false), plannedCard(macB, 4001, true)}
	rec := moveOK(t, w, e, p)
	got := rec.Plan.VM.NICs
	if len(got) != 1 || got[0].Key != 4000 || !got[0].Carried {
		t.Fatalf("record cards %+v", got)
	}
	if !hasMessage(rec.Notes, "note-carried-nic-gone") {
		t.Errorf("notes %v", rec.Notes)
	}
}

func TestOldPlanWithoutNICsStillRewrites(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	w.worker.netGuest = ifcfgGuest(macA)
	rec := moveOK(t, w, e, testPlan())
	if got := rec.Plan.VM.NICs; len(got) != 1 || got[0].MAC != macA || !got[0].Carried {
		t.Fatalf("the record must get the live cards: %+v", got)
	}
	if !writes(w.worker.fixNet, guestnet.RenameRulePath) {
		t.Errorf("no rewrite: %+v", w.worker.fixNet)
	}
}

func TestRewriteNotesReachRecord(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	g := ifcfgGuest(macA)
	g.Refs = append(g.Refs, guestnet.MACRef{Path: "/etc/licence.conf", MAC: macA})
	w.worker.netGuest = g
	rec := moveOK(t, w, e, testPlan())
	if !hasMessage(rec.Notes, "note-mac-rebound") {
		t.Errorf("notes %v", rec.Notes)
	}
	if !hasMessage(rec.Warnings, "note-mac-other-files") {
		t.Errorf("a warning-kind message belongs in the warnings: %v / %v", rec.Warnings, rec.Notes)
	}
}

func TestReadGuestNetFailureSkipsRewrite(t *testing.T) {
	for name, readErr := range map[string]error{
		"limit": fmt.Errorf("%w: more than 200 files", worker.ErrGuestNetLimit),
		"other": errors.New("guestfish: no space left on the scratch disk"),
	} {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			oneCardInfo(w, macA)
			w.worker.netErr = readErr
			p := testPlan()
			p.VM.NICs = []plan.NIC{plannedCard(macA, 4000, true)}
			rec := moveOK(t, w, e, p)
			if rec.Outcome.Status != store.StatusSucceeded {
				t.Fatalf("a failed read must not fail the move: %+v", rec.Outcome)
			}
			if w.count("FixGuest") != 1 || len(w.worker.fixNet.Write) != 0 || len(w.worker.fixNet.Remove) != 0 {
				t.Errorf("the guest fixes run without a rewrite: %+v", w.worker.fixNet)
			}
			if !hasMessage(rec.Warnings, "note-guest-net-unread") || hasMessage(rec.Notes, "note-guest-net-unread") {
				t.Errorf("a pinned guest may be left unfixed, so this is a warning: %v / %v", rec.Warnings, rec.Notes)
			}
			if e, _ := help.Lookup("note-guest-net-unread"); e.Kind != help.Warning {
				t.Errorf("kind %s", e.Kind)
			}
		})
	}
}

// hasMessage is true when one of the recorded texts is the text of the code, with any values.
func hasMessage(texts []string, code string) bool {
	e, _ := help.Lookup(code)
	prefix := strings.SplitN(e.Template, "%", 2)[0]
	for _, t := range texts {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func TestCloudInitStateReachesRecord(t *testing.T) {
	w, e := newWorld(t)
	oneCardInfo(w, macA)
	w.worker.netGuest = ifcfgGuest(macA)
	rec := moveOK(t, w, e, testPlan())
	if !hasMessage(rec.Notes, "note-cloud-init-state") {
		t.Errorf("the move must record what the read found about cloud-init: %v", rec.Notes)
	}
}

func TestColdLinuxMoveRecordsTheSerialConsoleNote(t *testing.T) {
	w, e := newWorld(t)
	w.worker.fixMsgs = []help.Message{help.New("note-serial-console-enabled")}
	rec := moveOK(t, w, e, testPlan())
	if !strings.Contains(strings.Join(rec.Notes, "|"), "serial console login was enabled") {
		t.Errorf("notes %v", rec.Notes)
	}
}

func TestColdLinuxMoveWarnsWhenTheSerialConsoleWasNotEnabled(t *testing.T) {
	w, e := newWorld(t)
	w.worker.fixMsgs = []help.Message{help.New("serial-console-not-enabled", "update-grub failed")}
	rec := moveOK(t, w, e, testPlan())
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "update-grub failed") || strings.Contains(strings.Join(rec.Notes, "|"), "serial console") {
		t.Errorf("warnings %v notes %v", rec.Warnings, rec.Notes)
	}
}
