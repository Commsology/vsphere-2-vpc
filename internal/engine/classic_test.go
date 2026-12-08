package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classiccopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/rescue"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const clTestPassword = "classic-root-password-marker-7"

// fakeClassicAPI is the Classic account: it keeps the server's power state and logs each call into the world's call log.
type fakeClassicAPI struct {
	w *world

	mu     sync.Mutex
	server classic.Server
	// offAfter is how many describes a soft power off takes before Classic reports the server off; -1 never
	offAfter  int
	described int
	// refuseOffWhenOff makes a power off of a halted server fail as Classic does (HTTP 500, already halted)
	refuseOffWhenOff bool
	// halted is a guest that powered itself off while Classic still reports it running: the power off is refused, then the state is off
	halted bool
	// busy is how many more describes report an active transaction on the server; startOn is the describe, counted down from
	// this number, at which the server is reported running again (zero: never)
	busy, startOn int
	softAt        int
	inRescue      bool
	errs          map[string]error
	password      string
	calls         []string
}

func (f *fakeClassicAPI) call(name string) error {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	err := f.errs[name]
	f.mu.Unlock()
	if lerr := f.w.log(name); lerr != nil {
		return lerr
	}
	return err
}

func (f *fakeClassicAPI) Describe(ctx context.Context, kind classic.Kind, id int) (classic.Server, error) {
	if err := f.call("ClassicDescribe"); err != nil {
		return classic.Server{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.described++
	if f.softAt > 0 && !f.inRescue && f.offAfter >= 0 && f.described-f.softAt >= f.offAfter {
		f.server.PowerState = classic.PowerOff
		f.softAt = 0 // the soft power off took effect once; a server that starts again is not stopped again
	}
	if f.startOn > 0 {
		if f.startOn--; f.startOn == 0 {
			f.server.PowerState = classic.PowerOn
		}
	}
	srv := f.server
	if f.busy > 0 {
		f.busy--
		srv.TransactionActive = true
	}
	return srv, nil
}

func (f *fakeClassicAPI) PowerOffSoft(ctx context.Context, kind classic.Kind, id int) error {
	f.mu.Lock()
	f.softAt = f.described + 1
	f.mu.Unlock()
	return f.call("ClassicPowerOffSoft")
}

func (f *fakeClassicAPI) PowerOff(ctx context.Context, kind classic.Kind, id int) error {
	f.mu.Lock()
	wasOff := f.server.PowerState == classic.PowerOff || f.halted
	f.halted = false
	f.server.PowerState = classic.PowerOff
	f.mu.Unlock()
	if err := f.call("ClassicPowerOff"); err != nil {
		return err
	}
	if wasOff && f.refuseOffWhenOff {
		return fmt.Errorf("HTTP 500 for powerOff: Failed to halt guest as it has already been halted.")
	}
	return nil
}

func (f *fakeClassicAPI) PowerOn(ctx context.Context, kind classic.Kind, id int) error {
	f.mu.Lock()
	f.server.PowerState = classic.PowerOn
	f.mu.Unlock()
	return f.call("ClassicPowerOn")
}

func (f *fakeClassicAPI) StartRescue(ctx context.Context, kind classic.Kind, id int) error {
	if err := f.call("ClassicStartRescue"); err != nil {
		return err
	}
	f.mu.Lock()
	f.inRescue = true
	f.server.PowerState = classic.PowerOn // the rescue system runs, not the server's own
	f.mu.Unlock()
	return nil
}

func (f *fakeClassicAPI) EndRescue(ctx context.Context, kind classic.Kind, id int) error {
	f.mu.Lock()
	in := f.inRescue
	f.mu.Unlock()
	if err := f.call("ClassicEndRescue"); err != nil {
		return err
	}
	if !in {
		return errors.New("the server is not in rescue")
	}
	f.mu.Lock()
	f.inRescue = false
	f.server.PowerState = classic.PowerOn
	f.mu.Unlock()
	return nil
}

func (f *fakeClassicAPI) RootPassword(ctx context.Context, kind classic.Kind, id int) ([]byte, error) {
	if err := f.call("ClassicRootPassword"); err != nil {
		return nil, err
	}
	return []byte(f.password), nil
}

func (f *fakeClassicAPI) state() classic.PowerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.server.PowerState
}

func (f *fakeClassicAPI) rescuing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inRescue
}

// fakeClassicWorker is the fake worker that can also read a Classic server's disks from its rescue system.
type fakeClassicWorker struct {
	*fakeWorker

	cmu          sync.Mutex
	prepared     []string
	servers      []worker.ClassicServer
	drives       [][]worker.ClassicDrive
	fetches      []worker.ClassicFetch
	statuses     []worker.ClassicStatus
	imageFetches []worker.ClassicImageFetch
	attachErr    error
	stops        int
	detaches     int
	onStart      func()
	dialed       []string
}

func (f *fakeClassicWorker) DialThrough(ctx context.Context, addr string) (net.Conn, error) {
	f.cmu.Lock()
	f.dialed = append(f.dialed, addr)
	f.cmu.Unlock()
	return nil, errors.New("the fake does not dial")
}

func (f *fakeClassicWorker) ClassicPrepare(ctx context.Context, key []byte, hostKey string) error {
	f.cmu.Lock()
	f.prepared = append(f.prepared, hostKey)
	f.cmu.Unlock()
	return f.w.log("ClassicPrepare")
}

func (f *fakeClassicWorker) ClassicAttach(ctx context.Context, srv worker.ClassicServer, drives []worker.ClassicDrive) ([]string, error) {
	if err := f.w.log("ClassicAttach"); err != nil {
		return nil, err
	}
	f.cmu.Lock()
	f.servers = append(f.servers, srv)
	f.drives = append(f.drives, drives)
	err := f.attachErr
	f.cmu.Unlock()
	var names []string
	for _, d := range drives {
		names = append(names, "csrc"+itoaT(d.Index))
	}
	return names, err
}

