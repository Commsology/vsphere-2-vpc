package moves

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const secretVBR = "s3cr3t-vbr-password"

// fakeVBR is VBR as a move and a proposal see it.
type fakeVBR struct {
	engine.Backup
	rps   []vbr.RestorePoint
	disks []vbr.Disk
	scans map[string]bool
}

func (f *fakeVBR) VMs(context.Context) ([]vbr.VM, error) {
	return []vbr.VM{{Name: "web01", RestorePoints: len(f.rps)}}, nil
}
func (f *fakeVBR) RestorePoints(context.Context, vbr.RestorePointFilter) ([]vbr.RestorePoint, error) {
	return f.rps, nil
}
func (f *fakeVBR) RestorePointDisks(context.Context, string) ([]vbr.Disk, error) { return f.disks, nil }
func (f *fakeVBR) FinishedScans(context.Context) (map[string]bool, error)        { return f.scans, nil }

// veeamHarness is a harness with VBR settings and counts of every login.
type veeamHarness struct {
	*harness
	env           map[string]string
	vcenterLogins int
	vbrLogins     int
	veeamEngines  int
	vsphereEngine int
	cfg           vbr.Config
	backup        *fakeVBR
}

func newVeeamHarness(t *testing.T) *veeamHarness {
	t.Helper()
	vh := &veeamHarness{harness: newHarness(t), env: map[string]string{}}
	for k, v := range testEnv {
		vh.env[k] = v
	}
	vh.env["VBR_URL"], vh.env["VBR_USERNAME"], vh.env["VBR_PASSWORD"] = "https://vbr.example:9419", "svc", secretVBR
	older, newer := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC), time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	vh.backup = &fakeVBR{
		rps: []vbr.RestorePoint{
			{ID: "rp-2", Name: "web01", Type: "Increment", GuestOSFamily: "Linux", MalwareStatus: "NotScanned", CreationTime: newer},
			{ID: "rp-1", Name: "web01", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "NotScanned", CreationTime: older},
			{ID: "rp-x", Name: "other", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "Clean", CreationTime: older},
		},
		disks: []vbr.Disk{{Name: "disk-a", Capacity: 40 * gib}, {Name: "disk-b", Capacity: 100 * gib}, {Name: "cfg", Capacity: 368 << 10}},
		scans: map[string]bool{},
	}
	return vh
}

func (vh *veeamHarness) deps() Deps {
	d := vh.harness.deps()
	d.Getenv = func(k string) string { return vh.env[k] }
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		vh.vcenterLogins++
		return &fakeSource{}, nil
	}
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
		vh.vsphereEngine++
		return fakeMover{}
	}
	d.NewBackup = func(cfg vbr.Config) (engine.Backup, error) {
		vh.vbrLogins++
		vh.cfg = cfg
		return vh.backup, nil
	}
	d.NewVeeamEngine = func(engine.Backup, vpc.Client, *store.FileStore) Mover {
		vh.veeamEngines++
		return fakeMover{}
	}
	return d
}

func TestPrepareVeeamNeverLogsInToVCenter(t *testing.T) {
	vh := newVeeamHarness(t)
	d := vh.deps()
	if _, err := d.Prepare(context.Background(), kindPlan(plan.SourceVeeam), nil); err != nil {
		t.Fatal(err)
	}
	if vh.vcenterLogins != 0 || vh.vsphereEngine != 0 {
		t.Fatalf("a Veeam move logged in to vCenter %d times and built %d vSphere engines", vh.vcenterLogins, vh.vsphereEngine)
	}
	if vh.vbrLogins != 1 || vh.veeamEngines != 1 {
		t.Fatalf("VBR logins %d, Veeam engines %d", vh.vbrLogins, vh.veeamEngines)
	}
	if vh.cfg.BaseURL != "https://vbr.example:9419" || vh.cfg.Username != "svc" || vh.cfg.Password != secretVBR {
		t.Fatalf("VBR was given %+v", vh.cfg)
	}
	// and a vSphere move never logs in to VBR
	vh.vbrLogins = 0
	if _, err := d.Prepare(context.Background(), kindPlan(plan.SourceVSphere), nil); err != nil {
		t.Fatal(err)
	}
	if vh.vbrLogins != 0 || vh.vcenterLogins != 1 {
		t.Fatalf("a vSphere move: VBR logins %d, vCenter logins %d", vh.vbrLogins, vh.vcenterLogins)
	}
}

