package moves

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const (
	secretPW  = "s3cr3t-vc-password"
	secretKey = "s3cr3t-ibm-api-key"
	gib       = int64(1) << 30
)

var testEnv = map[string]string{
	"IC_API_KEY": secretKey, "GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": secretPW, "GOVC_THUMBPRINT": "AA:BB",
}

type fakeSource struct{ source.Source }

func (f *fakeSource) FindVM(_ context.Context, n string) (string, error) {
	if n == "app01" || n == "vm-9" {
		return "vm-9", nil
	}
	return "", errors.New("not found")
}

func (f *fakeSource) Describe(context.Context, string) (source.VMInfo, error) {
	return source.VMInfo{VM: vsphere.VM{Moref: "vm-9", Name: "App 01", PowerState: "poweredOff", Firmware: "efi", GuestID: "ubuntu64Guest",
		GuestOS: "Ubuntu Linux (64-bit)", NumCPU: 3, MemoryMB: 8192,
		Disks: []vsphere.Disk{
			{Key: 2000, Label: "Hard disk 1", CapacityBytes: 300 * gib, Datastore: "ds1", DatastoreType: "VMFS"},
			{Key: 2001, Label: "Hard disk 2", CapacityBytes: 20*gib + 1, Datastore: "ds2", DatastoreType: "NFS"},
		}}, ToolsGuestName: "Ubuntu 24.04.3 LTS"}, nil
}

type fakeVPC struct {
	vpc.Client
	subnet vpc.SubnetDetail
	// images replaces the region's image list when set; minGB maps an image name to its minimum boot size in GB.
	images []vpc.Image
	minGB  map[string]int
	// regionSubnets replaces the region's subnet list when set.
	regionSubnets []vpc.Subnet
	// lookedUp is the id SubnetByID was last asked for.
	lookedUp string
	// addressesOf lists the subnets SubnetAddresses was asked about.
	addressesOf []string
}

func (f *fakeVPC) ImageMinimumGB(_ context.Context, name string) (int, error) {
	if n, ok := f.minGB[name]; ok {
		return n, nil
	}
	return 10, nil
}
func (f *fakeVPC) Profiles(context.Context) ([]vpc.Profile, error) {
	return []vpc.Profile{{Name: "bx2-4x16", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}, {Name: "bx3d-2x10", Family: "balanced"}}, nil
}
func (f *fakeVPC) Images(context.Context) ([]vpc.Image, error) {
	if f.images != nil {
		return f.images, nil
	}
	return []vpc.Image{
		{Name: "ibm-ubuntu-22-04-5-minimal-amd64-1", OS: "Ubuntu Linux ubuntu-22-04-amd64"},
		{Name: "ibm-ubuntu-24-04-3-minimal-amd64-2", OS: "Ubuntu Linux ubuntu-24-04-amd64"},
	}, nil
}
func (f *fakeVPC) RegionSubnets(context.Context) ([]vpc.Subnet, error) {
	if f.regionSubnets != nil {
		return f.regionSubnets, nil
	}
	return []vpc.Subnet{{ID: f.subnet.ID, Name: f.subnet.Name, VPC: f.subnet.VPC}}, nil
}
func (f *fakeVPC) SubnetByID(_ context.Context, id string) (vpc.SubnetDetail, error) {
	f.lookedUp = id
	return f.subnet, nil
}
func (f *fakeVPC) SubnetAddresses(_ context.Context, _, subnet string) (vpc.SubnetAddresses, error) {
	f.addressesOf = append(f.addressesOf, subnet)
	return vpc.SubnetAddresses{Name: f.subnet.Name, CIDR: f.subnet.CIDR}, nil
}

type fakeMover struct{ Mover }

type harness struct {
	dir     string
	vpc     *fakeVPC
	engines int
	held    bool
	reader  []byte
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{dir: t.TempDir(),
		vpc:    &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}},
		reader: append([]byte("\x7fELF"), make([]byte, 64)...)}
}