func itoaT(n int) string { return string(rune('0' + n)) }

func (f *fakeClassicWorker) ClassicDetach(ctx context.Context, srv worker.ClassicServer) error {
	f.cmu.Lock()
	f.detaches++
	f.cmu.Unlock()
	return f.w.log("ClassicDetach")
}

func (f *fakeClassicWorker) StartClassicFetch(ctx context.Context, fetch worker.ClassicFetch) error {
	if err := f.w.log("StartClassicFetch"); err != nil {
		return err
	}
	f.cmu.Lock()
	f.fetches = append(f.fetches, fetch)
	f.cmu.Unlock()
	if f.onStart != nil {
		f.onStart()
	}
	return nil
}

func (f *fakeClassicWorker) ClassicStatus(ctx context.Context) (worker.ClassicStatus, error) {
	_ = f.w.log("ClassicStatus")
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if len(f.statuses) == 0 {
		st := worker.OVAStatus{Done: true, Phase: "done"}
		if n := len(f.imageFetches); n > 0 && len(f.fetches) == 0 {
			last := f.imageFetches[n-1]
			st.Disks = append(st.Disks, worker.OVADiskDone{Device: last.Target, Bytes: last.DiskBytes})
			st.Cleared = append(st.Cleared, worker.OVADiskDone{Device: last.Target, Bytes: 1 << 20})
			st.Bytes, st.Total = last.DiskBytes, last.DiskBytes
		} else if n := len(f.fetches); n > 0 {
			for _, p := range f.fetches[n-1].Pairs {
				st.Disks = append(st.Disks, worker.OVADiskDone{Device: p.Target, Bytes: 30 << 30})
				st.Cleared = append(st.Cleared, worker.OVADiskDone{Device: p.Target, Bytes: 1 << 20})
				st.Bytes += 30 << 30
			}
			st.Total = st.Bytes
		}
		return worker.ClassicStatus{OVAStatus: st}, nil
	}
	s := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return s, nil
}

func (f *fakeClassicWorker) StopClassicFetch(ctx context.Context) error {
	f.cmu.Lock()
	f.stops++
	f.cmu.Unlock()
	return f.w.log("StopClassicFetch")
}

func (f *fakeClassicWorker) fetched() []worker.ClassicFetch {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	return append([]worker.ClassicFetch(nil), f.fetches...)
}

