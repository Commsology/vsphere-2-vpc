package classic

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The answers below are shaped like the Classic REST API's answers to the object masks the client asks for. Every value
// is made up: the addresses are from documentation ranges and the password is a marker no test may find in an output.
const rootPasswordMarker = "fake-root-password-marker"

const vsiAnswer = `{"id":1001,"hostname":"web01","domain":"example.test","fullyQualifiedDomainName":"web01.example.test",
"maxCpu":4,"maxMemory":8192,"datacenter":{"name":"fra02"},"powerState":{"keyName":"RUNNING"},
"operatingSystem":{"softwareLicense":{"softwareDescription":{"referenceCode":"UBUNTU_22_64","longDescription":"Ubuntu 22.04-64 Minimal for VSI"}},
 "passwords":[{"username":"root","password":"` + rootPasswordMarker + `"}]},
"blockDevices":[
 {"device":"0","diskImage":{"name":"web01-boot","capacity":25,"units":"GB"}},
 {"device":"1","diskImage":{"name":"web01-swap","capacity":2,"units":"GB","description":"SWAP"}},
 {"device":"2","diskImage":{"name":"web01-data","capacity":100,"units":"GB"}},
 {"device":"3","diskImage":{"name":"web01-metadata","capacity":64,"units":"MB"}}],
"primaryIpAddress":"203.0.113.10","primaryBackendIpAddress":"10.118.0.10",
"networkComponents":[{"port":0,"macAddress":"06:aa:00:00:00:01","primaryIpAddress":"10.118.0.10"},{"port":1,"macAddress":"06:aa:00:00:00:02","primaryIpAddress":"203.0.113.10"}],
"networkVlans":[{"vlanNumber":1101,"networkSpace":"PRIVATE"},{"vlanNumber":1102,"networkSpace":"PUBLIC"}],
"allowedNetworkStorage":[
 {"id":55,"nasType":"ISCSI","username":"SL02SEL000000-1","capacityGb":500,"serviceResourceBackendIpAddress":"10.1.2.3"},
 {"id":56,"nasType":"NAS","username":"SL02SEV000000-2","capacityGb":100,"serviceResourceBackendIpAddress":"10.1.2.4"}]}`

const bmAnswer = `{"id":2002,"hostname":"db01","domain":"example.test","fullyQualifiedDomainName":"db01.example.test",
"processorPhysicalCoreAmount":16,"memoryCapacity":64,"datacenter":{"name":"fra02"},
"operatingSystem":{"softwareLicense":{"softwareDescription":{"referenceCode":"WIN_2022-STD_64","longDescription":"Windows Server 2022 Standard Edition (64 bit)"}}},
"hardDrives":[{"capacity":960},{"capacity":960}],
"primaryIpAddress":"203.0.113.20","primaryBackendIpAddress":"10.118.0.20",
"networkComponents":[{"port":0,"macAddress":"0c:c4:00:00:00:01","primaryIpAddress":"203.0.113.20"},{"port":2,"macAddress":"0c:c4:00:00:00:03","primaryIpAddress":"10.118.0.20"}],
"backendNetworkComponents":[{"port":0},{"port":1}],
"networkVlans":[{"vlanNumber":1101,"networkSpace":"PRIVATE"},{"vlanNumber":1102,"networkSpace":"PUBLIC"}],
"allowedNetworkStorage":[]}`

// fakeAPI serves the answers and records every request.
type fakeAPI struct {
	mu       sync.Mutex
	requests []*http.Request
	answers  map[string]string // path below /rest/v3.1 to JSON
	status   int
	// onRequest, when set, sees each request after it is recorded
	onRequest func(*http.Request)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	if f.onRequest != nil {
		f.onRequest(r)
	}
	if user, pw, ok := r.BasicAuth(); !ok || user != "apikey" || pw != testKey {
		http.Error(w, `{"error":"Invalid API key `+pw+`","code":"SoftLayer_Exception_InvalidLogin"}`, http.StatusUnauthorized)
		return
	}
	if f.status != 0 {
		http.Error(w, `{"error":"broken, key `+testKey+`"}`, f.status)
		return
	}
	path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/v3.1/"), ".json")
	if body, ok := f.answers[path]; ok {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
		return
	}
	http.Error(w, `{"error":"Unable to find object with id","code":"SoftLayer_Exception_ObjectNotFound"}`, http.StatusNotFound)
}

