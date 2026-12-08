package hyperv

import (
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const testPassword = "S3cret-Pa55word!"

// fakeRunner stands in for the WinRM connection: it records every script and answers with recorded PowerShell output.
type fakeRunner struct {
	mu      sync.Mutex
	scripts []string
	reply   func(script string) (string, error)
}

func (f *fakeRunner) Run(_ context.Context, script string) (string, error) {
	f.mu.Lock()
	f.scripts = append(f.scripts, script)
	f.mu.Unlock()
	return f.reply(script)
}

func (f *fakeRunner) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scripts[len(f.scripts)-1]
}

func answer(out string) *fakeRunner {
	return &fakeRunner{reply: func(string) (string, error) { return out, nil }}
}

// recorded is what the describe script prints for a generation 2 VM that is running, with two disks, one network card
// and integration services that report a guest.
const recorded = `{"Matches":1,"Name":"web01","Id":"6f1c0a52-0000-4000-8000-000000000001","State":"Running","Generation":2,"CPUs":4,"MemoryMB":8192,
"HasCheckpoints":false,
"Disks":[
 {"Path":"C:\\Hyper-V\\Virtual Hard Disks\\web01\\web01.vhdx","Format":"VHDX","Size":42949672960,"ControllerType":"SCSI","ControllerNumber":0,"Location":0,"Parent":"","PassThrough":false,"Shared":false,"Boot":true},
 {"Path":"C:\\Hyper-V\\Virtual Hard Disks\\web01\\data.vhd","Format":"VHD","Size":21474836480,"ControllerType":"SCSI","ControllerNumber":0,"Location":1,"Parent":"","PassThrough":false,"Shared":false,"Boot":false}],
"NICs":[{"MAC":"00155D010203","IPs":["10.20.0.5","fe80::215:5dff:fe01:203"]}],
"Kvp":{"OSName":"Windows Server 2019 Datacenter","OSVersion":"10.0.17763","OSMajorVersion":"10"}}`

func TestDescribeVMReadsEveryField(t *testing.T) {
	c := NewClient(answer(recorded), "")
	vm, err := c.DescribeVM(context.Background(), "web01")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Name != "web01" || vm.ID != "6f1c0a52-0000-4000-8000-000000000001" || vm.State != "Running" || vm.Generation != 2 ||
		vm.CPUs != 4 || vm.MemoryMB != 8192 || vm.HasCheckpoints {
		t.Fatalf("vm %+v", vm)
	}
	if vm.GuestOSName != "Windows Server 2019 Datacenter" || vm.GuestOSVersion != "10.0.17763" || vm.GuestOSMajor != "10" {
		t.Fatalf("guest %q %q %q", vm.GuestOSName, vm.GuestOSVersion, vm.GuestOSMajor)
	}
	if len(vm.Disks) != 2 {
		t.Fatalf("disks %+v", vm.Disks)
	}
	d0, d1 := vm.Disks[0], vm.Disks[1]
	if d0.Path != `C:\Hyper-V\Virtual Hard Disks\web01\web01.vhdx` || d0.Format != "vhdx" || d0.SizeBytes != 40<<30 || d0.Controller != "SCSI 0" ||
		d0.Location != 0 || d0.Parent != "" || !d0.Boot {
		t.Fatalf("disk 0 %+v", d0)
	}
	if d1.Format != "vhd" || d1.SizeBytes != 20<<30 || d1.Location != 1 || d1.Boot {
		t.Fatalf("disk 1 %+v", d1)
	}
	if len(vm.NICs) != 1 || vm.NICs[0].MAC != "00:15:5d:01:02:03" || len(vm.NICs[0].IPs) != 2 || vm.NICs[0].IPs[0] != "10.20.0.5" {
		t.Fatalf("nics %+v", vm.NICs)
	}
}

func TestFirmwareFollowsTheGeneration(t *testing.T) {
	for gen, want := range map[int]string{1: "bios", 2: "efi"} {
		if got := (VM{Generation: gen}).Firmware(); got != want {
			t.Errorf("generation %d: %q, want %q", gen, got, want)
		}
	}
	if got := (VM{Generation: 3}).Firmware(); got != "" {
		t.Errorf("generation 3: %q", got)
	}
}