func (h *harness) deps() Deps {
	return Deps{
		Store:  store.NewFileStore(h.dir),
		Getenv: func(k string) string { return testEnv[k] },
		NewSource: func(context.Context, nfc.VCenterConfig) (VMSource, error) {
			return &fakeSource{}, nil
		},
		NewVPC: func(string, string) (VPC, error) { return h.vpc, nil },
		NewEngine: func(source.Source, vpc.Client, *store.FileStore) Mover {
			h.engines++
			return fakeMover{}
		},
		Reader: func() []byte { return h.reader },
		Locks: Locks{
			Lock:   func(string, int) (func(), error) { return func() {}, nil },
			Held:   func(string) bool { return h.held },
			Signal: func(int) error { return nil },
			Pid:    func() int { return 4242 },
		},
	}
}

func saveRecord(t *testing.T, dir string, rec store.Record) {
	t.Helper()
	if err := store.NewFileStore(dir).SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareBuildsOneMoverWithRedaction(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	if _, err := d.Prepare(context.Background(), kindPlan(plan.SourceVSphere), nil); err != nil {
		t.Fatal(err)
	}
	if h.engines != 1 {
		t.Fatalf("Prepare built %d movers, want 1", h.engines)
	}

	t.Setenv("GOVC_PASSWORD", secretPW)
	t.Setenv("IC_API_KEY", secretKey)
	real := DefaultDeps(h.dir)
	real.Getenv, real.NewSource, real.NewVPC, real.Reader = d.Getenv, d.NewSource, d.NewVPC, d.Reader
	m, err := real.Prepare(context.Background(), kindPlan(plan.SourceVSphere), nil)
	if err != nil {
		t.Fatal(err)
	}
	// a vSphere mover carries its vCenter session, so the move can end it (#167)
	sm, ok := m.(sessionMover)
	if !ok {
		t.Fatalf("the real mover is %T, want the engine with its vCenter session", m)
	}
	if _, ok := sm.Mover.(*engine.Engine); !ok {
		t.Fatalf("the real mover is %T, want the engine", sm.Mover)
	}
	got := SecretFilter(os.Getenv, nil)("login " + secretPW + " key " + secretKey)
	if strings.Contains(got, secretPW) || strings.Contains(got, secretKey) || !strings.Contains(got, "****") {
		t.Fatalf("log line not redacted: %q", got)
	}
}

func TestPrepareRefusesPlaceholderReader(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	for name, rd := range map[string][]byte{"missing": nil, "not an ELF": []byte("hello")} {
		h.reader = rd
		_, err := d.Prepare(context.Background(), kindPlan(plan.SourceVSphere), nil)
		if help.CodeOf(err) != "reader-not-embedded" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if h.engines != 0 {
		t.Fatal("no mover may be built")
	}
}

func TestSwitchoverWritesRequestAndRefusesCold(t *testing.T) {
	h := newHarness(t)
	st := store.NewFileStore(h.dir)
	saveRecord(t, h.dir, store.Record{ID: "w1", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}})
	saveRecord(t, h.dir, store.Record{ID: "c1", Outcome: store.Outcome{Status: store.StatusRunning}})
	saveRecord(t, h.dir, store.Record{ID: "w2", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusSucceeded}})
	if rec, err := Switchover(st, "w1"); err != nil || rec.ID != "w1" {
		t.Fatalf("%+v %v", rec, err)
	}
	if ok, _ := st.Request("w1", "switchover"); !ok {
		t.Fatal("no switchover request was written")
	}
	if _, err := Switchover(st, "c1"); help.CodeOf(err) != "switchover-not-warm" {
		t.Fatalf("cold move: %v", err)
	}
	if _, err := Switchover(st, "w2"); help.CodeOf(err) != "move-not-running" {
		t.Fatalf("finished move: %v", err)
	}
	for _, id := range []string{"c1", "w2"} {
		if ok, _ := st.Request(id, "switchover"); ok {
			t.Fatalf("a request was written for %s", id)
		}
	}
}

