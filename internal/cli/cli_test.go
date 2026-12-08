package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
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

// ---- fakes: an embedded nil interface answers only what the test sets up ----

type fakeSource struct {
	source.Source
	info     source.VMInfo
	describe error
	logouts  int
}

func (f *fakeSource) Logout(context.Context) error { f.logouts++; return nil }

func (f *fakeSource) FindVM(_ context.Context, n string) (string, error) {
	if n == "app01" || n == "vm-9" {
		return "vm-9", nil
	}
	return "", errors.New("not found")
}
func (f *fakeSource) Describe(context.Context, string) (source.VMInfo, error) {
	return f.info, f.describe
}

func efiVM() source.VMInfo {
	return source.VMInfo{VM: vsphere.VM{Moref: "vm-9", Name: "App 01", PowerState: "poweredOff", Firmware: "efi", GuestID: "ubuntu64Guest",
		GuestOS: "Ubuntu Linux (64-bit)", NumCPU: 3, MemoryMB: 8192,
		Disks: []vsphere.Disk{
			{Key: 2000, Label: "Hard disk 1", CapacityBytes: 300 * gib, Datastore: "ds1", DatastoreType: "VMFS"},
			{Key: 2001, Label: "Hard disk 2", CapacityBytes: 20*gib + 1, Datastore: "ds2", DatastoreType: "NFS"},
		}}, ToolsGuestName: "Ubuntu 24.04.3 LTS"}
}

type fakeVPC struct {
	vpc.Client
	mu       sync.Mutex
	deleted  []string
	subnet   vpc.SubnetDetail
	cidr     string
	reserved []vpc.ReservedIP
	// what ImageMinimumGB says about every image, in GB
	imageMin int
}

func (f *fakeVPC) ImageMinimumGB(context.Context, string) (int, error) { return f.imageMin, nil }

func (f *fakeVPC) Profiles(context.Context) ([]vpc.Profile, error) {
	return []vpc.Profile{{Name: "bx2-4x16", Family: "balanced"}, {Name: "bx3d-4x20", Family: "balanced"}, {Name: "bx3d-2x10", Family: "balanced"}}, nil
}
func (f *fakeVPC) Images(context.Context) ([]vpc.Image, error) {
	return []vpc.Image{
		{Name: "ibm-ubuntu-22-04-5-minimal-amd64-1", OS: "Ubuntu Linux ubuntu-22-04-amd64"},
		{Name: "ibm-ubuntu-24-04-3-minimal-amd64-2", OS: "Ubuntu Linux ubuntu-24-04-amd64"},
		{Name: "ibm-windows-server-2022-full-standard-amd64-9", OS: "Windows Server windows-server-2022-amd64"},
	}, nil
}
func (f *fakeVPC) SubnetByID(context.Context, string) (vpc.SubnetDetail, error) { return f.subnet, nil }
func (f *fakeVPC) RegionSubnets(context.Context) ([]vpc.Subnet, error) {
	return []vpc.Subnet{{ID: f.subnet.ID, Name: f.subnet.Name, VPC: f.subnet.VPC}}, nil
}
func (f *fakeVPC) SubnetAddresses(context.Context, string, string) (vpc.SubnetAddresses, error) {
	return vpc.SubnetAddresses{Name: f.subnet.Name, CIDR: f.subnet.CIDR, Reserved: f.reserved}, nil
}
func (f *fakeVPC) WaitVolumeFree(context.Context, string, time.Duration) error { return nil }
func (f *fakeVPC) DeleteVolume(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeMover struct {
	moved    []plan.Plan
	resumed  []string
	opts     engine.Options
	tidied   []string
	rec      store.Record
	err      error
	duringFn func(id string)
}

func (m *fakeMover) Move(_ context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	m.moved, m.opts = append(m.moved, p), o
	if m.duringFn != nil {
		m.duringFn(o.ID)
	}
	rec := m.rec
	rec.ID = o.ID
	return rec, m.err
}
func (m *fakeMover) MoveWarm(ctx context.Context, p plan.Plan, o engine.Options) (store.Record, error) {
	return m.Move(ctx, p, o)
}
func (m *fakeMover) Resume(_ context.Context, id string, o engine.Options) (store.Record, error) {
	m.resumed, m.opts = append(m.resumed, id), o
	rec := m.rec
	rec.ID = id
	return rec, m.err
}
func (m *fakeMover) Tidy(_ context.Context, id string) error {
	m.tidied = append(m.tidied, id)
	return nil
}
func (m *fakeMover) Release(context.Context, string) error { return errors.New("not used") }
func (m *fakeMover) ClosePublish(context.Context, string, string) error {
	return errors.New("not used")
}

type harness struct {
	t        *testing.T
	dir      string
	src      *fakeSource
	vpc      *fakeVPC
	mover    *fakeMover
	reader   []byte
	signals  []int
	alive    bool
	newMover func(src source.Source, v vpc.Client, st *store.FileStore, reader []byte) Mover
	srcErr   error
	// env is added to testEnv; srcCalls counts the vCenter logins the command line made
	env      map[string]string
	srcCalls int
	// srcCfgs are the settings of each vCenter login, in order
	srcCfgs []nfc.VCenterConfig
	// exchange and held replace the IAM exchange and the lock check when set
	exchange func(apiKey, iamURL string) (string, error)
	held     func(path string) bool
	// newBackup replaces the VBR login when set
	newBackup func(cfg vbr.Config) (engine.Backup, error)
	// newLock replaces the pid lock when set
	newLock func(path string, pid int) (func(), error)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t: t, dir: t.TempDir(), src: &fakeSource{info: efiVM()},
		vpc:    &fakeVPC{subnet: vpc.SubnetDetail{ID: "sn-1", Name: "v2v-sn", Zone: "eu-de-3", CIDR: "10.1.0.0/24", VPC: "v2v-vpc", ResourceGroup: "vsphere-2-vpc-rg"}},
		mover:  &fakeMover{rec: store.Record{Outcome: store.Outcome{Status: store.StatusSucceeded, TargetIP: "10.1.0.20"}}},
		reader: append([]byte("\x7fELF"), make([]byte, 64)...)}
}