func TestDescribeVMReadsDifferencingAndCheckpointsAndOneItemLists(t *testing.T) {
	// PowerShell 5.1 prints a one-item list as a bare object, and a missing list as null
	out := `{"Matches":1,"Name":"db","Id":"i","State":"Off","Generation":1,"CPUs":2,"MemoryMB":4096,"HasCheckpoints":true,
"Disks":{"Path":"D:\\vm\\db.avhdx","Format":"VHDX","Size":1073741824,"ControllerType":"IDE","ControllerNumber":0,"Location":0,"Parent":"D:\\vm\\db.vhdx","PassThrough":false,"Shared":true,"Boot":true},
"NICs":null,"Kvp":null}`
	vm, err := NewClient(answer(out), "").DescribeVM(context.Background(), "db")
	if err != nil {
		t.Fatal(err)
	}
	if !vm.HasCheckpoints || len(vm.Disks) != 1 || vm.Disks[0].Parent != `D:\vm\db.vhdx` || !vm.Disks[0].Shared || vm.Disks[0].Controller != "IDE 0" ||
		len(vm.NICs) != 0 || vm.GuestOSName != "" {
		t.Fatalf("vm %+v", vm)
	}
}

func TestDescribeVMMarksAPassThroughDisk(t *testing.T) {
	out := `{"Matches":1,"Name":"p","Id":"i","State":"Off","Generation":2,"CPUs":1,"MemoryMB":1024,"HasCheckpoints":false,
"Disks":[{"Path":"","Format":"","Size":0,"ControllerType":"SCSI","ControllerNumber":0,"Location":0,"Parent":"","PassThrough":true,"Shared":false,"Boot":true}],"NICs":[],"Kvp":null}`
	vm, err := NewClient(answer(out), "").DescribeVM(context.Background(), "p")
	if err != nil || len(vm.Disks) != 1 || !vm.Disks[0].PassThrough {
		t.Fatalf("%v %+v", err, vm)
	}
}

func TestDescribeVMNotFoundOrAmbiguous(t *testing.T) {
	for matches, code := range map[string]string{"0": "hyperv-vm-not-found", "2": "hyperv-vm-ambiguous"} {
		_, err := NewClient(answer(`{"Matches":`+matches+`}`), "").DescribeVM(context.Background(), "web01")
		if help.CodeOf(err) != code {
			t.Errorf("%s matches: %v", matches, err)
		}
	}
}

func TestDescribeVMRefusesOutputItCannotRead(t *testing.T) {
	_, err := NewClient(answer("this is not json"), "").DescribeVM(context.Background(), "web01")
	if help.CodeOf(err) != "hyperv-output-unreadable" {
		t.Fatalf("%v", err)
	}
}