func newTestClient(t *testing.T, f *fakeAPI) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := New(Config{URL: srv.URL + "/rest/v3.1", APIKey: testKey, CAPEM: string(pemBytes)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func standardAPI() *fakeAPI {
	return &fakeAPI{answers: map[string]string{
		"SoftLayer_Virtual_Guest/1001/getObject":             vsiAnswer,
		"SoftLayer_Hardware_Server/2002/getObject":           bmAnswer,
		"SoftLayer_Hardware_Server/2002/getServerPowerState": `"on"`,
	}}
}

func TestDescribeVirtualServer(t *testing.T) {
	c := newTestClient(t, standardAPI())
	s, err := c.Describe(t.Context(), VirtualServer, 1001)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != 1001 || s.Kind != VirtualServer || s.Hostname != "web01" || s.Domain != "example.test" || s.Datacenter != "fra02" ||
		s.Cores != 4 || s.MemoryMB != 8192 || s.PowerState != PowerOn {
		t.Fatalf("%+v", s)
	}
	if s.OS != "Ubuntu 22.04-64 Minimal for VSI" || s.OSCode != "UBUNTU_22_64" {
		t.Fatalf("os %q %q", s.OS, s.OSCode)
	}
	if s.PrivateIP != "10.118.0.10" || s.PublicIP != "203.0.113.10" || s.PrivateVLAN != 1101 || s.PublicVLAN != 1102 || s.PortRedundancy {
		t.Fatalf("network %+v", s)
	}
	want := []Disk{{Device: "0", Name: "web01-boot", SizeBytes: 25 << 30}, {Device: "1", Name: "web01-swap", SizeBytes: 2 << 30, Swap: true},
		{Device: "2", Name: "web01-data", SizeBytes: 100 << 30}, {Device: "3", Name: "web01-metadata", SizeBytes: 64 << 20, Metadata: true}}
	if len(s.Disks) != len(want) {
		t.Fatalf("disks %+v", s.Disks)
	}
	for i := range want {
		if s.Disks[i] != want[i] {
			t.Errorf("disk %d: %+v, want %+v", i, s.Disks[i], want[i])
		}
	}
	if len(s.NICs) != 2 || s.NICs[0] != (NIC{Port: 0, MAC: "06:aa:00:00:00:01", IP: "10.118.0.10", Private: true}) || s.NICs[1].Private {
		t.Fatalf("nics %+v", s.NICs)
	}
	if len(s.Storage) != 2 || s.Storage[0] != (Storage{Kind: StorageBlock, ID: 55, Name: "SL02SEL000000-1", CapacityGB: 500, Address: "10.1.2.3"}) ||
		s.Storage[1].Kind != StorageFile || s.Storage[1].ID != 56 {
		t.Fatalf("storage %+v", s.Storage)
	}
}

func TestDescribeBareMetalServer(t *testing.T) {
	c := newTestClient(t, standardAPI())
	s, err := c.Describe(t.Context(), BareMetal, 2002)
	if err != nil {
		t.Fatal(err)
	}
	if s.Kind != BareMetal || s.Cores != 16 || s.MemoryMB != 64*1024 || s.PowerState != PowerOn || s.OSCode != "WIN_2022-STD_64" {
		t.Fatalf("%+v", s)
	}
	if !s.PortRedundancy {
		t.Fatal("two private ports are port redundancy")
	}
	if len(s.Disks) != 2 || s.Disks[0] != (Disk{Device: "0", Name: "drive 0", SizeBytes: 960_000_000_000}) || s.Disks[1].Device != "1" {
		t.Fatalf("disks %+v", s.Disks)
	}
	if len(s.Storage) != 0 {
		t.Fatalf("storage %+v", s.Storage)
	}
}

func TestPowerStateNames(t *testing.T) {
	for state, want := range map[string]PowerState{"RUNNING": PowerOn, "HALTED": PowerOff, "PAUSED": PowerOther, "": PowerOther} {
		f := standardAPI()
		f.answers["SoftLayer_Virtual_Guest/1001/getObject"] = strings.Replace(vsiAnswer, `"RUNNING"`, `"`+state+`"`, 1)
		s, err := newTestClient(t, f).Describe(t.Context(), VirtualServer, 1001)
		if err != nil || s.PowerState != want {
			t.Errorf("%q: %v %v", state, s.PowerState, err)
		}
	}
	f := standardAPI()
	f.answers["SoftLayer_Hardware_Server/2002/getServerPowerState"] = `"off"`
	if s, err := newTestClient(t, f).Describe(t.Context(), BareMetal, 2002); err != nil || s.PowerState != PowerOff {
		t.Fatalf("%v %v", s.PowerState, err)
	}
}

// passwordValue matches a mask field that is the password itself, as in "passwords[username,password]", and not the list
// of users that have one.
var passwordValue = regexp.MustCompile(`(?i)\bpassword\b`)

func TestDescribeAsksOnlyWithGETAndNeverForAPassword(t *testing.T) {
	f := standardAPI()
	c := newTestClient(t, f)
	if _, err := c.Describe(t.Context(), VirtualServer, 1001); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Describe(t.Context(), BareMetal, 2002); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		// the mask may ask which user names have a password recorded ("passwords[username]"), never the password itself
		if query, _ := url.QueryUnescape(r.URL.RawQuery); passwordValue.MatchString(query) || strings.Contains(r.URL.String(), testKey) {
			t.Errorf("the request %s asks for a password or carries the key", r.URL)
		}
	}
}

func TestTheRootPasswordAndKeyAreInNoOutput(t *testing.T) {
	c := newTestClient(t, standardAPI())
	s, err := c.Describe(t.Context(), VirtualServer, 1001)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	text := string(b) + s.OS
	if strings.Contains(text, rootPasswordMarker) || strings.Contains(text, testKey) {
		t.Fatalf("a secret is in the description: %s", b)
	}
}

func TestErrorsNeverCarryTheKey(t *testing.T) {
	f := standardAPI()
	srv := httptest.NewTLSServer(f)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	wrong, err := New(Config{URL: srv.URL + "/rest/v3.1", APIKey: "another-fake-key", CAPEM: string(pemBytes)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrong.Describe(t.Context(), VirtualServer, 1001)
	if help.CodeOf(err) != "classic-access-denied" || strings.Contains(err.Error(), "another-fake-key") {
		t.Fatalf("%v", err)
	}
	f.status = http.StatusInternalServerError
	right, err := New(Config{URL: srv.URL + "/rest/v3.1", APIKey: testKey, CAPEM: string(pemBytes)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = right.Describe(t.Context(), VirtualServer, 1001)
	if help.CodeOf(err) != "classic-request-failed" || strings.Contains(err.Error(), testKey) {
		t.Fatalf("%v", err)
	}
	srv.Close()
	_, err = right.Describe(t.Context(), VirtualServer, 1001)
	if help.CodeOf(err) != "classic-request-failed" || strings.Contains(err.Error(), testKey) {
		t.Fatalf("%v", err)
	}
}

func TestAServerThatIsNotThereIsNotFound(t *testing.T) {
	_, err := newTestClient(t, standardAPI()).Describe(t.Context(), VirtualServer, 9)
	if help.CodeOf(err) != "classic-not-found" {
		t.Fatalf("%v", err)
	}
}

func TestAnAnswerThatIsNotJSONIsUnreadable(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Virtual_Guest/1001/getObject"] = "<html>"
	_, err := newTestClient(t, f).Describe(t.Context(), VirtualServer, 1001)
	if help.CodeOf(err) != "classic-output-unreadable" {
		t.Fatalf("%v", err)
	}
}

func TestResolveByIDNeedsNoCall(t *testing.T) {
	f := standardAPI()
	id, err := newTestClient(t, f).ResolveID(t.Context(), VirtualServer, " 1001 ")
	if err != nil || id != 1001 || len(f.requests) != 0 {
		t.Fatalf("%d %v %d", id, err, len(f.requests))
	}
}

func TestResolveByHostname(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Account/getVirtualGuests"] = `[{"id":1001,"hostname":"web01","domain":"example.test"}]`
	c := newTestClient(t, f)
	for _, ref := range []string{"web01", "web01.example.test", "WEB01"} {
		id, err := c.ResolveID(t.Context(), VirtualServer, ref)
		if err != nil || id != 1001 {
			t.Errorf("%s: %d %v", ref, id, err)
		}
	}
	f.answers["SoftLayer_Account/getHardware"] = `[{"id":2002,"hostname":"db01","domain":"example.test"}]`
	if id, err := c.ResolveID(t.Context(), BareMetal, "db01"); err != nil || id != 2002 {
		t.Fatalf("%d %v", id, err)
	}
}

func TestAHostnameThatMatchesTwoServersIsRefused(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Account/getVirtualGuests"] = `[{"id":1001,"hostname":"web01","domain":"a.test"},{"id":1002,"hostname":"web01","domain":"b.test"}]`
	c := newTestClient(t, f)
	_, err := c.ResolveID(t.Context(), VirtualServer, "web01")
	if help.CodeOf(err) != "classic-server-ambiguous" || !strings.Contains(err.Error(), "1001") || !strings.Contains(err.Error(), "1002") {
		t.Fatalf("%v", err)
	}
	if id, err := c.ResolveID(t.Context(), VirtualServer, "web01.b.test"); err != nil || id != 1002 {
		t.Fatalf("the full name tells them apart: %d %v", id, err)
	}
}

func TestAHostnameThatMatchesNoServerIsNotFound(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Account/getVirtualGuests"] = `[]`
	_, err := newTestClient(t, f).ResolveID(t.Context(), VirtualServer, "nobody")
	if help.CodeOf(err) != "classic-not-found" {
		t.Fatalf("%v", err)
	}
}

func TestAnEmptyOrUnsafeNameIsRefusedBeforeAnyCall(t *testing.T) {
	f := standardAPI()
	c := newTestClient(t, f)
	for _, ref := range []string{"", "  ", "web01/../x", "web 01", "a?b"} {
		if _, err := c.ResolveID(t.Context(), VirtualServer, ref); help.CodeOf(err) != "classic-name-invalid" {
			t.Errorf("%q: %v", ref, err)
		}
	}
	if len(f.requests) != 0 {
		t.Fatal("a call was made")
	}
}

// The client reads; it never reloads, cancels or changes a network (spec 5.1 item 3, D229). The words are built from
// parts so that this file does not hold them itself.
func TestTheClientHoldsNoReloadCancelOrNetworkChangeCall(t *testing.T) {
	forbidden := []string{"re" + "load", "can" + "cel", "create" + "Object", "delete" + "Object", "edit" + "Object", "network" + "-change",
		"Network" + "Change", "assign" + "Vlan", "un" + "assign", "Order" + "Service", "place" + "Order", "set" + "Network", "Os" + "Reload", "reload" + "Current"}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no source files found", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		low := strings.ToLower(string(b))
		for _, w := range forbidden {
			if strings.Contains(low, strings.ToLower(w)) {
				t.Errorf("%s contains %q", f, w)
			}
		}
	}
}

func TestTheReadingClientUsesOnlyGET(t *testing.T) {
	b, err := os.ReadFile("client.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"MethodPost", "MethodPut", "MethodDelete", "MethodPatch"} {
		if strings.Contains(string(b), m) {
			t.Errorf("client.go uses %s", m)
		}
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDescribeSaysWhetherClassicRecordsAPasswordWithoutReadingIt(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Virtual_Guest/1002/getObject"] = strings.Replace(strings.Replace(vsiAnswer, `"id":1001`, `"id":1002`, 1),
		`"passwords":[{"username":"root","password":"`+rootPasswordMarker+`"}]`, `"passwords":[{"username":"Administrator","password":"`+rootPasswordMarker+`"}]`, 1)
	f.answers["SoftLayer_Virtual_Guest/1003/getObject"] = strings.Replace(strings.Replace(vsiAnswer, `"id":1001`, `"id":1003`, 1),
		`"passwords":[{"username":"root","password":"`+rootPasswordMarker+`"}]`, `"passwords":[]`, 1)
	c := newTestClient(t, f)
	for _, tc := range []struct {
		kind Kind
		id   int
		want bool
	}{{VirtualServer, 1001, true}, {VirtualServer, 1002, true}, {VirtualServer, 1003, false}, {BareMetal, 2002, false}} {
		s, err := c.Describe(t.Context(), tc.kind, tc.id)
		if err != nil || s.RootPasswordRecorded != tc.want {
			t.Errorf("%s %d: recorded %v (%v), want %v", tc.kind, tc.id, s.RootPasswordRecorded, err, tc.want)
		}
		if b, _ := json.Marshal(s); strings.Contains(string(b), rootPasswordMarker) {
			t.Errorf("the password is in the description of %d", tc.id)
		}
	}
	for _, r := range f.requests {
		if query, _ := url.QueryUnescape(r.URL.RawQuery); strings.Contains(r.URL.Path, "getObject") && !strings.Contains(query, "passwords[username]") {
			t.Errorf("the describe %s does not ask for the names of the users that have a password", r.URL)
		}
	}
}

func describeDisks(t *testing.T, blockDevices string) []Disk {
	t.Helper()
	f := standardAPI()
	f.answers["SoftLayer_Virtual_Guest/1003/getObject"] = `{"id":1003,"hostname":"lab","domain":"example.test","powerState":{"keyName":"RUNNING"},"blockDevices":[` + blockDevices + `]}`
	s, err := newTestClient(t, f).Describe(t.Context(), VirtualServer, 1003)
	if err != nil {
		t.Fatal(err)
	}
	return s.Disks
}

func TestDescribeFindsTheConfigurationDiskWhateverItsDeviceNumberAndName(t *testing.T) {
	disks := describeDisks(t, `
 {"device":"0","diskImage":{"name":"lab-boot","capacity":25,"units":"GB"}},
 {"device":"1","diskImage":{"name":"lab-swap","capacity":2,"units":"GB","description":"SWAP"}},
 {"device":"2","diskImage":{"name":"lab-data","capacity":25,"units":"GB"}},
 {"device":"7","diskImage":{"name":"lab-7231","capacity":64,"units":"MB"}}`)
	for _, d := range disks {
		if want := d.Device == "7"; d.Metadata != want {
			t.Errorf("device %s: Metadata is %v, want %v", d.Device, d.Metadata, want)
		}
	}
}

func TestDescribeTakesAMetadataDescriptionAsTheConfigurationDisk(t *testing.T) {
	disks := describeDisks(t, `
 {"device":"0","diskImage":{"name":"lab-boot","capacity":25,"units":"GB"}},
 {"device":"5","diskImage":{"name":"lab-5","capacity":1,"units":"GB","description":"Config Metadata disk"}}`)
	if disks[0].Metadata || !disks[1].Metadata {
		t.Fatalf("%+v", disks)
	}
}

func TestDescribeKeepsA64MBBootDiskAndALargerDiskNamedForSize(t *testing.T) {
	disks := describeDisks(t, `
 {"device":"0","diskImage":{"name":"tiny-boot","capacity":64,"units":"MB"}},
 {"device":"2","diskImage":{"name":"lab-data","capacity":65,"units":"MB"}}`)
	if disks[0].Metadata || disks[1].Metadata {
		t.Fatalf("%+v", disks)
	}
}

func TestDescribeSkipsACDDeviceAndNamesIt(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Virtual_Guest/1003/getObject"] = `{"id":1003,"hostname":"lab","domain":"example.test","powerState":{"keyName":"RUNNING"},"blockDevices":[
 {"device":"0","mountType":"Disk","diskImage":{"name":"lab-boot","capacity":25,"units":"GB"}},
 {"device":"2","mountType":"Disk","diskImage":{"name":"lab-data","capacity":25,"units":"GB"}},
 {"device":"3","mountType":"cd"}]}`
	s, err := newTestClient(t, f).Describe(t.Context(), VirtualServer, 1003)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Disks) != 2 || s.Disks[1].Device != "2" {
		t.Fatalf("disks %+v", s.Disks)
	}
	if len(s.CDDevices) != 1 || s.CDDevices[0] != "3" {
		t.Fatalf("CD devices %v", s.CDDevices)
	}
}

func TestDescribeKeepsADiskWithNoSizeThatIsNotACD(t *testing.T) {
	disks := describeDisks(t, `
 {"device":"0","mountType":"Disk","diskImage":{"name":"lab-boot","capacity":25,"units":"GB"}},
 {"device":"3","mountType":"Disk"}`)
	if len(disks) != 2 || disks[1].SizeBytes != 0 {
		t.Fatalf("%+v", disks)
	}
}

func TestDescribeMarksTheSwapDisk(t *testing.T) {
	s, err := newTestClient(t, standardAPI()).Describe(t.Context(), VirtualServer, 1001)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range s.Disks {
		if want := d.Device == "1"; d.Swap != want {
			t.Errorf("device %s: Swap is %v, want %v", d.Device, d.Swap, want)
		}
	}
}

func TestDescribeOfAVirtualServerSaysWhetherATransactionIsWorkingOnIt(t *testing.T) {
	f := standardAPI()
	c := newTestClient(t, f)
	s, err := c.Describe(t.Context(), VirtualServer, 1001)
	if err != nil || s.TransactionActive {
		t.Fatalf("a server with no active transaction: %v %v", s.TransactionActive, err)
	}
	f.answers["SoftLayer_Virtual_Guest/1001/getObject"] = strings.Replace(vsiAnswer, `"powerState"`, `"activeTransaction":{"id":5},"powerState"`, 1)
	s, err = c.Describe(t.Context(), VirtualServer, 1001)
	if err != nil || !s.TransactionActive {
		t.Fatalf("a server with an active transaction: %v %v", s.TransactionActive, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if q, _ := url.QueryUnescape(f.requests[0].URL.RawQuery); !strings.Contains(q, "activeTransaction[id]") {
		t.Fatalf("the mask does not ask for the active transaction: %s", q)
	}
}

// The real Classic API sends the capacity of a hardware drive as a string ("4000"), not a number (#666).
func TestDescribeReadsABareMetalDriveCapacitySentAsAString(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Hardware_Server/2002/getObject"] = strings.Replace(bmAnswer, `"hardDrives":[{"capacity":960},{"capacity":960}]`,
		`"hardDrives":[{"capacity":"4000"},{"capacity":"960"}]`, 1)
	s, err := newTestClient(t, f).Describe(t.Context(), BareMetal, 2002)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if len(s.Disks) != 2 || s.Disks[0].SizeBytes != 4_000_000_000_000 || s.Disks[1].SizeBytes != 960_000_000_000 {
		t.Errorf("disks = %+v, want 4000 GB and 960 GB", s.Disks)
	}
}

// A bare metal drive's capacity is in decimal GB (lab server: two drives of "4000", and the operating system shows
// 4,000,225,165,312 bytes), and the disks the system sees are Classic's storage groups, not its drives (#511).
func TestDescribeReadsABareMetalRaidVolumeAsOneDiskOfDecimalGB(t *testing.T) {
	f := standardAPI()
	f.answers["SoftLayer_Hardware_Server/2002/getObject"] = strings.Replace(bmAnswer, `"hardDrives":[{"capacity":960},{"capacity":960}]`,
		`"hardDrives":[{"capacity":"4000"},{"capacity":"4000"}],"storageGroups":[{"diskSpace":"4000","units":"GB","hardDrives":[{"id":1},{"id":2}]}]`, 1)
	s, err := newTestClient(t, f).Describe(t.Context(), BareMetal, 2002)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if len(s.Disks) != 1 || s.Disks[0].SizeBytes != 4_000_000_000_000 || s.Disks[0].Drives != 2 || s.Disks[0].Raid != "RAID 1" || !s.LayoutKnown {
		t.Errorf("disks = %+v layoutKnown %v, want one 4 TB RAID 1 disk of 2 drives", s.Disks, s.LayoutKnown)
	}
	if len(s.Drives) != 2 || s.Drives[0].SizeBytes != 4_000_000_000_000 || s.Drives[1].SizeBytes != 4_000_000_000_000 {
		t.Errorf("drives = %+v, want two of 4 TB", s.Drives)
	}
}

func TestDescribeNamesTheRaidLevelFromTheVolumeAndTheDrives(t *testing.T) {
	for _, c := range []struct {
		drives, space int
		want          string
	}{{2, 8000, "RAID 0"}, {2, 4000, "RAID 1"}, {4, 8000, "RAID 10"}, {4, 12000, "RAID 5"}, {3, 8000, "RAID 5"}, {3, 4000, ""}, {1, 4000, ""}} {
		if got := raidLevel(c.drives, int64(c.space)*1_000_000_000, 4_000_000_000_000); got != c.want {
			t.Errorf("%d drives, %d GB: %q, want %q", c.drives, c.space, got, c.want)
		}
	}
}

func TestDescribeWithNoStorageGroupsKeepsTheDrivesAsDisksAndSaysTheLayoutIsUnknown(t *testing.T) {
	s, err := newTestClient(t, standardAPI()).Describe(t.Context(), BareMetal, 2002)
	if err != nil || s.LayoutKnown || len(s.Disks) != 2 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestDescribeAsksForTheStorageGroupsOfABareMetalServer(t *testing.T) {
	f := standardAPI()
	if _, err := newTestClient(t, f).Describe(t.Context(), BareMetal, 2002); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if q, _ := url.QueryUnescape(f.requests[0].URL.RawQuery); !strings.Contains(q, "storageGroups[") {
		t.Fatalf("the mask does not ask for the storage groups: %s", q)
	}
}