func TestPrepareRefusesSourceNotConfigured(t *testing.T) {
	vh := newVeeamHarness(t)
	d := vh.deps()
	vcenterOnly := map[string]string{}
	for k, v := range testEnv {
		vcenterOnly[k] = v
	}
	vh.env = vcenterOnly
	_, err := d.Prepare(context.Background(), kindPlan(plan.SourceVeeam), nil)
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "VBR_URL") || strings.Contains(err.Error(), secretVBR) {
		t.Fatalf("Veeam plan without VBR settings: %v", err)
	}
	vbrOnly := map[string]string{"IC_API_KEY": secretKey, "VBR_URL": "https://vbr.example:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": secretVBR}
	vh.env = vbrOnly
	_, err = d.Prepare(context.Background(), kindPlan(plan.SourceVSphere), nil)
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "GOVC_URL") {
		t.Fatalf("vSphere plan without vCenter settings: %v", err)
	}
	if vh.vbrLogins+vh.vcenterLogins+vh.veeamEngines+vh.vsphereEngine != 0 {
		t.Fatal("a refused move logged in or built an engine")
	}
}

func TestPrepareVeeamNamesAPartialVBRSetting(t *testing.T) {
	vh := newVeeamHarness(t)
	delete(vh.env, "VBR_USERNAME")
	_, err := vh.deps().Prepare(context.Background(), kindPlan(plan.SourceVeeam), nil)
	if help.CodeOf(err) != "vbr-settings-incomplete" || !strings.Contains(err.Error(), "VBR_USERNAME") || strings.Contains(err.Error(), secretVBR) {
		t.Fatalf("%v", err)
	}
}

func veeamRequest() ProposeRequest {
	return ProposeRequest{Source: plan.SourceVeeam, VM: "web01", Subnet: "sn-1", Profile: "bx2-2x8", BootDisk: "disk-a", StockImage: "ibm-ubuntu-24-04-3-minimal-amd64-2"}
}

