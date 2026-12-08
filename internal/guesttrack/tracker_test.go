package guesttrack

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
)

// fakeKernel stands in for the kernel: it keeps the control map, the stamp map and the counters in memory and pins by
// creating empty files, so the tests see what a real attach would leave in the BPF filesystem.
type fakeKernel struct {
	attachErr error
	attaches  int
	resumes   int
	removes   int
	session   *fakeSession
}

type fakeSession struct {
	disks     []Disk
	gen       byte
	misses    [2]uint64
	baseline  [2]uint64
	confirmed byte
	stamps    []byte
	closed    bool
	setGenErr error
}

func (k *fakeKernel) Attach(pinDir string, layout Layout, disks []Disk) (Session, error) {
	k.attaches++
	if k.attachErr != nil {
		return nil, k.attachErr
	}
	for _, n := range PinNames {
		if err := os.WriteFile(filepath.Join(pinDir, n), nil, 0o600); err != nil {
			return nil, err
		}
	}
	k.session = &fakeSession{disks: slices.Clone(disks), gen: 1, stamps: make([]byte, layout.Total)}
	return k.session, nil
}

func (k *fakeKernel) Resume(pinDir string) (Session, error) {
	k.resumes++
	if k.session == nil {
		return nil, ErrNoTracker
	}
	return k.session, nil
}

func (k *fakeKernel) Remove(pinDir string) error {
	k.removes++
	k.session = nil
	return nil
}

func (s *fakeSession) Disks() []Disk                    { return s.disks }
func (s *fakeSession) Generation() (byte, error)        { return s.gen, nil }
func (s *fakeSession) Misses() ([2]uint64, error)       { return s.misses, nil }
func (s *fakeSession) MissBaseline() ([2]uint64, error) { return s.baseline, nil }
func (s *fakeSession) SetMissBaseline(b [2]uint64) error {
	s.baseline = b
	return nil
}
func (s *fakeSession) Confirmed() (byte, error) { return s.confirmed, nil }
func (s *fakeSession) SetConfirmed(g byte) error {
	s.confirmed = g
	return nil
}
func (s *fakeSession) SetGeneration(g byte) error {
	if s.setGenErr != nil {
		return s.setGenErr
	}
	s.gen = g
	return nil
}
func (s *fakeSession) Stamps(e DiskExtent) ([]byte, error) {
	return slices.Clone(s.stamps[e.Base : e.Base+e.Blocks]), nil
}
func (s *fakeSession) Close() error { s.closed = true; return nil }

// write is what the BPF program does when a request completes.
func (s *fakeSession) write(e DiskExtent, block uint64) { s.stamps[e.Base+block] = s.gen }

type ledgerRecorder struct{ objects []guestinstall.Object }

func (l *ledgerRecorder) record(o guestinstall.Object) error {
	l.objects = append(l.objects, o)
	return nil
}

func config(t *testing.T, k Kernel, rec *ledgerRecorder) Config {
	t.Helper()
	files := map[string]string{KernelReleasePath: "6.8.0-1069-ibm\n", LockdownPath: "[none] integrity confidentiality\n"}
	return Config{
		PinDir: filepath.Join(t.TempDir(), "v2v-guest"),
		Disks:  []Disk{{Name: "xvda", Dev: DevNumber(202, 0), Size: 10 * BlockSize}, {Name: "xvdc", Dev: DevNumber(202, 32), Size: 4 * BlockSize}},
		Kernel: k,
		Record: rec.record,
		ReadFile: func(p string) ([]byte, error) {
			c, ok := files[p]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(c), nil
		},
	}
}

