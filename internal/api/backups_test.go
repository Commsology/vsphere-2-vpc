package api

import (
	"context"
	"errors"
	"net/http"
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

// fakeVBR is VBR as the listings and a proposal see it. A non-nil err is what every call answers, as a VBR error
// that quotes its login would.
type fakeVBR struct {
	engine.Backup
	err   error
	rps   []vbr.RestorePoint
	disks []vbr.Disk
	scans map[string]bool
}

func (f *fakeVBR) VMs(context.Context) ([]vbr.VM, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []vbr.VM{{Name: "web01", Platform: "VMware", RestorePoints: len(f.rps)}}, nil
}

func (f *fakeVBR) RestorePoints(context.Context, vbr.RestorePointFilter) ([]vbr.RestorePoint, error) {
	return f.rps, f.err
}

func (f *fakeVBR) RestorePointDisks(context.Context, string) ([]vbr.Disk, error) {
	return f.disks, f.err
}

func (f *fakeVBR) FinishedScans(context.Context) (map[string]bool, error) { return f.scans, f.err }

// withVBR gives the environment VBR settings and a fake VBR, and rebuilds the handler. The runner keeps the
// settings it was made with; these tests do not start a Veeam move.
func (e *env) withVBR() *fakeVBR {
	older, newer := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC), time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	f := &fakeVBR{
		rps: []vbr.RestorePoint{
			{ID: "rp-1", Name: "web01", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "Clean", CreationTime: older},
			{ID: "rp-2", Name: "web01", Type: "Increment", GuestOSFamily: "Linux", MalwareStatus: "NotScanned", CreationTime: newer},
			{ID: "rp-x", Name: "other", Type: "Full", GuestOSFamily: "Linux", MalwareStatus: "Clean", CreationTime: older},
		},
		disks: []vbr.Disk{{Name: "disk-a", Capacity: 40 * gib}, {Name: "disk-b", Capacity: 100 * gib}},
		scans: map[string]bool{"rp-1": true},
	}
	env := map[string]string{"VBR_URL": "https://vbr.example:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": secretVBR}
	for k, v := range testEnv {
		env[k] = v
	}
	e.deps.Moves.Getenv = func(k string) string { return env[k] }
	e.deps.Moves.NewBackup = func(vbr.Config) (engine.Backup, error) { return f, nil }
	e.h = New(e.deps)
	return f
}

func TestVeeamListingsNeedLogin(t *testing.T) {
	e := newEnv(t, 0)
	e.withVBR()
	for _, path := range []string{"/vbr/vms", "/vbr/vms/web01/restore-points"} {
		if rec := call(e.h, "GET", path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with no header: %d", path, rec.Code)
		}
		if rec := call(e.h, "GET", path, "", "Bearer outsider"); rec.Code != http.StatusForbidden {
			t.Errorf("%s for an outsider: %d", path, rec.Code)
		}
		if rec := get(e.h, path); rec.Code != http.StatusOK {
			t.Errorf("%s with a login: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestVeeamListingsWithoutVBRSettingsAnswer409(t *testing.T) {
	e := newEnv(t, 0) // the test environment has vCenter settings only
	for _, path := range []string{"/vbr/vms", "/vbr/vms/web01/restore-points"} {
		rec := get(e.h, path)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		body := decodeError(t, rec)
		wantErrorCode(t, body, "source-not-configured")
		if !strings.Contains(body.Error, "VBR_URL") {
			t.Errorf("%s does not name the settings: %s", path, body.Error)
		}
	}
}

func TestVeeamListingsAnswerTheMachinesAndTheirPointsNewestFirst(t *testing.T) {
	e := newEnv(t, 0)
	e.withVBR()
	vms := decode[[]vbr.VM](t, get(e.h, "/vbr/vms"))
	if len(vms) != 1 || vms[0].Name != "web01" {
		t.Fatalf("%+v", vms)
	}
	views := decode[[]moves.RestorePointView](t, get(e.h, "/vbr/vms/web01/restore-points"))
	if len(views) != 2 || views[0].ID != "rp-2" || views[0].Scanned || views[1].ID != "rp-1" || !views[1].Scanned {
		t.Fatalf("%+v", views)
	}
}

func TestAMachineWithNoRestorePointsIs404(t *testing.T) {
	e := newEnv(t, 0)
	e.withVBR()
	rec := get(e.h, "/vbr/vms/nobody/restore-points")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := decodeError(t, rec)
	wantErrorCode(t, body, "no-restore-points")
	if !strings.Contains(body.Error, "nobody") {
		t.Fatalf("the machine is not named: %s", body.Error)
	}
}

func TestAVBRFailureIs502AndHidesThePassword(t *testing.T) {
	e := newEnv(t, 0)
	f := e.withVBR()
	f.err = errors.New("login to https://svc:" + secretVBR + "@vbr.example:9419 failed")
	for _, path := range []string{"/vbr/vms", "/vbr/vms/web01/restore-points"} {
		rec := get(e.h, path)
		if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), secretVBR) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		wantErrorCode(t, decodeError(t, rec), "vbr-request-failed")
	}
}

func TestProposeVeeamThroughAPISavesPlan(t *testing.T) {
	e := newEnv(t, 0)
	e.withVBR()
	body := `{"source":"veeam","vm":"web01","subnet":"sn-1","profile":"bx2-2x8","restorePoint":"latest-full","bootDisk":"disk-a","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2"}`
	rec := post(e.h, "/plans", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := decode[store.SavedPlan](t, rec)
	if got.Plan.SourceKind() != plan.SourceVeeam || got.Plan.Mode != plan.ModeCold || got.Plan.Backup == nil ||
		got.Plan.Backup.Machine != "web01" || got.Plan.Backup.RestorePoint.ID != "rp-1" {
		t.Fatalf("plan %+v", got.Plan)
	}
	if saved, err := e.st.LoadPlan(got.ID); err != nil || saved.Plan.Backup == nil {
		t.Fatalf("saved plan %+v: %v", saved, err)
	}
	// a Veeam plan is cold only
	rec = post(e.h, "/plans", strings.Replace(body, `"source"`, `"warm":true,"source"`, 1))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("warm: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "move-warm-needs-vsphere")
}

func TestStartWarmVeeamRefusedByAPI(t *testing.T) {
	e := newEnv(t, 0)
	e.withVBR()
	body := `{"source":"veeam","vm":"web01","subnet":"sn-1","profile":"bx2-2x8","bootDisk":"disk-a","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2"}`
	saved := e.proposed(t, body)
	// a cold Veeam plan with a warm request
	rec := post(e.h, "/moves", mustJSON(t, map[string]any{"mode": "warm", "plan": saved.Plan}))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cold plan, warm request: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "plan-veeam-cold-only")
	// a hand-edited Veeam plan whose mode is warm, with a warm request
	edited := saved.Plan
	edited.Mode = plan.ModeWarm
	rec = post(e.h, "/moves", mustJSON(t, map[string]any{"mode": "warm", "plan": edited}))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("warm plan, warm request: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "plan-veeam-cold-only")
	// by saved plan id too
	rec = post(e.h, "/moves", `{"mode":"warm","planId":"`+saved.ID+`"}`)
	wantErrorCode(t, decodeError(t, rec), "plan-veeam-cold-only")
	if recs, _ := e.st.ListRecords(); len(recs) != 0 {
		t.Fatalf("a refused request started %d moves", len(recs))
	}
}
