package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

const secretVBR = "s3cr3t-vbr-password"

// TestPlanDefaultSourceOutputUnchanged: v2v plan without --source writes what it wrote before Veeam existed. The golden
// file is the output of the command as it was before the --source option was added.
func TestPlanDefaultSourceOutputUnchanged(t *testing.T) {
	h := newHarness(t)
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--ip", "10.1.0.20")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "plan_default_source.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Fatalf("output changed:\n%s\nwant:\n%s", out, want)
	}
}

// fakeVBR is VBR as the listings and a Veeam proposal see it.
type fakeVBR struct {
	engine.Backup
	rps   []vbr.RestorePoint
	scans map[string]bool
}

func (f *fakeVBR) VMs(context.Context) ([]vbr.VM, error) {
	return []vbr.VM{{Name: "web01", Platform: "VMware", RestorePoints: len(f.rps), LatestRestorePointID: "rp-2",
		LatestRestorePoint: time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)}}, nil
}
func (f *fakeVBR) RestorePoints(context.Context, vbr.RestorePointFilter) ([]vbr.RestorePoint, error) {
	return f.rps, nil
}
func (f *fakeVBR) RestorePointDisks(context.Context, string) ([]vbr.Disk, error) {
	return []vbr.Disk{{Name: "disk-a", Capacity: 40 << 30}, {Name: "disk-b", Capacity: 100 << 30}}, nil
}
func (f *fakeVBR) FinishedScans(context.Context) (map[string]bool, error) { return f.scans, nil }

// withVBR gives the harness VBR settings and a fake VBR, for the commands that run in this process.
func (h *harness) withVBR() *fakeVBR {
	f := &fakeVBR{
		rps: []vbr.RestorePoint{
			{ID: "rp-1", Name: "web01", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "Clean", CreationTime: time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC)},
			{ID: "rp-2", Name: "web01", Type: "Increment", GuestOSFamily: "Linux", MalwareStatus: "NotScanned", CreationTime: time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)},
		},
		scans: map[string]bool{"rp-1": true},
	}
	h.env = map[string]string{"VBR_URL": "https://vbr.example:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": secretVBR}
	h.newBackup = func(vbr.Config) (engine.Backup, error) { return f, nil }
	return f
}

func TestBackupsListRemoteAndLocal(t *testing.T) {
	// local: this process asks VBR
	h := newHarness(t)
	h.withVBR()
	code, out := h.run("backups", "list")
	if code != 0 || !strings.Contains(out, "web01") || !strings.Contains(out, "rp-2") || strings.Contains(out, secretVBR) {
		t.Fatalf("local list: exit %d: %s", code, out)
	}
	code, out = h.run("backups", "points", "--vm", "web01")
	if code != 0 {
		t.Fatalf("local points: exit %d: %s", code, out)
	}
	i2, i1 := strings.Index(out, "rp-2"), strings.Index(out, "rp-1")
	if i2 < 0 || i1 < 0 || i2 > i1 || !strings.Contains(out, "Not scanned") || !strings.Contains(out, "Scanned") {
		t.Fatalf("local points are not newest first with their scan state: %s", out)
	}
	if code, out = h.run("backups", "points", "--vm", "nobody"); code != 1 || !strings.Contains(out, "no-restore-points") {
		t.Fatalf("unknown machine: exit %d: %s", code, out)
	}
	if code, out = h.run("backups", "points"); code == 0 || !strings.Contains(out, "--vm") {
		t.Fatalf("points without --vm: exit %d: %s", code, out)
	}
	code, out = h.run("backups", "list", "-o", "json")
	var vms []vbr.VM
	if code != 0 || json.Unmarshal([]byte(out), &vms) != nil || len(vms) != 1 {
		t.Fatalf("json list: exit %d: %s", code, out)
	}
	// local with no VBR settings is refused, naming them
	h = newHarness(t)
	if code, out = h.run("backups", "list"); code == 0 || !strings.Contains(out, "VBR_URL") || !strings.Contains(out, "source-not-configured") {
		t.Fatalf("no VBR settings: exit %d: %s", code, out)
	}

	// remote: v2vd answers, and nothing is read in this process
	h = newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/restore-points") {
			jsonAnswer(w, 200, []moves.RestorePointView{{RestorePoint: vbr.RestorePoint{ID: "rp-9", Type: "Full", CreationTime: time.Date(2026, 11, 24, 3, 0, 0, 0, time.UTC)}, Scanned: true}})
			return
		}
		jsonAnswer(w, 200, []vbr.VM{{Name: "remote01", RestorePoints: 3, LatestRestorePointID: "rp-9"}})
	})
	code, out = h.runRaw("backups", "list")
	if code != 0 || !strings.Contains(out, "remote01") {
		t.Fatalf("remote list: exit %d: %s", code, out)
	}
	code, out = h.runRaw("backups", "points", "--vm", "remote01")
	if code != 0 || !strings.Contains(out, "rp-9") || f.called() != "GET /vbr/vms,GET /vbr/vms/remote01/restore-points" {
		t.Fatalf("remote points: exit %d calls %q: %s", code, f.called(), out)
	}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 409, map[string]any{"error": "this is a Veeam plan and v2vd has no VBR settings; set VBR_URL", "next": "set them", "code": "source-not-configured"})
	})
	if code, out = h.runRaw("backups", "list"); code != 1 || !strings.Contains(out, "source-not-configured") {
		t.Fatalf("remote 409: exit %d: %s", code, out)
	}
}