func TestStartAttachesPinsAndRecordsEveryPinInTheLedgerFirst(t *testing.T) {
	k, rec := &fakeKernel{}, &ledgerRecorder{}
	cfg := config(t, k, rec)
	tr, mode := Start(cfg)
	if tr == nil {
		t.Fatalf("no tracker: %s", mode.Warning)
	}
	defer tr.Close()
	if k.attaches != 1 {
		t.Fatalf("attaches = %d", k.attaches)
	}
	want := []guestinstall.Object{{Kind: "dir", Path: cfg.PinDir}}
	for _, n := range PinNames {
		want = append(want, guestinstall.Object{Kind: "file", Path: filepath.Join(cfg.PinDir, n)})
	}
	if !reflect.DeepEqual(rec.objects, want) {
		t.Fatalf("ledger = %+v, want %+v", rec.objects, want)
	}
	for _, o := range want[1:] {
		if _, err := os.Stat(o.Path); err != nil {
			t.Errorf("pin %s not created: %v", o.Path, err)
		}
	}
}

func TestUninstallRemovesThePins(t *testing.T) {
	root := t.TempDir()
	k := &fakeKernel{}
	opts := guestinstall.Options{
		Root:      root,
		Binary:    []byte("x"),
		Systemctl: func(...string) error { return nil },
		IsRoot:    func() bool { return true },
	}
	if _, err := guestinstall.Install(opts); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, k, &ledgerRecorder{})
	cfg.Record = func(o guestinstall.Object) error { return guestinstall.Record(opts, o) }
	tr, _ := Start(cfg)
	if tr == nil {
		t.Fatal("no tracker")
	}
	tr.Close()
	if _, err := os.Stat(cfg.PinDir); err != nil {
		t.Fatal(err)
	}
	if _, err := guestinstall.Uninstall(opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg.PinDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pin folder still there after uninstall: %v", err)
	}
}

func TestStartWithAnOldKernelIsCompareOnlyAndLoadsNothing(t *testing.T) {
	k := &fakeKernel{}
	cfg := config(t, k, &ledgerRecorder{})
	inner := cfg.ReadFile
	cfg.ReadFile = func(p string) ([]byte, error) {
		if p == KernelReleasePath {
			return []byte("4.18.0-553.el8_10.x86_64\n"), nil
		}
		return inner(p)
	}
	tr, mode := Start(cfg)
	if tr != nil || mode.Kind != CompareOnly || mode.Warning == "" {
		t.Fatalf("tracker %v mode %+v", tr, mode)
	}
	if k.attaches+k.resumes != 0 {
		t.Fatal("the kernel was touched on a compare-only system")
	}
}

func TestStartWithLockdownIsCompareOnly(t *testing.T) {
	k := &fakeKernel{}
	cfg := config(t, k, &ledgerRecorder{})
	inner := cfg.ReadFile
	cfg.ReadFile = func(p string) ([]byte, error) {
		if p == LockdownPath {
			return []byte("none integrity [confidentiality]\n"), nil
		}
		return inner(p)
	}
	tr, mode := Start(cfg)
	if tr != nil || !strings.Contains(mode.Warning, "lockdown") {
		t.Fatalf("tracker %v mode %+v", tr, mode)
	}
}

func TestStartFallsBackToCompareOnlyWhenTheKernelRefusesTheProgram(t *testing.T) {
	k := &fakeKernel{attachErr: errors.New("operation not permitted")}
	tr, mode := Start(config(t, k, &ledgerRecorder{}))
	if tr != nil || mode.Kind != CompareOnly || !strings.Contains(mode.Warning, "operation not permitted") {
		t.Fatalf("tracker %v mode %+v", tr, mode)
	}
}

func TestStartResumesAPinnedTrackerForTheSameDisks(t *testing.T) {
	k, rec := &fakeKernel{}, &ledgerRecorder{}
	tr, _ := Start(config(t, k, rec))
	tr.Close()
	k.session.gen = 7
	cfg := config(t, k, rec)
	tr2, _ := Start(cfg)
	if tr2 == nil {
		t.Fatal("no tracker")
	}
	if k.attaches != 1 || k.removes != 0 {
		t.Fatalf("attaches %d removes %d: a pinned tracker for the same disks must be reused", k.attaches, k.removes)
	}
	if g, _ := tr2.Generation(); g != 7 {
		t.Fatalf("generation = %d, want the kernel's 7", g)
	}
}

