package api

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const (
	ovaSigned = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRET123&X-Amz-Expires=3600"
	ovaBare   = "https://s3.eu-de.example/bucket/web01.ova"
)

func ovaPlan(url string) plan.Plan {
	return plan.Plan{Version: 1, Kind: plan.SourceOVA, Mode: plan.ModeCold, VM: plan.Source{Name: "web01"},
		OVA: &plan.OVA{URL: url}, Guest: plan.Guest{Family: "linux", Firmware: "bios"},
		Target: plan.Target{Region: "eu-de", Zone: "eu-de-3", ResourceGroup: "rg", VPC: "v2v-vpc", Subnet: "v2v-sn", IP: "10.1.0.20", Name: "web01", Profile: "bx2-2x8"},
		Disks:  []plan.Disk{{Name: "disk1.vmdk", Role: plan.RoleBoot, CapacityGB: 40, VolumeProfile: "general-purpose"}}}
}

// Every answer that carries a plan shows an OVA's address without its query string, whatever route it takes.
func TestNoAnswerShowsTheOVAQuery(t *testing.T) {
	e := newEnv(t, 0)
	sp := store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}
	if err := e.st.SavePlan(sp); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveRecord(store.Record{ID: "m1", Plan: ovaPlan(ovaSigned), Outcome: store.Outcome{Status: store.StatusFailed}}); err != nil {
		t.Fatal(err)
	}
	answers := map[string]*httptest.ResponseRecorder{
		"GET /plans":        get(e.h, "/plans"),
		"GET /plans/p1":     get(e.h, "/plans/p1"),
		"GET /moves":        get(e.h, "/moves"),
		"GET /moves/m1":     get(e.h, "/moves/m1"),
		"start by id":       post(e.h, "/moves", `{"mode":"cold","planId":"p1"}`),
		"start inline":      post(e.h, "/moves", `{"mode":"cold","plan":`+mustJSON(t, ovaPlan(ovaSigned))+`}`),
		"check inline":      post(e.h, "/plans/check", mustJSON(t, ovaPlan(ovaSigned))),
		"check http":        post(e.h, "/plans/check", mustJSON(t, ovaPlan(strings.Replace(ovaSigned, "https", "http", 1)))),
		"batch with an OVA": post(e.h, "/batches/check", `{"batch":{"vms":[{"plan":"w.yaml"}]},"plans":{"w.yaml":`+mustJSON(t, ovaPlan(ovaSigned))+`}}`),
	}
	for name, a := range answers {
		if strings.Contains(a.Body.String(), "SECRET123") || strings.Contains(a.Body.String(), "X-Amz") {
			t.Errorf("%s shows the query: %s", name, a.Body.String())
		}
	}
	if !strings.Contains(answers["GET /plans/p1"].Body.String(), ovaBare) || !strings.Contains(answers["GET /moves/m1"].Body.String(), ovaBare) {
		t.Fatalf("the address without its query is missing: %s", answers["GET /plans/p1"].Body.String())
	}
	// an OVA move starts like any other: v2vd builds its engine and runs it
	if c := answers["start by id"].Code; c != http.StatusAccepted && c != http.StatusCreated && c != http.StatusOK {
		t.Fatalf("start by id: %d %s", answers["start by id"].Code, answers["start by id"].Body.String())
	}
	// the stored plan keeps the full address, for the engine
	if got, _ := e.st.LoadPlan("p1"); got.Plan.OVA.URL != ovaSigned {
		t.Fatalf("stored %q", got.Plan.OVA.URL)
	}
}

// A move started by the id of a saved plan runs with the stored plan's full address.
func TestAMoveStartedByIdGetsTheFullURL(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{d: e.deps}
	got, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, PlanID: "p1"})
	if !ok || got.OVA.URL != ovaSigned {
		t.Fatalf("the engine would get %v %+v", ok, got.OVA)
	}
}

// An inline plan is used exactly as posted: it never acquires the query of a plan another user saved for the same address.
func TestAnInlinePlanNeverAcquiresAnotherPlansQuery(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), CreatedBy: "alice", Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{d: e.deps}
	for _, u := range []string{ovaBare, "https://public.example/free.ova", ovaSigned} {
		in := ovaPlan(u)
		got, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, Plan: &in})
		if !ok || got.OVA.URL != u {
			t.Errorf("an inline plan with %q reached the engine as %v", u, got.OVA)
		}
	}
}