func (h *harness) deps() Deps {
	return Deps{
		Getenv: func(k string) string {
			if v, ok := h.env[k]; ok {
				return v
			}
			return testEnv[k]
		},
		Exchange: func(apiKey, iamURL string) (string, error) {
			if h.exchange != nil {
				return h.exchange(apiKey, iamURL)
			}
			return "exchanged-token", nil
		},
		NewSource: func(_ context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
			h.srcCalls++
			h.srcCfgs = append(h.srcCfgs, cfg)
			if h.srcErr != nil {
				return nil, h.srcErr
			}
			return h.src, nil
		},
		NewVPC: func(string, string) (VPC, error) { return h.vpc, nil },
		NewMover: func(src source.Source, v vpc.Client, st *store.FileStore, reader []byte) Mover {
			if h.newMover != nil {
				return h.newMover(src, v, st, reader)
			}
			return h.mover
		},
		NewBackup: func(cfg vbr.Config) (engine.Backup, error) {
			if h.newBackup == nil {
				return nil, errors.New("no VBR in this test")
			}
			return h.newBackup(cfg)
		},
		Reader: func() []byte { return h.reader },
		Signal: func(pid int) error { h.signals = append(h.signals, pid); return nil },
		LockPid: func(path string, pid int) (func(), error) {
			if h.newLock != nil {
				return h.newLock(path, pid)
			}
			return lockPidFile(path, pid)
		},
		Held: func(path string) bool {
			if h.held != nil {
				return h.held(path)
			}
			return h.alive
		},
		Pid:   func() int { return 4242 },
		NewID: func() string { return "m1" },
	}
}

// run executes the command line in this process (--local), with --data-dir set, and returns the exit code and all output.
func (h *harness) run(args ...string) (int, string) {
	h.t.Helper()
	return h.runRaw(append([]string{"--local"}, args...)...)
}

// runRaw executes the command line exactly as given, with --data-dir set.
func (h *harness) runRaw(args ...string) (int, string) {
	h.t.Helper()
	var out bytes.Buffer
	code := Execute(context.Background(), append([]string{"--data-dir", h.dir}, args...), &out, &out, h.deps())
	return code, out.String()
}

func (h *harness) planFile() string {
	h.t.Helper()
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "-o", p)
	if code != 0 {
		h.t.Fatalf("plan: %d %s", code, out)
	}
	return p
}

// ---- tests ----

func TestPlanCommandWritesPlan(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--ip", "10.1.0.20", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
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

func TestPlanCommandWarmWritesDefaults(t *testing.T) {
	h := newHarness(t)
	h.src.info.ToolsRunning = true
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--warm", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != plan.ModeWarm || got.Warm == nil || *got.Warm != (plan.WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 8, StopWaitMinutes: 10}) {
		t.Fatalf("mode %q warm %+v", got.Mode, got.Warm)
	}
	if !got.Guest.ToolsRunning {
		t.Fatalf("Tools status not recorded: %+v", got.Guest)
	}
}

func TestPlanCommandWarmPrintsTheLinuxToolsWarning(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--warm", "-o", p)
	if code != 0 || !strings.Contains(out, "warning:") || !strings.Contains(out, "plan-warm-linux-without-tools") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestPlanCommandRefusesAnAddressOutsideTheSubnetAndWritesNoFile(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--ip", "192.168.9.9", "-o", p)
	if code != 2 || !strings.Contains(out, "192.168.9.9") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("a refused plan must not be written")
	}
}