func TestPlanSourceVeeamWritesBackupBlock(t *testing.T) {
	// local
	h := newHarness(t)
	h.withVBR()
	p := filepath.Join(h.dir, "veeam.yaml")
	code, out := h.run("plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--profile", "bx2-2x8",
		"--restore-point", "latest-full", "--boot-disk", "disk-a", "--stock-image", "ibm-ubuntu-24-04-3-minimal-amd64-2", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceKind() != plan.SourceVeeam || got.Mode != plan.ModeCold || got.Backup == nil || got.Backup.Machine != "web01" || got.Backup.RestorePoint.ID != "rp-1" {
		t.Fatalf("plan %+v", got)
	}
	if h.srcCalls != 0 {
		t.Fatal("a Veeam plan logged in to vCenter")
	}
	// the Veeam options are refused for a vSphere plan, and --source names what it accepts
	h = newHarness(t)
	if code, out = h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--restore-point", "latest"); code != 2 || !strings.Contains(out, "plan-vsphere-names-backup") {
		t.Fatalf("a restore point on a vSphere plan: exit %d: %s", code, out)
	}
	if code, out = h.run("plan", "--source", "tape", "--vm", "app01", "--subnet", "sn-1"); code != 2 || !strings.Contains(out, "plan-source-unknown") {
		t.Fatalf("an unknown source: exit %d: %s", code, out)
	}

	// remote: the request carries the Veeam fields, and the file is the plan v2vd proposed
	h = newHarness(t)
	proposed := plan.Plan{Kind: plan.SourceVeeam, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"}, Backup: &plan.Backup{Machine: "web01"}, Target: plan.Target{Region: "eu-de", Name: "web01"}}
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Source != plan.SourceVeeam || req.VM != "web01" || req.RestorePoint != "latest" ||
			req.BootDisk != "largest" || req.MalwareReason != "to inspect it" || req.Profile != "bx2-2x8" {
			t.Errorf("%v %+v", err, req)
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: proposed})
	})
	out2 := filepath.Join(h.dir, "remote.yaml")
	code, text := h.runRaw("plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--profile", "bx2-2x8", "--restore-point", "latest",
		"--boot-disk", "largest", "--malware-reason", "to inspect it", "-o", out2)
	if code != 0 || !strings.Contains(text, "wrote "+out2) {
		t.Fatalf("exit %d: %s", code, text)
	}
	if rp, err := plan.Load(out2); err != nil || rp.Backup == nil {
		t.Fatalf("%+v %v", rp, err)
	}
}

