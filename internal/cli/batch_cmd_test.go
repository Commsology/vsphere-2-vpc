package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
)

const batchYAML = "mapping: lab\nmode: warm\nvms:\n  - vm: app01\n  - vm: db01\n    wave: 2\n    mode: cold\n"

func batchView(id string, finished bool, status ...string) runner.View {
	v := runner.View{ID: id, Finished: finished}
	for i, s := range status {
		v.Entries = append(v.Entries, runner.EntryView{Index: i + 1, Wave: i + 1, Mode: "cold", VM: []string{"app01", "db01"}[i%2], MoveID: "m" + string(rune('1'+i)), State: "started", Status: s})
	}
	return v
}

func TestBatchStartSendsTheBatchAndPrintsTheIDFirst(t *testing.T) {
	h := newHarness(t)
	var got api.BatchRequest
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("%v", err)
		}
		jsonAnswer(w, 202, api.BatchStarted{ID: "b1"})
	})
	code, out := h.runRaw("move", "start", "--batch", h.writeFile("b.yaml", batchYAML))
	if code != 0 || !strings.Contains(out, "batch b1 started; follow it with: v2v batch status b1") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if f.called() != "POST /batches" || got.Mapping != "lab" || len(got.VMs) != 2 || got.VMs[1].Wave != 2 || got.VMs[0].Mode != "warm" || len(got.Plans) != 0 {
		t.Fatalf("calls %q sent %+v", f.called(), got)
	}
}

func TestBatchStartReadsPlanFilesAndSendsThemInline(t *testing.T) {
	h := newHarness(t)
	var got api.BatchRequest
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		jsonAnswer(w, 202, api.BatchStarted{ID: "b2"})
	})
	h.writeFile("web01.yaml", mustPlan(t, plan.ModeCold, "web01"))
	file := h.writeFile("b.yaml", "vms:\n  - plan: web01.yaml\n    wave: 3\n")
	if code, out := h.runRaw("move", "start", "--batch", file); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if p, ok := got.Plans["web01.yaml"]; !ok || p.VM.Name != "web01" || got.VMs[0].Plan != "web01.yaml" || got.VMs[0].Wave != 3 {
		t.Fatalf("sent %+v", got)
	}
}