func TestPlanCommandNeedsTheCredentialsFromTheEnvironment(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	d.Getenv = func(k string) string {
		if k == "GOVC_PASSWORD" {
			return ""
		}
		return testEnv[k]
	}
	var out bytes.Buffer
	code := Execute(context.Background(), []string{"--local", "--data-dir", h.dir, "plan", "--vm", "app01", "--subnet", "sn-1"}, &out, &out, d)
	if code != 1 || !strings.Contains(out.String(), "GOVC_PASSWORD") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

func TestMoveStartRefusesWarm(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	code, out := h.run("move", "start", pf)
	if code != 2 || !strings.Contains(out, "--cold") {
		t.Fatalf("without --cold: exit %d: %s", code, out)
	}
	b, _ := os.ReadFile(pf)
	warm := filepath.Join(h.dir, "warm.yaml")
	_ = os.WriteFile(warm, []byte(strings.Replace(string(b), "mode: cold", "mode: warm", 1)), 0o600)
	code, out = h.run("move", "start", "--cold", warm)
	if code != 2 {
		t.Fatalf("a warm plan: exit %d: %s", code, out)
	}
	if len(h.mover.moved) != 0 {
		t.Fatal("nothing may run")
	}
}

func TestMoveStartRefusesAPlaceholderReader(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	for name, rd := range map[string][]byte{"missing": nil, "not an ELF": []byte("hello")} {
		h.reader = rd
		code, out := h.run("move", "start", "--cold", pf)
		if code != 1 || !strings.Contains(out, "make build") {
			t.Fatalf("%s: exit %d: %s", name, code, out)
		}
	}
	if len(h.mover.moved) != 0 {
		t.Fatal("nothing may run")
	}
}

func TestMoveStartRunsInTheForegroundWithAPidFile(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	pidPath := filepath.Join(h.dir, "moves", "m1", "pid")
	sawPid := ""
	h.mover.duringFn = func(string) { b, _ := os.ReadFile(pidPath); sawPid = strings.TrimSpace(string(b)) }
	code, out := h.run("move", "start", "--cold", pf)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if sawPid != "4242" {
		t.Fatalf("the pid file held %q while the move ran", sawPid)
	}
	if _, err := os.Stat(pidPath); err == nil {
		t.Fatal("the pid file must be removed when the move ends")
	}
	if len(h.mover.moved) != 1 || h.mover.opts.ID != "m1" || string(h.reader) == "" {
		t.Fatalf("moved %d, opts %+v", len(h.mover.moved), h.mover.opts)
	}
	if !strings.Contains(out, "m1") || !strings.Contains(out, "10.1.0.20") || !strings.Contains(out, "succeeded") {
		t.Fatalf("the result must say the id, status and address: %s", out)
	}
}

func TestMoveStartExitsOneWhenTheMoveDidNotSucceed(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	h.mover.rec = store.Record{Outcome: store.Outcome{Status: store.StatusFellBack, FailedStep: "7-convert", Error: "conversion failed", ErrorCode: "step-convert-failed"}}
	h.mover.err = errors.New("conversion failed")
	code, out := h.run("move", "start", "--cold", pf)
	if code != 1 || !strings.Contains(out, "fell-back") || !strings.Contains(out, "7-convert") || !strings.Contains(out, "move release m1") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func saveRecord(t *testing.T, dir string, rec store.Record) {
	t.Helper()
	if err := store.NewFileStore(dir).SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
}

func TestStatusPrintsSteps(t *testing.T) {
	h := newHarness(t)
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	saveRecord(t, h.dir, store.Record{ID: "m7", Started: t0, Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Steps:   []store.Step{{Name: "1-plan-check", Start: t0, End: t0.Add(2 * time.Second)}, {Name: "6-copy", Start: t0.Add(time.Minute), End: t0.Add(31 * time.Minute), Err: "reader died"}},
		Ledger:  store.Ledger{Entries: []store.Entry{{Type: "volume", Name: "v2v-m7-boot", ID: "vol-1", State: store.EntryKept}}},
		Outcome: store.Outcome{Status: store.StatusFellBack, FailedStep: "6-copy", Error: "reader died", ErrorCode: "reader-failed"}})
	code, out := h.run("move", "status", "m7")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"m7", "fell-back", "1-plan-check", "6-copy", "30m0s", "reader died", "v2v-m7-boot", "kept"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if code, out := h.run("move", "status", "nope"); code != 1 || !strings.Contains(out, "nope") {
		t.Fatalf("unknown move: %d %s", code, out)
	}
}

func TestCancelSignalsTheRunningProcess(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "m2", Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "m2", "pid"), []byte("777\n"), 0o600)
	h.alive = true
	code, out := h.run("move", "cancel", "m2")
	if code != 0 || len(h.signals) != 1 || h.signals[0] != 777 {
		t.Fatalf("exit %d signals %v: %s", code, h.signals, out)
	}
}

func TestCancelOfAMoveWhoseProcessIsGoneIsEndedFromItsRecord(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "m3", Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "m3", "pid"), []byte("777\n"), 0o600)
	h.alive = false
	h.mover.rec = store.Record{Outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}}
	code, out := h.run("move", "cancel", "m3")
	// a plain tidy-up would leave a server the move kept running (#127), so the engine ends the move through Resume
	if code != 0 || len(h.signals) != 0 || len(h.mover.resumed) != 1 || h.mover.resumed[0] != "m3" || len(h.mover.tidied) != 0 {
		t.Fatalf("exit %d signals %v resumed %v tidied %v: %s", code, h.signals, h.mover.resumed, h.mover.tidied, out)
	}
}

func TestCancelRefusesAMoveThatHasFinished(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "m4", Outcome: store.Outcome{Status: store.StatusSucceeded}})
	code, out := h.run("move", "cancel", "m4")
	if code != 1 || !strings.Contains(out, "succeeded") || len(h.signals) != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestReleaseDeletesKeptVolumes(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "m5", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusFellBack},
		Ledger: store.Ledger{Entries: []store.Entry{
			{Type: "volume", Name: "v2v-m5-boot", ID: "vol-b", State: store.EntryKept},
			{Type: "volume", Name: "v2v-m5-data0", ID: "vol-d", State: store.EntryKept},
		}}})
	h.newMover = func(_ source.Source, v vpc.Client, st *store.FileStore, rd []byte) Mover {
		return engine.New(engine.Deps{VPC: v, Store: st})
	}
	code, out := h.run("move", "release", "m5")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if strings.Join(h.vpc.deleted, ",") != "vol-b,vol-d" {
		t.Fatalf("deleted %v", h.vpc.deleted)
	}
	rec, _ := store.NewFileStore(h.dir).LoadRecord("m5")
	for _, e := range rec.Ledger.Entries {
		if e.State != store.EntryDeleted {
			t.Errorf("ledger entry not deleted: %+v", e)
		}
	}
}