func TestCancelRequestRefusesFinishedMove(t *testing.T) {
	h := newHarness(t)
	st := store.NewFileStore(h.dir)
	saveRecord(t, h.dir, store.Record{ID: "k1", Outcome: store.Outcome{Status: store.StatusRunning}})
	saveRecord(t, h.dir, store.Record{ID: "k2", Outcome: store.Outcome{Status: store.StatusSucceeded}})
	if _, err := CancelRequest(st, "k1"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.Request("k1", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
	if _, err := CancelRequest(st, "k2"); help.CodeOf(err) != "move-not-running" {
		t.Fatalf("finished move: %v", err)
	}
	if ok, _ := st.Request("k2", "cancel"); ok {
		t.Fatal("a request was written for a finished move")
	}
}

func TestCheckResumeRefusesHeldLock(t *testing.T) {
	h := newHarness(t)
	st := store.NewFileStore(h.dir)
	saveRecord(t, h.dir, store.Record{ID: "r1", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}})
	saveRecord(t, h.dir, store.Record{ID: "r2", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusFellBack}})
	l := h.deps().Locks
	h.held = true
	if _, err := CheckResume(st, l, "r1"); help.CodeOf(err) != "move-already-running" {
		t.Fatalf("held: %v", err)
	}
	if _, err := CheckResume(st, l, "r2"); help.CodeOf(err) != "resume-move-finished" {
		t.Fatalf("finished: %v", err)
	}
	h.held = false
	if rec, err := CheckResume(st, l, "r1"); err != nil || rec.ID != "r1" {
		t.Fatalf("free: %+v %v", rec, err)
	}
}

func proposeRequest() ProposeRequest {
	return ProposeRequest{VM: "app01", Subnet: "sn-1", IP: "10.1.0.20", Region: "eu-de", WorkerProfile: "bx2-4x16", WorkerBootGB: 50}
}

func TestProposeMatchesPlanCommand(t *testing.T) {
	h := newHarness(t)
	got, warnings, err := h.deps().Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0].Code != "plan-mac-changes" {
		t.Fatalf("warnings %v", warnings)
	}
	if got.Mode != plan.ModeCold || got.VM.MoRef != "vm-9" || got.VM.Name != "App 01" || got.Guest.Firmware != "efi" || got.Guest.Family != "linux" {
		t.Fatalf("vm/guest: %+v %+v", got.VM, got.Guest)
	}
	tg := got.Target
	if tg.Zone != "eu-de-3" || tg.VPC != "v2v-vpc" || tg.ResourceGroup != "vsphere-2-vpc-rg" || tg.Subnet != "v2v-sn" || tg.IP != "10.1.0.20" || tg.Region != "eu-de" {
		t.Fatalf("target: %+v", tg)
	}
	if tg.Profile != "bx3d-4x20" {
		t.Fatalf("profile = %q, want the smallest gen-3 with 3 vCPU and 8 GB", tg.Profile)
	}
	if tg.StockImage != "ibm-ubuntu-24-04-3-minimal-amd64-2" || got.Worker.Image != "ibm-ubuntu-24-04-3-minimal-amd64-2" {
		t.Fatalf("images: %q %q", tg.StockImage, got.Worker.Image)
	}
	if tg.Name != "app-01" {
		t.Fatalf("server name %q", tg.Name)
	}
	if len(got.Disks) != 2 || got.Disks[0].Role != plan.RoleBoot || got.Disks[1].Role != plan.RoleData {
		t.Fatalf("disks: %+v", got.Disks)
	}
	if d := got.Disks[0]; d.CapacityGB != 300 || d.VolumeProfile != "sdp" || d.DatastoreType != plan.DatastoreVMFS {
		t.Fatalf("a 300 GB boot disk must be proposed as sdp: %+v", d)
	}
	if d := got.Disks[1]; d.CapacityGB != 21 || d.VolumeProfile != "general-purpose" || d.DatastoreType != plan.DatastoreNFS {
		t.Fatalf("data disk rounds up to whole GB: %+v", d)
	}
}

func TestProposeRefusesAnAddressOutsideTheSubnet(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.IP = "192.168.9.9"
	_, _, err := h.deps().Propose(context.Background(), req)
	var r help.Refusals
	if !errors.As(err, &r) || !strings.Contains(err.Error(), "192.168.9.9") {
		t.Fatalf("want refusals naming the address: %v", err)
	}
}

