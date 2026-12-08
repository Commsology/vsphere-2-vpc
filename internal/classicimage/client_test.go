package classicimage

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	testKey    = "classic-test-key-marker"
	exportKey  = "export-test-key-marker"
	templateSv = "SoftLayer_Virtual_Guest_Block_Device_Template_Group"
)

type request struct {
	Method, Path, Query, Body string
}

type fakeAPI struct {
	mu       sync.Mutex
	requests []request
	answers  map[string]string // "METHOD path below /rest/v3.1" to JSON
	status   map[string]int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	key := r.Method + " " + strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/v3.1/"), ".json")
	f.mu.Lock()
	f.requests = append(f.requests, request{r.Method, strings.TrimPrefix(r.URL.Path, "/rest/v3.1/"), query, string(body)})
	f.mu.Unlock()
	if user, pw, ok := r.BasicAuth(); !ok || user != "apikey" || pw != testKey {
		http.Error(w, `{"error":"bad key `+pw+`"}`, http.StatusUnauthorized)
		return
	}
	if code := f.status[key]; code != 0 {
		http.Error(w, `{"error":"broken, keys `+testKey+` `+exportKey+`"}`, code)
		return
	}
	if a, ok := f.answers[key]; ok {
		_, _ = w.Write([]byte(a))
		return
	}
	http.Error(w, `{"error":"Unable to find object with id"}`, http.StatusNotFound)
}

func newClient(t *testing.T, f *fakeAPI) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := New(classic.Config{URL: srv.URL + "/rest/v3.1", APIKey: testKey, CAPEM: string(pemBytes)}, exportKey)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBlockDevicesListsEachDiskWithItsIDAndRole(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"GET SoftLayer_Virtual_Guest/1001/getBlockDevices": `[
 {"id":11,"device":"0","mountType":"Disk","diskImage":{"capacity":100,"units":"GB"}},
 {"id":12,"device":"1","mountType":"Disk","diskImage":{"capacity":2,"units":"GB","description":"SWAP"}},
 {"id":13,"device":"2","mountType":"Disk","diskImage":{"capacity":100,"units":"GB"}},
 {"id":14,"device":"3","mountType":"Disk","diskImage":{"capacity":64,"units":"MB"}},
 {"id":15,"device":"4","mountType":"CD"}]`}}
	got, err := newClient(t, f).BlockDevices(t.Context(), 1001)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("%+v", got)
	}
	want := []struct {
		id         int
		swap, meta bool
		cd         bool
		size       int64
	}{{11, false, false, false, 100 << 30}, {12, true, false, false, 2 << 30}, {13, false, false, false, 100 << 30}, {14, false, true, false, 64 << 20}, {15, false, false, true, 0}}
	for i, w := range want {
		g := got[i]
		if g.ID != w.id || g.Swap != w.swap || g.Metadata != w.meta || g.CD != w.cd || g.SizeBytes != w.size {
			t.Errorf("%d: %+v, want %+v", i, g, w)
		}
	}
}

func TestCaptureAsksForTheNamedDisksOnly(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"POST SoftLayer_Virtual_Guest/1001/createArchiveTransaction": `{"id":9}`}}
	if err := newClient(t, f).Capture(t.Context(), 1001, "v2v-move-1", "made by a move", []int{11, 13}); err != nil {
		t.Fatal(err)
	}
	var body struct{ Parameters []json.RawMessage }
	if err := json.Unmarshal([]byte(f.requests[0].Body), &body); err != nil || len(body.Parameters) != 3 {
		t.Fatalf("%v %s", err, f.requests[0].Body)
	}
	var name string
	var devs []struct{ ID int }
	_ = json.Unmarshal(body.Parameters[0], &name)
	_ = json.Unmarshal(body.Parameters[1], &devs)
	if name != "v2v-move-1" || len(devs) != 2 || devs[0].ID != 11 || devs[1].ID != 13 {
		t.Fatalf("%s %+v", name, devs)
	}
}

func TestCaptureRefusesAnEmptyDiskListAndAnUnsafeName(t *testing.T) {
	f := &fakeAPI{}
	c := newClient(t, f)
	if err := c.Capture(t.Context(), 1001, "v2v-x", "", nil); err == nil {
		t.Error("no disks was accepted")
	}
	for _, n := range []string{"", "a b", "a/b", "A?"} {
		if err := c.Capture(t.Context(), 1001, n, "", []int{1}); err == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	if len(f.requests) != 0 {
		t.Fatal("a call was made")
	}
}

func TestFindImageReadsTheTemplateAndWhetherItsCaptureHasEnded(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"GET SoftLayer_Account/getPrivateBlockDeviceTemplateGroups": `[{"id":77,"name":"v2v-move-1","transaction":{"id":5}}]`}}
	c := newClient(t, f)
	im, err := c.FindImage(t.Context(), "v2v-move-1")
	if err != nil || im.ID != 77 || im.Ready {
		t.Fatalf("%+v %v", im, err)
	}
	f.answers["GET SoftLayer_Account/getPrivateBlockDeviceTemplateGroups"] = `[{"id":77,"name":"v2v-move-1"}]`
	if im, err = c.FindImage(t.Context(), "v2v-move-1"); err != nil || !im.Ready {
		t.Fatalf("%+v %v", im, err)
	}
	if q := f.requests[0].Query; !strings.Contains(q, "v2v-move-1") {
		t.Errorf("the name is not in the filter: %s", q)
	}
	f.answers["GET SoftLayer_Account/getPrivateBlockDeviceTemplateGroups"] = `[{"id":78,"name":"other"}]`
	if _, err = c.FindImage(t.Context(), "v2v-move-1"); help.CodeOf(err) != "classic-image-not-found" {
		t.Errorf("%v", err)
	}
}

