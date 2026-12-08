// Copied from veeam-vpc-restore@14e0e58 internal/vbr/client_test.go; changed: removed the scan not-implemented test, the timeout and failed-publish tests expect the coded messages, the login and wait tests are extended.

package vbr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeVBR is an httptest server that returns response shapes recorded in
// docs/findings (P-01, P-03c, P-07, P-11).
type fakeVBR struct {
	t       *testing.T
	mu      sync.Mutex
	tokens  int
	revoked map[string]bool
	routes  map[string]http.HandlerFunc
	srv     *httptest.Server
	calls   []string
}

func newFakeVBR(t *testing.T) *fakeVBR {
	f := &fakeVBR{t: t, revoked: map[string]bool{}, routes: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVBR) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	if r.Header.Get("x-api-version") != "1.3-rev2" {
		http.Error(w, "missing x-api-version", http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/api/oauth2/token" {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "password":
			if r.PostForm.Get("username") != "svc" || r.PostForm.Get("password") != "s3cret" {
				http.Error(w, `{"message":"bad login"}`, http.StatusBadRequest)
				return
			}
		case "refresh_token":
			if r.PostForm.Get("refresh_token") == "" {
				http.Error(w, `{"message":"no refresh"}`, http.StatusBadRequest)
				return
			}
		default:
			http.Error(w, "bad grant", 400)
			return
		}
		f.mu.Lock()
		f.tokens++
		n := f.tokens
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("tok%d", n), "refresh_token": fmt.Sprintf("ref%d", n), "token_type": "bearer", "expires_in": 900})
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	revoked := f.revoked[tok]
	f.mu.Unlock()
	if tok == "" || revoked {
		http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	h, ok := f.routes[r.Method+" "+r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h(w, r)
}

func (f *fakeVBR) client() *Client {
	c, err := New(Config{BaseURL: f.srv.URL, Username: "svc", Password: "s3cret"})
	if err != nil {
		f.t.Fatal(err)
	}
	c.PollInterval = time.Millisecond
	return c
}

func jsonReply(v string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, v)
	}
}

