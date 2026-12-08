// Copied from veeam-vpc-restore@14e0e58 internal/client/client_test.go; changed: moves for restores, plans saved by v2vd, the move view, and a route test for each call; the VBR listings only, no serial console.

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(Config{BaseURL: srv.URL, Token: "tok"})
}

func TestCallsCarryTheTokenAndDecodeTheAnswer(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/api/v1/moves" || r.Method != "GET" {
			t.Errorf("%s %s auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write([]byte(`[{"id":"m1","outcome":{"status":"running"}}]`))
	})
	recs, err := c.Moves(context.Background())
	if err != nil || len(recs) != 1 || recs[0].ID != "m1" || recs[0].Outcome.Status != store.StatusRunning {
		t.Fatalf("%+v %v", recs, err)
	}
}

func TestMoveIDIsEscapedInThePath(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v1/moves/my%20move%2Fx" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		w.Write([]byte(`{"record":{"id":"m1"},"runHere":true,"predicted":{"known":true,"total":5000000000}}`))
	})
	v, err := c.Move(context.Background(), "my move/x")
	if err != nil || v.Record.ID != "m1" || !v.RunHere || !v.Predicted.Known || v.Predicted.Total.Seconds() != 5 {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestAPIErrorKeepsStatusMessageAndNext(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"error":"you are not in the access group","next":"ask an administrator"}`))
	})
	_, err := c.Moves(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 403 || ae.Message != "you are not in the access group" || ae.Next != "ask an administrator" {
		t.Fatalf("%#v", err)
	}
	if err.Error() != "you are not in the access group" {
		t.Fatalf("Error() = %q", err.Error())
	}
}

func TestAnswerThatIsNotTheErrorShapeIsStillPlain(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		w.Write([]byte("<html>bad gateway</html>"))
	})
	_, err := c.Moves(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 502 || !strings.Contains(ae.Message, "HTTP 502") || ae.Next == "" {
		t.Fatalf("%#v", err)
	}
	if strings.Contains(ae.Next, "VVR") || !strings.Contains(ae.Next, "V2V_URL") {
		t.Fatalf("next step names the wrong variable: %q", ae.Next)
	}
}

func TestUnreachableServerIsPlain(t *testing.T) {
	c := New(Config{BaseURL: "http://127.0.0.1:1", Token: "tok"})
	_, err := c.Moves(context.Background())
	if err == nil || !strings.Contains(err.Error(), "could not reach v2vd") {
		t.Fatalf("%v", err)
	}
}

func TestProposePlanSendsTheRequestAndReturnsTheSavedPlan(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var req moves.ProposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.VM != "app01" || req.Subnet != "sn-1" || r.Method != "POST" || r.URL.Path != "/api/v1/plans" {
			t.Errorf("%v %+v %s %s", err, req, r.Method, r.URL.Path)
		}
		w.WriteHeader(201)
		w.Write([]byte(`{"id":"p1","plan":{"mode":"warm"},"warnings":[{"code":"w1","message":"careful","help":"/x"}]}`))
	})
	sp, err := c.ProposePlan(context.Background(), moves.ProposeRequest{VM: "app01", Subnet: "sn-1"})
	if err != nil || sp.ID != "p1" || sp.Plan.Mode != plan.ModeWarm || len(sp.Warnings) != 1 {
		t.Fatalf("%+v %v", sp, err)
	}
}

func TestARefusedPlanKeepsEveryReason(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		w.Write([]byte(`{"error":"the plan would be refused: a; b","next":"fix","code":"plan-no-zone","help":"/h","refusals":[{"code":"plan-no-zone","message":"a","help":"/h1"},{"code":"plan-no-vpc","message":"b","help":"/h2"}]}`))
	})
	_, err := c.ProposePlan(context.Background(), moves.ProposeRequest{})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 422 || len(ae.Refusals) != 2 || ae.Refusals[1].Code != "plan-no-vpc" {
		t.Fatalf("%#v", err)
	}
}

func TestStartMoveSendsTheStartRequest(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var req api.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Mode != "warm" || req.Plan == nil || req.Plan.Mode != "warm" || r.Method != "POST" || r.URL.Path != "/api/v1/moves" {
			t.Errorf("%v %+v %s %s", err, req, r.Method, r.URL.Path)
		}
		w.WriteHeader(202)
		w.Write([]byte(`{"id":"m1","outcome":{"status":"running"}}`))
	})
	rec, err := c.StartMove(context.Background(), api.StartRequest{Mode: "warm", Plan: &plan.Plan{Mode: "warm"}})
	if err != nil || rec.ID != "m1" || rec.Outcome.Status != store.StatusRunning {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestEachMoveActionCallsItsOwnRouteOnce(t *testing.T) {
	var calls []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Write([]byte(`{"id":"m1","outcome":{"status":"running"}}`))
	})
	ctx := context.Background()
	for _, f := range []func(context.Context, string) (store.Record, error){c.Switchover, c.Cancel, c.Resume, c.Release} {
		if rec, err := f(ctx, "m1"); err != nil || rec.ID != "m1" {
			t.Fatalf("%+v %v", rec, err)
		}
	}
	want := "POST /api/v1/moves/m1/switchover,POST /api/v1/moves/m1/cancel,POST /api/v1/moves/m1/resume,POST /api/v1/moves/m1/release"
	if strings.Join(calls, ",") != want {
		t.Fatalf("calls %v", calls)
	}
}

func TestServerVersionNeedsNoLoginRoute(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/healthz" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte(`{"status":"ok","version":"1.2.3"}`))
	})
	if v, err := c.ServerVersion(context.Background()); err != nil || v != "1.2.3" {
		t.Fatalf("%q %v", v, err)
	}
}

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		w.Write([]byte(e + "\n\n"))
	}
}

func TestWatchReportsLogLinesAndReturnsTheFinalRecord(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/moves/m1/events" {
			t.Errorf("path %s", r.URL.Path)
		}
		sse(w,
			"event: record\ndata: {\"id\":\"m1\",\"outcome\":{\"status\":\"running\"}}",
			"event: log\ndata: \"first line\"",
			"event: log\ndata: \"second line\"",
			"event: end\ndata: {\"id\":\"m1\",\"outcome\":{\"status\":\"succeeded\",\"targetIp\":\"10.0.0.9\"}}")
	})
	var lines []string
	rec, err := c.Watch(context.Background(), "m1", func(l string) { lines = append(lines, l) })
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || rec.Outcome.TargetIP != "10.0.0.9" {
		t.Fatalf("%+v %v", rec, err)
	}
	if strings.Join(lines, "|") != "first line|second line" {
		t.Fatalf("lines %v", lines)
	}
}

func TestWatchWhenTheStreamEndsEarlyAsksForTheRecord(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			sse(w, "event: record\ndata: {\"id\":\"m1\",\"outcome\":{\"status\":\"running\"}}")
			return
		}
		w.Write([]byte(`{"record":{"id":"m1","outcome":{"status":"failed","failedStep":"5-copy-convert"}}}`))
	})
	rec, err := c.Watch(context.Background(), "m1", func(string) {})
	if err != nil || rec.Outcome.Status != store.StatusFailed || rec.Outcome.FailedStep != "5-copy-convert" {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestWatchWhenTheStreamEndsAndTheMoveRunsSaysSo(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			sse(w)
			return
		}
		w.Write([]byte(`{"record":{"id":"m1","outcome":{"status":"running"}}}`))
	})
	_, err := c.Watch(context.Background(), "m1", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "m1") || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("%v", err)
	}
}

func TestWatchUnknownMoveIsAnAPIError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":"there is no move with id x","next":"list them"}`))
	})
	_, err := c.Watch(context.Background(), "x", func(string) {})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("%#v", err)
	}
}