func TestProposeVeeamLatestPoint(t *testing.T) {
	vh := newVeeamHarness(t)
	d := vh.deps()

	// the newest point needs no explaining; it is not scanned, so the plan warns
	p, warns, err := d.Propose(context.Background(), veeamRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceVeeam || p.Mode != plan.ModeCold || p.Backup == nil || p.Backup.Machine != "web01" || p.Backup.RestorePoint.ID != "rp-2" {
		t.Fatalf("plan %+v", p)
	}
	if vh.vcenterLogins != 0 {
		t.Fatal("proposing a Veeam plan logged in to vCenter")
	}
	if p.Target.IP != "" || p.VM.Name != "web01" || p.VM.MoRef != "" {
		t.Fatalf("a Veeam plan proposed an address or a vCenter VM: %+v", p.Target)
	}
	if p.Target.Zone != "eu-de-3" || p.Target.VPC != "v2v-vpc" || p.Target.ResourceGroup != "vsphere-2-vpc-rg" || p.Target.Profile != "bx2-2x8" {
		t.Fatalf("target %+v", p.Target)
	}
	if len(p.Disks) != 2 || p.Backup.IgnoredDisks[0] != "cfg" {
		t.Fatalf("disks %+v ignored %v", p.Disks, p.Backup.IgnoredDisks)
	}
	if p.Worker.Image != "ibm-ubuntu-24-04-3-minimal-amd64-2" || p.Worker.Profile != DefaultWorkerProfile || p.Worker.BootGB != DefaultWorkerBootGB {
		t.Fatalf("worker %+v", p.Worker)
	}
	codes := map[string]bool{}
	for _, w := range warns {
		codes[w.Code] = true
	}
	if !codes["restore-point-unscanned"] || codes["note-restore-point-chosen"] {
		t.Fatalf("messages %+v", warns)
	}

	// a named choice is explained, and a finished scan clears the warning
	vh.backup.scans["rp-1"] = true
	req := veeamRequest()
	req.RestorePoint = "latest-full"
	p, warns, err = d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Backup.RestorePoint.ID != "rp-1" || !p.Backup.RestorePoint.Scanned {
		t.Fatalf("restore point %+v", p.Backup.RestorePoint)
	}
	codes = map[string]bool{}
	for _, w := range warns {
		codes[w.Code] = true
	}
	if !codes["note-restore-point-chosen"] || codes["restore-point-unscanned"] || codes["plan-veeam-address-unchecked"] {
		t.Fatalf("messages %+v", warns)
	}
}

func TestProposeVeeamCarriesTheOperatorsChoices(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.backup.rps[0].MalwareStatus = "Suspicious"
	req := veeamRequest()
	req.BootDisk, req.MalwareReason, req.Licence, req.Name = "disk-b", "restoring to inspect it", "keep", "web01-new"
	p, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Backup.Malware.Reason != "restoring to inspect it" || p.Guest.Licence != "keep" || p.Target.Name != "web01-new" {
		t.Fatalf("plan %+v", p)
	}
	for _, d := range p.Disks {
		if (d.Name == "disk-b") != (d.Role == plan.RoleBoot) {
			t.Fatalf("disk %+v", d)
		}
	}
	found := false
	for _, w := range warns {
		found = found || w.Code == "malware-restore-anyway"
	}
	if !found {
		t.Fatalf("no malware warning in %+v", warns)
	}
	// without a reason, a Suspicious point is refused
	req.MalwareReason = ""
	if _, _, err := vh.deps().Propose(context.Background(), req); err == nil || !strings.Contains(err.Error(), "malware") && !strings.Contains(err.Error(), "Suspicious") {
		t.Fatalf("a Suspicious point with no reason: %v", err)
	}
}

// VBR holds no CPU or memory and no firmware, so a plan with no profile takes the smallest third-generation profile of
// a default size for the guest family (#140). Third generation boots a backup with an MBR disk and one with an EFI
// partition; second generation cannot boot a UEFI-only backup, as B-6 showed. The plan says it chose.
func TestProposeVeeamWithoutAProfileTakesAThirdGenerationOne(t *testing.T) {
	for _, tc := range []struct{ family, want string }{{"Linux", "bx3d-2x10"}, {"Windows", "bx3d-4x20"}} {
		vh := newVeeamHarness(t)
		vh.backup.rps[0].GuestOSFamily = tc.family
		vh.vpc.images = []vpc.Image{{Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}, {Name: "ibm-windows-server-2025-full-standard-amd64-19"}}
		req := veeamRequest()
		req.Profile, req.StockImage = "", ""
		p, warns, err := vh.deps().Propose(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", tc.family, err)
		}
		codes := messageCodes(warns)
		if p.Target.Profile != tc.want || !codes["plan-veeam-profile-defaulted"] || !codes["plan-veeam-firmware-unknown-gen3"] {
			t.Fatalf("%s: profile %q messages %+v", tc.family, p.Target.Profile, warns)
		}
		if vh.vbrLogins == 0 || vh.vcenterLogins != 0 {
			t.Fatalf("logins: VBR %d vCenter %d", vh.vbrLogins, vh.vcenterLogins)
		}
	}
	// a profile the operator gave is not replaced and not warned about; efi on a second-generation one is still refused
	vh := newVeeamHarness(t)
	req := veeamRequest()
	p, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil || p.Target.Profile != "bx2-2x8" || messageCodes(warns)["plan-veeam-profile-defaulted"] {
		t.Fatalf("given profile: %v %q %+v", err, p.Target.Profile, warns)
	}
	req.Firmware = "efi"
	if _, _, err := vh.deps().Propose(context.Background(), req); !strings.Contains(fmt.Sprint(err), "third-generation") {
		t.Fatalf("efi on a given second-generation profile: %v", err)
	}
	// with the firmware efi and no profile the default is third generation too
	req.Profile = ""
	if p, _, err := vh.deps().Propose(context.Background(), req); err != nil || p.Target.Profile != "bx3d-2x10" {
		t.Fatalf("efi, no profile: %v %q", err, p.Target.Profile)
	}
}

func TestProposeVeeamRefusesWarmAndUnconfigured(t *testing.T) {
	vh := newVeeamHarness(t)
	req := veeamRequest()
	req.Warm = true
	if _, _, err := vh.deps().Propose(context.Background(), req); help.CodeOf(err) != "move-warm-needs-vsphere" {
		t.Fatalf("warm: %v", err)
	}
	delete(vh.env, "VBR_URL")
	delete(vh.env, "VBR_USERNAME")
	delete(vh.env, "VBR_PASSWORD")
	if _, _, err := vh.deps().Propose(context.Background(), veeamRequest()); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("no VBR: %v", err)
	}
}