func TestCheckPlanRefusesAddressOutsideSubnet(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("a proposed plan must pass its own check: %v", err)
	}
	p.Target.IP = "192.168.9.9"
	_, err = d.CheckPlan(context.Background(), p)
	var r help.Refusals
	if !errors.As(err, &r) || !strings.Contains(err.Error(), "192.168.9.9") {
		t.Fatalf("want refusals naming the address: %v", err)
	}
}

func TestProposeRequestUsesLowerCamelCaseNames(t *testing.T) {
	b, err := json.Marshal(ProposeRequest{StockImage: "a", WorkerImage: "b", WorkerProfile: "c", SSHKey: "d", WorkerBootGB: 5, Warm: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"stockImage"`, `"workerImage"`, `"workerProfile"`, `"sshKey"`, `"workerBootGB"`, `"warm"`, `"vm"`, `"subnet"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("JSON lacks %s: %s", want, b)
		}
	}
}

func TestPredictStopNeedsARepeatPass(t *testing.T) {
	t0 := time.Now().Add(-time.Hour)
	passes := []store.Pass{
		{Disk: "d0", Bytes: 9 << 20, Start: t0.Add(-time.Hour), End: t0.Add(-30 * time.Minute)},
		{Disk: "d0", Bytes: 1 << 20, Start: t0, End: t0.Add(4 * time.Minute)},
	}
	if p := PredictStop(store.Record{Passes: passes, Warm: &store.Warm{Passes: 1}}); p.Known {
		t.Fatalf("one pass is not enough: %+v", p)
	}
	p := PredictStop(store.Record{Passes: passes, Warm: &store.Warm{Passes: 2}})
	if !p.Known || p.Total != 8*time.Minute+30*time.Second || p.FinalPass != 4*time.Minute || p.Shutdown != time.Minute ||
		p.Convert != 2*time.Minute || p.Create != 90*time.Second {
		t.Fatalf("%+v", p)
	}
}

func TestMeasuredStopNeedsTheAnswer(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	rec := store.Record{Warm: &store.Warm{Stop: &store.Stop{Started: t0}}}
	if _, ok := MeasuredStop(rec); ok {
		t.Fatal("no answer yet")
	}
	rec.Warm.Stop.Answered = t0.Add(7*time.Minute + 20*time.Second)
	if d, ok := MeasuredStop(rec); !ok || d != 7*time.Minute+20*time.Second {
		t.Fatalf("%v %v", d, ok)
	}
}

func TestCheckReaderAcceptsOnlyALinuxExecutable(t *testing.T) {
	if err := checkReader(nil); err == nil {
		t.Fatal("empty")
	}
	if err := checkReader([]byte("placeholder")); err == nil {
		t.Fatal("not ELF")
	}
	if err := checkReader(append([]byte("\x7fELF"), 1, 2, 3)); err != nil {
		t.Fatal(err)
	}
}

func TestRedactCatchesEscapedForms(t *testing.T) {
	secret := `pa"ss\word<1>`
	var buf bytes.Buffer
	w := NewRedactWriter(&buf, secret)
	j, _ := json.Marshal(map[string]string{"error": "login failed for " + secret})
	w.Write(j)
	fmt.Fprintf(w, "%q\n", "login failed for "+secret)
	got := buf.String()
	jq, _ := json.Marshal(secret)
	for _, form := range []string{secret, strings.Trim(string(jq), `"`), strings.Trim(fmt.Sprintf("%q", secret), `"`)} {
		if strings.Contains(got, form) {
			t.Fatalf("output still holds the secret in the form %q: %s", form, got)
		}
	}
}

func TestRedactStringHidesSecretsInAKeptLog(t *testing.T) {
	got := redactString("login hunter2 ok\nkey abc123\n", "hunter2", "abc123", "")
	if got != "login **** ok\nkey ****\n" {
		t.Fatalf("%q", got)
	}
	if redactString("plain", "") != "plain" {
		t.Fatal("no secrets must leave the text alone")
	}
}