func mustPlan(t *testing.T, mode, vm string) string {
	t.Helper()
	b, err := plan.Marshal(plan.Plan{Mode: mode, VM: plan.Source{Name: vm}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBatchStartRefusesAMissingPlanFileAndABadBatchWithoutCallingV2vd(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(http.ResponseWriter, *http.Request) {})
	for name, body := range map[string]string{
		"missing plan file": "vms:\n  - plan: nowhere.yaml\n",
		"unknown field":     "vms:\n  - vm: a\n    colour: red\n",
		"no vms":            "vms: []\n",
	} {
		code, out := h.runRaw("move", "start", "--batch", h.writeFile("bad.yaml", body))
		if code == 0 || f.called() != "" {
			t.Errorf("%s: exit %d calls %q: %s", name, code, f.called(), out)
		}
	}
	if code, _ := h.runRaw("move", "start", "--batch", h.dir+"/none.yaml"); code == 0 {
		t.Error("a missing batch file was accepted")
	}
}

func TestBatchStartRefusedExitsTwoWithEveryReason(t *testing.T) {
	h := newHarness(t)
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 422, map[string]any{"error": "the batch would be refused", "next": "fix", "code": "batch-entry-refused", "help": "/h",
			"refusals": []help.Message{{Code: "batch-entry-refused", Message: "entry 1 (app01) is refused: one"}, {Code: "batch-entry-refused", Message: "entry 2 (db01) is refused: two"}}})
	})
	code, out := h.runRaw("move", "start", "--batch", h.writeFile("b.yaml", batchYAML))
	if code != ExitRefused || !strings.Contains(out, "entry 1 (app01) is refused: one") || !strings.Contains(out, "entry 2 (db01) is refused: two") || strings.Contains(out, "started") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestBatchNeedsV2vdAndNotLocal(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(http.ResponseWriter, *http.Request) { t.Error("v2vd was called") })
	file := h.writeFile("b.yaml", batchYAML)
	for _, args := range [][]string{{"--local", "move", "start", "--batch", file}, {"--local", "batch", "status", "b1"}, {"--local", "batch", "list"}} {
		code, out := h.runRaw(args...)
		if code != ExitRefused || !strings.Contains(out, "v2vd") || !strings.Contains(out, "cli-batch-needs-v2vd") {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
	h2 := newHarness(t)
	if code, out := h2.runRaw("batch", "status", "b1"); code != ExitRefused || !strings.Contains(out, "V2V_URL") {
		t.Errorf("no URL: exit %d: %s", code, out)
	}
	if code, out := h.runRaw("move", "start", "--cold", "--batch", file); code != ExitRefused || f.called() != "" {
		t.Errorf("--batch with --cold: exit %d calls %q: %s", code, f.called(), out)
	}
}

func TestBatchStartWaitFollowsUntilEveryMoveEnded(t *testing.T) {
	h := newHarness(t)
	old := batchPoll
	batchPoll = time.Millisecond
	t.Cleanup(func() { batchPoll = old })
	var polls atomic.Int32
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonAnswer(w, 202, api.BatchStarted{ID: "b1"})
			return
		}
		switch polls.Add(1) {
		case 1:
			jsonAnswer(w, 200, batchView("b1", false, "running", ""))
		case 2:
			jsonAnswer(w, 200, batchView("b1", false, "succeeded", "running"))
		default:
			jsonAnswer(w, 200, batchView("b1", true, "succeeded", "succeeded"))
		}
	})
	code, out := h.runRaw("move", "start", "--batch", h.writeFile("b.yaml", batchYAML), "--wait")
	if code != 0 || polls.Load() != 3 || f.called() != "POST /batches,GET /batches/b1,GET /batches/b1,GET /batches/b1" {
		t.Fatalf("exit %d polls %d calls %q: %s", code, polls.Load(), f.called(), out)
	}
	if strings.Index(out, "batch b1 started") > strings.Index(out, "WAVE") || !strings.Contains(out, "every move of batch b1 succeeded") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestBatchStartWaitExitsOneWhenAMoveDidNotSucceed(t *testing.T) {
	h := newHarness(t)
	old := batchPoll
	batchPoll = time.Millisecond
	t.Cleanup(func() { batchPoll = old })
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			jsonAnswer(w, 202, api.BatchStarted{ID: "b1"})
			return
		}
		jsonAnswer(w, 200, batchView("b1", true, "succeeded", "failed"))
	})
	code, out := h.runRaw("move", "start", "--batch", h.writeFile("b.yaml", batchYAML), "--wait")
	if code != 1 || !strings.Contains(out, "failed") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestBatchStatusShowsEachEntry(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		v := batchView("b1", false, "running", "")
		v.Entries[1].State, v.Entries[1].Reason = "waiting", ""
		v.Entries[1].MoveID = ""
		jsonAnswer(w, 200, v)
	})
	code, out := h.runRaw("batch", "status", "b1")
	if code != 0 || f.called() != "GET /batches/b1" {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"WAVE", "VM", "MODE", "MOVE", "STATE", "STATUS", "app01", "m1", "running", "db01", "waiting"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q:\n%s", want, out)
		}
	}
}

func TestBatchListSwitchoverAndCancel(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == api.Prefix+"/batches" {
			jsonAnswer(w, 200, []runner.View{batchView("b1", false, "running"), batchView("b0", true, "succeeded")})
			return
		}
		jsonAnswer(w, 202, batchView("b1", false, "running"))
	})
	code, out := h.runRaw("batch", "list")
	if code != 0 || !strings.Contains(out, "b1") || !strings.Contains(out, "b0") || !strings.Contains(out, "ID") {
		t.Fatalf("list: exit %d: %s", code, out)
	}
	code, out = h.runRaw("batch", "switchover", "b1")
	if code != 0 || !strings.Contains(out, "batch b1: switchover requested") {
		t.Fatalf("switchover: exit %d: %s", code, out)
	}
	code, out = h.runRaw("batch", "cancel", "b1")
	if code != 0 || !strings.Contains(out, "batch b1: cancel accepted") {
		t.Fatalf("cancel: exit %d: %s", code, out)
	}
	if f.called() != "GET /batches,POST /batches/b1/switchover,POST /batches/b1/cancel" {
		t.Fatalf("calls %q", f.called())
	}
}