func TestProposeVeeamUnknownMachine(t *testing.T) {
	vh := newVeeamHarness(t)
	req := veeamRequest()
	req.VM = "nobody"
	if _, _, err := vh.deps().Propose(context.Background(), req); help.CodeOf(err) != "no-restore-points" {
		t.Fatalf("err = %v", err)
	}
}

func TestBackupsAndRestorePointsListFromVBR(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.backup.scans["rp-1"] = true
	d := vh.deps()
	vms, err := d.Backups(context.Background(), "")
	if err != nil || len(vms) != 1 || vms[0].Name != "web01" {
		t.Fatalf("%+v %v", vms, err)
	}
	views, err := d.RestorePoints(context.Background(), "", "web01")
	if err != nil || len(views) != 2 {
		t.Fatalf("%+v %v", views, err)
	}
	if views[0].ID != "rp-2" || views[0].Scanned || views[1].ID != "rp-1" || !views[1].Scanned {
		t.Fatalf("%+v", views)
	}
	delete(vh.env, "VBR_URL")
	delete(vh.env, "VBR_USERNAME")
	delete(vh.env, "VBR_PASSWORD")
	if _, err := d.Backups(context.Background(), ""); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("no VBR: %v", err)
	}
	if _, err := d.RestorePoints(context.Background(), "", "web01"); help.CodeOf(err) != "source-not-configured" {
		t.Fatalf("no VBR: %v", err)
	}
}

func TestRedactsVBRPassword(t *testing.T) {
	t.Setenv("VBR_PASSWORD", secretVBR)
	t.Setenv("GOVC_PASSWORD", secretPW)
	t.Setenv("IC_API_KEY", secretKey)
	got := SecretFilter(os.Getenv, nil)("login " + secretVBR + " key " + secretKey)
	if strings.Contains(got, secretVBR) || strings.Contains(got, secretKey) || !strings.Contains(got, "****") {
		t.Fatalf("log line not redacted: %q", got)
	}
}