// Whatever form the address takes, no route shows its secret parts: the query, a fragment, a user name and password.
func TestNoRouteShowsAnyPartOfAnOVAAddressThatIsSecret(t *testing.T) {
	variants := []string{
		"https://alice:hunter2@s3.example/bucket/a.ova?X-Amz-Signature=SECRET123",
		"https://s3.example/bucket/a.ova#SECRET123",
		"https://s3.example/bucket/a%2Fb.ova?sig=SECRET123%22%5C",
		"https://s3.example/bucket/a%3Fb.ova?sig=SECRET123",
		"https://s3.example/bucket/a.ova?sig=SECRET123%5C%22",
		"https://s3.example/a.ova?sig=SECRET123&x=%3C%3E",
	}
	for i, u := range variants {
		e := newEnv(t, 0)
		id := fmt.Sprintf("p%d", i)
		if err := e.st.SavePlan(store.SavedPlan{ID: id, Created: time.Now().UTC(), Plan: ovaPlan(u)}); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveRecord(store.Record{ID: "m1", Plan: ovaPlan(u), Outcome: store.Outcome{Status: store.StatusFailed}}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/plans", "/plans/" + id, "/moves", "/moves/m1", "/moves/m1/events"} {
			body := get(e.h, path).Body.String()
			for _, secret := range []string{"SECRET123", "hunter2", "alice", "X-Amz"} {
				if strings.Contains(body, secret) {
					t.Errorf("GET %s with %q shows %q: %s", path, u, secret, body)
				}
			}
		}
		for name, a := range map[string]*httptest.ResponseRecorder{
			"start by id":  post(e.h, "/moves", `{"mode":"cold","planId":"`+id+`"}`),
			"start inline": post(e.h, "/moves", `{"mode":"cold","plan":`+mustJSON(t, ovaPlan(u))+`}`),
			"check":        post(e.h, "/plans/check", mustJSON(t, ovaPlan(u))),
			"batch check":  post(e.h, "/batches/check", `{"batch":{"vms":[{"plan":"w.yaml"}]},"plans":{"w.yaml":`+mustJSON(t, ovaPlan(u))+`}}`),
		} {
			body := a.Body.String()
			for _, secret := range []string{"SECRET123", "hunter2", "alice", "X-Amz"} {
				if strings.Contains(body, secret) {
					t.Errorf("%s with %q shows %q: %s", name, u, secret, body)
				}
			}
		}
	}
}

// A plan with an address that carries a user name, a password or a fragment is refused, naming the address without them.
func TestAnOVAAddressWithCredentialsOrAFragmentIsRefused(t *testing.T) {
	e := newEnv(t, 0)
	for _, u := range []string{"https://alice:hunter2@s3.example/a.ova", "https://alice@s3.example/a.ova?sig=SECRET123", "https://s3.example/a.ova#SECRET123"} {
		a := post(e.h, "/plans/check", mustJSON(t, ovaPlan(u)))
		body := a.Body.String()
		if a.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "ova-url-refused") {
			t.Errorf("%q: %d %s", u, a.Code, body)
		}
		for _, secret := range []string{"SECRET123", "hunter2", "alice"} {
			if strings.Contains(body, secret) {
				t.Errorf("%q: the refusal shows %q: %s", u, secret, body)
			}
		}
	}
}

// An edited plan sent with the id of the saved plan it came from runs with that plan's full address: the page only ever
// has the address without its query, so the server puts the stored one back.
func TestAnEditedPlanWithTheSameIdKeepsTheFullURL(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{d: e.deps}
	edited := ovaPlan(ovaBare)
	edited.Target.Name = "web01-renamed"
	got, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, PlanID: "p1", Plan: &edited})
	if !ok || got.OVA.URL != ovaSigned || got.Target.Name != "web01-renamed" {
		t.Fatalf("the engine would get %v %+v name %q", ok, got.OVA, got.Target.Name)
	}
}

// The saved plan's address is put back only into that plan's own query-less address. Any other address is used as posted,
// and no other saved plan is read.
func TestAnEditedPlanWithAnotherAddressDoesNotGetTheSavedQuery(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	other := "https://s3.eu-de.example/bucket/other.ova?X-Amz-Signature=OTHERSECRET"
	if err := e.st.SavePlan(store.SavedPlan{ID: "p2", Created: time.Now().UTC(), Plan: ovaPlan(other)}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{d: e.deps}
	for _, c := range []struct{ id, url string }{
		{"p1", "https://s3.eu-de.example/bucket/other.ova"},
		{"p2", ovaBare},
		{"p1", "https://elsewhere.example/bucket/web01.ova"},
		{"p1", "https://s3.eu-de.example/bucket/other.ova?x=1"},
	} {
		in := ovaPlan(c.url)
		got, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, PlanID: c.id, Plan: &in})
		if !ok || got.OVA.URL != c.url {
			t.Errorf("id %s with %q reached the engine as %v", c.id, c.url, got.OVA)
		}
	}
}