func TestNoSecretInOutput(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	saveRecord(t, h.dir, store.Record{ID: "m6", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusFellBack}})
	// a source whose login error carries the password, and a mover whose error carries the key, must still print neither
	leaky := errors.New("login to " + testEnv["GOVC_URL"] + " as admin with " + secretPW + " failed; key " + secretKey)
	h.mover.err, h.mover.rec = leaky, store.Record{Outcome: store.Outcome{Status: store.StatusFailed, Error: leaky.Error()}}
	h.newMover = nil
	runs := [][]string{
		{"plan", "--vm", "app01", "--subnet", "sn-1"},
		{"move", "start", "--cold", pf},
		{"move", "status", "m6"},
		{"move", "cancel", "m6"},
		{"move", "release", "m6"},
		{"move", "start", "--warm", pf},
		{"move", "switchover", "m6"},
		{"move", "resume", "m6"},
		{"--help"}, {"move", "--help"}, {"move", "start", "--help"}, {"move", "resume", "--help"}, {"move", "switchover", "--help"},
	}
	for _, srcErr := range []error{nil, leaky} {
		h.srcErr = srcErr
		for _, args := range runs {
			_, out := h.run(args...)
			for _, secret := range []string{secretPW, secretKey} {
				if strings.Contains(out, secret) {
					t.Errorf("v2v %s (source error %v) printed a secret:\n%s", strings.Join(args, " "), srcErr != nil, out)
				}
			}
		}
	}
}

func TestPlanCommandAddsTags(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--tag", "project:vsphere-2-vpc", "--tag", "lab", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Target.Tags, ",") != "project:vsphere-2-vpc,lab" {
		t.Fatalf("tags = %v", got.Target.Tags)
	}
	code, out = h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--tag", "bad/tag", "-o", filepath.Join(h.dir, "x.yaml"))
	if code != 2 || !strings.Contains(out, "bad/tag") {
		t.Fatalf("a bad tag: exit %d: %s", code, out)
	}
}

func TestPlanCommandWritesSecurityGroupsToTheTargetAndTheWorker(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--security-group", "v2v-sg", "--security-group", "ssh-in", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := "v2v-sg,ssh-in"
	if strings.Join(got.Target.SecurityGroups, ",") != want || strings.Join(got.Worker.SecurityGroups, ",") != want {
		t.Fatalf("target %v worker %v", got.Target.SecurityGroups, got.Worker.SecurityGroups)
	}
}

func TestPlanCommandRaisesTheBootVolumeToTheStockImageMinimum(t *testing.T) {
	for _, c := range []struct {
		min     int
		wantGB  int
		profile string
	}{{100, 100, "general-purpose"}, {260, 260, "sdp"}, {50, 90, "general-purpose"}} {
		h := newHarness(t)
		h.src.info.Disks = h.src.info.Disks[:1]
		h.src.info.Disks[0].CapacityBytes = 90 * gib
		h.vpc.imageMin = c.min
		p := filepath.Join(h.dir, "plan.yaml")
		if code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "-o", p); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		got, err := plan.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if d := got.Disks[0]; d.CapacityGB != c.wantGB || d.VolumeProfile != c.profile || d.SizeBytes != 90*gib {
			t.Errorf("minimum %d: boot disk %+v", c.min, d)
		}
	}
}

func TestPlanCommandRaisesEveryVolumeToItsProfileMinimum(t *testing.T) {
	h := newHarness(t)
	h.src.info.Disks = h.src.info.Disks[:2]
	h.src.info.Disks[0].CapacityBytes = 5 * gib
	h.src.info.Disks[1].CapacityBytes = 5 * gib
	p := filepath.Join(h.dir, "plan.yaml")
	if code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "-o", p); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got.Disks {
		if d.CapacityGB != 10 || d.VolumeProfile != "general-purpose" || d.SizeBytes != 5*gib {
			t.Errorf("disk %+v", d)
		}
	}
}

func (h *harness) warmPlanFile() string {
	h.t.Helper()
	b, _ := os.ReadFile(h.planFile())
	warm := filepath.Join(h.dir, "warm.yaml")
	if err := os.WriteFile(warm, []byte(strings.Replace(string(b), "mode: cold", "mode: warm", 1)), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return warm
}

func TestStartNeedsColdOrWarm(t *testing.T) {
	h := newHarness(t)
	cold, warm := h.planFile(), h.warmPlanFile()
	for name, args := range map[string][]string{
		"neither":           {"move", "start", cold},
		"both":              {"move", "start", "--cold", "--warm", cold},
		"warm on cold plan": {"move", "start", "--warm", cold},
		"cold on warm plan": {"move", "start", "--cold", warm},
	} {
		code, out := h.run(args...)
		if code != 2 {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	if len(h.mover.moved) != 0 {
		t.Fatal("nothing may run")
	}
	if code, out := h.run("move", "start", "--warm", warm); code != 0 || len(h.mover.moved) != 1 || h.mover.moved[0].Mode != plan.ModeWarm {
		t.Fatalf("a warm move: exit %d moved %d: %s", code, len(h.mover.moved), out)
	}
	if code, out := h.run("move", "start", "--help"); code != 0 || !strings.Contains(out, "systemd-run --unit v2v-") || !strings.Contains(out, "nohup") {
		t.Fatalf("the help must suggest systemd-run and nohup: %s", out)
	}
}

func TestSwitchoverWritesRequest(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "w1", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}})
	code, out := h.run("move", "switchover", "w1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if ok, _ := store.NewFileStore(h.dir).Request("w1", "switchover"); !ok {
		t.Fatal("no switchover request was written")
	}
}