func TestCancelFromRecordOfAVeeamMoveNeedsNoVCenter(t *testing.T) {
	vh := newVeeamHarness(t)
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold, Backup: &plan.Backup{Machine: "web01"}, Target: plan.Target{Region: "eu-de"}}
	saveRecord(t, vh.dir, store.Record{ID: "v1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
	d := vh.deps()
	var tidied bool
	d.NewVeeamEngine = func(bk engine.Backup, _ vpc.Client, _ *store.FileStore) Mover {
		if bk == nil {
			t.Error("the tidy of a Veeam move was given no VBR to withdraw the publish")
		}
		vh.veeamEngines++
		return tidyMover{onTidy: func() { tidied = true }}
	}
	rec, err := d.CancelFromRecord(context.Background(), "v1", func(string) {})
	if err != nil || !tidied || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("rec %+v err %v tidied %v", rec.Outcome, err, tidied)
	}
	if vh.vcenterLogins != 0 || vh.vsphereEngine != 0 {
		t.Fatal("ending a Veeam move touched vCenter")
	}
	// with no VBR settings the move is not ended, and the error says why
	delete(vh.env, "VBR_URL")
	delete(vh.env, "VBR_USERNAME")
	delete(vh.env, "VBR_PASSWORD")
	saveRecord(t, vh.dir, store.Record{ID: "v2", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
	_, err = d.CancelFromRecord(context.Background(), "v2", func(string) {})
	if help.CodeOf(err) != "move-cancel-failed" || !strings.Contains(err.Error(), "VBR_URL") {
		t.Fatalf("err = %v", err)
	}
}

type tidyMover struct {
	Mover
	onTidy func()
}

func (m tidyMover) Tidy(context.Context, string) error { m.onTidy(); return nil }

// Resume is how a Veeam record is ended from its record: the engine tidies it and marks it cancelled.
func (m tidyMover) Resume(_ context.Context, id string, _ engine.Options) (store.Record, error) {
	m.onTidy()
	return store.Record{ID: id, Outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}}, nil
}

func TestReleaseOfAVeeamRecordWithdrawsItsPublish(t *testing.T) {
	vh := newVeeamHarness(t)
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold, Backup: &plan.Backup{Machine: "web01"}, Target: plan.Target{Region: "eu-de"}}
	saveRecord(t, vh.dir, store.Record{ID: "v1", Plan: p, Outcome: store.Outcome{Status: store.StatusFailed, FailedStep: "10-confirm"},
		Ledger: store.Ledger{Entries: []store.Entry{{Type: "vbr-publish", Name: "v2v-v1-publish", ID: "mount-1", State: store.EntryCreated}}}})
	d := vh.deps()
	var unpublished []string
	vh.backup.Backup = unpublishRecorder{&unpublished}
	d.NewVeeamEngine = func(bk engine.Backup, v vpc.Client, st *store.FileStore) Mover {
		return engine.New(engine.Deps{Backup: bk, VPC: v, Store: st})
	}
	if err := d.Release(context.Background(), "v1"); err != nil {
		t.Fatal(err)
	}
	if len(unpublished) != 1 || unpublished[0] != "mount-1" {
		t.Fatalf("unpublished %v", unpublished)
	}
	if vh.vsphereEngine != 0 {
		t.Fatal("releasing a Veeam record built a vSphere engine")
	}
}

type unpublishRecorder struct{ ids *[]string }

func (u unpublishRecorder) RestorePointDisks(context.Context, string) ([]vbr.Disk, error) {
	return nil, nil
}
func (u unpublishRecorder) Publish(context.Context, string, string, []string, string) (string, error) {
	return "", nil
}
func (u unpublishRecorder) WaitMounted(context.Context, string, time.Duration) (vbr.Mount, error) {
	return vbr.Mount{}, nil
}
func (u unpublishRecorder) Unpublish(_ context.Context, id string) error {
	*u.ids = append(*u.ids, id)
	return nil
}

func TestVCenterSetIgnoresBlankSpaces(t *testing.T) {
	vh := newVeeamHarness(t)
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		vh.env[n] = "  "
	}
	if vh.deps().vcenterSet() {
		t.Fatal("blank settings count as set")
	}
}

// resumeMover is a Veeam engine that ends a record through Resume; a Tidy call fails the test.
type resumeMover struct {
	Mover
	t        *testing.T
	locked   *bool
	resumed  *bool
	outcome  store.Outcome
	resumeOK error
}

func (m resumeMover) Resume(_ context.Context, id string, _ engine.Options) (store.Record, error) {
	if !*m.locked {
		m.t.Error("the record was ended without the move's lock")
	}
	*m.resumed = true
	return store.Record{ID: id, Outcome: m.outcome}, m.resumeOK
}

func (m resumeMover) Tidy(context.Context, string) error {
	m.t.Error("a Veeam record was tidied instead of ended by the Veeam rule")
	return nil
}

