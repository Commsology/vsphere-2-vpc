package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const ocTestToken = "sha256~s3cr3t-cluster-token"

// fakeOCPVCluster is the OpenShift cluster of the API tests. A test changes its VM, list or error.
type fakeOCPVCluster struct {
	vm      ocpv.VM
	list    []ocpv.VMSummary
	listErr error
	asked   [][2]string
}

func (f *fakeOCPVCluster) DescribeVM(_ context.Context, ns, name string) (ocpv.VM, error) {
	f.asked = append(f.asked, [2]string{ns, name})
	return f.vm, nil
}
func (f *fakeOCPVCluster) ListVMs(_ context.Context, ns string) ([]ocpv.VMSummary, error) {
	f.asked = append(f.asked, [2]string{ns, ""})
	return f.list, f.listErr
}
func (f *fakeOCPVCluster) Stop(context.Context, string, string, bool) error { return nil }
func (f *fakeOCPVCluster) WaitStopped(context.Context, string, string, time.Duration) error {
	return nil
}
func (f *fakeOCPVCluster) Start(context.Context, string, string, string, bool) error  { return nil }
func (f *fakeOCPVCluster) CreateExport(context.Context, string, string, string) error { return nil }
func (f *fakeOCPVCluster) WaitExportReady(context.Context, string, string, time.Duration) error {
	return nil
}
func (f *fakeOCPVCluster) ExportLinks(context.Context, string, string) (ocpv.ExportLinks, error) {
	return ocpv.ExportLinks{}, nil
}
func (f *fakeOCPVCluster) DeleteExport(context.Context, string, string) error { return nil }

func ocTestVM(status string) ocpv.VM {
	return ocpv.VM{Namespace: "v2v-b17", Name: "web01", Status: status, RunStrategy: "Halted", Firmware: "efi", CPUs: 2, MemoryMB: 4096,
		Disks: []ocpv.Disk{{Name: "rootdisk", Kind: ocpv.KindDataVolume, Claim: "web01-root", SizeBytes: 40 * gib, BootOrder: 1}},
		NICs:  []ocpv.NIC{{Name: "default", MAC: "02:ab:cd:00:00:01", IPs: []string{"10.1.0.50"}}}}
}

const ocProposeBody = `{"source":"ocpv","namespace":"v2v-b17","vm":"web01","subnet":"sn-1","ip":"10.1.0.20","stockImage":"ibm-ubuntu-24-04-3-minimal-amd64-2"`

func TestProposeWithSourceOCPVKeepsTheNamespaceAndStopChoice(t *testing.T) {
	e := newEnv(t, 0)
	e.oc.vm = ocTestVM("Running")
	rec := post(e.h, "/plans", ocProposeBody+`,"stopSource":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	saved := decode[store.SavedPlan](t, rec)
	if saved.Plan.Kind != plan.SourceOCPV || saved.Plan.OCPV == nil || saved.Plan.OCPV.Namespace != "v2v-b17" || saved.Plan.OCPV.VM != "web01" || !saved.Plan.OCPV.StopSource {
		t.Fatalf("plan %+v ocpv %+v", saved.Plan.Kind, saved.Plan.OCPV)
	}
	if strings.Contains(rec.Body.String(), ocTestToken) {
		t.Fatalf("the answer shows the token: %s", rec.Body)
	}
}

func TestProposeOCPVRunningVMWithoutStopSourceIsRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.oc.vm = ocTestVM("Running")
	rec := post(e.h, "/plans", ocProposeBody+`}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestOCPVVMListAnswersNameStateAndFirmware(t *testing.T) {
	e := newEnv(t, 0)
	e.oc.list = []ocpv.VMSummary{{Name: "web02", Status: "Running", Firmware: "bios"}, {Name: "web01", Status: "Stopped", Firmware: "efi"}}
	rec := get(e.h, "/ocpv/vms?namespace=v2v-b17")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode[[]map[string]any](t, rec)
	if len(got) != 2 || got[0]["name"] != "web01" || got[0]["state"] != "Stopped" || got[0]["firmware"] != "efi" || got[1]["name"] != "web02" || got[1]["firmware"] != "bios" {
		t.Fatalf("list %v", got)
	}
	if e.oc.asked[0][0] != "v2v-b17" {
		t.Fatalf("asked %v", e.oc.asked)
	}
}

func TestOCPVVMListWithNoVMsIsAnEmptyList(t *testing.T) {
	e := newEnv(t, 0)
	rec := get(e.h, "/ocpv/vms?namespace=v2v-b17")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestOCPVVMListRefusesANamespaceThatIsNotAName(t *testing.T) {
	e := newEnv(t, 0)
	for _, q := range []string{"", "?namespace=", "?namespace=..%2Fx", "?namespace=UPPER"} {
		rec := get(e.h, "/ocpv/vms"+q)
		if rec.Code == http.StatusOK || rec.Code >= 500 {
			t.Fatalf("%q: %d %s", q, rec.Code, rec.Body)
		}
	}
	if len(e.oc.asked) != 0 {
		t.Fatalf("the cluster was asked %v", e.oc.asked)
	}
}

func TestOCPVVMListRefusesCleanlyWhenOpenShiftIsNotConfigured(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.Moves.Getenv = func(k string) string {
		if strings.HasPrefix(k, "OCPV_") {
			return ""
		}
		return testEnv[k]
	}
	e.h = New(e.deps)
	rec := get(e.h, "/ocpv/vms?namespace=v2v-b17")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "source-not-configured")
	if !strings.Contains(rec.Body.String(), "OCPV_API_URL") {
		t.Fatalf("the answer does not name the settings: %s", rec.Body)
	}
}

func TestOCPVVMListFailureIs502AndHidesTheToken(t *testing.T) {
	e := newEnv(t, 0)
	e.oc.listErr = errors.New("GET https://api.sno.example:6443 with Bearer " + ocTestToken + " failed")
	rec := get(e.h, "/ocpv/vms?namespace=v2v-b17")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), ocTestToken) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "ocpv-request-failed")
}