func TestListVMs(t *testing.T) {
	out := `[{"Name":"a","Id":"1","State":"Running","Generation":2},{"Name":"b","Id":"2","State":"Off","Generation":1}]`
	got, err := NewClient(answer(out), "").ListVMs(context.Background())
	if err != nil || len(got) != 2 || got[0].Name != "a" || got[1].State != "Off" || got[1].Generation != 1 {
		t.Fatalf("%v %+v", err, got)
	}
	// one VM prints as a bare object
	got, err = NewClient(answer(`{"Name":"a","Id":"1","State":"Off","Generation":2}`), "").ListVMs(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
}

var b64Literal = regexp.MustCompile(`'[A-Za-z0-9+/=]*'`)

// The VM name reaches the script only as base64 in one quoted literal, so no name can change what the script does.
func TestAVMNameCannotInjectIntoTheScript(t *testing.T) {
	evil := []string{
		`x'; Remove-VM -Name * -Force; '`,
		`"; Stop-Computer -Force; "`,
		`$(Remove-Item C:\ -Recurse)`,
		"a`nb",
		`web01' -ErrorAction Stop; calc #`,
		`é€ unicode`,
	}
	var baseline string
	for i, name := range append([]string{"web01"}, evil...) {
		r := answer(recorded)
		c := NewClient(r, "")
		if _, err := c.DescribeVM(context.Background(), name); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		script := r.last()
		if i > 0 && strings.Contains(script, name) {
			t.Errorf("%q appears in the script text", name)
		}
		want := base64.StdEncoding.EncodeToString([]byte(name))
		if !strings.Contains(script, "'"+want+"'") {
			t.Errorf("%q: the script does not carry the name as base64", name)
		}
		// the same script, apart from the one literal, whatever the name is
		shape := strings.Replace(script, "'"+want+"'", "'NAME'", 1)
		if i == 0 {
			baseline = shape
		} else if shape != baseline {
			t.Errorf("%q changed the shape of the script", name)
		}
		if strings.Count(script, "'"+want+"'") != 1 {
			t.Errorf("%q is in the script more than once", name)
		}
	}
	if len(b64Literal.FindAllString(baseline, -1)) == 0 {
		t.Fatal("test cannot see the name literal")
	}
}

func TestEveryEntryPointCarriesTheNameAsBase64(t *testing.T) {
	name := `x'; calc; '`
	want := base64.StdEncoding.EncodeToString([]byte(name))
	r := &fakeRunner{reply: func(s string) (string, error) {
		if strings.Contains(s, "Get-VM") && strings.Contains(s, "Matches") {
			return `{"Matches":1,"State":"Off"}`, nil
		}
		return `"Off"`, nil
	}}
	c := NewClient(r, "")
	c.Poll = time.Millisecond
	_ = c.Start(context.Background(), name)
	_ = c.Stop(context.Background(), name, true, 0)
	_ = c.Stop(context.Background(), name, false, 0)
	if len(r.scripts) < 3 {
		t.Fatalf("only %d scripts ran", len(r.scripts))
	}
	for _, s := range r.scripts {
		if strings.Contains(s, name) || !strings.Contains(s, "'"+want+"'") {
			t.Errorf("script carries the name unsafely: %.200s", s)
		}
	}
}

func TestANameThatIsEmptyOrHasControlCharactersIsRefusedBeforeAnythingRuns(t *testing.T) {
	for _, name := range []string{"", "a\x00b", "a\x1bb", "line1\r\nline2", strings.Repeat("n", 200)} {
		r := answer(recorded)
		_, err := NewClient(r, "").DescribeVM(context.Background(), name)
		if help.CodeOf(err) != "hyperv-vm-name-invalid" || len(r.scripts) != 0 {
			t.Errorf("%q: %v, %d scripts", name, err, len(r.scripts))
		}
	}
}

func TestScriptsFitInOneWinRMCommandLine(t *testing.T) {
	long := strings.Repeat("n", 100)
	for name, s := range map[string]string{"describe": describeScript(long), "list": listScript, "stop": stopScript(long, true), "turnoff": stopScript(long, false),
		"start": startScript(long), "state": stateScript(long)} {
		if n := len(encodeCommand(s)); n > maxCommandChars {
			t.Errorf("%s: %d characters, over %d", name, n, maxCommandChars)
		}
	}
}

func TestStartRunsStartVM(t *testing.T) {
	r := answer(`"Running"`)
	if err := NewClient(r, "").Start(context.Background(), "web01"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "Start-VM") {
		t.Fatalf("%s", r.last())
	}
}

func stopRunner(states ...string) *fakeRunner {
	i := 0
	return &fakeRunner{reply: func(s string) (string, error) {
		if strings.Contains(s, "Stop-VM") {
			return "", nil
		}
		st := states[min(i, len(states)-1)]
		i++
		return `"` + st + `"`, nil
	}}
}

func TestStopGracefulWaitsForOff(t *testing.T) {
	r := stopRunner("Running", "Running", "Off")
	c := NewClient(r, "")
	c.Poll = time.Millisecond
	if err := c.Stop(context.Background(), "web01", true, 0); err != nil {
		t.Fatal(err)
	}
	for _, s := range r.scripts {
		if strings.Contains(s, "-TurnOff") {
			t.Fatalf("a graceful stop turned the VM off: %s", s)
		}
	}
	if !strings.Contains(r.scripts[0], "Stop-VM") {
		t.Fatalf("%s", r.scripts[0])
	}
}

func TestStopTurnsOffAfterTheTimeLimit(t *testing.T) {
	r := stopRunner("Running")
	c := NewClient(r, "")
	c.Poll = time.Millisecond
	// the VM stays Running through the graceful wait; the turn-off then ends it
	r.reply = func(s string) (string, error) {
		switch {
		case strings.Contains(s, "-TurnOff"):
			return "", nil
		case strings.Contains(s, "Stop-VM"):
			return "", nil
		}
		for _, prev := range r.scripts {
			if strings.Contains(prev, "-TurnOff") {
				return `"Off"`, nil
			}
		}
		return `"Running"`, nil
	}
	if err := c.Stop(context.Background(), "web01", true, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	turnedOff := false
	for _, s := range r.scripts {
		turnedOff = turnedOff || strings.Contains(s, "-TurnOff")
	}
	if !turnedOff {
		t.Fatal("the VM was never turned off")
	}
}

func TestStopWithoutTurnOffGivesUpWithAnError(t *testing.T) {
	r := stopRunner("Running")
	c := NewClient(r, "")
	c.Poll = time.Millisecond
	c.DefaultStopWait = 20 * time.Millisecond
	err := c.Stop(context.Background(), "web01", true, 0)
	if help.CodeOf(err) != "hyperv-stop-timeout" {
		t.Fatalf("%v", err)
	}
	for _, s := range r.scripts {
		if strings.Contains(s, "-TurnOff") {
			t.Fatal("turned the VM off without being allowed to")
		}
	}
}

func TestStopNotGracefulTurnsOffAtOnce(t *testing.T) {
	r := stopRunner("Off")
	c := NewClient(r, "")
	c.Poll = time.Millisecond
	if err := c.Stop(context.Background(), "web01", false, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], "-TurnOff") {
		t.Fatalf("%s", r.scripts[0])
	}
}

func TestARunnerErrorIsWrappedAndNeverShowsThePassword(t *testing.T) {
	r := &fakeRunner{reply: func(string) (string, error) {
		return "", errors.New("http response error: 401 - invalid content type; sent Basic " + testPassword)
	}}
	_, err := NewClient(r, testPassword).DescribeVM(context.Background(), "web01")
	if help.CodeOf(err) != "hyperv-request-failed" || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("%v", err)
	}
}