func TestCancelFromRecordEndsAVeeamMoveThroughResumeUnderTheLock(t *testing.T) {
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold, Backup: &plan.Backup{Machine: "web01"}, Target: plan.Target{Region: "eu-de"}}
	for _, tc := range []struct {
		name    string
		outcome store.Outcome
		wantErr string
	}{
		{"cancelled before confirm", store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, ""},
		{"finished after confirm", store.Outcome{Status: store.StatusSucceeded}, ""},
		{"still running", store.Outcome{Status: store.StatusRunning}, "move-cancel-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vh := newVeeamHarness(t)
			saveRecord(t, vh.dir, store.Record{ID: "v1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
			d := vh.deps()
			var locked, resumed bool
			d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
			d.NewVeeamEngine = func(bk engine.Backup, _ vpc.Client, _ *store.FileStore) Mover {
				if bk == nil {
					t.Error("the Veeam engine was given no VBR")
				}
				return resumeMover{t: t, locked: &locked, resumed: &resumed, outcome: tc.outcome}
			}
			rec, err := d.CancelFromRecord(context.Background(), "v1", func(string) {})
			if !resumed || help.CodeOf(err) != tc.wantErr {
				t.Fatalf("resumed %v err %v", resumed, err)
			}
			if rec.Outcome.Status != tc.outcome.Status {
				t.Fatalf("record %+v", rec.Outcome)
			}
			if vh.vcenterLogins != 0 || vh.vsphereEngine != 0 {
				t.Fatal("ending a Veeam move touched vCenter")
			}
		})
	}
	t.Run("a live process holds the lock", func(t *testing.T) {
		vh := newVeeamHarness(t)
		saveRecord(t, vh.dir, store.Record{ID: "v1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
		d := vh.deps()
		d.Locks.Lock = func(string, int) (func(), error) { return nil, errors.New("held") }
		d.NewVeeamEngine = func(engine.Backup, vpc.Client, *store.FileStore) Mover {
			return resumeMover{t: t, locked: new(bool), resumed: new(bool)}
		}
		if _, err := d.CancelFromRecord(context.Background(), "v1", func(string) {}); help.CodeOf(err) != "move-already-running" {
			t.Fatalf("err = %v", err)
		}
	})
}

// source-not-configured names its own subject: a plan says it is a Veeam plan, a listing does not (#122).
func TestSourceNotConfiguredWordingFitsTheCaller(t *testing.T) {
	vh := newVeeamHarness(t)
	d := vh.deps()
	delete(vh.env, "VBR_URL")
	delete(vh.env, "VBR_USERNAME")
	delete(vh.env, "VBR_PASSWORD")
	_, err := d.Backups(context.Background(), "")
	if help.CodeOf(err) != "source-not-configured" || strings.Contains(err.Error(), "plan") {
		t.Fatalf("a listing: %v", err)
	}
	if _, err = d.RestorePoints(context.Background(), "", "web01"); help.CodeOf(err) != "source-not-configured" || strings.Contains(err.Error(), "plan") {
		t.Fatalf("a listing: %v", err)
	}
	_, err = d.Prepare(context.Background(), kindPlan(plan.SourceVeeam), nil)
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "Veeam plan") {
		t.Fatalf("a Veeam plan: %v", err)
	}
	if _, _, err = d.Propose(context.Background(), veeamRequest()); help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "Veeam plan") {
		t.Fatalf("proposing a plan: %v", err)
	}
}

// A server that names a worker image needs no Ubuntu 24.04 image in the region's list.
func TestProposeVeeamUsesServerWorkerImage(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.vpc.images = []vpc.Image{{Name: "ibm-windows-server-2022-amd64-1", OS: "windows"}}
	vh.vpc.minGB = map[string]int{"v2v-x-worker-image": 100}
	if _, _, err := vh.deps().Propose(context.Background(), veeamRequest()); help.CodeOf(err) != "plan-no-image-found" {
		t.Fatalf("without the setting: %v", err)
	}
	vh.env["V2V_WORKER_IMAGE"] = "v2v-x-worker-image"
	req := veeamRequest()
	req.WorkerBootGB = 30
	p, _, err := vh.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Worker.Image != "v2v-x-worker-image" || !p.Worker.Prebuilt || p.Worker.BootGB != 100 {
		t.Fatalf("worker %+v", p.Worker)
	}
}

func messageCodes(ms []help.Message) map[string]bool {
	codes := map[string]bool{}
	for _, m := range ms {
		codes[m.Code] = true
	}
	return codes
}