func TestWatchStopsWhenTheContextEnds(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, "event: record\ndata: {\"id\":\"m1\",\"outcome\":{\"status\":\"running\"}}")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { cancel() }()
	if _, err := c.Watch(ctx, "m1", func(string) {}); err == nil {
		t.Fatal("want an error when the watch is stopped")
	}
}

func TestLogReturnsText(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/moves/m1/log" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte("line one\nline two\n"))
	})
	got, err := c.Log(context.Background(), "m1")
	if err != nil || got != "line one\nline two\n" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestBackupsAndRestorePointsCallTheVBRListings(t *testing.T) {
	var paths []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		if strings.HasSuffix(r.URL.Path, "/restore-points") {
			w.Write([]byte(`[{"id":"rp-2","name":"web 01","type":"Increment","scanned":true},{"id":"rp-1","name":"web 01","scanned":false}]`))
			return
		}
		w.Write([]byte(`[{"name":"web 01","restorePoints":2}]`))
	})
	vms, err := c.Backups(context.Background(), "")
	if err != nil || len(vms) != 1 || vms[0].Name != "web 01" || vms[0].RestorePoints != 2 {
		t.Fatalf("%+v %v", vms, err)
	}
	rps, err := c.RestorePoints(context.Background(), "", "web 01")
	if err != nil || len(rps) != 2 || rps[0].ID != "rp-2" || !rps[0].Scanned || rps[1].Scanned {
		t.Fatalf("%+v %v", rps, err)
	}
	want := "GET /api/v1/vbr/vms,GET /api/v1/vbr/vms/web%2001/restore-points"
	if got := strings.Join(paths, ","); got != want {
		t.Fatalf("calls %s, want %s", got, want)
	}
}