func clTestPlan() plan.Plan {
	p := testPlan()
	p.Kind = plan.SourceClassicVSI
	p.VM = plan.Source{Name: "web01"}
	p.Target.IP = "10.250.0.50"
	p.Classic = &plan.Classic{ID: 1001, Hostname: "web01.example.test", Datacenter: "fra02", PrivateIP: "10.118.0.10", PublicIP: "203.0.113.10", PowerState: "on"}
	p.Disks = []plan.Disk{
		{Name: "device-0", SizeBytes: 30 * gib, Role: plan.RoleBoot, CapacityGB: 30, VolumeProfile: "general-purpose"},
		{Name: "device-1", SizeBytes: 2 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
		{Name: "device-2", SizeBytes: 5 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
	}
	return p
}

func clServer() classic.Server {
	return classic.Server{ID: 1001, Kind: classic.VirtualServer, Hostname: "web01", PowerState: classic.PowerOn, PrivateIP: "10.118.0.10",
		Disks: []classic.Disk{{Device: "0", SizeBytes: 30 * gib}, {Device: "1", SizeBytes: 2 * gib, Name: "swap", Swap: true}, {Device: "2", SizeBytes: 5 * gib}, {Device: "3", SizeBytes: 64 << 20, Metadata: true}}}
}

type classicWorld struct {
	*world
	cw     *fakeClassicWorker
	api    *fakeClassicAPI
	e      *Engine
	logins []rescue.Config
	// loginPassword is what the password was when the login ran
	loginPassword string
	loginErr      error
	rescueDisks   []rescue.Disk
	logs          []string
}

// newClassicWorld is a world whose engine has no vCenter, no VBR and no reader, a Classic account whose server runs, and a
// worker that can read the server's disks from its rescue system.
func newClassicWorld(t *testing.T) *classicWorld {
	t.Helper()
	w, _ := newWorld(t)
	// the new server's subnet is outside the address blocks Classic keeps, which the plan check refuses
	w.vpc.subnet.CIDR = "10.250.0.0/24"
	cw := &fakeClassicWorker{fakeWorker: w.worker}
	api := &fakeClassicAPI{w: w, server: clServer(), offAfter: 1, errs: map[string]error{}, password: clTestPassword}
	c := &classicWorld{world: w, cw: cw, api: api,
		rescueDisks: []rescue.Disk{{Path: "/dev/xvda", SizeBytes: 30 * gib}, {Path: "/dev/xvdb", SizeBytes: 2 * gib}, {Path: "/dev/xvdc", SizeBytes: 5 * gib}, {Path: "/dev/xvdi", SizeBytes: 64 << 20}}}
	n := 0
	c.e = New(Deps{
		VPC: w.vpc, Store: w.st, Agent: []byte("agent-binary"),
		Classic: &ClassicSource{API: api, AllowRescue: true, Login: func(ctx context.Context, cfg rescue.Config) (rescue.Result, error) {
			w.log("RescueLogin")
			c.logins = append(c.logins, cfg)
			c.loginPassword = string(cfg.Password)
			if c.loginErr != nil {
				return rescue.Result{}, c.loginErr
			}
			return rescue.Result{HostKey: "10.118.0.10 ssh-ed25519 AAAAhostkey", Disks: c.rescueDisks}, nil
		}},
		NewKey: func() (worker.KeyPair, error) {
			return worker.KeyPair{AuthorizedKey: "ssh-ed25519 AAAA test", Private: []byte("PRIVATE-KEY")}, nil
		},
		NewRSAKey: func() (worker.KeyPair, error) { return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test"}, nil },
		Dial:      func(ip string, kp worker.KeyPair) Worker { return cw },
		Probe:     func(ctx context.Context, addr string) error { w.log("Probe:" + addr); return w.probeErr },
		Now:       time.Now,
		NewID: func() string {
			n++
			return "c" + string(rune('0'+n))
		},
		NamePrefix: "v2v-t",
		Timeouts: Timeouts{Instance: time.Second, WorkerReady: time.Second, Attach: 50 * time.Millisecond, Copy: time.Second,
			Poll: time.Millisecond, Unreachable: 20 * time.Millisecond, Convert: time.Second, Boot: 50 * time.Millisecond, Tidy: time.Second, Volume: time.Second,
			SourceStop: 40 * time.Millisecond, Rescue: time.Second},
	})
	return c
}

func (c *classicWorld) move(t *testing.T, p plan.Plan) (store.Record, error) {
	t.Helper()
	return c.e.Move(context.Background(), p, Options{ID: "c1", Log: func(s string) { c.logs = append(c.logs, s) }})
}

var clSteps11 = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-stop-source", "5-rescue-login", "6-fetch", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}

func TestClassicMoveStopsIntoRescueLogsInOnceFetchesThenRunsTheSharedConversionOnward(t *testing.T) {
	c := newClassicWorld(t)
	rec, err := c.move(t, clTestPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, c.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(clSteps11, " ") {
		t.Fatalf("steps %s", got)
	}
	// the target is made before the source is stopped, and the source is stopped before it is read
	mustBefore(t, c.world, "AttachVolume", "ClassicStartRescue")
	mustBefore(t, c.world, "ClassicStartRescue", "RescueLogin")
	mustBefore(t, c.world, "RescueLogin", "ClassicAttach")
	mustBefore(t, c.world, "ClassicAttach", "StartClassicFetch")
	mustBefore(t, c.world, "StartClassicFetch", "StartInPlace")
	mustBefore(t, c.world, "StartInPlace", "CreateTarget")
	for _, call := range []string{"Describe", "Prepare", "Finish", "PowerOn", "HostAddresses", "StartReader", "Forward", "ClassicEndRescue", "ClassicPowerOn"} {
		if c.count(call) != 0 {
			t.Errorf("%s was called", call)
		}
	}
	// the copy runs v2v-reader on the worker, so the reader is put there before the fetch starts (#670)
	if c.exact("Upload") != 1 || c.worker.uploadPath != readerPath {
		t.Errorf("the reader must be uploaded once to %s: %d uploads, %q", readerPath, c.exact("Upload"), c.worker.uploadPath)
	}
	mustBefore(t, c.world, "Upload", "StartClassicFetch")
	// the login is once, with the recorded password, to the server's private address through the worker, with the agent
	if len(c.logins) != 1 {
		t.Fatalf("%d logins", len(c.logins))
	}
	l := c.logins[0]
	if l.Addr != "10.118.0.10:22" || c.loginPassword != clTestPassword || string(l.PrivateKey) != "PRIVATE-KEY" || string(l.Agent) != "agent-binary" || l.Marker == "" || l.Dial == nil {
		t.Fatalf("login %+v password %q", l, c.loginPassword)
	}
	// the move has powered the source off by now; the check is run as if Classic reports the server in rescue
	c.api.mu.Lock()
	c.api.server.PowerState = classic.PowerOn
	c.api.mu.Unlock()
	if l.Verify == nil || l.Verify(context.Background()) != nil {
		t.Fatal("the login has no check that Classic reports the server in rescue")
	}
	c.api.mu.Lock()
	c.api.server.PowerState = classic.PowerOff
	c.api.mu.Unlock()
	defer func() { c.api.mu.Lock(); c.api.server.PowerState = classic.PowerOn; c.api.mu.Unlock() }()
	if l.Verify(context.Background()) == nil {
		t.Fatal("the check passes for a server that Classic reports off")
	}
	if len(c.cw.prepared) != 1 || c.cw.prepared[0] != "10.118.0.10 ssh-ed25519 AAAAhostkey" {
		t.Fatalf("host key %v", c.cw.prepared)
	}
	// each disk by size and order: the swap disk is copied, the 64 MB configuration disk is not
	if len(c.cw.drives) != 1 || len(c.cw.drives[0]) != 3 || c.cw.drives[0][0] != (worker.ClassicDrive{Index: 0, Path: "/dev/xvda"}) || c.cw.drives[0][2] != (worker.ClassicDrive{Index: 2, Path: "/dev/xvdc"}) {
		t.Fatalf("drives %+v", c.cw.drives)
	}
	if c.cw.servers[0] != (worker.ClassicServer{IP: "10.118.0.10", Marker: l.Marker}) {
		t.Fatalf("server %+v", c.cw.servers)
	}
	f := c.cw.fetched()
	if len(f) != 1 || len(f[0].Pairs) != 3 || f[0].Pairs[0].Source != "csrc0" || f[0].Pairs[1].Source != "csrc1" || f[0].Pairs[2].Source != "csrc2" {
		t.Fatalf("fetches %+v", f)
	}
	if want := c.worker.inPlaceDevs; len(want) != 3 || want[0] != f[0].Pairs[0].Target || want[1] != f[0].Pairs[1].Target || want[2] != f[0].Pairs[2].Target {
		t.Fatalf("the fetch wrote %+v but the conversion reads %v", f[0].Pairs, want)
	}
	if len(rec.Passes) != 3 || rec.Passes[0].Disk != "device-0" {
		t.Fatalf("passes %+v", rec.Passes)
	}
	// the source is powered off after the move succeeds, and its own system is never booted: a second copy must not run
	if c.api.state() != classic.PowerOff || c.exact("ClassicPowerOff") != 1 || c.count("ClassicEndRescue") != 0 {
		t.Fatalf("source %v: %v", c.api.state(), c.calls)
	}
	mustBefore(t, c.world, "StartInPlace", "ClassicPowerOff")
	if len(rec.Warnings) != 0 || !hasNote(rec, "powered off") {
		t.Fatalf("warnings %v notes %v", rec.Warnings, rec.Notes)
	}
	if c.cw.detaches != 1 || c.cw.stops != 1 {
		t.Fatalf("detaches %d stops %d", c.cw.detaches, c.cw.stops)
	}
	mustBefore(t, c.world, "ClassicDetach", "DeleteInstance:worker")
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if rec.ClassicStop == nil {
		t.Fatal("the record does not say the tool stopped the server")
	}
}

func TestClassicPowerOffFailureAfterASuccessfulMoveIsOnlyAWarning(t *testing.T) {
	c := newClassicWorld(t)
	c.api.errs["ClassicPowerOff"] = help.Errorf("classic-request-failed", "api", "HTTP 500")
	rec, err := c.move(t, clTestPlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if len(rec.Warnings) != 1 || !strings.Contains(rec.Warnings[0], "could not be powered off") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	if hasNote(rec, "powered off") {
		t.Fatalf("a note says it was powered off: %v", rec.Notes)
	}
}

func TestClassicPasswordIsInNoRecordPlanLogWorkerCallOrError(t *testing.T) {
	c := newClassicWorld(t)
	c.loginErr = errors.New("the login said " + clTestPassword)
	rec, err := c.move(t, clTestPlan())
	if err == nil {
		t.Fatal("the login was told to fail")
	}
	b, _ := json.Marshal(rec)
	all := string(b) + err.Error() + strings.Join(c.logs, "\n") + strings.Join(c.world.calls, "\n")
	for _, f := range c.cw.fetches {
		all += strings.Join(c.cw.prepared, "") + string(mustJSON(f))
	}
	for _, s := range c.cw.servers {
		all += string(mustJSON(s))
	}
	if strings.Contains(all, clTestPassword) {
		t.Fatalf("the password is in an output")
	}
	if strings.Contains(string(mustJSON(clTestPlan())), clTestPassword) {
		t.Fatal("the password is in the plan")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestClassicReadsThePasswordBeforeAnyPowerChangeSoAMissingOneStopsTheMoveWithTheServerRunning(t *testing.T) {
	c := newClassicWorld(t)
	c.api.errs["ClassicRootPassword"] = help.Errorf("classic-no-root-password", 1001)
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "classic-no-root-password" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if c.count("ClassicPowerOffSoft")+c.count("ClassicPowerOff")+c.count("ClassicStartRescue") != 0 || c.api.state() != classic.PowerOn {
		t.Fatalf("the server was touched: %v", c.calls)
	}
}

func TestClassicRescueForbiddenBySettingIsRefusedAtStepOne(t *testing.T) {
	c := newClassicWorld(t)
	c.e.d.Classic.AllowRescue = false
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "classic-rescue-not-allowed" || rec.Outcome.FailedStep != "1-plan-check" || c.count("CreateWorker") != 0 {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
}

func TestClassicRefusesAServerThatChangedSincethePlan(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.Disks = c.api.server.Disks[:2]
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "plan-vm-changed" || rec.Outcome.FailedStep != "1-plan-check" || c.api.state() != classic.PowerOn {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	c = newClassicWorld(t)
	c.api.server.PowerState = classic.PowerOther
	if _, err := c.move(t, clTestPlan()); help.CodeOf(err) != "classic-power-state" {
		t.Fatalf("%v", err)
	}
}

func TestClassicRunningVirtualServerIsNotStoppedBeforeRescue(t *testing.T) {
	c := newClassicWorld(t)
	if _, err := c.move(t, clTestPlan()); err != nil {
		t.Fatal(err)
	}
	if c.count("ClassicPowerOffSoft") != 0 || c.exact("ClassicPowerOff") != 1 || c.count("ClassicStartRescue") != 1 {
		t.Fatalf("the rescue call alone stops a running virtual server: %v", c.calls)
	}
	mustBefore(t, c.world, "ClassicStartRescue", "ClassicPowerOff") // the only power off is the one after the move
}

func TestClassicRunningBareMetalIsTurnedOffBeforeRescue(t *testing.T) {
	c := newClassicWorld(t)
	p := clTestPlan()
	p.Kind = plan.SourceClassicBM
	c.api.server.Kind = classic.BareMetal
	if _, err := c.move(t, p); err != nil {
		t.Fatal(err)
	}
	// one power off before rescue, and one after the move succeeds
	if c.count("ClassicPowerOffSoft") != 0 || c.exact("ClassicPowerOff") != 2 {
		t.Fatalf("%v", c.calls)
	}
	mustBefore(t, c.world, "ClassicPowerOff", "ClassicStartRescue")
}

// A virtual server that is already off keeps the earlier behaviour (rescue is called with no power on). Whether Classic
// then starts its rescue system is unproven in the lab.
func TestClassicServerThatIsOffNeedsNoStop(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.PowerState = classic.PowerOff
	if _, err := c.move(t, clTestPlan()); err != nil {
		t.Fatal(err)
	}
	if c.count("ClassicPowerOffSoft") != 0 || c.exact("ClassicPowerOff") != 1 || c.count("ClassicStartRescue") != 1 {
		t.Fatalf("%v", c.calls)
	}
	mustBefore(t, c.world, "ClassicStartRescue", "ClassicPowerOff") // only the power off after the move
}

// classicReports are two disks' reports as the worker gives them: the boot disk (csrc0, device-0) listed its used blocks, the
// second data disk (csrc2, device-2) was read whole.
func classicReports(copied bool) []classiccopy.DiskReport {
	a := classiccopy.DiskReport{Source: "csrc0", Size: 30 << 30, WillWrite: 4 << 30, Parts: []classiccopy.PartReport{
		{Start: 1 << 20, Length: 29 << 30, FS: "xfs", Listed: 3 << 30, Used: 3<<30 + 5, HasUsed: true}}}
	b := classiccopy.DiskReport{Source: "csrc2", Size: 5 << 30, WillWrite: 5 << 30, Parts: []classiccopy.PartReport{
		{Start: 1 << 20, Length: 5 << 30, FS: "ext4", Whole: true, Reason: "list shorter than statfs used: 1 listed of 9 used bytes"}}}
	if copied {
		a.Wrote, a.Seconds, a.Copied = a.WillWrite, 90, true
		b.Wrote, b.Seconds, b.Copied = b.WillWrite, 40.25, true
	}
	return []classiccopy.DiskReport{a, b}
}

func (c *classicWorld) logged(sub string) bool {
	for _, l := range c.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func TestClassicMoveLogShowsWhatTheFetchListedAndWroteForEachDisk(t *testing.T) {
	c := newClassicWorld(t)
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Done: true, Phase: "done", Reports: classicReports(true)}}}
	if _, err := c.move(t, clTestPlan()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"disk device-0: xfs partition at byte 1048576: listed 3221225472 of 3221225477 used bytes; will write 4294967296 bytes of 32212254720; wrote 4294967296 bytes in 90 seconds",
		"disk device-2: ext4 partition at byte 1048576: read whole: list shorter than statfs used: 1 listed of 9 used bytes; will write 5368709120 bytes of 5368709120; wrote 5368709120 bytes in 40.3 seconds",
	} {
		if !c.logged(want) {
			t.Errorf("the move log lacks %q:\n%s", want, strings.Join(c.logs, "\n"))
		}
	}
}

func TestClassicMoveLogShowsTheListsEvenWhenTheFetchFails(t *testing.T) {
	c := newClassicWorld(t)
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "x", Reports: classicReports(false)}}}
	if _, err := c.move(t, clTestPlan()); help.CodeOf(err) != "classic-disk-write-failed" {
		t.Fatalf("err %v", err)
	}
	if !c.logged("disk device-0: xfs partition") || !c.logged("disk device-2: ext4 partition") || c.logged("wrote ") {
		t.Errorf("the move log:\n%s", strings.Join(c.logs, "\n"))
	}
}

func TestClassicFailedFetchDeletesWhatItMadeEndsRescueAndTheServerBootsAgain(t *testing.T) {
	c := newClassicWorld(t)
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "qemu-img could not write"}}}
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "classic-disk-write-failed" {
		t.Fatalf("err %v", err)
	}
	if rec.Outcome.Status != store.StatusFellBack || rec.Outcome.TargetInstanceID != "" {
		t.Fatalf("%+v", rec.Outcome)
	}
	if c.count("ClassicEndRescue") != 1 || c.api.rescuing() || c.api.state() != classic.PowerOn {
		t.Fatalf("rescue was not ended and the server not started: %v", c.calls)
	}
	if c.count("ClassicPowerOn") != 0 {
		t.Fatal("a server that rescue ended is not powered on as well")
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("the failed move kept something: %v", left)
	}
	if c.cw.detaches == 0 || c.cw.stops == 0 {
		t.Fatal("the fetch and the drives were not cleaned off the worker")
	}
	mustBefore(t, c.world, "ClassicDetach", "ClassicEndRescue")
}

func TestClassicFailureAtTheNewServersStartStopsItBeforeRescueEnds(t *testing.T) {
	c := newClassicWorld(t)
	c.world.probeErr = errors.New("no answer")
	rec, err := c.move(t, clTestPlan())
	if err == nil || rec.Outcome.FailedStep != "10-confirm" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	mustBefore(t, c.world, "StopInstance:target", "ClassicEndRescue")
	if c.api.rescuing() || c.api.state() != classic.PowerOn {
		t.Fatal("the source did not boot again")
	}
}

func TestClassicRescueRefusedPutsTheServerBackWithAPowerOn(t *testing.T) {
	c := newClassicWorld(t)
	c.api.errs["ClassicStartRescue"] = help.Errorf("classic-request-failed", "api", "HTTP 500: RescueLayer is not supported for this operating system.")
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "classic-request-failed" || !strings.Contains(err.Error(), "RescueLayer is not supported") || rec.Outcome.FailedStep != "5-stop-source" {
		t.Fatalf("the API's refusal must be reported plainly: %v", err)
	}
	if c.api.state() != classic.PowerOn || c.count("ClassicPowerOn") != 1 {
		t.Fatalf("the server is %v: %v", c.api.state(), c.calls)
	}
	if c.count("RescueLogin") != 0 {
		t.Fatal("a login was tried")
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClassicServerThatWasOffIsLeftOffAfterAFallBack(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.PowerState = classic.PowerOff
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "x"}}}
	if _, err := c.move(t, clTestPlan()); err == nil {
		t.Fatal("the fetch was told to fail")
	}
	if c.count("ClassicEndRescue") != 1 || c.api.state() != classic.PowerOff {
		t.Fatalf("a server that was off stays off: %v %v", c.api.state(), c.calls)
	}
}