func TestExportSendsTheURIAndTheKeyAndTheKeyIsInNoError(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"POST " + templateSv + "/77/copyToIcos": "true"}}
	c := newClient(t, f)
	if err := c.Export(t.Context(), 77, "cos://eu-de/v2v-move-1/disk.vhd"); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Parameters []struct{ URI, IbmApiKey string }
	}
	if err := json.Unmarshal([]byte(f.requests[0].Body), &body); err != nil || len(body.Parameters) != 1 {
		t.Fatalf("%v %s", err, f.requests[0].Body)
	}
	if p := body.Parameters[0]; p.URI != "cos://eu-de/v2v-move-1/disk.vhd" || p.IbmApiKey != exportKey {
		t.Fatalf("%+v", p)
	}
	f.status = map[string]int{"POST " + templateSv + "/77/copyToIcos": 500}
	err := c.Export(t.Context(), 77, "cos://eu-de/bkt/o")
	if err == nil || strings.Contains(err.Error(), exportKey) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("the error shows a key or is nil: %v", err)
	}
}

func TestExportRefusesAnAnswerOfFalseAndAnUnsafeURI(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"POST " + templateSv + "/77/copyToIcos": "false"}}
	c := newClient(t, f)
	if err := c.Export(t.Context(), 77, "cos://eu-de/bkt/o"); help.CodeOf(err) != "classic-action-refused" {
		t.Errorf("%v", err)
	}
	for _, u := range []string{"", "https://eu-de/bkt/o", "cos://eu-de/bkt", "cos://eu de/bkt/o", "cos://eu-de/bkt/o p"} {
		if err := c.Export(t.Context(), 77, u); err == nil {
			t.Errorf("%q was accepted", u)
		}
	}
}

func TestDeleteImageDeletesOnlyATemplateAndAGoneTemplateIsFine(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{"DELETE " + templateSv + "/77": "true"}}
	c := newClient(t, f)
	if err := c.DeleteImage(t.Context(), 77); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteImage(t.Context(), 78); err != nil {
		t.Fatalf("a template that is gone is an error: %v", err)
	}
	for _, r := range f.requests {
		if r.Method == http.MethodDelete && !strings.HasPrefix(r.Path, templateSv+"/") {
			t.Errorf("a delete went to %s", r.Path)
		}
	}
}

// Every request the client can make, by verb and Classic method. A server's own deleteObject cancels the server, so no
// request of this package may reach a server with a delete, and the list is the whole of what the package does.
func TestTheClientMakesExactlyTheAllowedCalls(t *testing.T) {
	f := &fakeAPI{answers: map[string]string{
		"GET SoftLayer_Virtual_Guest/1/getBlockDevices":             `[]`,
		"POST SoftLayer_Virtual_Guest/1/createArchiveTransaction":   `{}`,
		"GET SoftLayer_Account/getPrivateBlockDeviceTemplateGroups": `[{"id":2,"name":"v2v-a"}]`,
		"POST " + templateSv + "/2/copyToIcos":                      "true",
		"DELETE " + templateSv + "/2":                               "true",
	}}
	c := newClient(t, f)
	ctx := t.Context()
	_, _ = c.BlockDevices(ctx, 1)
	_ = c.Capture(ctx, 1, "v2v-a", "", []int{3})
	_, _ = c.FindImage(ctx, "v2v-a")
	_ = c.Export(ctx, 2, "cos://eu-de/bkt/o")
	_ = c.DeleteImage(ctx, 2)
	got := map[string]bool{}
	for _, r := range f.requests {
		parts := strings.Split(strings.TrimSuffix(r.Path, ".json"), "/")
		method := parts[len(parts)-1]
		if r.Method == http.MethodDelete {
			method = "deleteObject"
		}
		got[r.Method+" "+parts[0]+"/"+method] = true
	}
	want := []string{
		"GET SoftLayer_Virtual_Guest/getBlockDevices", "POST SoftLayer_Virtual_Guest/createArchiveTransaction",
		"GET SoftLayer_Account/getPrivateBlockDeviceTemplateGroups", "POST " + templateSv + "/copyToIcos", "DELETE " + templateSv + "/deleteObject",
	}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing %s in %v", w, got)
		}
	}
}

// The package has no call that reloads a server or changes its network, or that orders anything.
func TestThePackageHoldsNoReloadOrOrderCall(t *testing.T) {
	forbidden := []string{"re" + "load", "Order" + "Service", "place" + "Order", "Os" + "Reload", "assign" + "Vlan", "set" + "Network", "power" + "Off", "power" + "On"}
	b, err := os.ReadFile("client.go")
	if err != nil {
		t.Fatal(err)
	}
	low := strings.ToLower(string(b))
	for _, w := range forbidden {
		if strings.Contains(low, strings.ToLower(w)) {
			t.Errorf("client.go contains %q", w)
		}
	}
	if strings.Contains(low, "deleteobject") {
		t.Error("client.go names a delete by its Classic method; the delete of a template is the DELETE verb on the template service")
	}
}