func TestTokenRefreshedOn401(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/restorePoints"] = jsonReply(`{"data":[],"pagination":{"total":0,"count":0,"skip":0,"limit":200}}`)
	c := f.client()
	if _, err := c.RestorePoints(context.Background(), RestorePointFilter{}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.revoked["tok1"] = true
	f.mu.Unlock()
	if _, err := c.RestorePoints(context.Background(), RestorePointFilter{}); err != nil {
		t.Fatalf("second call should recover from 401: %v", err)
	}
	if f.tokens != 2 {
		t.Fatalf("tokens issued = %d, want 2", f.tokens)
	}
}

func TestBadLoginErrorHasNoPassword(t *testing.T) {
	f := newFakeVBR(t)
	c, _ := New(Config{BaseURL: f.srv.URL, Username: "svc", Password: "wrong-pw"})
	_, err := c.RestorePoints(context.Background(), RestorePointFilter{})
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "wrong-pw") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

func TestVMsGroupsRestorePointsByName(t *testing.T) {
	f := newFakeVBR(t)
	// two pages of one item each to check paging
	f.routes["GET /api/v1/restorePoints"] = func(w http.ResponseWriter, r *http.Request) {
		skip := r.URL.Query().Get("skip")
		switch skip {
		case "", "0":
			fmt.Fprint(w, `{"data":[{"platformName":"CustomPlatform","type":"Full","malwareStatus":"Clean","guestOsFamily":"Linux","id":"2a9d7f75","name":"vvr-p03c-rhel9","creationTime":"2026-11-16T12:38:00-06:00","backupId":"b1"}],"pagination":{"total":3,"count":1,"skip":0,"limit":1}}`)
		case "1":
			fmt.Fprint(w, `{"data":[{"platformName":"CustomPlatform","type":"Full","malwareStatus":"Clean","guestOsFamily":"Linux","id":"8574bac8","name":"vvr-p03c-ubuntu","creationTime":"2026-11-16T12:38:05-06:00","backupId":"b2"}],"pagination":{"total":3,"count":1,"skip":1,"limit":1}}`)
		default:
			fmt.Fprint(w, `{"data":[{"platformName":"CustomPlatform","type":"Increment","malwareStatus":"Clean","guestOsFamily":"Linux","id":"newer","name":"vvr-p03c-ubuntu","creationTime":"2026-11-17T12:38:05-06:00","backupId":"b2"}],"pagination":{"total":3,"count":1,"skip":2,"limit":1}}`)
		}
	}
	c := f.client()
	c.PageSize = 1
	vms, err := c.VMs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 2 {
		t.Fatalf("got %d vms: %+v", len(vms), vms)
	}
	var ub VM
	for _, v := range vms {
		if v.Name == "vvr-p03c-ubuntu" {
			ub = v
		}
	}
	if ub.RestorePoints != 2 || ub.LatestRestorePointID != "newer" || ub.BackupID != "b2" {
		t.Fatalf("ubuntu vm = %+v", ub)
	}
}

func TestRestorePointsFilterAndFields(t *testing.T) {
	f := newFakeVBR(t)
	var q string
	f.routes["GET /api/v1/restorePoints"] = func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		fmt.Fprint(w, `{"data":[{"platformName":"LinuxPhysical","type":"Increment","malwareStatus":"Infected","guestOsFamily":"Linux","id":"8b143f97","name":"vvr-p07-s1","creationTime":"2026-11-17T01:10:28-06:00","backupId":"1d1b44ad","allowedOperations":["StartDiskPublish"],"originalSize":3184786944}],"pagination":{"total":1,"count":1,"skip":0,"limit":200}}`)
	}
	rps, err := f.client().RestorePoints(context.Background(), RestorePointFilter{BackupID: "1d1b44ad"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "backupIdFilter=1d1b44ad") {
		t.Fatalf("query %q lacks backup filter", q)
	}
	rp := rps[0]
	if rp.ID != "8b143f97" || rp.MalwareStatus != "Infected" || rp.GuestOSFamily != "Linux" || rp.OriginalSize != 3184786944 {
		t.Fatalf("rp = %+v", rp)
	}
	want := time.Date(2026, 11, 17, 7, 10, 28, 0, time.UTC)
	if !rp.CreationTime.Equal(want) {
		t.Fatalf("time %v want %v", rp.CreationTime, want)
	}
}

func TestRestorePointDisks(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/restorePoints/8574bac8/disks"] = jsonReply(`{"data":[{"platform":"LinuxPhysical","type":"EndPoint","state":"Processed","uid":"a:b:{67f4}:c","name":"{67f4d30e}","capacity":32212254720},{"platform":"LinuxPhysical","type":"EndPoint","state":"Processed","uid":"a:b:DEV__dev_vdb:c","name":"DEV__dev_vdb","capacity":5368709120},{"platform":"LinuxPhysical","type":"EndPoint","state":"Processed","uid":"x","name":"DEV__dev_vdc","capacity":376832}],"pagination":{"total":3,"count":3,"skip":0,"limit":200}}`)
	disks, err := f.client().RestorePointDisks(context.Background(), "8574bac8")
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 3 || disks[0].Name != "{67f4d30e}" || disks[0].Capacity != 32212254720 || disks[2].Capacity != 376832 {
		t.Fatalf("disks = %+v", disks)
	}
}

func TestHasFinishedScan(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/taskSessions"] = jsonReply(`{"data":[
	 {"scanType":"Antivirus","scanResult":"None","scanState":"InProgress","restorePointId":"rp-running","type":"Antivirus","id":"1"},
	 {"scanType":"Antivirus","scanResult":"Clean","scanState":"Finished","restorePointId":"rp-scanned","type":"Antivirus","id":"2"},
	 {"scanType":"Antivirus","scanResult":"Infected","scanState":"Finished","restorePointId":"rp-bad","type":"Antivirus","id":"3"}],
	 "pagination":{"total":3,"count":3,"skip":0,"limit":200}}`)
	c := f.client()
	for rp, want := range map[string]bool{"rp-scanned": true, "rp-bad": true, "rp-running": false, "rp-never": false} {
		got, err := c.HasFinishedScan(context.Background(), rp)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("HasFinishedScan(%s) = %v, want %v", rp, got, want)
		}
	}
}

func TestFinishedScansIsOneCallForEveryScannedPoint(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/taskSessions"] = jsonReply(`{"data":[
	 {"scanType":"Antivirus","scanState":"InProgress","restorePointId":"rp-running"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Clean","restorePointId":"rp-scanned"}],
	 "pagination":{"total":2,"count":2,"skip":0,"limit":200}}`)
	got, err := f.client().FinishedScans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got["rp-scanned"] {
		t.Fatalf("got %v", got)
	}
}

// A restore point counts as scanned only when VBR holds a finished antivirus scan of it that gave a verdict: Clean,
// Infected or Suspicious (#144). A scan that failed, was cancelled, was inconclusive or has no result found nothing
// out, and a task with no scan state (a backup task) is not a scan. The call is limited to antivirus scans, as helper
// finding P-07 tested it, so a listing does not page through every task session VBR holds.
func TestFinishedScansCountsOnlyAScanThatGaveAVerdict(t *testing.T) {
	f := newFakeVBR(t)
	var query string
	f.routes["GET /api/v1/taskSessions"] = func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		fmt.Fprint(w, `{"data":[
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Clean","restorePointId":"rp-clean"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Infected","restorePointId":"rp-infected"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Suspicious","restorePointId":"rp-suspicious"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Inconclusive","restorePointId":"rp-inconclusive"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"None","restorePointId":"rp-none"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Failed","restorePointId":"rp-failed"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Canceled","restorePointId":"rp-canceled"},
	 {"scanType":"Antivirus","scanState":"Finished","restorePointId":"rp-no-result"},
	 {"scanType":"Antivirus","scanState":"InProgress","scanResult":"Clean","restorePointId":"rp-running"},
	 {"scanState":"","restorePointId":"rp-backup-task"},
	 {"scanType":"Antivirus","scanState":"Finished","scanResult":"Clean","restorePointId":""}],
	 "pagination":{"total":11,"count":11,"skip":0,"limit":200}}`)
	}
	got, err := f.client().FinishedScans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got["rp-clean"] || !got["rp-infected"] || !got["rp-suspicious"] {
		t.Fatalf("got %v", got)
	}
	if !strings.Contains(query, "scanTypeFilter=Antivirus") {
		t.Fatalf("the call does not limit the scans to the type tested: %s", query)
	}
}

const mountedBody = `{"mountState":"Mounted","id":"dd773869-b1e1-4ff7-aba9-ffbb98a1145b","restorePointId":"8574bac8","info":{"mode":"ISCSI","serverPort":3261,"serverIps":["10.250.0.180","::1","127.0.0.1"],"disks":[{"diskId":"412A","diskName":"6745a759 (86ff)\\{67f4d30e}","accessLink":"","mountPoints":[]},{"diskId":"A2F7","diskName":"6745a759 (86ff)\\DEV__dev_vdb","accessLink":"","mountPoints":[]}]}}`

func TestPublishWaitMountedUnpublish(t *testing.T) {
	f := newFakeVBR(t)
	var body map[string]any
	f.routes["POST /api/v1/dataIntegration/publish"] = func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(201)
		fmt.Fprint(w, `{"sessionType":"PublishBackupContentViaMount","state":"Starting","id":"dd773869-b1e1-4ff7-aba9-ffbb98a1145b","name":"x","result":{"result":"None","message":""}}`)
	}
	polls := 0
	f.routes["GET /api/v1/dataIntegration"] = func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls < 3 {
			fmt.Fprint(w, `{"data":[{"mountState":"Mounting","id":"dd773869-b1e1-4ff7-aba9-ffbb98a1145b","restorePointId":"8574bac8","info":{"mode":"ISCSI"}}],"pagination":{"total":1,"count":1,"skip":0,"limit":200}}`)
			return
		}
		fmt.Fprint(w, `{"data":[`+mountedBody+`],"pagination":{"total":1,"count":1,"skip":0,"limit":200}}`)
	}
	f.routes["GET /api/v1/sessions/dd773869-b1e1-4ff7-aba9-ffbb98a1145b"] = jsonReply(`{"state":"Working","result":{"result":"None","message":""}}`)
	var unpub bool
	f.routes["POST /api/v1/dataIntegration/dd773869-b1e1-4ff7-aba9-ffbb98a1145b/unpublish"] = func(w http.ResponseWriter, r *http.Request) {
		unpub = true
		w.WriteHeader(201)
		fmt.Fprint(w, `{"state":"Starting"}`)
	}
	c := f.client()
	id, err := c.Publish(context.Background(), "8574bac8", "10.250.0.201", []string{"{67f4d30e}", "DEV__dev_vdb"}, "vvr restore r1")
	if err != nil {
		t.Fatal(err)
	}
	if id != "dd773869-b1e1-4ff7-aba9-ffbb98a1145b" {
		t.Fatalf("id %s", id)
	}
	if body["type"] != "ISCSITarget" || body["restorePointId"] != "8574bac8" {
		t.Fatalf("body %v", body)
	}
	ips, _ := body["allowedIps"].([]any)
	if len(ips) != 1 || ips[0] != "10.250.0.201" {
		t.Fatalf("allowedIps %v", body["allowedIps"])
	}
	dn, _ := body["diskNames"].([]any)
	if len(dn) != 2 {
		t.Fatalf("diskNames %v", body["diskNames"])
	}
	m, err := c.WaitMounted(context.Background(), id, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if m.Port != 3261 || m.ServerIPs[0] != "10.250.0.180" || len(m.Disks) != 2 {
		t.Fatalf("mount %+v", m)
	}
	if err := c.Unpublish(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if !unpub {
		t.Fatal("unpublish not called")
	}
}

func TestWaitMountedReportsFailedPublishSession(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/dataIntegration"] = jsonReply(`{"data":[],"pagination":{"total":0,"count":0,"skip":0,"limit":200}}`)
	f.routes["GET /api/v1/sessions/s1"] = jsonReply(`{"state":"Stopped","result":{"result":"Failed","message":"Unsupported platform"}}`)
	_, err := f.client().WaitMounted(context.Background(), "s1", time.Second)
	if err == nil || !strings.Contains(err.Error(), "Unsupported platform") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitMountedTimesOut(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/dataIntegration"] = jsonReply(`{"data":[],"pagination":{"total":0,"count":0,"skip":0,"limit":200}}`)
	f.routes["GET /api/v1/sessions/s1"] = jsonReply(`{"state":"Working","result":{"result":"None","message":""}}`)
	c := f.client()
	c.published = map[string]string{"s1": "rp-1"}
	_, err := c.WaitMounted(context.Background(), "s1", 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not present restore point rp-1 within") {
		t.Fatalf("err = %v", err)
	}
}

func TestInsecureTLSRequiredForSelfSigned(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"access_token": "t", "refresh_token": "r"})
	}))
	defer srv.Close()
	strict, _ := New(Config{BaseURL: srv.URL, Username: "u", Password: "p"})
	if _, err := strict.RestorePoints(context.Background(), RestorePointFilter{}); err == nil {
		t.Fatal("self-signed certificate must be refused by default")
	}
	loose, _ := New(Config{BaseURL: srv.URL, Username: "u", Password: "p", InsecureTLS: true})
	// the fake only knows the token path, so the list call 200s with the token JSON, which has no data
	if _, err := loose.RestorePoints(context.Background(), RestorePointFilter{}); err != nil {
		t.Fatalf("insecure client: %v", err)
	}
}

func TestPublishSaysWhetherVBRAnswered(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["POST /api/v1/dataIntegration/publish"] = func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"restore point is locked"}`, http.StatusConflict)
	}
	_, err := f.client().Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x")
	if err == nil || !Answered(err) {
		t.Fatalf("a refusal VBR answered with HTTP 409 must be Answered: %v", err)
	}
	// no answer: the server hangs up
	f.routes["POST /api/v1/dataIntegration/publish"] = func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}
	_, err = f.client().Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x")
	if err == nil || Answered(err) {
		t.Fatalf("a dropped connection is no answer: %v", err)
	}
	// 2xx without a session id: VBR may have made a mount, so it is not a refusal
	f.routes["POST /api/v1/dataIntegration/publish"] = jsonReply(`{}`)
	_, err = f.client().Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x")
	if err == nil || Answered(err) {
		t.Fatalf("an answer with no session id is not a refusal: %v", err)
	}
}