func TestSwitchoverRefusesColdMove(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c1", Outcome: store.Outcome{Status: store.StatusRunning}})
	saveRecord(t, h.dir, store.Record{ID: "w2", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusSucceeded}})
	code, out := h.run("move", "switchover", "c1")
	if code != 1 || !strings.Contains(out, "switchover-not-warm") {
		t.Fatalf("cold move: exit %d: %s", code, out)
	}
	code, out = h.run("move", "switchover", "w2")
	if code != 1 || !strings.Contains(out, "move-not-running") {
		t.Fatalf("finished move: exit %d: %s", code, out)
	}
	for _, id := range []string{"c1", "w2"} {
		if ok, _ := store.NewFileStore(h.dir).Request(id, "switchover"); ok {
			t.Fatalf("a request was written for %s", id)
		}
	}
}

func TestResumeRefusedWhileLockHeld(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "r1", Warm: &store.Warm{}, Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "r1", "pid"), []byte("777\n"), 0o600)
	h.alive = true
	code, out := h.run("move", "resume", "r1")
	if code != 1 || !strings.Contains(out, "move-already-running") || len(h.mover.resumed) != 0 {
		t.Fatalf("exit %d resumed %v: %s", code, h.mover.resumed, out)
	}
	h.alive = false
	pidPath := filepath.Join(h.dir, "moves", "r1", "pid")
	_ = os.Remove(pidPath)
	code, out = h.run("move", "resume", "r1")
	if code != 0 || len(h.mover.resumed) != 1 || h.mover.resumed[0] != "r1" {
		t.Fatalf("free lock: exit %d resumed %v: %s", code, h.mover.resumed, out)
	}
	if _, err := os.Stat(pidPath); err == nil {
		t.Fatal("the pid file must be removed when the move ends")
	}
}

func TestStatusShowsPredictedStop(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-time.Hour)
	saveRecord(t, h.dir, store.Record{ID: "p1", Started: t0, Step: "6-repeat", Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Passes: []store.Pass{
			{Disk: "d0", Bytes: 500, Start: t0, End: t0.Add(10 * time.Minute)},
			{Disk: "d1", Bytes: 700, Start: t0, End: t0.Add(10 * time.Minute)},
			{Disk: "d0", Bytes: 1 << 20, Start: t0.Add(20 * time.Minute), End: t0.Add(24 * time.Minute)},
			{Disk: "d1", Bytes: 2 << 20, Start: t0.Add(20 * time.Minute), End: t0.Add(24 * time.Minute)},
		},
		Warm:    &store.Warm{Passes: 2, NextPassAt: t0.Add(30 * time.Minute), LastRate: 2 << 20},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	code, out := h.run("move", "status", "p1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"2 passes", "3.0 MiB", "2.0 MiB/s", "predicted stop", "8m30s", "estimate"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "measured stop") {
		t.Errorf("no measured stop before the stop:\n%s", out)
	}
	rec, _ := store.NewFileStore(h.dir).LoadRecord("p1")
	rec.Step = "8-stop"
	saveRecord(t, h.dir, rec)
	if _, out := h.run("move", "status", "p1"); strings.Contains(out, "predicted stop") {
		t.Errorf("no prediction once the stop began:\n%s", out)
	}
}

func TestStatusShowsMeasuredStop(t *testing.T) {
	h := newHarness(t)
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	saveRecord(t, h.dir, store.Record{ID: "p2", Started: t0, Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Warm:    &store.Warm{Passes: 3, Stop: &store.Stop{Method: "guest-shutdown", Started: t0.Add(time.Hour), Answered: t0.Add(time.Hour + 7*time.Minute + 20*time.Second)}},
		Outcome: store.Outcome{Status: store.StatusSucceeded}})
	_, out := h.run("move", "status", "p2")
	if !strings.Contains(out, "measured stop") || !strings.Contains(out, "7m20s") || strings.Contains(out, "predicted stop") {
		t.Fatalf("status:\n%s", out)
	}
}

func TestCancelAlsoWritesTheRequest(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "k1", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "k1", "pid"), []byte("777\n"), 0o600)
	h.alive = true
	if code, out := h.run("move", "cancel", "k1"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if ok, _ := store.NewFileStore(h.dir).Request("k1", "cancel"); !ok {
		t.Fatal("no cancel request was written")
	}
}

func TestPredictedStopIgnoresTheWaitForTheNextPass(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-time.Hour)
	saveRecord(t, h.dir, store.Record{ID: "p3", Started: t0, Step: "6-repeat", Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Passes: []store.Pass{{Disk: "d0", Bytes: 9 << 20, Start: t0.Add(-time.Hour), End: t0.Add(-30 * time.Minute)},
			{Disk: "d0", Bytes: 1 << 20, Start: t0, End: t0.Add(4 * time.Minute)}},
		Warm:    &store.Warm{Passes: 2, NextPassAt: time.Now().Add(50 * time.Minute), LastRate: 1 << 20},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	_, out := h.run("move", "status", "p3")
	if !strings.Contains(out, "predicted stop: 8m30s") {
		t.Fatalf("a switchover stops the VM now, so the wait for the next pass is not part of the stop:\n%s", out)
	}
}

func TestSwitchoverSaysWhenNoProcessRunsTheMove(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "w3", Warm: &store.Warm{}, Outcome: store.Outcome{Status: store.StatusRunning}})
	h.alive = false
	_, out := h.run("move", "switchover", "w3")
	if !strings.Contains(out, "not running") || !strings.Contains(out, "v2v move resume w3") {
		t.Fatalf("output:\n%s", out)
	}
	h.alive = true
	_, out = h.run("move", "switchover", "w3")
	if strings.Contains(out, "v2v move resume") {
		t.Fatalf("a live process holds the move:\n%s", out)
	}
}