func TestClassicFailureBeforeTheStopRemovesEverythingAndTouchesNothing(t *testing.T) {
	c := newClassicWorld(t)
	c.world.fail["CreateStockInstance"] = errors.New("boom")
	rec, err := c.move(t, clTestPlan())
	if err == nil || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if c.count("ClassicPowerOffSoft")+c.count("ClassicStartRescue")+c.count("ClassicEndRescue")+c.count("ClassicPowerOn") != 0 {
		t.Fatalf("%v", c.calls)
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClassicRescueDisksThatDoNotMatchThePlanStopTheMoveBeforeAnythingIsRead(t *testing.T) {
	for name, disks := range map[string][]rescue.Disk{
		"missing":   {{Path: "/dev/xvda", SizeBytes: 30 * gib}},
		"unplanned": {{Path: "/dev/xvda", SizeBytes: 30 * gib}, {Path: "/dev/xvdb", SizeBytes: 2 * gib}, {Path: "/dev/xvdc", SizeBytes: 5 * gib}, {Path: "/dev/xvdd", SizeBytes: 50 * gib}},
		"wrong":     {{Path: "/dev/xvda", SizeBytes: 31 * gib}, {Path: "/dev/xvdb", SizeBytes: 2 * gib}, {Path: "/dev/xvdc", SizeBytes: 5 * gib}},
	} {
		c := newClassicWorld(t)
		c.rescueDisks = disks
		rec, err := c.move(t, clTestPlan())
		if help.CodeOf(err) != "classic-rescue-disks-differ" || rec.Outcome.FailedStep != "5-rescue-login" {
			t.Fatalf("%s: %v", name, err)
		}
		if c.count("ClassicAttach") != 0 || c.count("StartClassicFetch") != 0 || c.count("ClassicEndRescue") != 1 {
			t.Fatalf("%s: %v", name, c.calls)
		}
	}
}

func TestClassicDisksOfTheSameSizeAreMatchedInOrderAndTheMoveSaysSo(t *testing.T) {
	c := newClassicWorld(t)
	p := clTestPlan()
	p.Disks = p.Disks[:2]
	p.Disks[1].SizeBytes, p.Disks[1].CapacityGB = 30*gib, 30
	c.api.server.Disks = []classic.Disk{{Device: "0", SizeBytes: 30 * gib}, {Device: "1", SizeBytes: 30 * gib}}
	c.rescueDisks = []rescue.Disk{{Path: "/dev/xvda", SizeBytes: 30 * gib}, {Path: "/dev/xvdc", SizeBytes: 30 * gib}}
	rec, err := c.move(t, p)
	if err != nil {
		t.Fatal(err)
	}
	if d := c.cw.drives[0]; d[0].Path != "/dev/xvda" || d[1].Path != "/dev/xvdc" {
		t.Fatalf("%+v", d)
	}
	found := false
	for _, n := range rec.Notes {
		found = found || strings.Contains(n, "share one size")
	}
	if !found {
		t.Fatalf("no note about disks of one size: %v", rec.Notes)
	}
}

func TestClassicMoveNeedsAWorkerThatCanReadFromRescue(t *testing.T) {
	c := newClassicWorld(t)
	c.e.d.Dial = func(string, worker.KeyPair) Worker { return c.worker }
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "worker-no-classic-support" || rec.Outcome.FailedStep != "5-rescue-login" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if c.count("ClassicEndRescue") != 1 {
		t.Fatalf("the server was left in rescue: %v", c.calls)
	}
}

func TestClassicCancelDuringTheFetchEndsRescue(t *testing.T) {
	c := newClassicWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	c.cw.onStart = cancel
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Phase: "write", Bytes: 1, Total: 100}}}
	rec, err := c.e.Move(ctx, clTestPlan(), Options{ID: "c1"})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if c.count("ClassicEndRescue") != 1 || c.api.rescuing() {
		t.Fatalf("%v", c.calls)
	}
}