func TestClientExportMovesCopiesArchiveAndCount(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/moves/export" || r.URL.RawQuery != "id=m1&id=my+move" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s ? %s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set(api.ExportCountHeader, "2")
		w.Write([]byte("ARCHIVE-BYTES"))
	})
	var b strings.Builder
	n, size, err := c.ExportMoves(context.Background(), []string{"m1", "my move"}, &b)
	if err != nil || n != 2 || size != 13 || b.String() != "ARCHIVE-BYTES" {
		t.Fatalf("%d %d %q %v", n, size, b.String(), err)
	}
	c2 := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
	})
	if _, _, err := c2.ExportMoves(context.Background(), nil, &b); err != nil {
		t.Fatal(err)
	}
	c3 := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":"there is no move with id x","next":"n","code":"move-not-found"}`))
	})
	var ae *APIError
	if _, _, err := c3.ExportMoves(context.Background(), []string{"x"}, &b); !errors.As(err, &ae) || ae.Code != "move-not-found" {
		t.Fatalf("err %v", err)
	}
}

func TestHooksCallsTheHooksListing(t *testing.T) {
	var path string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		w.Write([]byte(`["drain-lb","stop-app"]`))
	})
	got, err := c.Hooks(context.Background())
	if err != nil || strings.Join(got, ",") != "drain-lb,stop-app" || path != "GET /api/v1/hooks" {
		t.Fatalf("%v %v %q", got, err, path)
	}
}

func TestMappingCallsUseTheMappingRoutes(t *testing.T) {
	var calls []string
	var putBody string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.Method {
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			putBody = string(b)
			w.Write(b)
		case "DELETE":
			w.Write([]byte(`{"deleted":"my map"}`))
		case "GET":
			if r.URL.Path == "/api/v1/mappings" {
				w.Write([]byte(`[{"name":"a"},{"name":"b"}]`))
				return
			}
			w.Write([]byte(`{"name":"lab","networks":{"n":"s"}}`))
		}
	})
	ctx := context.Background()
	list, err := c.Mappings(ctx)
	if err != nil || len(list) != 2 || list[1].Name != "b" {
		t.Fatalf("list %v %v", list, err)
	}
	one, err := c.Mapping(ctx, "lab")
	if err != nil || one.Networks["n"] != "s" {
		t.Fatalf("get %v %v", one, err)
	}
	saved, err := c.SaveMapping(ctx, mapping.Mapping{Name: "my map", Tags: []string{"t"}})
	if err != nil || saved.Name != "my map" || !strings.Contains(putBody, `"name":"my map"`) {
		t.Fatalf("put %v %v %s", saved, err, putBody)
	}
	if err := c.DeleteMapping(ctx, "my map"); err != nil {
		t.Fatal(err)
	}
	want := "GET /api/v1/mappings,GET /api/v1/mappings/lab,PUT /api/v1/mappings/my map,DELETE /api/v1/mappings/my map"
	if strings.Join(calls, ",") != want {
		t.Fatalf("calls %q", calls)
	}
}

