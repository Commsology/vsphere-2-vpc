package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func listRecords() []store.Record {
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	return []store.Record{
		{ID: "a1", Started: t0, Plan: plan.Plan{VM: plan.Source{Name: "app01"}, Mode: "cold"}, Outcome: store.Outcome{Status: store.StatusSucceeded}},
		{ID: "b2", Started: t0.Add(time.Hour), Plan: plan.Plan{Kind: "veeam", VM: plan.Source{Name: "win01"}, Mode: "cold"}, Outcome: store.Outcome{Status: store.StatusRunning}},
		{ID: "c3", Started: t0.Add(30 * time.Minute), Plan: plan.Plan{VM: plan.Source{Name: "db01"}, Mode: "warm"}, Outcome: store.Outcome{Status: store.StatusFellBack}},
	}
}

// B-8 gap 7: the run sheet expected v2v move list.
func TestMoveListShowsEachMoveNewestFirst(t *testing.T) {
	h := newHarness(t)
	for _, r := range listRecords() {
		saveRecord(t, h.dir, r)
	}
	code, out := h.run("move", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want a header and three moves:\n%s", out)
	}
	for _, col := range []string{"ID", "MACHINE", "SOURCE", "KIND", "MODE", "STATUS", "STARTED"} {
		if !strings.Contains(lines[0], col) {
			t.Errorf("header lacks %s: %q", col, lines[0])
		}
	}
	for i, want := range [][]string{
		{"b2", "win01", "-", "veeam", "cold", "running", "2026-11-25T11:00:00Z"},
		{"c3", "db01", "-", "vsphere", "warm", "fell-back", "2026-11-25T10:30:00Z"},
		{"a1", "app01", "-", "vsphere", "cold", "succeeded", "2026-11-25T10:00:00Z"},
	} {
		if got := strings.Fields(lines[i+1]); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("line %d = %q, want %q", i+1, got, want)
		}
	}
}

func TestMoveListWithNoMovesSaysSo(t *testing.T) {
	h := newHarness(t)
	code, out := h.run("move", "list")
	if code != 0 || !strings.Contains(out, "no moves") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestMoveListAsJSON(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, listRecords()[0])
	code, out := h.run("move", "list", "-o", "json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["id"] != "a1" || got[0]["machine"] != "app01" || got[0]["status"] != "succeeded" {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestRemoteMoveListAsksV2vd(t *testing.T) {
	h := newHarness(t)
	f := h.remote(func(w http.ResponseWriter, r *http.Request) {
		jsonAnswer(w, 200, listRecords())
	})
	code, out := h.runRaw("move", "list")
	if code != 0 || f.called() != "GET /moves" {
		t.Fatalf("exit %d calls %q: %s", code, f.called(), out)
	}
	if !strings.Contains(out, "win01") || strings.Index(out, "b2") > strings.Index(out, "a1") {
		t.Fatalf("remote list:\n%s", out)
	}
}

func namedRecords() []store.Record {
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	london := &store.SourceRef{Name: "london-vc", Kind: "vcenter", Address: "https://vc-london.example.com/sdk"}
	paris := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com/sdk"}
	return []store.Record{
		{ID: "a1", Started: t0, Source: london, Plan: plan.Plan{VM: plan.Source{Name: "app01"}, Mode: "cold"}},
		{ID: "b2", Started: t0.Add(time.Hour), Source: paris, Plan: plan.Plan{VM: plan.Source{Name: "db01"}, Mode: "cold"}},
	}
}

func TestMoveListShowsAndFiltersBySourceName(t *testing.T) {
	h := newHarness(t)
	for _, r := range namedRecords() {
		saveRecord(t, h.dir, r)
	}
	code, out := h.run("move", "list")
	if code != 0 || !strings.Contains(out, "london-vc") || !strings.Contains(out, "paris-vc") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out = h.run("move", "list", "--source", "paris-vc")
	if code != 0 || strings.Contains(out, "a1") || !strings.Contains(out, "b2") {
		t.Fatalf("filtered, exit %d:\n%s", code, out)
	}
	code, out = h.run("move", "list", "--source", "paris-vc", "-o", "json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["source"] != "paris-vc" || got[0]["kind"] != "vsphere" {
		t.Fatalf("json, exit %d: %s", code, out)
	}
}

func TestRemoteMoveListPassesTheSourceFilterToV2vd(t *testing.T) {
	h := newHarness(t)
	var query string
	h.remote(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		jsonAnswer(w, 200, namedRecords()[:1])
	})
	code, out := h.runRaw("move", "list", "--source", "london-vc")
	if code != 0 || query != "source=london-vc" || !strings.Contains(out, "london-vc") {
		t.Fatalf("exit %d query %q:\n%s", code, query, out)
	}
}

func bmListRecord() store.Record {
	t0 := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	return store.Record{ID: "bm1", Started: t0, Plan: plan.Plan{VM: plan.Source{Name: "app02"}, Mode: "cold",
		Target: plan.Target{Kind: plan.TargetBareMetal, Profile: "mx3d-metal-16x128",
			BareMetal: &plan.BareMetalTarget{Disks: []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0}, {DiskKey: 2001, Drive: 1}}}}},
		Outcome: store.Outcome{Status: store.StatusFellBack},
		BareMetal: &store.BareMetalRecord{ServerID: "bm-1", Profile: "mx3d-metal-16x128", Ordered: t0,
			Driver:   &store.DriverRecord{Mode: "same-kernel", BootKernel: "6.8.0-1"},
			DeleteAt: t0.Add(3 * time.Hour)}}
}

func TestMoveListMarksABareMetalMoveWithItsServerProfileDrivesDriverAndDeadline(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, listRecords()[0])
	saveRecord(t, h.dir, bmListRecord())
	code, out := h.run("move", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"TARGET", "SERVER", "PROFILE", "DRIVES", "DRIVER", "KEPT UNTIL",
		"bare-metal", "bm-1", "mx3d-metal-16x128", "2", "same-kernel ok", "2026-11-25T15:00:00Z"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	code, out = h.run("move", "list", "-o", "json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, r := range got {
		if r["id"] == "a1" {
			for _, k := range []string{"target", "server", "profile", "drives", "driver", "keptUntil"} {
				if _, ok := r[k]; ok {
					t.Errorf("a virtual server move has %s in its JSON row", k)
				}
			}
		} else if r["target"] != "bare-metal" || r["server"] != "bm-1" || r["keptUntil"] != "2026-11-25T15:00:00Z" {
			t.Errorf("bare metal row %v", r)
		}
	}
}

func TestMoveListWithNoBareMetalMoveKeepsItsColumns(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, listRecords()[0])
	_, out := h.run("move", "list")
	if strings.Contains(out, "TARGET") || strings.Contains(out, "SERVER") {
		t.Fatalf("a list with no bare metal move has its columns:\n%s", out)
	}
}