// A Veeam plan with only the machine, the subnet and the profile (#142): the boot disk is the largest, the stock image
// and the worker image come from the region's image list, and the plan says which of these it assumed.
func TestProposeVeeamPicksTheBootDiskAndTheImagesWhenNoneAreGiven(t *testing.T) {
	vh := newVeeamHarness(t)
	req := ProposeRequest{Source: plan.SourceVeeam, VM: "web01", Subnet: "sn-1", Profile: "bx2-2x8"}
	p, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.StockImage != "ibm-ubuntu-24-04-3-minimal-amd64-2" || p.Worker.Image != "ibm-ubuntu-24-04-3-minimal-amd64-2" {
		t.Fatalf("images: stock %q worker %q", p.Target.StockImage, p.Worker.Image)
	}
	var boot []string
	for _, d := range p.Disks {
		if d.Role == plan.RoleBoot {
			boot = append(boot, d.Name)
		}
	}
	if len(boot) != 1 || boot[0] != "disk-b" {
		t.Fatalf("boot disk %v, want the largest, disk-b", boot)
	}
	codes := messageCodes(warns)
	if !codes["plan-veeam-boot-disk-defaulted"] || !codes["plan-veeam-stock-image-assumed"] {
		t.Fatalf("the plan does not say what it assumed: %+v", warns)
	}
	// a stock image the operator gave is not an assumption
	req.StockImage = "ibm-ubuntu-22-04-5-minimal-amd64-1"
	p, warns, err = vh.deps().Propose(context.Background(), req)
	if err != nil || p.Target.StockImage != req.StockImage || messageCodes(warns)["plan-veeam-stock-image-assumed"] {
		t.Fatalf("given image: %v %q %+v", err, p.Target.StockImage, warns)
	}
}

// When the region has no image to choose from, the plan is refused and says which image it could not choose.
func TestProposeVeeamRefusesOnlyWhenNoImageCanBeChosen(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.vpc.images = []vpc.Image{{Name: "ibm-windows-server-2022-full-standard-amd64-43", OS: "Windows Server"}}
	req := ProposeRequest{Source: plan.SourceVeeam, VM: "web01", Subnet: "sn-1", Profile: "bx2-2x8", BootDisk: "disk-a"}
	_, _, err := vh.deps().Propose(context.Background(), req)
	if help.CodeOf(err) != "plan-no-image-found" || !strings.Contains(err.Error(), "Ubuntu") {
		t.Fatalf("no Ubuntu stock image: %v", err)
	}
	req.StockImage = "own-image"
	_, _, err = vh.deps().Propose(context.Background(), req)
	if help.CodeOf(err) != "plan-no-image-found" || !strings.Contains(err.Error(), "worker") {
		t.Fatalf("no worker image: %v", err)
	}
}

// The plan holds the firmware the operator gave, refuses an EFI backup on a second-generation profile, and warns when
// it does not know (#140).
func TestProposeVeeamFirmware(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.backup.rps[0].GuestOSFamily = "Windows"
	vh.vpc.images = []vpc.Image{{Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}, {Name: "ibm-windows-server-2025-full-standard-amd64-19", OS: "Windows Server"}}
	req := veeamRequest()
	req.StockImage, req.Profile = "", "bx2-4x16"

	_, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil || !messageCodes(warns)["plan-veeam-firmware-unknown"] {
		t.Fatalf("unknown firmware: %v %+v", err, warns)
	}
	req.Firmware = "efi"
	if _, _, err := vh.deps().Propose(context.Background(), req); !strings.Contains(fmt.Sprint(err), "third-generation") {
		t.Fatalf("an EFI backup on bx2 must be refused at plan time: %v", err)
	}
	req.Profile = "bx3d-4x20"
	p, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil || p.Guest.Firmware != "efi" || messageCodes(warns)["plan-veeam-firmware-unknown"] {
		t.Fatalf("efi on bx3d: %v %q %+v", err, p.Guest.Firmware, warns)
	}
	req.Firmware = "uefi"
	if _, _, err := vh.deps().Propose(context.Background(), req); !strings.Contains(fmt.Sprint(err), "uefi") {
		t.Fatalf("a firmware that is not bios or efi: %v", err)
	}
}