func TestColdStatusPrintsNoWarmLines(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c9", Plan: plan.Plan{VM: plan.Source{Name: "app01"}}, Outcome: store.Outcome{Status: store.StatusRunning}})
	_, out := h.run("move", "status", "c9")
	for _, bad := range []string{"warm move", "predicted stop", "measured stop", "next pass"} {
		if strings.Contains(out, bad) {
			t.Errorf("a cold move's status shows %q:\n%s", bad, out)
		}
	}
}

func TestCancelOfAWarmMoveWhoseProcessIsGoneResumesItFromTheRecord(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-10 * time.Minute)
	saveRecord(t, h.dir, store.Record{ID: "w5", Step: "9-final-pass", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}},
		Warm:    &store.Warm{Passes: 3, Stop: &store.Stop{Method: "shutdown", Started: t0}},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "w5", "pid"), []byte("777\n"), 0o600)
	h.alive = false
	h.mover.rec = store.Record{Outcome: store.Outcome{Status: store.StatusFellBack, FailedStep: "9-final-pass", Error: "the move was cancelled", ErrorCode: "move-cancelled"}}
	h.mover.err = context.Canceled
	code, out := h.run("move", "cancel", "w5")
	if code != 0 || len(h.mover.tidied) != 0 || len(h.mover.resumed) != 1 || h.mover.resumed[0] != "w5" {
		t.Fatalf("exit %d tidied %v resumed %v: %s", code, h.mover.tidied, h.mover.resumed, out)
	}
	if ok, _ := store.NewFileStore(h.dir).Request("w5", "cancel"); !ok {
		t.Fatal("the cancel request must be written before the move is resumed")
	}
	if !strings.Contains(out, "fell-back") || !strings.Contains(out, "v2v move release w5") {
		t.Fatalf("the outcome of the resumed move must be shown:\n%s", out)
	}
	if rec, _ := store.NewFileStore(h.dir).LoadRecord("w5"); rec.Outcome.Status != store.StatusRunning {
		t.Fatalf("the command must not write the outcome over the one the engine saved: %+v", rec.Outcome)
	}
}

func TestCancelOfAWarmMoveRefusedWhenTheSourceCannotBeReached(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "w6", Step: "6-repeat", Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}},
		Warm: &store.Warm{Passes: 2}, Outcome: store.Outcome{Status: store.StatusRunning}})
	h.alive = false
	h.srcErr = errors.New("vCenter does not answer")
	code, out := h.run("move", "cancel", "w6")
	if code != 1 || len(h.mover.tidied) != 0 || len(h.mover.resumed) != 0 {
		t.Fatalf("exit %d tidied %v resumed %v: %s", code, h.mover.tidied, h.mover.resumed, out)
	}
}