// The generation of the last pass the worker confirmed lives with the pinned tracker, so an agent that restarts does not take
// "nothing is confirmed" for its first pass, which sends every block ever stamped (#644).
func TestTheConfirmedGenerationSurvivesAnAgentRestart(t *testing.T) {
	k, rec := &fakeKernel{}, &ledgerRecorder{}
	tr, _ := Start(config(t, k, rec))
	if g, err := tr.Confirmed(); err != nil || g != 0 {
		t.Fatalf("a new tracker has confirmed %d, %v", g, err)
	}
	if err := tr.SetConfirmed(9); err != nil {
		t.Fatal(err)
	}
	tr.Close()
	tr2, _ := Start(config(t, k, rec))
	if g, err := tr2.Confirmed(); err != nil || g != 9 {
		t.Fatalf("a restarted agent finds confirmed %d, %v; want 9", g, err)
	}
}

func TestStartReplacesAPinnedTrackerWhenTheDisksChanged(t *testing.T) {
	k := &fakeKernel{}
	tr, _ := Start(config(t, k, &ledgerRecorder{}))
	tr.Close()
	cfg := config(t, k, &ledgerRecorder{})
	cfg.Disks[1].Size *= 2
	tr2, _ := Start(cfg)
	if tr2 == nil {
		t.Fatal("no tracker")
	}
	if k.removes != 1 || k.attaches != 2 {
		t.Fatalf("removes %d attaches %d", k.removes, k.attaches)
	}
}

func start(t *testing.T) (*Tracker, *fakeSession) {
	t.Helper()
	k := &fakeKernel{}
	tr, mode := Start(config(t, k, &ledgerRecorder{}))
	if tr == nil {
		t.Fatalf("no tracker: %s", mode.Warning)
	}
	return tr, k.session
}

func TestPassRaisesTheGenerationAndReturnsTheBlocksOfThreeGenerations(t *testing.T) {
	tr, s := start(t)
	x := tr.layout.Disks[0]
	s.write(x, 2) // stamped 1, before the first pass
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Gen != 2 || s.gen != 2 {
		t.Fatalf("gen = %d, kernel %d", p.Gen, s.gen)
	}
	got, _ := tr.Changed(p, 0)
	if !reflect.DeepEqual(got, []Range{{Block: 2, Count: 1}}) {
		t.Fatalf("pass 1 ranges = %+v", got)
	}
	s.write(x, 5) // stamped 2
	p, _ = tr.Pass(2)
	got, _ = tr.Changed(p, 0)
	if !reflect.DeepEqual(got, []Range{{Block: 2, Count: 1}, {Block: 5, Count: 1}}) {
		t.Fatalf("pass 2 ranges = %+v (the block stamped 1 is still inside the three generations)", got)
	}
	p, _ = tr.Pass(3)
	p, _ = tr.Pass(4)
	got, _ = tr.Changed(p, 0)
	if len(got) != 0 {
		t.Fatalf("pass 4 ranges = %+v, want none: both writes are older than three generations", got)
	}
}

func TestAWriteStampedBeforeARaiseButStoredAfterTheScanIsFoundByTheNextPass(t *testing.T) {
	tr, s := start(t)
	x := tr.layout.Disks[1]
	p1, _ := tr.Pass(0) // generation 2
	if _, err := tr.Changed(p1, 1); err != nil {
		t.Fatal(err)
	}
	// A request read generation 2 before pass 2 raised it to 3, and stores its stamp only now, after pass 2 scanned.
	p2, _ := tr.Pass(2)
	if got, _ := tr.Changed(p2, 1); len(got) != 0 {
		t.Fatal("nothing was stamped yet")
	}
	s.stamps[x.Base+3] = 2
	p3, _ := tr.Pass(3)
	got, _ := tr.Changed(p3, 1)
	if !reflect.DeepEqual(got, []Range{{Block: 3, Count: 1}}) {
		t.Fatalf("pass 3 ranges = %+v, want the late write", got)
	}
}