func TestPidFileHeldOnlyWhileTheMoveHoldsItsLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pid")
	if PidFileHeld(p) {
		t.Fatal("a missing pid file reads as held")
	}
	release, err := LockPid(p, 4242)
	if err != nil {
		t.Fatal(err)
	}
	if !PidFileHeld(p) {
		t.Fatal("a locked pid file reads as not held")
	}
	release()
	if PidFileHeld(p) {
		t.Fatal("a released pid file reads as held, so a reused pid could be signalled")
	}
	if PidPath("/d", "m1") != filepath.Join("/d", "moves", "m1", "pid") {
		t.Fatal(PidPath("/d", "m1"))
	}
	_ = os.Remove(p)
}

func TestProposeFillsDefaults(t *testing.T) {
	h := newHarness(t)
	got, _, err := h.deps().Propose(context.Background(), ProposeRequest{VM: "app01", Subnet: "sn-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Target.Region != "eu-de" || got.Worker.Profile != "bx2-4x16" || got.Worker.BootGB != 50 {
		t.Fatalf("region %q worker %+v", got.Target.Region, got.Worker)
	}
	if DefaultRegion != "eu-de" || DefaultWorkerProfile != "bx2-4x16" || DefaultWorkerBootGB != 50 {
		t.Fatal("the default constants changed")
	}
}

// A source that is not empty, vsphere or veeam is refused before vCenter is asked for the machine, as the v2v
// command does. "Veeam" with a capital is a typo, not a second spelling (#120).
func TestProposeRefusesAnUnknownSource(t *testing.T) {
	for _, src := range []string{"Veeam", "VSphere", "tape", " veeam"} {
		h := newHarness(t)
		d := h.deps()
		logins := 0
		d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
			logins++
			return &fakeSource{}, nil
		}
		req := proposeRequest()
		req.Source = src
		_, _, err := d.Propose(context.Background(), req)
		var rs help.Refusals
		if !errors.As(err, &rs) || len(rs) != 1 || rs[0].Code != "plan-source-unknown" || !strings.Contains(rs[0].Message, src) {
			t.Fatalf("source %q: %v", src, err)
		}
		if logins != 0 {
			t.Fatalf("source %q: vCenter was asked about the machine", src)
		}
	}
	for _, src := range []string{"", plan.SourceVSphere} {
		req := proposeRequest()
		req.Source = src
		if _, _, err := newHarness(t).deps().Propose(context.Background(), req); err != nil {
			t.Fatalf("source %q: %v", src, err)
		}
	}
}

// While pass 3 runs and only its first disk has finished, the predicted final pass is pass 2's length, not the wait
// between the passes (#85).
func TestPredictStopIgnoresAPassInFlightOnAMultiDiskMove(t *testing.T) {
	t0 := time.Now().Add(-4 * time.Hour)
	m := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	passes := []store.Pass{
		{Pass: 1, Disk: "d0", Bytes: 1, Start: m(0), End: m(30)}, {Pass: 1, Disk: "d1", Bytes: 1, Start: m(0), End: m(30)},
		{Pass: 2, Disk: "d0", Bytes: 1, Start: m(60), End: m(70)}, {Pass: 2, Disk: "d1", Bytes: 1, Start: m(60), End: m(70)},
		{Pass: 3, Disk: "d0", Bytes: 1, Start: m(120), End: m(125)},
	}
	p := PredictStop(store.Record{Passes: passes, Warm: &store.Warm{Passes: 2}})
	if !p.Known || p.FinalPass != 10*time.Minute {
		t.Fatalf("final pass %v known %v, want 10m", p.FinalPass, p.Known)
	}
}

type twoCardSource struct{ *fakeSource }

