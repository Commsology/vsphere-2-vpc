package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func TestProposeSavesPlanAndReturnsLocation(t *testing.T) {
	e := newEnv(t, 0)
	rec := post(e.h, "/plans", proposeBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := decode[store.SavedPlan](t, rec)
	if got.ID == "" || rec.Header().Get("Location") != Prefix+"/plans/"+got.ID {
		t.Fatalf("id %q Location %q", got.ID, rec.Header().Get("Location"))
	}
	if got.CreatedBy != "neil@example.com (IBMid-1)" || got.Created.IsZero() {
		t.Fatalf("created by %q at %v", got.CreatedBy, got.Created)
	}
	// the request named no region: Propose fills the default, and the API does not
	if got.Plan.Target.Region != "eu-de" || got.Plan.Target.Name != "app-01" || got.Plan.Worker.Profile != "bx2-4x16" {
		t.Fatalf("plan %+v", got.Plan)
	}
	saved, err := e.st.LoadPlan(got.ID)
	if err != nil || saved.Plan.Target.Name != "app-01" {
		t.Fatalf("saved plan %+v: %v", saved, err)
	}
	if list := decode[[]store.SavedPlan](t, get(e.h, "/plans")); len(list) != 1 || list[0].ID != got.ID {
		t.Fatalf("list %+v", list)
	}
	if one := decode[store.SavedPlan](t, get(e.h, "/plans/"+got.ID)); one.ID != got.ID {
		t.Fatalf("get %+v", one)
	}
}

func TestListOfNoPlansIsAnEmptyList(t *testing.T) {
	e := newEnv(t, 0)
	if body := strings.TrimSpace(get(e.h, "/plans").Body.String()); body != "[]" {
		t.Fatalf("%q", body)
	}
	if body := strings.TrimSpace(get(e.h, "/moves").Body.String()); body != "[]" {
		t.Fatalf("%q", body)
	}
}

func TestProposeRefusalIs422WithEveryReasonAndSavesNothing(t *testing.T) {
	e := newEnv(t, 0)
	rec := post(e.h, "/plans", `{"vm":"app01","subnet":"sn-1","ip":"192.168.9.9"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := decodeError(t, rec)
	if len(body.Refusals) == 0 || body.Refusals[0].Code != "ip-outside-subnet" || body.Code != "ip-outside-subnet" {
		t.Fatalf("%+v", body)
	}
	if list, _ := e.st.ListPlans(); len(list) != 0 {
		t.Fatalf("a refused plan was saved: %+v", list)
	}
}

func TestProposeRefusesAnUnknownField(t *testing.T) {
	e := newEnv(t, 0)
	rec := post(e.h, "/plans", `{"vm":"app01","subnet":"sn-1","colour":"red"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	wantErrorCode(t, decodeError(t, rec), "request-body-invalid")
}

func TestCheckPlanSavesNothing(t *testing.T) {
	e := newEnv(t, 0)
	p := e.proposed(t, proposeBody)
	before, _ := e.st.ListPlans()
	rec := post(e.h, "/plans/check", mustJSON(t, p.Plan))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"warnings"`) {
		t.Fatalf("no warnings field: %s", rec.Body)
	}
	if after, _ := e.st.ListPlans(); len(after) != len(before) {
		t.Fatalf("check saved %d plans", len(after)-len(before))
	}
	if recs, _ := e.st.ListRecords(); len(recs) != 0 {
		t.Fatalf("check started %d moves", len(recs))
	}
	p.Plan.Target.IP = "192.168.9.9"
	rec = post(e.h, "/plans/check", mustJSON(t, p.Plan))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "ip-outside-subnet")
}

func TestAPlanThatIsNotThereIs404(t *testing.T) {
	e := newEnv(t, 0)
	rec := get(e.h, "/plans/nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	wantErrorCode(t, decodeError(t, rec), "plan-not-found")
}

func TestAProposeErrorThatQuotesTheVCenterPasswordIsShownRedacted(t *testing.T) {
	e := newEnv(t, 0)
	e.src.findErr = help.Errorf("vm-not-found", "app01", "login to https://admin:"+secretPW+"@vc/sdk failed")
	rec := post(e.h, "/plans", proposeBody)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), secretPW) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "vm-not-found")
}