func TestPassReadsTheDisksSeparately(t *testing.T) {
	tr, s := start(t)
	s.write(tr.layout.Disks[1], 0)
	p, _ := tr.Pass(0)
	if got, _ := tr.Changed(p, 0); len(got) != 0 {
		t.Fatalf("disk 0 ranges = %+v", got)
	}
	if got, _ := tr.Changed(p, 1); len(got) != 1 {
		t.Fatalf("disk 1 ranges = %+v", got)
	}
}

func TestAnIncreaseOfEitherMissCounterMakesThePassACompare(t *testing.T) {
	for _, bump := range []func(*fakeSession){
		func(s *fakeSession) { s.misses[0] += 3 },
		func(s *fakeSession) { s.misses[1]++ },
	} {
		tr, s := start(t)
		p, _ := tr.Pass(0)
		if p.ForceCompare {
			t.Fatal("no misses yet")
		}
		bump(s)
		p, _ = tr.Pass(2)
		if !p.ForceCompare {
			t.Fatal("a miss must make the pass a compare")
		}
		p, _ = tr.Pass(3)
		if p.ForceCompare {
			t.Fatal("the next pass without new misses is not a compare")
		}
	}
}

func TestAMissWhileTheAgentWasDownMakesTheFirstPassACompare(t *testing.T) {
	k := &fakeKernel{}
	tr, _ := Start(config(t, k, &ledgerRecorder{}))
	tr.Close()
	k.session.misses[1] = 2
	tr2, _ := Start(config(t, k, &ledgerRecorder{}))
	p, _ := tr2.Pass(1)
	if !p.ForceCompare {
		t.Fatal("misses counted while no agent was reading must force a compare")
	}
}

func TestACounterThatWentBackwardIsTreatedAsAMiss(t *testing.T) {
	tr, s := start(t)
	s.misses = [2]uint64{5, 5}
	tr.Pass(0)
	s.misses = [2]uint64{0, 0}
	p, _ := tr.Pass(2)
	if !p.ForceCompare {
		t.Fatal("a counter that went down means the programs were replaced: compare")
	}
}

