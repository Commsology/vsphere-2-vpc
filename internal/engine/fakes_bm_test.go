package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// ---- fake bare metal VPC calls ----

type fbm struct {
	id, name, ip, ripID, status, rg string
}

type fakeBareMetal struct {
	w       *world
	mu      sync.Mutex
	n       int
	servers map[string]*fbm
	images  []vpc.BareMetalImage
	spec    vpc.BareMetalSpec
	// price is the hourly price of every profile
	price vpc.Price
	// reinit is every ReinitializeBareMetal call, as "<server id>|<image id>|<key id>"
	reinit []string
	// tagErr is what the order says about the tag
	tagErr string
	// taken are the server names FindBareMetal finds that the fake did not make
	taken map[string]bool
	// deleteLeft is how long the last DeleteBareMetal call's context had left
	deleteLeft time.Duration
}

func newFakeBareMetal(w *world) *fakeBareMetal {
	return &fakeBareMetal{w: w, servers: map[string]*fbm{}, images: []vpc.BareMetalImage{
		{ID: "img-old", Name: "ibm-ubuntu-22-04-5-minimal-amd64-1", OS: "ubuntu-22-04-amd64"},
		{ID: "img-ubuntu", Name: bmStockImage, OS: "ubuntu-24-04-amd64"},
	}}
}

func (f *fakeBareMetal) BareMetalProfiles(ctx context.Context) ([]vpc.BareMetalProfile, error) {
	return nil, errors.New("not used by the engine")
}

func (f *fakeBareMetal) BareMetalCapacity(ctx context.Context, zone string) ([]string, error) {
	return nil, errors.New("not used by the engine")
}

func (f *fakeBareMetal) BareMetalImages(ctx context.Context) ([]vpc.BareMetalImage, error) {
	if err := f.w.log("BareMetalImages"); err != nil {
		return nil, err
	}
	return f.images, nil
}

func (f *fakeBareMetal) CountBareMetalServers(ctx context.Context) (int, error) {
	return 0, errors.New("not used by the engine")
}

func (f *fakeBareMetal) CreateBareMetal(ctx context.Context, s vpc.BareMetalSpec) (vpc.BareMetalServer, error) {
	if f.w.vpc.onCreate != nil {
		f.w.vpc.onCreate("CreateBareMetal")
	}
	if err := f.w.log("CreateBareMetal"); err != nil {
		return vpc.BareMetalServer{}, err
	}
	f.mu.Lock()
	f.spec = s
	f.n++
	srv := &fbm{id: fmt.Sprintf("bm-%d", f.n), name: s.Name, ip: "10.0.0.99", status: "starting"}
	f.mu.Unlock()
	if id := s.Placement.ReservedIPID; id != "" {
		f.w.vpc.mu.Lock()
		r := f.w.vpc.rips[id]
		if r == nil || r.bound != "" {
			f.w.vpc.mu.Unlock()
			return vpc.BareMetalServer{}, fmt.Errorf("reserved IP %s is missing or already bound", id)
		}
		r.bound, srv.ip, srv.ripID = s.Name, r.addr, id
		f.w.vpc.mu.Unlock()
	}
	f.mu.Lock()
	f.servers[srv.id] = srv
	f.mu.Unlock()
	return vpc.BareMetalServer{ID: srv.id, Name: srv.name, Status: srv.status, PrimaryIP: srv.ip, TagError: f.tagErr}, nil
}

func (f *fakeBareMetal) server(id string) (*fbm, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.servers[id]
	if s == nil {
		return nil, fmt.Errorf("no bare metal server %s: %w", id, vpc.ErrBareMetalNotFound)
	}
	return s, nil
}

// seed adds a server that already exists, as a person or an earlier move made it, and returns its id.
func (f *fakeBareMetal) seed(name, ip, status string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := "bm-existing"
	f.servers[id] = &fbm{id: id, name: name, ip: ip, status: status, rg: "rg"}
	return id
}

func (f *fakeBareMetal) GetBareMetal(ctx context.Context, id string) (vpc.BareMetalServer, error) {
	s, err := f.server(id)
	if err != nil {
		return vpc.BareMetalServer{}, err
	}
	return vpc.BareMetalServer{ID: s.id, Name: s.name, Status: s.status, PrimaryIP: s.ip, ResourceGroup: s.rg}, nil
}