func TestProposeVSphereRefusesAFirmware(t *testing.T) {
	req := proposeRequest()
	req.Firmware = "efi"
	if _, _, err := newHarness(t).deps().Propose(context.Background(), req); help.CodeOf(err) != "plan-firmware-veeam-only" {
		t.Fatalf("err = %v", err)
	}
}

// With --firmware bios and no profile the plan takes a second-generation profile, which boots every BIOS layout
// (#140); it warns of nothing about firmware. With no second-generation profile that fits, it takes a third-generation one.
func TestProposeVeeamBIOSWithoutAProfileTakesASecondGenerationOne(t *testing.T) {
	vh := newVeeamHarness(t)
	req := veeamRequest()
	req.Profile, req.Firmware = "", "bios"
	p, warns, err := vh.deps().Propose(context.Background(), req)
	if err != nil || p.Target.Profile != "bx2-4x16" {
		t.Fatalf("%v %q", err, p.Target.Profile)
	}
	if messageCodes(warns)["plan-veeam-bios-on-gen3"] || !messageCodes(warns)["plan-veeam-profile-defaulted"] {
		t.Fatalf("messages %+v", warns)
	}
	req.Profile = "bx3d-4x20"
	if _, warns, err = vh.deps().Propose(context.Background(), req); err != nil || !messageCodes(warns)["plan-veeam-bios-on-gen3"] {
		t.Fatalf("bios on a given gen3 profile: %v %+v", err, warns)
	}
}

// VBR records a clean inline scan only in the restore point's malwareStatus (issue 144). A point is scanned when that
// status is Clean, Infected or Suspicious, or when an antivirus scan gave a verdict; NotScanned, Unknown, nothing and
// any other value mean it was not scanned.
func TestRestorePointsCountAnInlineScanFromMalwareStatus(t *testing.T) {
	vh := newVeeamHarness(t)
	at := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	want := map[string]bool{"rp-clean": true, "rp-infected": true, "rp-suspicious": true, "rp-notscanned": false, "rp-unknown": false, "rp-empty": false, "rp-other": false, "rp-av": true}
	status := map[string]string{"rp-clean": "Clean", "rp-infected": "Infected", "rp-suspicious": "Suspicious", "rp-notscanned": "NotScanned", "rp-unknown": "Unknown", "rp-empty": "", "rp-other": "Quarantined", "rp-av": "NotScanned"}
	vh.backup.rps = nil
	for id, s := range status {
		vh.backup.rps = append(vh.backup.rps, vbr.RestorePoint{ID: id, Name: "web01", Type: "Full", MalwareStatus: s, CreationTime: at})
	}
	vh.backup.scans["rp-av"] = true
	views, err := vh.deps().RestorePoints(context.Background(), "", "web01")
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != len(want) {
		t.Fatalf("%d views", len(views))
	}
	for _, v := range views {
		if v.Scanned != want[v.ID] {
			t.Errorf("%s (%q): scanned %v, want %v", v.ID, v.MalwareStatus, v.Scanned, want[v.ID])
		}
	}
}

func TestProposeVeeamCleanInlineScanHasNoUnscannedWarning(t *testing.T) {
	vh := newVeeamHarness(t)
	vh.backup.rps[0].MalwareStatus = "Clean"
	p, warns, err := vh.deps().Propose(context.Background(), veeamRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Backup.RestorePoint.Scanned {
		t.Fatalf("a Clean point was not counted as scanned: %+v", p.Backup.RestorePoint)
	}
	for _, w := range warns {
		if w.Code == "restore-point-unscanned" {
			t.Fatalf("unscanned warning for a Clean point: %+v", warns)
		}
	}
}

// A Veeam request's SSH key is the new server's key too (#193).
func TestProposeVeeamPutsTheRequestsSSHKeyOnTheNewServer(t *testing.T) {
	vh := newVeeamHarness(t)
	req := veeamRequest()
	req.SSHKey = "ops-rsa"
	p, _, err := vh.deps().Propose(context.Background(), req)
	if err != nil || p.Target.SSHKey != "ops-rsa" {
		t.Fatalf("ssh key %q %v", p.Target.SSHKey, err)
	}
}