func TestPlanWithoutSourceSendsNoVeeamFields(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		for _, k := range []string{"source", "restorePoint", "bootDisk", "malwareReason"} {
			if raw[k] != "" && raw[k] != nil {
				t.Errorf("%s = %v on a vSphere plan", k, raw[k])
			}
		}
		jsonAnswer(w, 201, store.SavedPlan{ID: "p1", Plan: plan.Plan{Mode: plan.ModeCold}})
	})
	if code, out := h.runRaw("plan", "--vm", "app01", "--subnet", "sn-1"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestStartWarmVeeamRefused(t *testing.T) {
	h := newHarness(t)
	h.withVBR()
	p := filepath.Join(h.dir, "veeam.yaml")
	if code, out := h.run("plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--profile", "bx2-2x8", "--boot-disk", "disk-a", "--stock-image", "ibm-ubuntu-24-04-3-minimal-amd64-2", "-o", p); code != 0 {
		t.Fatalf("plan: exit %d: %s", code, out)
	}
	code, out := h.runRaw("--local", "move", "start", "--warm", p)
	if code != ExitRefused || !strings.Contains(out, "plan-veeam-cold-only") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(h.mover.moved) != 0 {
		t.Fatal("a refused start ran a move")
	}
	// the same refusal in client mode, before v2vd is asked
	f := h.remote(func(w http.ResponseWriter, r *http.Request) { t.Error("v2vd was asked to start a warm Veeam move") })
	if code, out := h.runRaw("move", "start", "--warm", p); code != ExitRefused || !strings.Contains(out, "plan-veeam-cold-only") || f.called() != "" {
		t.Fatalf("remote: exit %d calls %q: %s", code, f.called(), out)
	}
}

func TestCancelOfAVeeamMoveWhoseProcessIsGoneShowsHowItEnded(t *testing.T) {
	h := newHarness(t)
	h.withVBR()
	p := plan.Plan{Version: 1, Kind: plan.SourceVeeam, Mode: plan.ModeCold, Backup: &plan.Backup{Machine: "web01"}, Target: plan.Target{Region: "eu-de"}}
	saveRecord(t, h.dir, store.Record{ID: "v9", Step: "3-present", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
	h.alive = false
	code, out := h.run("move", "cancel", "v9")
	if code != 0 || len(h.mover.tidied) != 0 {
		t.Fatalf("exit %d tidied %v: %s", code, h.mover.tidied, out)
	}
	if !strings.Contains(out, "move v9 failed") || !strings.Contains(out, "failed at step 3-present") {
		t.Fatalf("the outcome of the ended move must be shown:\n%s", out)
	}
	if rec, _ := store.NewFileStore(h.dir).LoadRecord("v9"); rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

func TestPlanFirmwareIsForAVeeamPlanAndIsCheckedAgainstTheProfile(t *testing.T) {
	h := newHarness(t)
	h.withVBR()
	p := filepath.Join(h.dir, "veeam.yaml")
	base := []string{"plan", "--source", "veeam", "--vm", "web01", "--subnet", "sn-1", "--boot-disk", "disk-a", "--stock-image", "ibm-ubuntu-24-04-3-minimal-amd64-2", "-o", p}
	if code, out := h.run(append(base, "--profile", "bx2-2x8", "--firmware", "efi")...); code != 2 || !strings.Contains(out, "plan-efi-needs-gen3") {
		t.Fatalf("efi on a second-generation profile: exit %d: %s", code, out)
	}
	if code, out := h.run(append(base, "--profile", "bx3d-4x20", "--firmware", "efi")...); code != 0 {
		t.Fatalf("efi on a third-generation profile: exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil || got.Guest.Firmware != "efi" {
		t.Fatalf("firmware %q %v", got.Guest.Firmware, err)
	}
	h = newHarness(t)
	if code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--firmware", "efi"); code != 2 || !strings.Contains(out, "plan-firmware-veeam-only") {
		t.Fatalf("firmware on a vSphere plan: exit %d: %s", code, out)
	}
}