// A login that fails is a failure before the publish request is sent: nothing was presented. A request that was sent
// and got no answer is not (#118).
func TestPublishSaysWhenTheRequestWasNeverSent(t *testing.T) {
	f := newFakeVBR(t)
	bad, _ := New(Config{BaseURL: f.srv.URL, Username: "svc", Password: "wrong"})
	if _, err := bad.Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x"); err == nil || !NotSent(err) || Answered(err) {
		t.Fatalf("a refused login sends no publish request: %v", err)
	}
	f.mu.Lock()
	for _, c := range f.calls {
		if strings.Contains(c, "dataIntegration/publish") {
			t.Fatalf("the publish request was sent: %v", f.calls)
		}
	}
	f.mu.Unlock()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	down, _ := New(Config{BaseURL: gone.URL, Username: "svc", Password: "s3cret"})
	if _, err := down.Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x"); err == nil || !NotSent(err) {
		t.Fatalf("a login that cannot connect sends no publish request: %v", err)
	}
	f.routes["POST /api/v1/dataIntegration/publish"] = func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}
	if _, err := f.client().Publish(context.Background(), "rp", "10.0.0.1", nil, "v2v move x"); err == nil || NotSent(err) {
		t.Fatalf("a dropped publish request was sent: %v", err)
	}
}

// VBR 13.1 lists restore points with malwareStatus; a clean inline scan is recorded only there (issue 144).
func TestRestorePointMalwareStatusAsVBRSendsIt(t *testing.T) {
	f := newFakeVBR(t)
	f.routes["GET /api/v1/restorePoints"] = jsonReply(`{"data":[
	 {"platformName":"VMware","type":"Full","malwareStatus":"Clean","guestOsFamily":"Linux","id":"a","name":"x","creationTime":"2026-11-25T03:00:00Z"},
	 {"platformName":"VMware","type":"Full","malwareStatus":"NotScanned","guestOsFamily":"Linux","id":"b","name":"x","creationTime":"2026-11-24T03:00:00Z"}],
	 "pagination":{"total":2,"count":2,"skip":0,"limit":200}}`)
	rps, err := f.client().RestorePoints(context.Background(), RestorePointFilter{})
	if err != nil || len(rps) != 2 {
		t.Fatalf("%v %v", rps, err)
	}
	got := map[string]bool{}
	for _, rp := range rps {
		got[rp.ID] = rp.ScannedInline()
	}
	if !got["a"] || got["b"] {
		t.Fatalf("inline scan by status: %v", got)
	}
}