func TestMappingNotFoundComesBackAsAnAPIError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":"there is no saved mapping named \"x\"","next":"n","code":"mapping-not-found"}`))
	})
	var ae *APIError
	if _, err := c.Mapping(context.Background(), "x"); !errors.As(err, &ae) || ae.Code != "mapping-not-found" {
		t.Fatalf("err %v", err)
	}
}

func TestBatchCallsUseTheBatchRoutes(t *testing.T) {
	var calls []string
	var sent api.BatchRequest
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		if r.Method == "POST" && (strings.HasSuffix(r.URL.Path, "/batches") || strings.HasSuffix(r.URL.Path, "/check")) {
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("body: %v", err)
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/check"):
			w.Write([]byte(`{"entries":[{"index":1,"vm":"app01","wave":1,"mode":"cold","plan":{},"warnings":[]}]}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/batches"):
			w.WriteHeader(202)
			w.Write([]byte(`{"id":"b1"}`))
		case r.URL.Path == "/api/v1/batches":
			w.Write([]byte(`[{"id":"b1","finished":false,"entries":[]}]`))
		default:
			w.Write([]byte(`{"id":"b 1","finished":true,"entries":[{"index":1,"wave":2,"mode":"warm","vm":"app01","moveID":"m1","state":"started","status":"succeeded"}]}`))
		}
	})
	ctx := context.Background()
	req := api.BatchRequest{Plans: map[string]plan.Plan{"a.yaml": {Mode: plan.ModeCold}}}
	req.VMs = nil
	chk, err := c.CheckBatch(ctx, req)
	if err != nil || len(chk.Entries) != 1 || chk.Entries[0].VM != "app01" {
		t.Fatalf("check %+v %v", chk, err)
	}
	if _, ok := sent.Plans["a.yaml"]; !ok {
		t.Fatalf("the plans were not sent: %+v", sent)
	}
	if id, err := c.StartBatch(ctx, req); err != nil || id != "b1" {
		t.Fatalf("start %q %v", id, err)
	}
	if l, err := c.Batches(ctx); err != nil || len(l) != 1 || l[0].ID != "b1" {
		t.Fatalf("list %+v %v", l, err)
	}
	v, err := c.Batch(ctx, "b 1")
	if err != nil || !v.Finished || v.Entries[0].MoveID != "m1" || v.Entries[0].Wave != 2 {
		t.Fatalf("get %+v %v", v, err)
	}
	if _, err := c.SwitchoverBatch(ctx, "b 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelBatch(ctx, "b 1"); err != nil {
		t.Fatal(err)
	}
	want := "POST /api/v1/batches/check,POST /api/v1/batches,GET /api/v1/batches,GET /api/v1/batches/b%201,POST /api/v1/batches/b%201/switchover,POST /api/v1/batches/b%201/cancel"
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls\n%s\nwant\n%s", got, want)
	}
}

func TestClientSourceFilterIsSentOnTheListAndTheExport(t *testing.T) {
	var queries []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		if strings.HasSuffix(r.URL.Path, "/export") {
			w.Header().Set(api.ExportCountHeader, "1")
			return
		}
		w.Write([]byte(`[]`))
	})
	var b strings.Builder
	if _, err := c.MovesFrom(context.Background(), "london vc"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ExportMovesFrom(context.Background(), []string{"m1"}, "london vc", &b); err != nil {
		t.Fatal(err)
	}
	if queries[0] != "/api/v1/moves?source=london+vc" || queries[1] != "/api/v1/moves/export?id=m1&source=london+vc" {
		t.Errorf("queries %q", queries)
	}
}

func TestAgentFileCopiesTheFileAndReturnsItsNameAndInstallCommand(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/moves/m1/agent" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s", r.URL.Path)
		}
		w.Header().Set("Content-Disposition", `attachment; filename="v2v-guest"`)
		w.Header().Set(api.InstallCommandHeader, "sudo ./v2v-guest install")
		w.Write([]byte("AGENT"))
	})
	var b strings.Builder
	got, err := c.AgentFile(context.Background(), "m1", &b)
	if err != nil || b.String() != "AGENT" || got.Name != "v2v-guest" || got.Install != "sudo ./v2v-guest install" || got.Size != 5 {
		t.Fatalf("%+v %q %v", got, b.String(), err)
	}
	c2 := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":"no file","next":"n","code":"agent-file-unavailable"}`))
	})
	var ae *APIError
	if _, err := c2.AgentFile(context.Background(), "m1", &b); !errors.As(err, &ae) || ae.Code != "agent-file-unavailable" {
		t.Fatalf("err %v", err)
	}
}