func TestStatusShowsTheSwitchoverAndTheStopSoFar(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-2 * time.Hour)
	saveRecord(t, h.dir, store.Record{ID: "s1", Started: t0, Step: "7-catch-up", Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Passes:  []store.Pass{{Disk: "d0", Bytes: 1 << 20, Start: t0, End: t0.Add(4 * time.Minute)}, {Disk: "d0", Bytes: 1 << 20, Start: t0.Add(time.Hour), End: t0.Add(time.Hour + time.Minute)}},
		Warm:    &store.Warm{Passes: 2, Switchover: "catching-up", CatchUpPasses: 3, Checked: true, LastRate: 1 << 20},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	_, out := h.run("move", "status", "s1")
	for _, want := range []string{"switchover: catching-up", "catch-up passes: 3", "check against the source: passed"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	rec, _ := store.NewFileStore(h.dir).LoadRecord("s1")
	rec.Step, rec.Warm.Stop = "10-convert", &store.Stop{Method: "shutdown", Started: time.Now().Add(-3 * time.Minute)}
	saveRecord(t, h.dir, rec)
	if _, out := h.run("move", "status", "s1"); !strings.Contains(out, "stop so far: 3m") {
		t.Errorf("during the stop the status shows how long the VM has been stopped:\n%s", out)
	}
	rec.Step, rec.Warm = "6-repeat", &store.Warm{Passes: 1}
	saveRecord(t, h.dir, rec)
	if _, out := h.run("move", "status", "s1"); !strings.Contains(out, "predicted stop: not known until a repeat pass has finished") ||
		!strings.Contains(out, "check against the source: not passed yet") {
		t.Errorf("after only the first copy the stop is not predicted:\n%s", out)
	}
}

// v2vd's unit sets V2V_DATA_DIR, and sudo drops the environment of whoever runs v2v, so the variable is the default of
// --data-dir and the flag wins over it.
func TestDataDirDefaultsToV2VDataDirAndTheFlagWins(t *testing.T) {
	h := newHarness(t)
	fromEnv, fromFlag := t.TempDir(), t.TempDir()
	saveRecord(t, fromEnv, store.Record{ID: "envmove", Outcome: store.Outcome{Status: store.StatusSucceeded}})
	saveRecord(t, fromFlag, store.Record{ID: "flagmove", Outcome: store.Outcome{Status: store.StatusSucceeded}})
	h.env = map[string]string{"V2V_DATA_DIR": fromEnv}
	var out bytes.Buffer
	if code := Execute(context.Background(), []string{"--local", "move", "status", "envmove"}, &out, &out, h.deps()); code != 0 {
		t.Fatalf("V2V_DATA_DIR was not used: exit %d: %s", code, out.String())
	}
	out.Reset()
	if code := Execute(context.Background(), []string{"--local", "--data-dir", fromFlag, "move", "status", "flagmove"}, &out, &out, h.deps()); code != 0 {
		t.Fatalf("--data-dir did not win: exit %d: %s", code, out.String())
	}
	out.Reset()
	if code := Execute(context.Background(), []string{"--local", "--data-dir", fromFlag, "move", "status", "envmove"}, &out, &out, h.deps()); code == 0 {
		t.Fatalf("the flag did not replace V2V_DATA_DIR: %s", out.String())
	}
}

// The cancel texts say what a Veeam move whose new server passed its confirm step does: it keeps the server (#122).
func TestCancelAndStartHelpSayAVeeamMoveThatPassedConfirmKeepsItsServer(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{{"move", "--help"}, {"move", "cancel", "--help"}, {"move", "start", "--help"}} {
		code, out := h.run(args...)
		if code != 0 || !strings.Contains(out, "passed its confirm step") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
}

// While a pass runs, status keeps the last finished pass apart from the pass in flight: it never adds up the records of
// two passes, and it gives the in-flight pass's own size and rate once a disk of it has finished (#85).
func TestStatusKeepsTheFinishedPassApartFromThePassInFlight(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-3 * time.Hour)
	const mb = int64(1 << 20)
	snap := &vsphere.MoveSnapshot{Name: "s2"}
	rec := store.Record{ID: "f1", Started: t0, Step: "6-repeat", Plan: plan.Plan{VM: plan.Source{Name: "app01"}},
		Passes: []store.Pass{
			{Pass: 1, Disk: "d0", Bytes: 600 * mb, Start: t0, End: t0.Add(10 * time.Minute)},
			{Pass: 1, Disk: "d1", Bytes: 600 * mb, Start: t0, End: t0.Add(10 * time.Minute)},
			{Pass: 2, Disk: "d0", Bytes: 90 * mb, Start: t0.Add(time.Hour), End: t0.Add(time.Hour + 3*time.Minute)},
		},
		Warm:    &store.Warm{Passes: 1, InFlight: snap, Activity: "pass 2: copying", LastRate: 2 * float64(mb)},
		Outcome: store.Outcome{Status: store.StatusRunning}}
	saveRecord(t, h.dir, rec)
	_, out := h.run("move", "status", "f1")
	for _, want := range []string{"1 passes made", "last pass 1200.0 MiB at 2.0 MiB/s", "pass 2 in progress: 90.0 MiB read so far at 0.5 MiB/s", "now: pass 2: copying"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	// the pass is finished and its disk check runs: both disks are in, and the count is still the finished passes
	rec.Passes = append(rec.Passes, store.Pass{Pass: 2, Disk: "d1", Bytes: 90 * mb, Start: t0.Add(time.Hour), End: t0.Add(time.Hour + 3*time.Minute)})
	rec.Warm.Activity = "pass 2: checking the boot disk against the source (reads the whole disk)"
	saveRecord(t, h.dir, rec)
	_, out = h.run("move", "status", "f1")
	for _, want := range []string{"1 passes made", "last pass 1200.0 MiB at 2.0 MiB/s", "pass 2 in progress: 180.0 MiB read so far at 1.0 MiB/s"} {
		if !strings.Contains(out, want) {
			t.Errorf("during the check status lacks %q:\n%s", want, out)
		}
	}
	// the pass ends: it is the last pass and nothing is in progress
	rec.Warm.Passes, rec.Warm.InFlight, rec.Warm.Activity, rec.Warm.LastRate = 2, nil, "", float64(mb)
	saveRecord(t, h.dir, rec)
	_, out = h.run("move", "status", "f1")
	if !strings.Contains(out, "2 passes made; last pass 180.0 MiB at 1.0 MiB/s") || strings.Contains(out, "in progress") {
		t.Errorf("after the pass:\n%s", out)
	}
}

func (f *fakeVPC) SerialConsoleTail(context.Context, string, time.Duration, vpc.ConsoleRead) (string, error) {
	return "", nil
}

func TestPlanCommandLocalPassesTheMappingToPropose(t *testing.T) {
	h := newHarness(t)
	h.src.info.NICs = []vsphere.NIC{{Key: 4000, Label: "Network adapter 1", MAC: "00:50:56:aa:00:01", Network: "VM Network"}}
	if err := mapping.NewStore(h.dir).Save(mapping.Mapping{Name: "lab", Networks: map[string]string{"VM Network": "v2v-sn"}, ResourceGroup: "mapped-rg"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(h.dir, "plan.yaml")
	if code, out := h.run("plan", "--vm", "app01", "--mapping", "lab", "-o", p); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	got, err := plan.Load(p)
	if err != nil || got.Mapping != "lab" || got.Target.ResourceGroup != "mapped-rg" {
		t.Fatalf("%v %+v", err, got)
	}
	if code, out := h.run("plan", "--vm", "app01", "--mapping", "nope", "-o", p); code == 0 || !strings.Contains(out, "mapping-not-found") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestPlanCommandAddsDiskKeys(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1",
		"--disk-key", "all=env:V2V_DISK_KEY_ROOT", "--disk-key", "/dev/sda2=file:a.key,bitlocker", "-o", p)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.Contains(out, "disk-key-boot-warning") || !strings.Contains(out, "disk-key-bitlocker-warning") {
		t.Fatalf("the plan command must print the encrypted disk warnings: %s", out)
	}
	got, err := plan.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}, {Device: "/dev/sda2", From: "file:a.key", Kind: "bitlocker"}}
	if len(got.Guest.DiskKeys) != 2 || got.Guest.DiskKeys[0] != want[0] || got.Guest.DiskKeys[1] != want[1] {
		t.Fatalf("disk keys = %+v", got.Guest.DiskKeys)
	}
}

func TestPlanCommandRefusesAMalformedDiskKeyBeforeReadingAnything(t *testing.T) {
	h := newHarness(t)
	for _, bad := range []string{"all", "=env:V2V_DISK_KEY_K", "all=hunter2", "sda=env:V2V_DISK_KEY_K", "all=env:V2V_DISK_KEY_K,veracrypt", "all=env:IC_API_KEY", "all=file:/etc/passwd", "all=file:../k"} {
		code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--disk-key", bad, "-o", filepath.Join(h.dir, "x.yaml"))
		if code != 2 || !strings.Contains(out, "disk-key-invalid") || strings.Contains(out, "hunter2") {
			t.Errorf("%q: exit %d: %s", bad, code, out)
		}
	}
}

// A refusal that is a coded error, not a list of reasons, exits 2 with --local as it does through v2vd, which answers
// it with status 422.
func TestPlanCommandLocalRefusalOfTheStockImageExitsWithTwo(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--stock-image", "ibm-rocky-linux-9-6-minimal-amd64-1", "-o", p)
	if !strings.Contains(out, "guest-os-image-mismatch") && !strings.Contains(out, "VM runs") {
		t.Fatalf("the plan was not refused for its image: exit %d: %s", code, out)
	}
	if code != 2 {
		t.Fatalf("a refused plan exits 2, got %d: %s", code, out)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("a refused plan must not be written")
	}
}

func TestMoveStartLocalRefusesAPlanThatFailsItsCheckWithTwo(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	edited := filepath.Join(h.dir, "edited.yaml")
	p, err := plan.Load(pf)
	if err != nil {
		t.Fatal(err)
	}
	// the address is outside the subnet's range, as in a plan edited after it was written
	p.Target.IP = "192.168.9.9"
	data, err := plan.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edited, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := h.run("move", "start", "--cold", edited)
	if code != 2 || !strings.Contains(out, "192.168.9.9") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(h.mover.moved) != 0 {
		t.Fatalf("a refused plan must not start a move: %v", h.mover.moved)
	}
}

func TestDiskKeyHelpNamesABareFileNameInTheKeyFolderNotAPath(t *testing.T) {
	h := newHarness(t)
	_, out := h.run("plan", "--help")
	if strings.Contains(out, "file:/absolute/path") || !strings.Contains(out, "file:NAME") || !strings.Contains(out, "disk-keys") {
		t.Fatalf("help: %s", out)
	}
}

// #314: --bitlocker-after-move reaches the plan command's request, and a value other than keep or suspend is refused.
func TestPlanCommandPassesTheBitLockerChoice(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "plan.yaml")
	code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--bitlocker-after-move", "decrypt", "-o", p)
	if code == 0 || !strings.Contains(out, "bitlocker-after-move-invalid") {
		t.Fatalf("decrypt must be refused: exit %d: %s", code, out)
	}
	// the Linux guest of the harness has no BitLocker key, so suspend is refused for that reason, which shows the value arrived
	code, out = h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--bitlocker-after-move", "suspend", "-o", p)
	if code == 0 || !strings.Contains(out, "bitlocker-after-move-needs-key") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if code, out = h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--bitlocker-after-move", "keep", "-o", p); code != 0 {
		t.Fatalf("keep: exit %d: %s", code, out)
	}
}

func TestPlanCommandRefusesBareMetalFlagsWithoutTheBareMetalTarget(t *testing.T) {
	h := newHarness(t)
	for _, f := range [][]string{{"--nic-driver", "refuse"}, {"--keep-failed-hours", "1"}, {"--bm-drive", "2001=1"}, {"--bm-reuse-server", "v2v-lab-bm"}, {"--bm-confirm-wipe"}} {
		code, out := h.run(append([]string{"plan", "--vm", "app01", "--subnet", "sn-1"}, f...)...)
		if code == 0 || !strings.Contains(out, "bm-block-on-vsi-target") {
			t.Errorf("%v: exit %d: %s", f, code, out)
		}
	}
	if code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--target", "teapot"); code == 0 || !strings.Contains(out, "plan-target-kind-unknown") {
		t.Errorf("unknown target: exit %d: %s", code, out)
	}
	if code, out := h.run("plan", "--vm", "app01", "--subnet", "sn-1", "--target", "bare-metal", "--bm-drive", "x"); code == 0 || !strings.Contains(out, "plan-bm-drive-invalid") {
		t.Errorf("malformed drive: exit %d: %s", code, out)
	}
}
