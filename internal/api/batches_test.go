package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
)

const oneVM = `{"vms":[{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20","wave":2}]}`

// inlinePlan is a proposed plan made a different move by name and VM, as a command line sends one it read from a file.
func (e *env) inlinePlan(t *testing.T, mode, name, moref string) plan.Plan {
	t.Helper()
	p := e.proposed(t, proposeBody).Plan
	p.Mode, p.Target.Name, p.VM.MoRef, p.VM.Name, p.Target.IP = mode, name, moref, name, ""
	if mode == plan.ModeWarm {
		w := plan.WarmSettings{}.WithDefaults()
		p.Warm = &w
	}
	return p
}

func planBatch(t *testing.T, plans map[string]plan.Plan, order ...string) string {
	t.Helper()
	var vms []map[string]any
	for _, path := range order {
		vms = append(vms, map[string]any{"plan": path})
	}
	b, err := json.Marshal(map[string]any{"vms": vms, "plans": plans})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitBatch(t *testing.T, e *env, id string, ok func(runner.View) bool) runner.View {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec := get(e.h, "/batches/"+id)
		v := decode[runner.View](t, rec)
		if rec.Code == http.StatusOK && ok(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("the batch never reached the wanted state: %s", rec.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBatchCheckAnswersEveryEntrysPlanAndWarnings(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches/check", oneVM)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode[BatchCheck](t, rec)
	if len(got.Entries) != 1 {
		t.Fatalf("entries %+v", got)
	}
	en := got.Entries[0]
	if en.Index != 1 || en.VM != "app01" || en.Wave != 2 || en.Mode != plan.ModeCold || en.Plan.VM.MoRef != "vm-9" || en.Plan.Target.IP != "10.1.0.20" || en.Warnings == nil {
		t.Fatalf("entry %+v", en)
	}
	if got := decode[[]runner.View](t, get(e.h, "/batches")); len(got) != 0 {
		t.Fatalf("a check started a batch: %+v", got)
	}
}

func TestBatchCheckListsEveryReasonOfEveryRefusedEntry(t *testing.T) {
	e := newEnv(t, 5)
	e.src.findErr = nil
	rec := post(e.h, "/batches/check", `{"vms":[{"vm":"app01","subnet":"sn-1","profile":"no-such-profile","name":"a1"},{"vm":"app01","subnet":"sn-1"},{"vm":"app01","subnet":"sn-1","profile":"no-such-profile","name":"a3"},{"vm":"app01","subnet":"sn-1"}]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := decodeError(t, rec)
	var entries, dup int
	for _, r := range body.Refusals {
		switch r.Code {
		case "batch-entry-refused":
			entries++
		case "batch-duplicate-vm", "batch-duplicate-target":
			dup++
		}
	}
	if entries != 2 || dup < 1 {
		t.Fatalf("refusals %+v", body.Refusals)
	}
	for _, want := range []string{"entry 1 (app01)", "entry 3 (app01)"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no reason names %q: %s", want, rec.Body)
		}
	}
}

func TestBatchRefusesAnEmptyBatchAndAnUnknownField(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches/check", `{"vms":[]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "batch-invalid")
	if rec := post(e.h, "/batches/check", `{"vms":[{"vm":"app01","colour":"red"}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", rec.Code, rec.Body)
	}
}

func TestAPIRefusesAPlanFileButTakesTheSamePlanInline(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches/check", `{"vms":[{"plan":"web01.yaml"}]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a plan path: %d %s", rec.Code, rec.Body)
	}
	body := decodeError(t, rec)
	if len(body.Refusals) != 1 || body.Refusals[0].Code != "batch-entry-refused" || !strings.Contains(rec.Body.String(), "command line") {
		t.Fatalf("%+v", body)
	}
	inline := planBatch(t, map[string]plan.Plan{"web01.yaml": e.inlinePlan(t, plan.ModeCold, "web01", "vm-web01")}, "web01.yaml")
	if rec := post(e.h, "/batches/check", inline); rec.Code != http.StatusOK {
		t.Fatalf("inline: %d %s", rec.Code, rec.Body)
	}
}

func TestBatchStartAnswersTheIdAndFollowsEachEntrysMove(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches", oneVM)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	id := decode[struct{ ID string }](t, rec).ID
	if id == "" || rec.Header().Get("Location") != Prefix+"/batches/"+id {
		t.Fatalf("id %q location %q", id, rec.Header().Get("Location"))
	}
	v := waitBatch(t, e, id, func(v runner.View) bool { return v.Entries[0].MoveID != "" })
	en := v.Entries[0]
	if en.Wave != 2 || en.VM != "App 01" || en.Mode != plan.ModeCold || en.State != "started" {
		t.Fatalf("entry %+v", en)
	}
	if rec := get(e.h, "/moves/"+en.MoveID); rec.Code != http.StatusOK {
		t.Fatalf("the entry's move: %d", rec.Code)
	}
	list := decode[[]runner.View](t, get(e.h, "/batches"))
	if len(list) != 1 || list[0].ID != id {
		t.Fatalf("list %+v", list)
	}
}

func TestARefusedBatchStartsNothing(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches", `{"vms":[{"vm":"app01","subnet":"sn-1"},{"vm":"app01","subnet":"sn-1","profile":"no-such-profile","name":"b"}]}`)
	if rec.Code != http.StatusUnprocessableEntity || len(decodeError(t, rec).Refusals) == 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := decode[[]runner.View](t, get(e.h, "/batches")); len(got) != 0 {
		t.Fatalf("batches %+v", got)
	}
	if got := decode[[]json.RawMessage](t, get(e.h, "/moves")); len(got) != 0 {
		t.Fatalf("moves %s", got)
	}
}

func TestBatchSwitchoverNeedsAWarmEntryAndAnUnknownBatchIs404(t *testing.T) {
	e := newEnv(t, 5)
	id := decode[struct{ ID string }](t, post(e.h, "/batches", oneVM)).ID
	rec := post(e.h, "/batches/"+id+"/switchover", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("a cold batch: %d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "batch-no-warm-moves")
	for _, path := range []string{"/batches/nope", "/batches/nope/switchover", "/batches/nope/cancel"} {
		method := "GET"
		if strings.Count(path, "/") > 2 {
			method = "POST"
		}
		rec := call(e.h, method, path, "", "Bearer tok")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		wantErrorCode(t, decodeError(t, rec), "batch-not-found")
	}
}

func TestBatchSwitchoverIsAcceptedForAWarmEntry(t *testing.T) {
	e := newEnv(t, 5)
	body := planBatch(t, map[string]plan.Plan{"w.yaml": e.inlinePlan(t, plan.ModeWarm, "w1", "vm-w1")}, "w.yaml")
	id := decode[struct{ ID string }](t, post(e.h, "/batches", body)).ID
	waitBatch(t, e, id, func(v runner.View) bool { return v.Entries[0].MoveID != "" })
	rec := post(e.h, "/batches/"+id+"/switchover", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if v := decode[runner.View](t, rec); !v.Switchover {
		t.Fatalf("view %+v", v)
	}
}

func TestBatchCancelStopsTheBatch(t *testing.T) {
	e := newEnv(t, 5)
	id := decode[struct{ ID string }](t, post(e.h, "/batches", oneVM)).ID
	waitBatch(t, e, id, func(v runner.View) bool { return v.Entries[0].MoveID != "" })
	rec := post(e.h, "/batches/"+id+"/cancel", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if v := decode[runner.View](t, rec); !v.Cancelled {
		t.Fatalf("view %+v", v)
	}
}

func TestBatchCheckRefusesAnAddressOutsideTheSubnetAndTwoEntriesWithOneAddress(t *testing.T) {
	e := newEnv(t, 5)
	rec := post(e.h, "/batches/check", `{"vms":[{"vm":"app01","subnet":"sn-1","ip":"192.168.5.5"}]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "is outside subnet v2v-sn") {
		t.Fatalf("the refusal does not say the address is outside the subnet: %s", rec.Body)
	}
	rec = post(e.h, "/batches/check", `{"vms":[{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20","name":"a1"},{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20","name":"a2"}]}`)
	codes := map[string]bool{}
	for _, r := range decodeError(t, rec).Refusals {
		codes[r.Code] = true
	}
	if rec.Code != http.StatusUnprocessableEntity || !codes["batch-duplicate-target"] {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