func (f *twoCardSource) Describe(ctx context.Context, m string) (source.VMInfo, error) {
	info, err := f.fakeSource.Describe(ctx, m)
	info.NICs = []vsphere.NIC{
		{Key: 4001, Label: "Network adapter 2", MAC: "00:50:56:AB:CD:02", IPs: []string{"10.1.0.20"}},
		{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:AB:CD:01", IPs: []string{"192.168.1.5"}},
	}
	return info, err
}

func TestProposeWritesNICs(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) { return &twoCardSource{&fakeSource{}}, nil }
	got, warnings, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.VM.NICs) != 2 {
		t.Fatalf("nics: %+v", got.VM.NICs)
	}
	carried := 0
	for _, n := range got.VM.NICs {
		if n.MAC != strings.ToLower(n.MAC) {
			t.Fatalf("MAC not lower case: %+v", n)
		}
		if n.Carried {
			carried++
			if n.Key != 4001 {
				t.Fatalf("the card that holds the planned address is 4001: %+v", n)
			}
		}
	}
	if carried != 1 {
		t.Fatalf("carried cards: %d in %+v", carried, got.VM.NICs)
	}
	codes := map[string]bool{}
	for _, w := range warnings {
		codes[w.Code] = true
	}
	if !codes["plan-nics-not-carried"] || !codes["plan-mac-changes"] {
		t.Fatalf("warnings: %v", warnings)
	}
}

// withWorkerImage is a harness whose server names a prebuilt worker image.
func (h *harness) withWorkerImage(image string) Deps {
	d := h.deps()
	d.Getenv = func(k string) string {
		if k == "V2V_WORKER_IMAGE" {
			return image
		}
		return testEnv[k]
	}
	return d
}

func TestProposeUsesServerWorkerImageAsPrebuilt(t *testing.T) {
	h := newHarness(t)
	got, _, err := h.withWorkerImage("v2v-x-worker-image").Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.Image != "v2v-x-worker-image" || !got.Worker.Prebuilt {
		t.Fatalf("worker %+v", got.Worker)
	}
}

func TestProposeNamingTheServerImageIsPrebuilt(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.WorkerImage = "v2v-x-worker-image"
	got, _, err := h.withWorkerImage("v2v-x-worker-image").Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.Image != "v2v-x-worker-image" || !got.Worker.Prebuilt {
		t.Fatalf("worker %+v", got.Worker)
	}
}

func TestProposeExplicitOtherImageIsNotPrebuilt(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.WorkerImage = "ibm-ubuntu-22-04-5-minimal-amd64-1"
	got, _, err := h.withWorkerImage("v2v-x-worker-image").Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.Image != "ibm-ubuntu-22-04-5-minimal-amd64-1" || got.Worker.Prebuilt {
		t.Fatalf("worker %+v", got.Worker)
	}
}

func TestProposeWorkerPrebuiltFlag(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.WorkerImage, req.WorkerPrebuilt = "my-own-worker-image", true
	got, _, err := h.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.Image != "my-own-worker-image" || !got.Worker.Prebuilt {
		t.Fatalf("worker %+v", got.Worker)
	}
}

func TestNoSettingStillPicksStockUbuntu(t *testing.T) {
	h := newHarness(t)
	got, _, err := h.deps().Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.Image != "ibm-ubuntu-24-04-3-minimal-amd64-2" || got.Worker.Prebuilt {
		t.Fatalf("worker %+v", got.Worker)
	}
}

func TestPrebuiltWorkerBootRaisedToImageMinimum(t *testing.T) {
	h := newHarness(t)
	h.vpc.minGB = map[string]int{"v2v-x-worker-image": 100}
	req := proposeRequest()
	req.WorkerBootGB = 30
	got, _, err := h.withWorkerImage("v2v-x-worker-image").Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.BootGB != 100 {
		t.Fatalf("worker boot %d GB, want the image minimum 100", got.Worker.BootGB)
	}
	// a stock worker keeps the size it was given
	got, _, err = h.deps().Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Worker.BootGB != 30 {
		t.Fatalf("stock worker boot %d GB, want 30", got.Worker.BootGB)
	}
}