func (f *fakeBareMetal) FindBareMetal(ctx context.Context, name string) (string, bool, error) {
	if err := f.w.log("FindBareMetal"); err != nil {
		return "", false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.taken[name] {
		return "bm-other", true, nil
	}
	for _, s := range f.servers {
		if s.name == name {
			return s.id, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeBareMetal) WaitBareMetalRunning(ctx context.Context, id string, timeout time.Duration) (vpc.BareMetalServer, error) {
	if err := f.w.log("WaitBareMetalRunning"); err != nil {
		return vpc.BareMetalServer{}, err
	}
	s, err := f.server(id)
	if err != nil {
		return vpc.BareMetalServer{}, err
	}
	f.mu.Lock()
	s.status = "running"
	f.mu.Unlock()
	return vpc.BareMetalServer{ID: s.id, Name: s.name, Status: s.status, PrimaryIP: s.ip}, nil
}

func (f *fakeBareMetal) StopBareMetal(ctx context.Context, id string, timeout time.Duration) error {
	if err := f.w.log("StopBareMetal"); err != nil {
		return err
	}
	s, err := f.server(id)
	if err != nil {
		return err
	}
	f.mu.Lock()
	s.status = "stopped"
	f.mu.Unlock()
	return nil
}

func (f *fakeBareMetal) RestartBareMetal(ctx context.Context, id string) error {
	return f.w.log("RestartBareMetal")
}

func (f *fakeBareMetal) ReinitializeBareMetal(ctx context.Context, id, imageID, keyID string) error {
	if err := f.w.log("ReinitializeBareMetal"); err != nil {
		return err
	}
	f.mu.Lock()
	f.reinit = append(f.reinit, id+"|"+imageID+"|"+keyID)
	f.mu.Unlock()
	return nil
}

// DeleteBareMetal removes the server, and its reserved IP when that IP deletes itself with its server, as VPC does.
func (f *fakeBareMetal) DeleteBareMetal(ctx context.Context, id string) error {
	if err := f.w.log("DeleteBareMetal"); err != nil {
		return err
	}
	f.mu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		f.deleteLeft = time.Until(dl)
	}
	s := f.servers[id]
	delete(f.servers, id)
	f.mu.Unlock()
	if s == nil || s.ripID == "" {
		return nil
	}
	f.w.vpc.mu.Lock()
	if r := f.w.vpc.rips[s.ripID]; r != nil {
		r.bound = ""
		if r.autoDelete {
			delete(f.w.vpc.rips, s.ripID)
		}
	}
	f.w.vpc.mu.Unlock()
	return nil
}

func (f *fakeBareMetal) WaitBareMetalGone(ctx context.Context, id string, timeout time.Duration) error {
	return f.w.log("WaitBareMetalGone")
}

func (f *fakeBareMetal) BareMetalConsole(ctx context.Context, id string, force bool) (*vpc.BareMetalConsoleSession, error) {
	return nil, errors.New("the fake opens its console through Deps.BareMetalConsole")
}

func (f *fakeBareMetal) BareMetalProfilePrice(ctx context.Context, profile string) vpc.Price {
	return f.price
}

func (f *fakeBareMetal) BareMetalLicencePrice(ctx context.Context, profile, line string) vpc.Price {
	return vpc.Price{}
}

// serverNames lists the bare metal servers the fake still holds.
func (f *fakeBareMetal) serverNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.servers {
		out = append(out, s.name)
	}
	sort.Strings(out)
	return out
}

// ---- fake console ----

type fakeConsole struct {
	w      *world
	out    string
	closed bool
	// after text arrives once Output has been called laterAfter times, as a boot that prints late would
	later      string
	laterAfter int
	reads      int
	// endsAtRestart makes Ended true once the server has been restarted, as the controller drops a session when the host
	// power-cycles
	endsAtRestart bool
}

// Ended says that the controller closed the session.
func (c *fakeConsole) Ended() bool { return c.endsAtRestart && c.w.count("RestartBareMetal") > 0 }

func (c *fakeConsole) Output() string {
	c.reads++
	if c.later != "" && c.reads > c.laterAfter {
		return c.out + c.later
	}
	return c.out
}

func (c *fakeConsole) Close() {
	c.closed = true
	c.w.log("ConsoleClose")
}

// ---- fake worker that reaches a bare metal server's drives ----

type fakeBMWorker struct {
	*fakeWorker
	// facts is what BareMetalCheck reads; checkErr its error
	facts    worker.BareMetalFacts
	checkErr error
	// drivesErr is what CheckDrives says until onCheckDrives runs
	drivesErr     error
	onCheckDrives func()
	// differ is what a compare reader reports as differing bytes
	differ   int64
	pkgs     []worker.DriverPackage
	starts   []worker.BMServer
	keys     [][]byte
	agents   [][]byte
	attached []map[string]worker.Device
	// attachedTo is the server each AttachDrives call was given
	attachedTo []worker.BMServer
	fixes      []worker.GuestFix
	checks     int
	// onFix runs after the guest fixes, as the guest then is; releaseRetried is what StartServer reports
	onFix          func()
	releaseRetried bool
	// startErrs are what the next StartServer calls return, in turn, before they succeed
	startErrs []error
	// running are the devices a reader still has open
	running map[string]bool
	// discards are the (disks, drive entries) each DiscardPast was given; discardErr is what it returns;
	// discardDuringCopy makes it wait until a reader that started has been polled again, which only happens when the
	// copy runs at the same time
	discards          []discardCall
	discardErr        error
	discardDuringCopy bool
	discardSawCopy    bool
}

type discardCall struct {
	srv   worker.BMServer
	disks []plan.Disk
	bm    []plan.BareMetalDisk
}

func (f *fakeBMWorker) DiscardPast(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) error {
	f.w.log("DiscardPast")
	f.mu.Lock()
	f.discards = append(f.discards, discardCall{srv, disks, bm})
	wait, err := f.discardDuringCopy, f.discardErr
	f.mu.Unlock()
	if wait {
		polls := f.w.count("ReaderStatus:bmd0")
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			f.mu.Lock()
			started := len(f.jobs) > 0
			f.mu.Unlock()
			if started && f.w.count("ReaderStatus:bmd0") > polls {
				f.mu.Lock()
				f.discardSawCopy = true
				f.mu.Unlock()
				break
			}
		}
	}
	return err
}

