package classic

import (
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const passwordsAnswer = `{"passwords":[{"username":"admin","password":"not-this-one"},{"username":"root","password":"` + rootPasswordMarker + `"}]}`

func controlAPI() *fakeAPI {
	f := standardAPI()
	for _, p := range []string{
		"SoftLayer_Virtual_Guest/1001/powerOffSoft", "SoftLayer_Virtual_Guest/1001/powerOff", "SoftLayer_Virtual_Guest/1001/powerOn",
		"SoftLayer_Virtual_Guest/1001/executeRescueLayer", "SoftLayer_Virtual_Guest/1001/rebootDefault",
		"SoftLayer_Hardware_Server/2002/powerOff", "SoftLayer_Hardware_Server/2002/powerOn",
		"SoftLayer_Hardware_Server/2002/bootToRescueLayer", "SoftLayer_Hardware_Server/2002/rebootDefault",
	} {
		f.answers[p] = "true"
	}
	f.answers["SoftLayer_Virtual_Guest/1001/getOperatingSystem"] = passwordsAnswer
	f.answers["SoftLayer_Hardware_Server/2002/getOperatingSystem"] = passwordsAnswer
	return f
}

// The calls the client may make that change a server, as the verb and the Classic method (spec 5.1 item 3, D229). This list is the
// whole of what the tool may do to a server: stop it, start it, start and end rescue, and read the recorded root password.
var allowedCalls = []string{
	"GET SoftLayer_Hardware_Server/getOperatingSystem",
	"GET SoftLayer_Hardware_Server/powerOff",
	"GET SoftLayer_Hardware_Server/powerOn",
	"GET SoftLayer_Hardware_Server/rebootDefault",
	"GET SoftLayer_Virtual_Guest/executeRescueLayer",
	"GET SoftLayer_Virtual_Guest/getOperatingSystem",
	"GET SoftLayer_Virtual_Guest/powerOff",
	"GET SoftLayer_Virtual_Guest/powerOffSoft",
	"GET SoftLayer_Virtual_Guest/powerOn",
	"GET SoftLayer_Virtual_Guest/rebootDefault",
	"POST SoftLayer_Hardware_Server/bootToRescueLayer",
}

func TestTheClientMakesExactlyTheAllowedCalls(t *testing.T) {
	f := controlAPI()
	c := newTestClient(t, f)
	ctx := t.Context()
	for name, err := range map[string]error{
		"vsi soft off": c.PowerOffSoft(ctx, VirtualServer, 1001), "vsi hard off": c.PowerOff(ctx, VirtualServer, 1001),
		"vsi on": c.PowerOn(ctx, VirtualServer, 1001), "vsi rescue": c.StartRescue(ctx, VirtualServer, 1001), "vsi end": c.EndRescue(ctx, VirtualServer, 1001),
		"bm off": c.PowerOff(ctx, BareMetal, 2002), "bm on": c.PowerOn(ctx, BareMetal, 2002),
		"bm rescue": c.StartRescue(ctx, BareMetal, 2002), "bm end": c.EndRescue(ctx, BareMetal, 2002),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, k := range []struct {
		kind Kind
		id   int
	}{{VirtualServer, 1001}, {BareMetal, 2002}} {
		if _, err := c.RootPassword(ctx, k.kind, k.id); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, r := range f.requests {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/v3.1/"), ".json"), "/")
		seen[r.Method+" "+parts[0]+"/"+parts[2]] = true
	}
	var got []string
	for k := range seen {
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(allowedCalls, "\n") {
		t.Fatalf("the client made\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(allowedCalls, "\n"))
	}
}

func TestOnlyBareMetalRescueStartIsAPostAndItsParametersAreEmpty(t *testing.T) {
	f := controlAPI()
	var body string
	f.onRequest = func(r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
		}
	}
	c := newTestClient(t, f)
	if err := c.StartRescue(t.Context(), BareMetal, 2002); err != nil {
		t.Fatal(err)
	}
	if body != `{"parameters":[]}` {
		t.Fatalf("body %q", body)
	}
}

func TestABareMetalServerHasNoSoftPowerOff(t *testing.T) {
	f := controlAPI()
	if err := newTestClient(t, f).PowerOffSoft(t.Context(), BareMetal, 2002); help.CodeOf(err) != "classic-no-soft-power-off" || len(f.requests) != 0 {
		t.Fatalf("%v %d", err, len(f.requests))
	}
}

func TestACallThatAnswersFalseIsAnError(t *testing.T) {
	f := controlAPI()
	f.answers["SoftLayer_Virtual_Guest/1001/executeRescueLayer"] = "false"
	if err := newTestClient(t, f).StartRescue(t.Context(), VirtualServer, 1001); help.CodeOf(err) != "classic-action-refused" {
		t.Fatalf("%v", err)
	}
}

func TestRescueRefusedByTheAPIIsReportedPlainly(t *testing.T) {
	f := controlAPI()
	f.status = http.StatusInternalServerError
	err := newTestClient(t, f).StartRescue(t.Context(), VirtualServer, 1001)
	if help.CodeOf(err) != "classic-request-failed" || strings.Contains(err.Error(), testKey) {
		t.Fatalf("%v", err)
	}
}

func TestRootPasswordIsTheRecordedRootOne(t *testing.T) {
	f := controlAPI()
	c := newTestClient(t, f)
	pw, err := c.RootPassword(t.Context(), VirtualServer, 1001)
	if err != nil || string(pw) != rootPasswordMarker {
		t.Fatalf("%q %v", pw, err)
	}
	f.answers["SoftLayer_Virtual_Guest/1001/getOperatingSystem"] = `{"passwords":[{"username":"admin","password":"x"}]}`
	if _, err := c.RootPassword(t.Context(), VirtualServer, 1001); help.CodeOf(err) != "classic-no-root-password" {
		t.Fatalf("%v", err)
	}
	f.answers["SoftLayer_Virtual_Guest/1001/getOperatingSystem"] = `{"passwords":[{"username":"root","password":""}]}`
	if _, err := c.RootPassword(t.Context(), VirtualServer, 1001); help.CodeOf(err) != "classic-no-root-password" {
		t.Fatalf("%v", err)
	}
}

func TestRootPasswordIsNeverInAnError(t *testing.T) {
	f := controlAPI()
	f.answers["SoftLayer_Virtual_Guest/1001/getOperatingSystem"] = `not json ` + rootPasswordMarker
	_, err := newTestClient(t, f).RootPassword(t.Context(), VirtualServer, 1001)
	if err == nil || strings.Contains(err.Error(), rootPasswordMarker) {
		t.Fatalf("%v", err)
	}
}

func TestEveryNameOfAClassicMethodIsInTheAllowedList(t *testing.T) {
	// the Classic method names appear in control.go only, each once as a constant
	b := readFile(t, "control.go")
	for _, w := range []string{"powerOffSoft", "powerOff", "powerOn", "executeRescueLayer", "bootToRescueLayer", "rebootDefault", "getOperatingSystem"} {
		if !strings.Contains(b, `"`+w+`"`) {
			t.Errorf("control.go has no constant for %s", w)
		}
	}
	if n := strings.Count(b, "http.MethodPost"); n != 1 {
		t.Errorf("control.go uses http.MethodPost %d times; only the bare metal rescue start is a POST", n)
	}
}