func TestPassReportsAFailureToRaiseTheGeneration(t *testing.T) {
	tr, s := start(t)
	s.setGenErr = errors.New("map closed")
	if _, err := tr.Pass(0); err == nil || !strings.Contains(err.Error(), "map closed") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseLeavesThePinsAndReleasesTheDescriptors(t *testing.T) {
	k := &fakeKernel{}
	cfg := config(t, k, &ledgerRecorder{})
	tr, _ := Start(cfg)
	tr.Close()
	if !k.session.closed {
		t.Fatal("session not closed")
	}
	if _, err := os.Stat(filepath.Join(cfg.PinDir, PinNames[0])); err != nil {
		t.Fatal("close must not remove the pins: the tracker has to outlive the agent")
	}
}

func TestSystemConfigRecordsInTheInstallLedgerOfTheOptions(t *testing.T) {
	opts := guestinstall.Options{
		Root:      t.TempDir(),
		Binary:    []byte("x"),
		Systemctl: func(...string) error { return nil },
		IsRoot:    func() bool { return true },
	}
	if _, err := guestinstall.Install(opts); err != nil {
		t.Fatal(err)
	}
	cfg := SystemConfig(opts, []Disk{{Name: "sda"}})
	if cfg.PinDir != DefaultPinDir || cfg.Kernel == nil || cfg.ReadFile == nil || len(cfg.Disks) != 1 {
		t.Fatalf("config = %+v", cfg)
	}
	if err := cfg.Record(guestinstall.Object{Kind: "file", Path: filepath.Join(opts.Root, "pin")}); err != nil {
		t.Fatal(err)
	}
	removed, err := guestinstall.Uninstall(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 4 {
		t.Fatalf("uninstall removed %+v: the recorded pin must be among them", removed)
	}
}

func TestDirtyIsWhatWasWrittenSinceTheLastPass(t *testing.T) {
	k := &fakeKernel{}
	tr, _ := Start(config(t, k, &ledgerRecorder{}))
	if tr == nil {
		t.Fatal("no tracker")
	}
	defer tr.Close()
	l := NewLayout([]uint64{10 * BlockSize, 4 * BlockSize})
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	_ = p
	// writes after the raise are stamped with the new generation; older stamps are not dirty
	k.session.stamps[l.Disks[0].Base+2] = k.session.gen - 1
	k.session.write(l.Disks[0], 3)
	k.session.write(l.Disks[0], 4)
	k.session.write(l.Disks[1], 0)
	got0, err := tr.Dirty(0)
	if err != nil || got0 != 2*BlockSize {
		t.Fatalf("disk 0: %d %v", got0, err)
	}
	got1, _ := tr.Dirty(1)
	if got1 != BlockSize {
		t.Fatalf("disk 1: %d", got1)
	}
	if _, err := tr.Dirty(5); err == nil {
		t.Fatal("an unknown disk was accepted")
	}
}

// Marked says whether the next pass would copy a block: the compare's self-check asks it of a block that differs.
func TestMarkedIsTrueForABlockWrittenSinceTheLastConfirmedPassAndFalseForOneNeverWritten(t *testing.T) {
	tr, s := start(t)
	x := tr.layout.Disks[0]
	s.write(x, 2)
	p, err := tr.Pass(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Changed(p, 0); err != nil {
		t.Fatal(err)
	}
	s.write(x, 5) // after the pass: stamped with the generation the pass raised to
	for block, want := range map[uint64]bool{2: true, 5: true, 3: false, 9: false} {
		got, err := tr.Marked(0, block, p.Gen)
		if err != nil || got != want {
			t.Errorf("block %d: marked %v (%v), want %v", block, got, err, want)
		}
	}
}

func TestMarkedIsFalseForAStampTooOldToBeTheNextPassesAndTrueWhenNothingWasConfirmed(t *testing.T) {
	tr, s := start(t)
	x := tr.layout.Disks[0]
	s.write(x, 1) // stamped 1
	confirmed := byte(0)
	for i := 0; i < 5; i++ {
		p, err := tr.Pass(confirmed)
		if err != nil {
			t.Fatal(err)
		}
		confirmed = p.Gen
	}
	if got, err := tr.Marked(0, 1, confirmed); err != nil || got {
		t.Fatalf("a block stamped five passes ago is not what the next pass copies: %v %v", got, err)
	}
	if got, err := tr.Marked(0, 1, 0); err != nil || !got {
		t.Fatalf("with no confirmed pass every stamped block is still to be sent: %v %v", got, err)
	}
}

func TestMarkedReadsOneBlocksStampAndRefusesADiskOrBlockThatIsNotTracked(t *testing.T) {
	tr, s := start(t)
	reads := 0
	counting := &countingSession{fakeSession: s, reads: &reads}
	tr.s = counting
	if _, err := tr.Marked(1, 3, 0); err != nil || reads != 1 || counting.last.Blocks != 1 || counting.last.Base != tr.layout.Disks[1].Base+3 {
		t.Fatalf("reads %d last %+v err %v", reads, counting.last, err)
	}
	if _, err := tr.Marked(2, 0, 0); err == nil {
		t.Fatal("a disk that is not tracked was accepted")
	}
	if _, err := tr.Marked(1, 4, 0); err == nil {
		t.Fatal("a block past the end of the disk was accepted")
	}
}

type countingSession struct {
	*fakeSession
	reads *int
	last  DiskExtent
}

func (c *countingSession) Stamps(e DiskExtent) ([]byte, error) {
	*c.reads++
	c.last = e
	return c.fakeSession.Stamps(e)
}