// With no id, the plan is used as posted; an id that names no plan is not found.
func TestAnEditedPlanWithNoIdIsUsedAsPostedAndAMissingIdIsNotFound(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{d: e.deps}
	in := ovaPlan(ovaBare)
	if got, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, Plan: &in}); !ok || got.OVA.URL != ovaBare {
		t.Fatalf("no id: %v %+v", ok, got.OVA)
	}
	if _, _, ok := srv.planToStart(StartRequest{Mode: plan.ModeCold, PlanID: "nope", Plan: &in}); ok {
		t.Fatal("a missing id was accepted")
	}
}

// POST /moves takes the edited plan and the id together, and the move it starts holds the full address.
func TestStartTakesAnEditedPlanAndItsId(t *testing.T) {
	e := newEnv(t, 0)
	if err := e.st.SavePlan(store.SavedPlan{ID: "p1", Created: time.Now().UTC(), Plan: ovaPlan(ovaSigned)}); err != nil {
		t.Fatal(err)
	}
	edited := ovaPlan(ovaBare)
	rec := post(e.h, "/moves", `{"mode":"cold","planId":"p1","plan":`+mustJSON(t, edited)+`}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "SECRET123") {
		t.Fatalf("the answer shows the query: %s", rec.Body)
	}
	recs, _ := e.st.ListRecords()
	if len(recs) != 1 || recs[0].Plan.OVA == nil || recs[0].Plan.OVA.URL != ovaSigned {
		t.Fatalf("records %+v", recs)
	}
}

const ovaOVFText = `<?xml version="1.0"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1"
 xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vmw="http://www.vmware.com/schema/ovf">
 <References><File ovf:href="disk1.vmdk" ovf:id="f1" ovf:size="3000"/></References>
 <DiskSection><Info>d</Info><Disk ovf:capacity="40" ovf:capacityAllocationUnits="byte * 2^30" ovf:diskId="d1" ovf:fileRef="f1"/></DiskSection>
 <VirtualSystem ovf:id="web01">
  <OperatingSystemSection ovf:id="94" vmw:osType="ubuntu64Guest"><Info>os</Info><Description>Ubuntu</Description></OperatingSystemSection>
  <VirtualHardwareSection><Info>hw</Info>
   <Item><rasd:ResourceType>3</rasd:ResourceType><rasd:VirtualQuantity>2</rasd:VirtualQuantity></Item>
   <Item><rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits><rasd:ResourceType>4</rasd:ResourceType><rasd:VirtualQuantity>4096</rasd:VirtualQuantity></Item>
  </VirtualHardwareSection>
 </VirtualSystem>
</Envelope>`

// POST /plans with source ova reads the OVA's descriptor and saves an OVA plan; no answer shows the link's query, and the
// saved plan keeps it for the engine.
func TestProposeWithSourceOVA(t *testing.T) {
	e := newEnv(t, 0)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []struct {
		name string
		b    []byte
	}{{"web01.ovf", []byte(ovaOVFText)}, {"disk1.vmdk", bytes.Repeat([]byte{1}, 3000)}} {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.b))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(m.b)
	}
	_ = tw.Close()
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.ova", time.Time{}, bytes.NewReader(buf.Bytes()))
	}))
	t.Cleanup(host.Close)
	e.deps.Moves.HTTPClient = host.Client()
	h := New(e.deps)
	full := host.URL + "/bucket/web01.ova?X-Amz-Signature=SECRET123"
	body, _ := json.Marshal(map[string]any{"source": "ova", "ova": full, "subnet": "sn-1", "ip": "10.1.0.20", "stockImage": "ibm-ubuntu-24-04-3-minimal-amd64-2"})
	rec := post(h, "/plans", string(body))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "SECRET123") {
		t.Fatalf("the answer shows the query: %s", rec.Body)
	}
	saved := decode[store.SavedPlan](t, rec)
	if saved.Plan.Kind != plan.SourceOVA || saved.Plan.OVA == nil || saved.Plan.OVA.URL != host.URL+"/bucket/web01.ova" {
		t.Fatalf("answer %+v", saved.Plan.OVA)
	}
	if stored, err := e.st.LoadPlan(saved.ID); err != nil || stored.Plan.OVA.URL != full {
		t.Fatalf("stored %v %+v", err, stored.Plan.OVA)
	}
}