func newFakeBMWorker(w *world) *fakeBMWorker {
	return &fakeBMWorker{fakeWorker: &fakeWorker{w: w}, facts: goodFacts()}
}

func (f *fakeBMWorker) StartServer(ctx context.Context, srv worker.BMServer, key, agent []byte, disks []plan.BareMetalDisk) (worker.BMStart, error) {
	if err := f.w.log("StartServer"); err != nil {
		return worker.BMStart{}, err
	}
	f.mu.Lock()
	f.starts = append(f.starts, srv)
	f.keys = append(f.keys, key)
	f.agents = append(f.agents, agent)
	var err error
	if len(f.startErrs) > 0 {
		err, f.startErrs = f.startErrs[0], f.startErrs[1:]
	}
	f.mu.Unlock()
	if err != nil {
		return worker.BMStart{}, err
	}
	return worker.BMStart{Drives: []worker.BMDrive{{Path: "/dev/nvme0n1", SizeBytes: 480e9}, {Path: "/dev/nvme1n1", SizeBytes: 7680e9}},
		ReleaseRetried: f.releaseRetried}, nil
}

func (f *fakeBMWorker) AttachDrives(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) (map[string]worker.Device, error) {
	if err := f.w.log("AttachDrives"); err != nil {
		return nil, err
	}
	out := map[string]worker.Device{}
	for _, d := range disks {
		for _, m := range bm {
			if m.Maps(d) {
				out[d.Name] = worker.Device{Name: fmt.Sprintf("bmd%d", m.Drive), SizeBytes: srv.Drives[m.Drive].SizeBytes}
			}
		}
	}
	f.mu.Lock()
	f.attached = append(f.attached, out)
	f.attachedTo = append(f.attachedTo, srv)
	f.mu.Unlock()
	return out, nil
}