func TestAClassicMoveIsNeverResumedItIsTidiedAndTheServerPutBack(t *testing.T) {
	c := newClassicWorld(t)
	c.world.block["StartClassicFetch"] = make(chan struct{})
	done := make(chan struct{})
	ctx, stop := context.WithCancelCause(context.Background())
	go func() {
		defer close(done)
		c.e.Move(ctx, clTestPlan(), Options{ID: "c1"})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for c.count("ClassicStartRescue") == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// the process dies: only the record is left
	rec, err := c.st.LoadRecord("c1")
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome.Status = store.StatusRunning
	stop(ErrTerminated)
	close(c.world.block["StartClassicFetch"])
	<-done
	c.e2(t, rec)
}

// e2 resumes the record on a fresh engine and checks the move ended and the server was put back.
func (c *classicWorld) e2(t *testing.T, rec store.Record) {
	t.Helper()
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Ended = time.Time{}
	if err := c.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	out, err := c.e.Resume(context.Background(), "c1", Options{})
	if help.CodeOf(err) != "classic-move-interrupted" {
		t.Fatalf("err %v", err)
	}
	if out.Outcome.Status == store.StatusRunning || c.api.rescuing() || c.api.state() != classic.PowerOn {
		t.Fatalf("outcome %+v rescue %v state %v", out.Outcome, c.api.rescuing(), c.api.state())
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// exact counts the calls named name, where count counts those that start with it.
func (c *classicWorld) exact(name string) int {
	n := 0
	for _, call := range c.calls {
		if call == name {
			n++
		}
	}
	return n
}

func TestClassicWithoutTheCopyAgentIsRefusedAtStepOne(t *testing.T) {
	c := newClassicWorld(t)
	c.e.d.Agent = nil
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "agent-not-embedded" || rec.Outcome.FailedStep != "1-plan-check" || c.api.state() != classic.PowerOn {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
}

func TestClassicPlanCheckPassesWhenTheConfigurationDiskIsAtAnotherDevice(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.Disks[3].Device = "7"
	if _, err := c.move(t, clTestPlan()); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestClassicPlanCheckRefusesADiskAddedSincethePlan(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.Disks = append(c.api.server.Disks, classic.Disk{Device: "4", SizeBytes: 9 * gib})
	rec, err := c.move(t, clTestPlan())
	if help.CodeOf(err) != "plan-vm-changed" || rec.Outcome.FailedStep != "1-plan-check" {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
}

func TestClassicPlanCheckPassesWhenTheServerHasACDDevice(t *testing.T) {
	c := newClassicWorld(t)
	c.api.server.CDDevices = []string{"3"}
	if _, err := c.move(t, clTestPlan()); err != nil {
		t.Fatalf("%v", err)
	}
}

// the sizes a Classic virtual server showed in the lab on 5 December 2026: Classic reports the boot disk as 25 GB, and
// the disk is 155,648 bytes larger than 25 GiB
func labClassicPlan() plan.Plan {
	p := clTestPlan()
	p.Disks = []plan.Disk{
		{Name: "device-0", SizeBytes: 25 * gib, Role: plan.RoleBoot, CapacityGB: 26, VolumeProfile: "general-purpose"},
		{Name: "device-1", SizeBytes: 2 * gib, Role: plan.RoleData, CapacityGB: 10, VolumeProfile: "general-purpose"},
		{Name: "device-2", SizeBytes: 25 * gib, Role: plan.RoleData, CapacityGB: 25, VolumeProfile: "general-purpose"},
	}
	return p
}

func labRescueDisks() []rescue.Disk {
	return []rescue.Disk{{Path: "/dev/xvda", SizeBytes: 26843701248}, {Path: "/dev/xvdb", SizeBytes: 2147483648},
		{Path: "/dev/xvdc", SizeBytes: 26843545600}, {Path: "/dev/xvdi", SizeBytes: 67125248}}
}

func TestClassicDrivesMatchTheLabDisksWithinTheTolerance(t *testing.T) {
	drives, _, err := classicDrives(labClassicPlan(), labRescueDisks())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/dev/xvda", "/dev/xvdb", "/dev/xvdc"}
	if len(drives) != 3 {
		t.Fatalf("%+v", drives)
	}
	for i, d := range drives {
		if d.Index != i || d.Path != want[i] {
			t.Fatalf("%+v", drives)
		}
	}
}

func TestClassicDrivesNeverGiveARescueDiskToASmallerPlanDisk(t *testing.T) {
	p := labClassicPlan()
	// the only disk of 25 GiB or more that is left for the second 25 GiB plan disk is smaller than it
	disks := []rescue.Disk{{Path: "/dev/xvda", SizeBytes: 26843701248}, {Path: "/dev/xvdb", SizeBytes: 2147483648}, {Path: "/dev/xvdc", SizeBytes: 26843545600 - 4096}}
	if _, _, err := classicDrives(p, disks); help.CodeOf(err) != "classic-rescue-disks-differ" {
		t.Fatalf("%v", err)
	}
}

func TestClassicDrivesRefuseADiskMoreThan16MiBLargerThanThePlans(t *testing.T) {
	disks := labRescueDisks()
	disks[2].SizeBytes = 25*gib + 16<<20 + 1
	if _, _, err := classicDrives(labClassicPlan(), disks); help.CodeOf(err) != "classic-rescue-disks-differ" {
		t.Fatalf("%v", err)
	}
}

func TestClassicDrivesRefuseALeftOverDiskAndAllowTheConfigurationDiskNearly64MiB(t *testing.T) {
	disks := append(labRescueDisks(), rescue.Disk{Path: "/dev/xvdj", SizeBytes: 5 * gib})
	if _, _, err := classicDrives(labClassicPlan(), disks); help.CodeOf(err) != "classic-rescue-disks-differ" {
		t.Fatalf("%v", err)
	}
	exact := labRescueDisks()
	exact[3].SizeBytes = 64 << 20
	if _, _, err := classicDrives(labClassicPlan(), exact); err != nil {
		t.Fatalf("the exact 64 MiB disk: %v", err)
	}
}

func TestClassicDrivesRefuseARescueDiskLargerThanTheVolumeMadeForIt(t *testing.T) {
	p := labClassicPlan()
	p.Disks[0].CapacityGB = 25
	_, _, err := classicDrives(p, labRescueDisks())
	if help.CodeOf(err) != "classic-rescue-disks-differ" || !strings.Contains(err.Error(), "larger than the volume") {
		t.Fatalf("%v", err)
	}
}

func TestClassicDrivesOfABareMetalServerMatchWithinTheTolerance(t *testing.T) {
	p := labClassicPlan()
	p.Kind = plan.SourceClassicBM
	// 25 GiB disks the plan lists are matched by the rescue disks that are within 0.9x to 1.02x; the 2 GiB disk is the same size,
	// and the 64 MiB-ish disk is the configuration disk
	if _, _, err := classicDrives(p, labRescueDisks()); err != nil {
		t.Fatalf("%v", err)
	}
	disks := labRescueDisks()
	disks[2].SizeBytes = 25 * gib * 103 / 100
	if _, _, err := classicDrives(p, disks); help.CodeOf(err) != "classic-rescue-disks-differ" {
		t.Fatalf("a disk 1.03x the plan's: %v", err)
	}
}

func TestClassicFitsForBareMetalAcceptsTheRescueDiskBetween0Point9And1Point02TimesThePlans(t *testing.T) {
	const real = 4_000_225_165_312
	for _, c := range []struct {
		have, want int64
		fits       bool
	}{
		{real, 4_000_000_000_000, true},
		{real, 4_294_967_296_000, true}, // a plan made when 4000 was read as GiB
		{real, 4_000_000_000_000 * 90 / 100, false},
		{4_000_000_000_000 * 90 / 100, 4_000_000_000_000, true},
		{4_000_000_000_000*90/100 - 1, 4_000_000_000_000, false},
		{4_000_000_000_000 * 102 / 100, 4_000_000_000_000, true},
		{4_000_000_000_000*102/100 + 1, 4_000_000_000_000, false},
	} {
		if got := classicFits(classic.BareMetal, c.have, c.want); got != c.fits {
			t.Errorf("have %d want %d: %v, want %v", c.have, c.want, got, c.fits)
		}
	}
	if classicFits(classic.VirtualServer, 4_000_225_165_312, 4_000_000_000_000) {
		t.Error("a virtual server's disk still fits only up to 16 MiB larger")
	}
}

// The lab server of #511: one disk sda of 4,000,225,165,312 bytes behind two 4 TB drives.
func labBareMetalPlan(sizes ...int64) plan.Plan {
	p := clTestPlan()
	p.Kind = plan.SourceClassicBM
	p.Disks = nil
	for i, n := range sizes {
		role := plan.RoleData
		if i == 0 {
			role = plan.RoleBoot
		}
		p.Disks = append(p.Disks, plan.Disk{Name: "device-" + strconv.Itoa(i), SizeBytes: n, Role: role, CapacityGB: int((n*1001/1000 + gib - 1) / gib), VolumeProfile: "general-purpose"})
	}
	return p
}

func labBareMetalServer() classic.Server {
	return classic.Server{ID: 1234567, Kind: classic.BareMetal, Hostname: "v2v-lab-lbm", PowerState: classic.PowerOn, PrivateIP: "10.118.0.10", LayoutKnown: true,
		Disks:  []classic.Disk{{Device: "0", SizeBytes: 4_000_000_000_000, Drives: 2, Raid: "RAID 1"}},
		Drives: []classic.Disk{{Device: "0", SizeBytes: 4_000_000_000_000}, {Device: "1", SizeBytes: 4_000_000_000_000}}}
}

func TestClassicDrivesOfTheLabBareMetalServerMatchItsOneDisk(t *testing.T) {
	p := labBareMetalPlan(4_000_000_000_000)
	drives, _, err := classicDrives(p, []rescue.Disk{{Path: "/dev/sda", SizeBytes: 4_000_225_165_312}})
	if err != nil || len(drives) != 1 || drives[0].Path != "/dev/sda" {
		t.Fatalf("%+v %v", drives, err)
	}
}

func TestClassicDrivesOfABareMetalServerRefuseADiskLargerThanTheVolume(t *testing.T) {
	p := labBareMetalPlan(4_000_000_000_000)
	p.Disks[0].CapacityGB = 3725 // 3,999,... bytes, less than the rescue disk
	_, _, err := classicDrives(p, []rescue.Disk{{Path: "/dev/sda", SizeBytes: 4_000_225_165_312}})
	if help.CodeOf(err) != "classic-rescue-disks-differ" || !strings.Contains(err.Error(), "larger than the volume") {
		t.Fatalf("%v", err)
	}
}

func TestClassicDrivesOfABareMetalServerTellTheUserToListTheDisksInThePlanFile(t *testing.T) {
	p := labBareMetalPlan(4_294_967_296_000, 4_294_967_296_000)
	_, _, err := classicDrives(p, []rescue.Disk{{Path: "/dev/sda", SizeBytes: 4_000_225_165_312}})
	if help.CodeOf(err) != "classic-rescue-disks-differ" || !strings.Contains(err.Error(), "plan file") {
		t.Fatalf("%v", err)
	}
}

func TestClassicDiffersAcceptsTheBareMetalLayoutTheAPIGives(t *testing.T) {
	srv := labBareMetalServer()
	if reason := classicDiffers(labBareMetalPlan(4_000_000_000_000), srv); reason != "" {
		t.Fatalf("the computed layout: %s", reason)
	}
}

func TestClassicDiffersAcceptsAPlausibleExplicitBareMetalDiskList(t *testing.T) {
	srv := labBareMetalServer()
	for name, p := range map[string]plan.Plan{
		"the size the system shows":    labBareMetalPlan(4_000_225_165_312),
		"within 10% of the layout":     labBareMetalPlan(3_700_000_000_000),
		"the drives as two disks":      labBareMetalPlan(4_000_000_000_000, 4_000_000_000_000),
		"the plan made with GiB sizes": labBareMetalPlan(4_294_967_296_000),
	} {
		if reason := classicDiffers(p, srv); reason != "" {
			t.Errorf("%s: refused: %s", name, reason)
		}
	}
}

func TestClassicDiffersRefusesAnImplausibleBareMetalDiskList(t *testing.T) {
	srv := labBareMetalServer()
	for name, p := range map[string]plan.Plan{
		"one disk the size of both drives": labBareMetalPlan(8_000_000_000_000),
		"a disk 25% under the layout":      labBareMetalPlan(3_000_000_000_000),
		"three disks":                      labBareMetalPlan(4_000_000_000_000, 4_000_000_000_000, 4_000_000_000_000),
		"two disks over the drives total":  labBareMetalPlan(4_000_000_000_000, 4_400_000_000_000),
	} {
		if reason := classicDiffers(p, srv); reason == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClassicDiffersKeepsTheExactRuleForAVirtualServer(t *testing.T) {
	srv := clServer()
	p := clTestPlan()
	p.Disks[0].SizeBytes = 31 * gib
	if classicDiffers(p, srv) == "" {
		t.Fatal("a virtual server's plan with a different size was accepted")
	}
}

func TestClassicMoveSaysWhichVolumesHadWhatLayAfterTheirDiskCleared(t *testing.T) {
	c := newClassicWorld(t)
	rec, err := c.move(t, clTestPlan())
	if err != nil {
		t.Fatal(err)
	}
	cleared := 0
	for _, n := range rec.Notes {
		if strings.Contains(n, "after the data of disk") && strings.Contains(n, "1048576 bytes") {
			cleared++
		}
	}
	if cleared != 3 {
		t.Fatalf("want a note for each of the 3 disks, got %d: %v", cleared, rec.Notes)
	}
}