// A stock image marked prebuilt would give a worker with no packages, so it is refused before anything is read.
func TestProposeWorkerPrebuiltNeedsAnImage(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.WorkerPrebuilt = true
	if _, _, err := h.deps().Propose(context.Background(), req); help.CodeOf(err) != "plan-worker-prebuilt-no-image" {
		t.Fatalf("vsphere: %v", err)
	}
	vh := newVeeamHarness(t)
	vreq := veeamRequest()
	vreq.WorkerPrebuilt = true
	if _, _, err := vh.deps().Propose(context.Background(), vreq); help.CodeOf(err) != "plan-worker-prebuilt-no-image" {
		t.Fatalf("veeam: %v", err)
	}
	// the server's image satisfies it
	req.WorkerImage = "my-own-worker-image"
	if _, _, err := h.deps().Propose(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.withWorkerImage("v2v-x-worker-image").Propose(context.Background(), proposeRequest()); err != nil {
		t.Fatal(err)
	}
}

func TestLocalAndAPIRedactionAreTheSame(t *testing.T) {
	const pw = "p/ss@w rd"
	env := map[string]string{"GOVC_PASSWORD": pw, "VBR_PASSWORD": "vb&r pw", "IC_API_KEY": "ic/key", "GOVC_URL": "https://admin:urlpw%2F1@vc.example/sdk"}
	redact := Redactor(func(k string) string { return env[k] })
	forms := []string{pw, url.QueryEscape(pw), url.PathEscape(pw), "vb&r pw", url.QueryEscape("vb&r pw"), "ic/key", url.PathEscape("ic/key"), "urlpw/1"}
	for _, f := range forms {
		got := redact("x " + f + " y")
		if strings.Contains(got, f) || !strings.Contains(got, "****") {
			t.Errorf("form %q survived: %q", f, got)
		}
	}
	if got := redact("nothing here"); got != "nothing here" {
		t.Errorf("clean text changed: %q", got)
	}
	if got := Redactor(func(string) string { return "" })("plain"); got != "plain" {
		t.Errorf("no secrets changed text: %q", got)
	}
}

func TestRedactorCoversDoubleEscapedAndUserInfoForms(t *testing.T) {
	const pw = `p"a\s/s@w rd`
	env := map[string]string{"GOVC_PASSWORD": pw}
	redact := Redactor(func(k string) string { return env[k] })
	quoted := fmt.Sprintf("%q", pw)
	stored, _ := json.Marshal(map[string]string{"error": "bad " + quoted})
	for name, text := range map[string]string{
		"%q then JSON": string(stored),
		"JSON":         func() string { b, _ := json.Marshal(pw); return string(b) }(),
		"user-info":    "https://admin:" + url.User(pw).String() + "@vc.example/sdk",
	} {
		if got := redact(text); strings.Contains(got, "s@w") || strings.Contains(got, "a\\\\\\\"") || strings.Contains(got, "%40w") || !strings.Contains(got, "****") {
			t.Errorf("%s survived: %q", name, got)
		}
	}
}

func TestSecretValuesTakesGOVCURLLoginEvenWhenUnparseable(t *testing.T) {
	for _, raw := range []string{"https://admin:pw%2Fone@vc.example/sdk", "https://admin:pw/one@vc.example:bad port/sdk"} {
		redact := Redactor(func(k string) string {
			if k == "GOVC_URL" {
				return raw
			}
			return ""
		})
		got := redact("dial " + raw + " failed")
		if strings.Contains(got, "pw") || strings.Contains(got, "admin") {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

func TestSecretValuesGOVCURLEdges(t *testing.T) {
	get := func(raw string) func(string) string {
		return func(k string) string {
			if k == "GOVC_URL" {
				return raw
			}
			return ""
		}
	}
	// an @ in the query is not a login, and a user name alone is no secret
	for _, raw := range []string{"https://vc.example:8443/sdk?x=a@b", "https://admin@vc.example/sdk"} {
		if got := SecretValues(get(raw)); len(got) != 0 {
			t.Errorf("%q gave secrets %q", raw, got)
		}
		if got := Redactor(get(raw))("dial " + raw); got != "dial "+raw {
			t.Errorf("%q changed to %q", raw, got)
		}
	}
	// a login with no scheme is covered, as sdkURL adds https://
	if got := Redactor(get("admin:s3cret@vc.example"))("dial https://admin:s3cret@vc.example/sdk"); strings.Contains(got, "s3cret") {
		t.Errorf("scheme-less login survived: %q", got)
	}
}

func (f *fakeVPC) SerialConsoleTail(context.Context, string, time.Duration, vpc.ConsoleRead) (string, error) {
	return "", nil
}

// With no address the subnet chooses one: the plan still marks exactly one card carried and passes its own check.
func TestProposeWithNoAddressLetsTheSubnetChoose(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	req := proposeRequest()
	req.IP = ""
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	if p.Target.IP != "" {
		t.Fatalf("ip %q", p.Target.IP)
	}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("check: %v", err)
	}
}

// A vSphere request's licence reaches the plan, as a Veeam request's does.
func TestProposeKeepsTheLicenceOfAVSphereRequest(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.Licence = "keep"
	p, _, err := h.deps().Propose(context.Background(), req)
	if err != nil || p.Guest.Licence != "keep" {
		t.Fatalf("licence %q %v", p.Guest.Licence, err)
	}
}

// The SSH key a person chooses on the plan page goes in the request and is the new server's key (#193).
func TestProposePutsTheRequestsSSHKeyOnTheNewServer(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.SSHKey = "ops-rsa"
	p, _, err := h.deps().Propose(context.Background(), req)
	if err != nil || p.Target.SSHKey != "ops-rsa" {
		t.Fatalf("ssh key %q %v", p.Target.SSHKey, err)
	}
}

// #314: a request's BitLocker choice reaches the plan, and the plan check holds it to keep or suspend, with suspend only
// for a Windows guest whose BitLocker key the plan names.
func TestProposeKeepsTheBitLockerChoice(t *testing.T) {
	for _, mode := range []string{"", "keep", "suspend"} {
		h := newHarness(t)
		h.vpc.images = nil
		for _, n := range euDeImages {
			h.vpc.images = append(h.vpc.images, vpc.Image{Name: n})
		}
		d := h.deps()
		d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
			return &guestSource{fakeSource: &fakeSource{}, id: "windows2019srv_64Guest", config: "Microsoft Windows Server 2019 (64-bit)"}, nil
		}
		req := proposeRequest()
		req.StockImage = "ibm-windows-server-2019-full-standard-amd64-49"
		req.SSHKey = "winkey"
		req.BitLockerAfterMove = mode
		req.DiskKeys = []plan.DiskKey{{Device: "all", From: "file:bl-key", Kind: "bitlocker"}}
		p, warnings, err := d.Propose(context.Background(), req)
		if err != nil || p.Guest.BitLockerAfterMove != mode {
			t.Fatalf("%q: %q %v", mode, p.Guest.BitLockerAfterMove, err)
		}
		want := "disk-key-bitlocker-warning"
		if mode == "suspend" {
			want = "disk-key-bitlocker-suspend-warning"
		}
		found := false
		for _, w := range warnings {
			found = found || w.Code == want
		}
		if !found {
			t.Errorf("%q: no %s in %v", mode, want, warnings)
		}
	}
}

func TestProposeRefusesAnUnknownBitLockerChoice(t *testing.T) {
	h := newHarness(t)
	req := proposeRequest()
	req.BitLockerAfterMove = "decrypt"
	if _, _, err := h.deps().Propose(context.Background(), req); err == nil || !strings.Contains(err.Error(), "bitlocker-after-move-invalid") && help.CodeOf(err) != "bitlocker-after-move-invalid" {
		t.Fatalf("err %v", err)
	}
}

// kindPlan is a plan of a kind, in eu-de, that names no source.
func kindPlan(kind string) plan.Plan {
	return plan.Plan{Kind: kind, Target: plan.Target{Region: "eu-de"}}
}

func TestCheckAgentAcceptsOnlyALinuxExecutable(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("placeholder")} {
		err := checkAgent(b)
		if err == nil || help.CodeOf(err) != "agent-not-embedded" {
			t.Fatalf("%q: %v", b, err)
		}
	}
	if err := checkAgent(append([]byte("\x7fELF"), 1, 2, 3)); err != nil {
		t.Fatal(err)
	}
}

func TestAgentFilesLiveInTheDataDirectoryOfTheStore(t *testing.T) {
	dir := t.TempDir()
	if err := AgentFiles(dir).Put("m1", "linux", []byte("file")); err != nil {
		t.Fatal(err)
	}
	d, err := AgentFiles(dir).AgentFile("m1")
	if err != nil || string(d.Data) != "file" {
		t.Fatalf("%v %q", err, d.Data)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents")); err != nil {
		t.Fatal(err)
	}
}