const soapAccessDenied = `http error 500: <s:Envelope xml:lang="en-US" xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:e="http://schemas.xmlsoap.org/ws/2004/08/eventing" xmlns:n="http://schemas.xmlsoap.org/ws/2004/09/enumeration" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd" xmlns:p="http://schemas.microsoft.com/wbem/wsman/1/wsman.xsd"><s:Header><a:Action>http://schemas.dmtf.org/wbem/wsman/1/wsman/fault</a:Action><a:MessageID>uuid:0F5D2F6C-1111-2222-3333-444455556666</a:MessageID></s:Header><s:Body><s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>w:AccessDenied</s:Value></s:Subcode></s:Code><s:Reason><s:Text xml:lang="en-US">Access is denied.</s:Text></s:Reason><s:Detail><p:WSManFault xmlns:p="http://schemas.microsoft.com/wbem/wsman/1/wsman.xsd" Code="5" Machine="hv01.corp.example"><p:Message>Access is denied. </p:Message></p:WSManFault></s:Detail></s:Fault></s:Body></s:Envelope>`

func TestARefusedWinRMRequestShowsTheFaultCodeAndTextOnly(t *testing.T) {
	r := &fakeRunner{reply: func(string) (string, error) { return "", errors.New(soapAccessDenied) }}
	_, err := NewClient(r, testPassword).DescribeVM(context.Background(), "web01")
	if help.CodeOf(err) != "hyperv-request-failed" {
		t.Fatalf("%v", err)
	}
	msg := err.Error()
	for _, want := range []string{"500", "AccessDenied", "Access is denied"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error does not say %q: %s", want, msg)
		}
	}
	for _, banned := range []string{"<s:", "xmlns", "uuid:", "Envelope", "hv01.corp.example"} {
		if strings.Contains(msg, banned) {
			t.Errorf("the error shows the SOAP envelope (%q): %s", banned, msg)
		}
	}
	if len(msg) > 400 {
		t.Errorf("the error is %d characters long: %s", len(msg), msg)
	}
}

func TestAResponseBodyWithNoFaultIsLeftOutOfTheError(t *testing.T) {
	r := &fakeRunner{reply: func(string) (string, error) {
		return "", errors.New("http error 502: <html><body>Bad gateway " + testPassword + "</body></html>")
	}}
	_, err := NewClient(r, testPassword).DescribeVM(context.Background(), "web01")
	msg := err.Error()
	if !strings.Contains(msg, "502") || strings.Contains(msg, "<html") || strings.Contains(msg, "Bad gateway") || strings.Contains(msg, testPassword) {
		t.Fatalf("%s", msg)
	}
}

func TestShareRootCarriesTheNameAsBase64AndReadsThePath(t *testing.T) {
	r := answer(`{"Path":"C:\\Hyper-V\\Virtual Hard Disks"}`)
	got, err := NewClient(r, "").ShareRoot(context.Background(), "VM'Share")
	if err != nil || got != `C:\Hyper-V\Virtual Hard Disks` {
		t.Fatalf("%v %q", err, got)
	}
	want := base64.StdEncoding.EncodeToString([]byte("VM'Share"))
	if strings.Contains(r.last(), "VM'Share") || !strings.Contains(r.last(), "'"+want+"'") || !strings.Contains(r.last(), "Get-SmbShare") {
		t.Fatalf("%s", r.last())
	}
	_, err = NewClient(answer(`{"Path":null}`), "").ShareRoot(context.Background(), "x")
	if help.CodeOf(err) != "hyperv-share-not-found" {
		t.Fatalf("%v", err)
	}
	if n := len(encodeCommand(shareScript(strings.Repeat("n", 100)))); n > maxCommandChars {
		t.Fatalf("%d", n)
	}
}
