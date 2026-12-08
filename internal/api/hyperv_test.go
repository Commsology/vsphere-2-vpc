package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const (
	hvTestPassword = "s3cr3t-hyperv-password"
	hvTestRoot     = `C:\Hyper-V\Virtual Hard Disks`
)

// fakeHyperVHost is the Hyper-V host of the API tests. A test changes its VM or its error.
type fakeHyperVHost struct {
	vm      hyperv.VM
	list    []hyperv.VMSummary
	listErr error
}

func (f *fakeHyperVHost) DescribeVM(context.Context, string) (hyperv.VM, error) { return f.vm, nil }
func (f *fakeHyperVHost) Stop(context.Context, string, bool, time.Duration) error {
	return nil
}
func (f *fakeHyperVHost) Start(context.Context, string) error { return nil }
func (f *fakeHyperVHost) ListVMs(context.Context) ([]hyperv.VMSummary, error) {
	return f.list, f.listErr
}
func (f *fakeHyperVHost) ShareRoot(context.Context, string) (string, error) { return hvTestRoot, nil }

func hvTestVM(state string) hyperv.VM {
	return hyperv.VM{Name: "web01", ID: "id-1", State: state, Generation: 2, CPUs: 2, MemoryMB: 4096,
		Disks: []hyperv.Disk{{Path: hvTestRoot + `\web01\web01.vhdx`, Format: "vhdx", SizeBytes: 40 * gib, Controller: "SCSI 0", Boot: true}},
		NICs:  []hyperv.NIC{{MAC: "00:15:5d:01:02:03", IPs: []string{"10.1.0.50"}}}}
}

const hvProposeBody = `{"source":"hyperv","vm":"web01","subnet":"sn-1","ip":"10.1.0.20","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2"`

func TestProposeWithSourceHyperVKeepsTheStopChoices(t *testing.T) {
	e := newEnv(t, 0)
	e.hv.vm = hvTestVM("Running")
	rec := post(e.h, "/plans", hvProposeBody+`,"stopSource":true,"allowTurnOff":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	saved := decode[store.SavedPlan](t, rec)
	if saved.Plan.Kind != plan.SourceHyperV || saved.Plan.HyperV == nil || saved.Plan.HyperV.VM != "web01" || !saved.Plan.HyperV.StopSource || !saved.Plan.HyperV.AllowTurnOff {
		t.Fatalf("plan %+v hyperv %+v", saved.Plan.Kind, saved.Plan.HyperV)
	}
	if strings.Contains(rec.Body.String(), hvTestPassword) {
		t.Fatalf("the answer shows the password: %s", rec.Body)
	}
}

func TestProposeHyperVRunningVMWithoutStopSourceIsRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.hv.vm = hvTestVM("Running")
	rec := post(e.h, "/plans", hvProposeBody+`}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "hyperv-vm-running") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestHyperVVMListAnswersNameStateAndGeneration(t *testing.T) {
	e := newEnv(t, 0)
	e.hv.list = []hyperv.VMSummary{{Name: "web02", ID: "b", State: "Running", Generation: 1}, {Name: "web01", ID: "a", State: "Off", Generation: 2}}
	rec := get(e.h, "/hyperv/vms")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode[[]map[string]any](t, rec)
	if len(got) != 2 || got[0]["name"] != "web01" || got[0]["state"] != "Off" || got[0]["generation"] != 2.0 || got[1]["name"] != "web02" {
		t.Fatalf("list %v", got)
	}
}

func TestHyperVVMListWithNoVMsIsAnEmptyList(t *testing.T) {
	e := newEnv(t, 0)
	rec := get(e.h, "/hyperv/vms")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestHyperVVMListRefusesCleanlyWhenHyperVIsNotConfigured(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.Moves.Getenv = func(k string) string {
		if strings.HasPrefix(k, "HYPERV_") {
			return ""
		}
		return testEnv[k]
	}
	e.h = New(e.deps)
	rec := get(e.h, "/hyperv/vms")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "source-not-configured")
	if !strings.Contains(rec.Body.String(), "HYPERV_URL") {
		t.Fatalf("the answer does not name the settings: %s", rec.Body)
	}
}

func TestHyperVVMListFailureIs502AndHidesThePassword(t *testing.T) {
	e := newEnv(t, 0)
	e.hv.listErr = errors.New("winrm to https://Administrator:" + hvTestPassword + "@hv.example failed")
	rec := get(e.h, "/hyperv/vms")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), hvTestPassword) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "hyperv-request-failed")
}

const hvBatch = `{"vms":[{"vm":"web01","source":"hyperv","subnet":"sn-1","ip":"10.1.0.20","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2","stopSource":true}]}`

func TestAHyperVBatchEntryIsCheckedAndStartedByTheBatchPath(t *testing.T) {
	e := newEnv(t, 5)
	e.hv.vm = hvTestVM("Running")
	rec := post(e.h, "/batches/check", hvBatch)
	if rec.Code != http.StatusOK {
		t.Fatalf("check %d %s", rec.Code, rec.Body)
	}
	got := decode[BatchCheck](t, rec)
	if len(got.Entries) != 1 || got.Entries[0].Plan.Kind != plan.SourceHyperV || got.Entries[0].Plan.HyperV == nil || !got.Entries[0].Plan.HyperV.StopSource {
		t.Fatalf("entries %+v", got.Entries)
	}
	rec = post(e.h, "/batches", hvBatch)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start %d %s", rec.Code, rec.Body)
	}
	id := decode[struct{ ID string }](t, rec).ID
	v := waitBatch(t, e, id, func(v runner.View) bool { return v.Entries[0].MoveID != "" })
	if v.Entries[0].State != "started" {
		t.Fatalf("entry %+v", v.Entries[0])
	}
}