func (f *fakeBMWorker) CheckDrives(ctx context.Context, srv worker.BMServer) error {
	f.w.log("CheckDrives")
	f.mu.Lock()
	err, hook := f.drivesErr, f.onCheckDrives
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (f *fakeBMWorker) WriteHead(ctx context.Context, srv worker.BMServer) error {
	return f.w.log("WriteHead")
}

// DetachDrives refuses while a reader still has a drive open, as dmsetup remove does on a busy device.
func (f *fakeBMWorker) DetachDrives(ctx context.Context) error {
	if err := f.w.log("DetachDrives"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for dev := range f.running {
		return fmt.Errorf("device-mapper: remove ioctl on v2v-bm: %s is busy", dev)
	}
	return nil
}

// StopReaders ends the readers of the devices, as the worker kills a reader that still has its device open.
func (f *fakeBMWorker) StopReaders(ctx context.Context, devs []string) error {
	if err := f.w.log("StopReaders"); err != nil {
		return err
	}
	for _, d := range devs {
		if d == "" {
			return fmt.Errorf("unsafe device name %q", d)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range devs {
		delete(f.running, d)
	}
	return nil
}

func (f *fakeBMWorker) StopAgent(ctx context.Context, srv worker.BMServer) error {
	return f.w.log("StopAgent")
}

func (f *fakeBMWorker) BareMetalCheck(ctx context.Context, devs []string, root string, pkgs []string, src worker.PackageSources) (worker.BareMetalFacts, error) {
	if err := f.w.log("BareMetalCheck"); err != nil {
		return worker.BareMetalFacts{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.facts, f.checkErr
}

func (f *fakeBMWorker) FetchDriverPackages(ctx context.Context, devs []string, root string, facts worker.BareMetalFacts, pkgs []string, mode string, src worker.PackageSources) ([]worker.DriverPackage, error) {
	if err := f.w.log("FetchDriverPackages"); err != nil {
		return nil, err
	}
	return f.pkgs, nil
}

// StartReader logs a compare reader as StartCompare, since it writes nothing.
func (f *fakeBMWorker) StartReader(ctx context.Context, j reader.Job) error {
	call := "StartReader"
	if j.Compare {
		call = "StartCompare"
	}
	if err := f.w.log(call); err != nil {
		return err
	}
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	if f.running == nil {
		f.running = map[string]bool{}
	}
	f.running[strings.TrimPrefix(j.Device, "/dev/")] = true
	f.mu.Unlock()
	return nil
}

// ReaderStatus answers for the newest reader on the device, as the worker's status file does.
func (f *fakeBMWorker) ReaderStatus(ctx context.Context, device string) (reader.Status, error) {
	f.w.log("ReaderStatus:" + device)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.polls == nil {
		f.polls = map[string]int{}
	}
	f.polls[device]++
	var j reader.Job
	started := 0
	for _, k := range f.jobs {
		if k.Device == "/dev/"+device {
			j = k
			started++
		}
	}
	now := time.Now()
	st := reader.Status{Total: j.Size, Started: now.Add(-time.Second), Updated: now, FirstDiffer: -1}
	if msg := f.readerErr[device]; msg != "" {
		delete(f.running, device)
		st.Err = msg
		return st, nil
	}
	// each reader runs at its first poll and is done at the next, so a cancel is seen while it runs
	if f.polls[device] < 2*started {
		return st, nil
	}
	delete(f.running, device)
	st.Done, st.BytesRead = true, j.Size
	if j.Compare && f.differ > 0 {
		st.Differ, st.FirstDiffer = f.differ, 4096
	}
	return st, nil
}

func (f *fakeBMWorker) FixGuest(ctx context.Context, dev string, fix worker.GuestFix) ([]help.Message, error) {
	f.mu.Lock()
	f.fixes = append(f.fixes, fix)
	f.mu.Unlock()
	msgs, err := f.fakeWorker.FixGuest(ctx, dev, fix)
	if f.onFix != nil {
		f.onFix()
	}
	return msgs, err
}

// copyJobs are the readers that wrote, in the order they started.
func (f *fakeBMWorker) copyJobs() []reader.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []reader.Job
	for _, j := range f.jobs {
		if !j.Compare {
			out = append(out, j)
		}
	}
	return out
}

// ---- the bare metal world ----

const bmStockImage = "ibm-ubuntu-24-04-3-minimal-amd64-2"

// bmTestPlan is testPlan moved onto a bare metal server: the boot disk on the boot drive and the data disk, on NFS, on
// a secondary drive.
func bmTestPlan() plan.Plan {
	p := testPlan()
	p.Guest = plan.Guest{Family: "linux", OS: "Ubuntu Linux (64-bit)", OSSystem: "ubuntu", OSVersion: "24.04", Firmware: "efi"}
	p.Target.Kind = plan.TargetBareMetal
	p.Target.Profile = "mx3d-metal-24x192"
	p.Target.StockImage = bmStockImage
	p.Target.IP = "10.0.0.50"
	p.Target.BareMetal = &plan.BareMetalTarget{Disks: []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0, DriveGB: 480}, {DiskKey: 2001, Drive: 1, DriveGB: 7680}}}
	p.Disks[1].DatastoreType = plan.DatastoreNFS
	return p
}

type bmWorld struct {
	*world
	bm       *fakeBareMetal
	bw       *fakeBMWorker
	consoles []*fakeConsole
	// what the next console shows: out at once, later after consoleLaterAfter reads
	consoleOut, consoleLater string
	consoleLaterAfter        int
	// consoleOpenErr makes opening the console fail
	consoleOpenErr error
	// ramKeyPolls is how many host key reads after the restart still get the stock image's key before the guest's; a
	// huge number is a server that never boots the guest. hostKeyErr makes every host key read fail.
	ramKeyPolls int
	// firstConsoleEnds makes the first console session end at the restart and gives the next the guest's boot; reopenErr
	// makes opening a console after the restart fail
	firstConsoleEnds bool
	reopenErr        error
	hostKeyErr       error
	// restartsBefore is how many restarts happened before the move under test, in a world that runs more than one: the
	// guest's host key shows only after a restart past it
	restartsBefore int
}

func newBMWorld(t *testing.T) (*bmWorld, *Engine) {
	t.Helper()
	w, e := newWorld(t)
	bw := &bmWorld{world: w, bm: newFakeBareMetal(w), bw: newFakeBMWorker(w), consoleOut: "system> console 1\nignored line\n[    4.1] ionic 0000:41:00.0 eth0: Pensando\napp01 login: "}
	e.d.BareMetal = bw.bm
	e.d.Agent = []byte("agent-binary")
	e.d.NewRSAKey = func() (worker.KeyPair, error) {
		return worker.KeyPair{AuthorizedKey: "ssh-rsa AAAA test", Private: []byte("rsa-private")}, nil
	}
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return bw.bw }
	e.d.HostKey = func(ctx context.Context, addr string) (string, error) {
		if err := w.log("HostKey:" + addr); err != nil {
			return "", err
		}
		if bw.hostKeyErr != nil {
			return "", bw.hostKeyErr
		}
		if w.count("RestartBareMetal") <= bw.restartsBefore {
			return "SHA256:stock-image", nil
		}
		if bw.ramKeyPolls > 0 {
			bw.ramKeyPolls--
			return "SHA256:stock-image", nil
		}
		return "SHA256:the-guest", nil
	}
	e.d.BareMetalConsole = func(ctx context.Context, id string) (BMConsole, error) {
		if err := w.log("ConsoleOpen"); err != nil {
			return nil, err
		}
		if bw.consoleOpenErr != nil {
			return nil, bw.consoleOpenErr
		}
		c := &fakeConsole{w: w, out: bw.consoleOut, later: bw.consoleLater, laterAfter: bw.consoleLaterAfter}
		if bw.firstConsoleEnds {
			if len(bw.consoles) == 0 {
				c.out, c.endsAtRestart = "system> console 1\n", true
			} else if bw.reopenErr != nil {
				return nil, bw.reopenErr
			}
		}
		bw.consoles = append(bw.consoles, c)
		return c, nil
	}
	return bw, e
}

// areas is a disk's in-use areas, for a source whose disk has data only there.
func areas(a ...vsphere.Area) vsphere.Changes { return vsphere.Changes{Areas: a} }

// bmServerName is the name the first move of a world gives its server: the move's prefix and the plan's target name.
const bmServerName = "v2v-t-r1-app01-moved"
