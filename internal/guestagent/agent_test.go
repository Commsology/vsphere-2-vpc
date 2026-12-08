package guestagent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcutover"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

const B = guestlink.BlockSize

// fakeTracker stands in for the kernel's write tracker: the test says which blocks it marked.
type fakeTracker struct {
	mu      sync.Mutex
	gen     byte
	changed map[int][]guesttrack.Range
	dirty   map[int]uint64
	passes  []byte // the confirmed generation each pass was given
	// confirmed is the generation of the last confirmed pass as the tracker keeps it, which outlives the agent
	confirmed byte
	// stamped is what the tracker has marked, for Marked: the self-check asks it of each block that differs
	stamped map[int]map[uint64]bool
}

func (f *fakeTracker) Marked(i int, block uint64, confirmed byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stamped[i][block], nil
}

// stamp makes Marked say yes for the block, as the kernel's programs do when a write completes.
func (f *fakeTracker) stamp(disk int, block uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stamped == nil {
		f.stamped = map[int]map[uint64]bool{}
	}
	if f.stamped[disk] == nil {
		f.stamped[disk] = map[uint64]bool{}
	}
	f.stamped[disk][block] = true
}

func (f *fakeTracker) Pass(confirmed byte) (guesttrack.Pass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gen++
	f.passes = append(f.passes, confirmed)
	return guesttrack.Pass{Gen: f.gen, Confirmed: confirmed}, nil
}

func (f *fakeTracker) Changed(p guesttrack.Pass, i int) ([]guesttrack.Range, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.changed[i]
	delete(f.changed, i)
	return r, nil
}

func (f *fakeTracker) Dirty(i int) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dirty[i], nil
}

func (f *fakeTracker) Confirmed() (byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.confirmed, nil
}

func (f *fakeTracker) SetConfirmed(g byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmed = g
	return nil
}

func (f *fakeTracker) Close() error { return nil }

func (f *fakeTracker) mark(disk int, block uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed[disk] = append(f.changed[disk], guesttrack.Range{Block: block, Count: 1})
}

type fakeFence struct{ on, off int }

func (f *fakeFence) On(allow []string) error { f.on++; return nil }
func (f *fakeFence) Off() error              { f.off++; return nil }

type brokenFence struct{ fakeFence }

func (b *brokenFence) On([]string) error { return errors.New("nft is not installed") }

type fakeFreezer struct {
	mu     sync.Mutex
	frozen int
	thawed int
}

func (f *fakeFreezer) Mounts() ([]guestcutover.Mount, []guestcutover.Skipped, error) {
	return []guestcutover.Mount{{Path: "/data", FSType: "ext4"}, {Path: "/", FSType: "ext4"}}, nil, nil
}
func (f *fakeFreezer) Freeze(guestcutover.Mount) error {
	f.mu.Lock()
	f.frozen++
	f.mu.Unlock()
	return nil
}
func (f *fakeFreezer) Thaw(guestcutover.Mount) error {
	f.mu.Lock()
	f.thawed++
	f.mu.Unlock()
	return nil
}

// fakePower records the state of the target at the moment the source is powered off.
type fakePower struct {
	check func() bool
	mu    sync.Mutex
	off   int
	same  bool
}

func (p *fakePower) PowerOff() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.off++
	p.same = p.check()
	return nil
}

func agentCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "agent"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, guestlink.Fingerprint(der)
}

func pattern(blocks int, seed byte) []byte {
	b := make([]byte, blocks*B)
	for i := range b {
		b[i] = seed + byte(i/B)
	}
	return b
}

type world struct {
	t       *testing.T
	dir     string
	srcBoot string
	srcData string
	dstBoot string
	dstData string
	client  *guestrecv.Client
	ctx     context.Context
	tracker *fakeTracker
	fence   Fencer
	freeze  *fakeFreezer
	power   *fakePower
	cfg     Config
	cancel  context.CancelFunc
	agent   *Agent
	// stop ends the agent that start made, and wait returns when it has
	stop context.CancelFunc
	wait chan struct{}
}

// Fencer is what the test's fence needs to be: the cutover's.
type Fencer interface {
	guestcutover.Fence
}

func newWorld(t *testing.T, withTracker bool) *world {
	t.Helper()
	// a unix socket's path is limited to about 100 bytes, which t.TempDir on macOS exceeds
	dir, err := os.MkdirTemp("/tmp", "ga")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	w := &world{t: t, dir: dir, freeze: &fakeFreezer{}, fence: &fakeFence{}}
	w.srcBoot, w.srcData = filepath.Join(dir, "src-boot"), filepath.Join(dir, "src-data")
	w.dstBoot, w.dstData = filepath.Join(dir, "dst-boot"), filepath.Join(dir, "dst-data")
	must := func(p string, b []byte) {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	must(w.srcBoot, pattern(8, 10))
	must(w.srcData, pattern(4, 100))
	// the boot volume starts as a stock image, so what lies in a gap must be overwritten
	must(w.dstBoot, bytes.Repeat([]byte{0xEE}, 8*B))
	must(w.dstData, make([]byte, 4*B))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w.ctx, w.cancel = ctx, cancel
	job := guestrecv.Job{MoveID: "m-9", Addr: "127.0.0.1:0", Dir: filepath.Join(dir, "run"),
		Disks: []guestrecv.DiskJob{{Device: w.dstBoot}, {Device: w.dstData, SkipZeros: true}}}
	go func() { _ = guestrecv.Run(ctx, job) }()
	w.client = guestrecv.NewClient(job.Dir)
	info, err := w.client.WaitUp(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cert, fp := agentCert(t)
	if err := w.client.Allow(ctx, fp); err != nil {
		t.Fatal(err)
	}
	w.tracker = &fakeTracker{changed: map[int][]guesttrack.Range{}, dirty: map[int]uint64{}}
	w.power = &fakePower{check: func() bool { return w.targetsMatch() }}
	w.cfg = Config{
		Settings: guestlink.Settings{MoveID: "m-9", WorkerAddr: info.Addr, WorkerFingerprint: info.Fingerprint, Streams: 2},
		Cert:     cert,
		// the guest lists its disks in the wrong order, and a third of no interest is the config disk
		Disks: func() ([]guestcopy.Disk, error) {
			return []guestcopy.Disk{
				{Name: "vdb", Path: w.srcData, Size: 4 * B, Major: 8, Minor: 16},
				{Name: "vda", Path: w.srcBoot, Size: 8 * B, Major: 8, Minor: 0},
			}, nil
		},
		Mapper: noMapper{},
		NewCutover: func(final guestcutover.Final, allow []string) (*guestcutover.Cutover, error) {
			return guestcutover.New(guestcutover.Config{Fence: w.fence, Freezer: w.freeze, Power: w.power, Final: final, Allow: allow}), nil
		},
		LinkTimeout: 10 * time.Second,
		Window:      4 * B,
		Chunk:       2 * B,
	}
	if withTracker {
		w.cfg.Tracker = func([]guesttrack.Disk) Tracker { return w.tracker }
	}
	return w
}

type noMapper struct{}

func (noMapper) Used(guestcopy.Partition) ([]guestcopy.Extent, error) {
	return nil, errors.New("no filesystem is mounted in this test")
}

// start runs the agent until the test ends and waits for it to dial in.
func (w *world) start() {
	w.t.Helper()
	a, err := New(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	w.agent = a
	ctx, stop := context.WithCancel(w.ctx)
	done := make(chan struct{})
	w.stop, w.wait = stop, done
	go func() { a.Run(ctx); close(done) }()
	w.t.Cleanup(func() { w.cancel(); <-done })
	if err := w.client.Wait(w.ctx, 5*time.Second); err != nil {
		w.t.Fatal(err)
	}
}

// do gives the agent a command and waits for it to end, as the engine does.
func (w *world) do(cmd guestlink.Command) guestlink.Status {
	w.t.Helper()
	if err := w.client.Start(w.ctx, cmd); err != nil {
		w.t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		st, err := w.client.Status(w.ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if !st.Running {
			return st
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the %s command never ended: %+v", cmd.Op, st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (w *world) planned() []uint64 { return []uint64{8 * B, 4 * B} }

func (w *world) targetsMatch() bool {
	for _, p := range [][2]string{{w.srcBoot, w.dstBoot}, {w.srcData, w.dstData}} {
		a, _ := os.ReadFile(p[0])
		b, _ := os.ReadFile(p[1])
		if !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

func (w *world) editSource(path string, block int, fill byte) {
	w.t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bytes.Repeat([]byte{fill}, B), int64(block)*B); err != nil {
		w.t.Fatal(err)
	}
}

func TestFirstCopyCopiesEveryDiskInPlanOrderAndWritesTheBootVolumesGaps(t *testing.T) {
	w := newWorld(t, true)
	// a hole in the boot disk: zero on the source, stock-image bytes on the target
	w.editSource(w.srcBoot, 3, 0)
	w.start()
	st := w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	if st.Error != "" || st.Report.Pass != 1 {
		t.Fatalf("status %+v", st)
	}
	if !w.targetsMatch() {
		t.Fatal("the targets differ from the sources after the first copy")
	}
	if len(st.Report.Disks) != 2 || st.Report.Disks[0].Disk != 0 || st.Report.Disks[0].Tracker != guestlink.TrackerTracking ||
		st.Report.Disks[0].BytesCopied != 8*B || st.Report.Disks[1].BytesCopied != 4*B {
		t.Fatalf("disks %+v", st.Report.Disks)
	}
	if st.Report.Bytes != 12*B {
		t.Fatalf("bytes %d", st.Report.Bytes)
	}
}

func TestAPassSendsTheMarkedBlocksAndReportsWhatIsDirtyAfterIt(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 2, 77)
	w.editSource(w.srcData, 1, 88)
	w.tracker.mark(0, 2)
	w.tracker.mark(1, 1)
	// an unmarked change is not sent by a pass
	w.editSource(w.srcBoot, 6, 55)
	w.tracker.dirty[0], w.tracker.dirty[1] = 5*B, 0
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	if st.Error != "" || st.Report.Pass != 2 || st.Report.Bytes != 2*B {
		t.Fatalf("status %+v", st)
	}
	boot, _ := os.ReadFile(w.dstBoot)
	data, _ := os.ReadFile(w.dstData)
	if boot[2*B] != 77 || data[B] != 88 {
		t.Fatal("the marked blocks were not sent")
	}
	if boot[6*B] == 55 {
		t.Fatal("a block nobody marked was sent")
	}
	if st.Report.Disks[0].BytesDirty != 5*B {
		t.Fatalf("dirty %+v", st.Report.Disks)
	}
}

func TestABlockThatBecameZeroOnTheSourceIsZeroedOnTheBlankDataVolume(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcData, 2, 0)
	w.tracker.mark(1, 2)
	w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	data, _ := os.ReadFile(w.dstData)
	if !bytes.Equal(data[2*B:3*B], make([]byte, B)) {
		t.Fatal("the block that became zero still holds its old data on the target")
	}
}

func TestCompareSendsAWriteTheTrackerMissed(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 5, 33)
	st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if st.Error != "" {
		t.Fatalf("status %+v", st)
	}
	if !w.targetsMatch() {
		t.Fatal("the compare left a difference")
	}
	if st.Report.Bytes != B {
		t.Fatalf("the compare sent %d bytes, want one block", st.Report.Bytes)
	}
}

func TestCompareLeavesTheTrackerTrustedWhenEveryDifferenceWasMarked(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 5, 33)
	w.tracker.stamp(0, 5)
	st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if st.Error != "" || !w.targetsMatch() {
		t.Fatalf("status %+v", st)
	}
	d := st.Report.Disks[0]
	if d.Tracker != guestlink.TrackerTracking || d.Unmarked != 0 {
		t.Fatalf("disk %+v", d)
	}
}

func TestCompareNamesAWriteTheTrackerNeverMarkedAndMarksThatDiskUntrusted(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 5, 33)
	w.editSource(w.srcBoot, 6, 34)
	w.tracker.stamp(0, 5)
	w.editSource(w.srcData, 2, 35)
	st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if st.Error != "" || !w.targetsMatch() {
		t.Fatalf("status %+v: the compare must still send what differs", st)
	}
	boot, data := st.Report.Disks[0], st.Report.Disks[1]
	if boot.Tracker != guestlink.TrackerUntrusted || boot.Unmarked != 1 || boot.FirstUnmarked != 6 {
		t.Fatalf("boot disk %+v", boot)
	}
	if data.Tracker != guestlink.TrackerUntrusted || data.Unmarked != 1 || data.FirstUnmarked != 2 {
		t.Fatalf("data disk %+v", data)
	}
}

func TestADiskTheCompareFoundUntrustedHasEveryLaterPassCompared(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 5, 33)
	w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	// the tracker marks nothing for this write, and a pass on a trusted disk would miss it
	w.editSource(w.srcBoot, 2, 77)
	w.editSource(w.srcData, 1, 78)
	w.tracker.dirty[0], w.tracker.dirty[1] = 9*B, 0
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	if st.Error != "" {
		t.Fatalf("status %+v", st)
	}
	boot, _ := os.ReadFile(w.dstBoot)
	data, _ := os.ReadFile(w.dstData)
	if boot[2*B] != 77 {
		t.Fatal("a pass on an untrusted disk did not compare it")
	}
	if data[B] == 78 {
		t.Fatal("a pass on a trusted disk sent a block nobody marked")
	}
	if st.Report.Disks[0].Tracker != guestlink.TrackerUntrusted || st.Report.Disks[1].Tracker != guestlink.TrackerTracking {
		t.Fatalf("disks %+v", st.Report.Disks)
	}
	// what an untrusted disk will send next is not known before it is compared: the one block this pass sent stands in for it,
	// not the 9 blocks the tracker says it holds
	if st.Report.Disks[0].BytesDirty != B {
		t.Fatalf("dirty %d", st.Report.Disks[0].BytesDirty)
	}
}

func TestOnlyWrittenRegionsOfAFilesystemAreCheckedByTheCompare(t *testing.T) {
	w := newWorld(t, true)
	// the boot disk holds one ext4 filesystem whose used blocks are the first four; the rest is free space
	w.cfg.Mapper = usedMapper{used: []guestcopy.Extent{{Offset: 0, Length: 4 * B}}}
	w.cfg.Disks = func() ([]guestcopy.Disk, error) {
		return []guestcopy.Disk{
			{Name: "vdb", Path: w.srcData, Size: 4 * B, Major: 8, Minor: 16},
			{Name: "vda", Path: w.srcBoot, Size: 8 * B, Major: 8, Minor: 0, Parts: []guestcopy.Partition{{Start: 0, Length: 8 * B, FSType: "ext4", Mount: "/"}}},
		}, nil
	}
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 6, 44) // free space: unwritten sectors may read differently each time (D272)
	st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	// the compare reads the used blocks only, as the first copy did, so free space is neither read nor sent (#644)
	if st.Error != "" || st.Report.Bytes != 0 {
		t.Fatalf("status %+v", st)
	}
	if d := st.Report.Disks[0]; d.Tracker != guestlink.TrackerTracking || d.Unmarked != 0 {
		t.Fatalf("a difference outside the used blocks counted: %+v", d)
	}
	w.editSource(w.srcBoot, 2, 45) // a used block that nobody marked
	st = w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if d := st.Report.Disks[0]; d.Tracker != guestlink.TrackerUntrusted || d.Unmarked != 1 || d.FirstUnmarked != 2 {
		t.Fatalf("a difference inside the used blocks did not count: %+v", d)
	}
}

type usedMapper struct{ used []guestcopy.Extent }

func (m usedMapper) Used(guestcopy.Partition) ([]guestcopy.Extent, error) { return m.used, nil }

func TestACompareWithoutATrackerChecksNothing(t *testing.T) {
	w := newWorld(t, false)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 5, 33)
	st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if st.Error != "" || st.Report.Disks[0].Tracker != guestlink.TrackerCompare || st.Report.Disks[0].Unmarked != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestFirstCopyCountsZeroRangesApartFromTheBytesItCovered(t *testing.T) {
	w := newWorld(t, true)
	w.editSource(w.srcBoot, 3, 0)
	w.editSource(w.srcBoot, 4, 0)
	w.editSource(w.srcBoot, 7, 0)
	w.start()
	st := w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	if st.Error != "" || !w.targetsMatch() {
		t.Fatalf("status %+v", st)
	}
	boot, data := st.Report.Disks[0], st.Report.Disks[1]
	// blocks 3 and 4 are one zero range, block 7 another; the whole disk is covered either way
	if boot.BytesCopied != 8*B || boot.ZeroRanges != 2 || boot.ZeroBytes != 3*B {
		t.Fatalf("boot disk %+v", boot)
	}
	if data.BytesCopied != 4*B || data.ZeroRanges != 0 || data.ZeroBytes != 0 {
		t.Fatalf("data disk %+v", data)
	}
}

// dataStreams is how many data streams the agent holds open now.
func (a *Agent) dataStreams() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.st.data)
}

// breakStream closes the connection of one data stream, as a network failure would.
func (a *Agent) breakStream(i int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.data[i].Close()
}

func TestStreamsFollowTheCPUsUpToTheMoveFilesSetting(t *testing.T) {
	for _, tc := range []struct{ setting, cpus, want int }{
		{2, 4, 2}, {2, 1, 1}, {2, 2, 1}, {2, 16, 2}, {8, 16, 8}, {8, 4, 2}, {0, 4, 1}, {-3, 4, 1}, {2, 0, 1}, {20, 64, 8},
	} {
		if got := streamCount(tc.setting, tc.cpus); got != tc.want {
			t.Errorf("setting %d on %d CPUs: %d streams, want %d", tc.setting, tc.cpus, got, tc.want)
		}
	}
}

func TestTwoDataStreamsCarryTheFirstCopyPassesAndCompareAndTheTargetsMatch(t *testing.T) {
	w := newWorld(t, true)
	w.cfg.CPUs = 4
	w.start()
	w.editSource(w.srcBoot, 3, 0)
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	if got := w.agent.dataStreams(); got != 2 {
		t.Fatalf("%d data streams, want 2", got)
	}
	if !w.targetsMatch() {
		t.Fatal("the targets differ from the sources after the first copy")
	}
	w.editSource(w.srcBoot, 2, 77)
	w.editSource(w.srcData, 1, 0) // a block that became zero
	w.tracker.mark(0, 2)
	w.tracker.mark(1, 1)
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" || !w.targetsMatch() {
		t.Fatalf("pass: %+v", st)
	}
	w.editSource(w.srcBoot, 6, 91) // a write nobody marked: only the compare finds it
	if st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()}); st.Error != "" || !w.targetsMatch() {
		t.Fatalf("compare: %+v", st)
	}
}

func TestADataStreamThatBreaksIsMadeAgainAndTheOtherKeepsGoing(t *testing.T) {
	w := newWorld(t, true)
	w.cfg.CPUs = 4
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 4, 66)
	w.tracker.mark(0, 4)
	w.agent.breakStream(1)
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" || !w.targetsMatch() {
		t.Fatalf("pass after a broken stream: %+v", st)
	}
	if got := w.agent.dataStreams(); got != 2 {
		t.Fatalf("%d streams are held", got)
	}
}

func TestWithoutATrackerEveryPassIsACompare(t *testing.T) {
	w := newWorld(t, false)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcData, 3, 9)
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	if st.Error != "" || !w.targetsMatch() {
		t.Fatalf("status %+v", st)
	}
	if st.Report.Disks[0].Tracker != guestlink.TrackerCompare {
		t.Fatalf("disks %+v", st.Report.Disks)
	}
}

func TestACommandAfterAnAgentRestartRebuildsItsStateFromThePlan(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	// no first copy ran in this agent: the plan's sizes in the pass are all it needs, and it sends everything the tracker
	// has stamped
	w.editSource(w.srcBoot, 1, 4)
	w.tracker.mark(0, 1)
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	if st.Error != "" {
		t.Fatalf("status %+v", st)
	}
	boot, _ := os.ReadFile(w.dstBoot)
	if boot[B] != 4 {
		t.Fatal("the marked block was not sent")
	}
}

func TestACommandThatNamesADiskTheGuestLacksFails(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: []uint64{8 * B, 99 * B}})
	if st.Error == "" || !strings.Contains(st.Error, "does not have") {
		t.Fatalf("status %+v", st)
	}
}

func TestStopFreezesSendsTheLastBlocksAndPowersOffOnlyAfterTheWorkerConfirmed(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 4, 61)
	w.tracker.mark(0, 4)
	st := w.do(guestlink.Command{Op: guestlink.OpStop, Planned: w.planned(),
		Stop: &guestlink.StopSettings{Fence: true, Quiesce: true, WatchdogSeconds: 60}})
	if st.Error != "" || !st.Report.Final || st.Report.Abandoned {
		t.Fatalf("status %+v", st)
	}
	if w.power.off != 1 || !w.power.same {
		t.Fatalf("power-offs %d, targets matched the sources at power-off: %v", w.power.off, w.power.same)
	}
	if f := w.fence.(*fakeFence); f.on != 1 || f.off != 0 {
		t.Fatalf("fence on %d off %d: a confirmed stop is never unfenced", f.on, f.off)
	}
	if w.freeze.frozen != 2 || w.freeze.thawed != 0 {
		t.Fatalf("frozen %d thawed %d", w.freeze.frozen, w.freeze.thawed)
	}
}

func TestAStopThatCannotBeMadeReadyLeavesTheSourceRunningAndReleaseAnswers(t *testing.T) {
	w := newWorld(t, true)
	w.fence = &brokenFence{}
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	st := w.do(guestlink.Command{Op: guestlink.OpStop, Planned: w.planned(),
		Stop: &guestlink.StopSettings{Fence: true, Quiesce: true, WatchdogSeconds: 60}})
	if !st.Report.Abandoned || st.Report.Final || !strings.Contains(st.Report.Error, "nft") {
		t.Fatalf("status %+v", st)
	}
	if w.power.off != 0 {
		t.Fatal("the source was powered off")
	}
	if rel := w.do(guestlink.Command{Op: guestlink.OpRelease}); rel.Error != "" {
		t.Fatalf("release %+v", rel)
	}
}

func TestAStopBeforeAnyFirstCopyStillCopiesTheDisksBeforeItPowersOff(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	// the tracker has stamped every block (confirmed is 0 in a new agent), so the final pass sends them all
	for i, n := range []int{8, 4} {
		for b := 0; b < n; b++ {
			w.tracker.mark(i, uint64(b))
		}
	}
	st := w.do(guestlink.Command{Op: guestlink.OpStop, Planned: w.planned(),
		Stop: &guestlink.StopSettings{Quiesce: true, WatchdogSeconds: 60}})
	if !st.Report.Final {
		t.Fatalf("status %+v", st)
	}
	if !w.power.same {
		t.Fatal("the source was powered off before the targets held its disks")
	}
}

// The agent never writes a source disk (spec 9, D266): nothing in this package opens a file for writing.
func TestNoCodeOfTheCommandLoopOpensAFileWritable(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, bad := range []string{"O_WRONLY", "O_RDWR", "os.Create(", "os.WriteFile("} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s uses %s", f, bad)
			}
		}
	}
}

// replaceWorker is the loss of the worker and the take-over of a new one (spec 11): the target volumes stay, the old receiver and
// its hash files are gone, a new receiver on the same volumes rebuilds the hashes by reading them, and the agent is installed
// again with the new worker's settings, which restarts it with no state. It returns the world to command the new pair with.
func (w *world) replaceWorker() *world {
	w.t.Helper()
	next := *w
	dir := filepath.Join(w.dir, "worker2")
	job := guestrecv.Job{MoveID: "m-9", Addr: "127.0.0.1:0", Dir: dir, Rehash: true,
		Disks: []guestrecv.DiskJob{{Device: w.dstBoot, Size: 8 * B}, {Device: w.dstData, Size: 4 * B, SkipZeros: true}}}
	go func() { _ = guestrecv.Run(w.ctx, job) }()
	next.client = guestrecv.NewClient(dir)
	info, err := next.client.WaitUp(w.ctx, 5*time.Second)
	if err != nil {
		w.t.Fatal(err)
	}
	cert, fp := agentCert(w.t)
	if err := next.client.Allow(w.ctx, fp); err != nil {
		w.t.Fatal(err)
	}
	next.cfg.Cert = cert
	next.cfg.Settings = guestlink.Settings{MoveID: "m-9", WorkerAddr: info.Addr, WorkerFingerprint: info.Fingerprint, Streams: 2}
	next.start()
	return &next
}

func TestANewWorkerTakesOverFromTheVolumesAndOnlyTheBlocksThatChangedAreSentAgain(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.editSource(w.srcBoot, 3, 0)
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 2, 77)
	w.tracker.mark(0, 2)
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" || !w.targetsMatch() {
		t.Fatalf("pass: %+v", st)
	}
	// the worker is lost; the source keeps changing while there is none
	w.editSource(w.srcBoot, 5, 33)
	w.editSource(w.srcBoot, 6, 0) // a block that became zero
	w.editSource(w.srcData, 1, 44)
	if w.targetsMatch() {
		t.Fatal("the test did not change the source")
	}
	n := w.replaceWorker()
	st := n.do(guestlink.Command{Op: guestlink.OpCompare, Planned: n.planned()})
	if st.Error != "" || !n.targetsMatch() {
		t.Fatalf("compare on the new worker: %+v", st)
	}
	// three blocks changed in 12: the first copy is not made again
	if st.Report.Bytes != 3*B {
		t.Fatalf("the compare sent %d bytes, want the 3 blocks that changed (%d)", st.Report.Bytes, 3*B)
	}
	// the stream carries on from here as before
	n.editSource(n.srcBoot, 1, 21)
	n.tracker.mark(0, 1)
	if st := n.do(guestlink.Command{Op: guestlink.OpPass, Planned: n.planned()}); st.Error != "" || !n.targetsMatch() {
		t.Fatalf("pass after the take-over: %+v", st)
	}
}

// restartAgent ends the agent and starts another on the same system, as a restart of the service does: the new one holds no
// state.
func (w *world) restartAgent() {
	w.t.Helper()
	w.stop()
	<-w.wait
	time.Sleep(300 * time.Millisecond) // the worker sees the old control link end before the new one arrives
	w.start()
}

// After a restart the tracker still holds the generation of the last pass the worker confirmed, so the first pass sends what
// was marked since then and not every block ever marked (#644).
func TestARestartedAgentsFirstPassStartsFromTheLastConfirmedGeneration(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 2, 61)
	w.tracker.mark(0, 2)
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" {
		t.Fatalf("pass: %+v", st)
	}
	confirmed := w.tracker.confirmed
	if confirmed == 0 {
		t.Fatal("the confirmed pass was not kept with the tracker")
	}
	w.restartAgent()
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" {
		t.Fatalf("pass after the restart: %+v", st)
	}
	if got := w.tracker.passes; len(got) != 2 || got[1] != confirmed {
		t.Fatalf("the passes were given confirmed generations %v, want the second to be %d", got, confirmed)
	}
}

// A first copy starts the move's record again: what an earlier move left with a pinned tracker must not narrow its passes.
func TestAFirstCopyForgetsTheConfirmedGenerationOfAnEarlierMove(t *testing.T) {
	w := newWorld(t, true)
	w.tracker.confirmed = 77
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	if w.tracker.confirmed != 0 {
		t.Fatalf("confirmed %d after a first copy", w.tracker.confirmed)
	}
	if st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()}); st.Error != "" {
		t.Fatalf("pass: %+v", st)
	}
	if got := w.tracker.passes; len(got) != 1 || got[0] != 0 {
		t.Fatalf("the first pass was given confirmed generation %v", got)
	}
}

// The free space of a filesystem holds what deleted files left. The first copy sent it as zeros, so a compare finds it
// different from the worker's copy; it is not sent, because nothing reads it (#644).
func TestACompareDoesNotSendTheFreeSpaceOfAFilesystem(t *testing.T) {
	for _, withTracker := range []bool{true, false} {
		w := newWorld(t, withTracker)
		w.cfg.Mapper = usedMapper{used: []guestcopy.Extent{{Offset: 0, Length: 4 * B}}}
		w.cfg.Disks = func() ([]guestcopy.Disk, error) {
			return []guestcopy.Disk{
				{Name: "vdb", Path: w.srcData, Size: 4 * B, Major: 8, Minor: 16},
				{Name: "vda", Path: w.srcBoot, Size: 8 * B, Major: 8, Minor: 0, Parts: []guestcopy.Partition{{Start: 0, Length: 8 * B, FSType: "ext4", Mount: "/"}}},
			}, nil
		}
		w.start()
		w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
		w.editSource(w.srcBoot, 6, 44)
		w.editSource(w.srcBoot, 7, 45)
		st := w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
		if st.Error != "" || st.Report.Bytes != 0 {
			t.Fatalf("tracker %v: the compare sent %d bytes of free space: %+v", withTracker, st.Report.Bytes, st)
		}
		w.editSource(w.srcBoot, 1, 46)
		st = w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
		if st.Report.Bytes != B {
			t.Fatalf("tracker %v: the compare sent %d bytes, want the one used block that differs", withTracker, st.Report.Bytes)
		}
	}
}

// The worker replaces each disk's confirmed bytes with its own running total, so what the last pass sent has a field of its
// own that reaches the move unchanged (#643).
func TestAPassAndACompareReportWhatTheyEachSentBesideTheWorkersRunningTotal(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	w.editSource(w.srcBoot, 2, 61)
	w.tracker.mark(0, 2)
	st := w.do(guestlink.Command{Op: guestlink.OpPass, Planned: w.planned()})
	if st.Error != "" || st.Report.Disks[0].Sent != B || st.Report.Disks[1].Sent != 0 {
		t.Fatalf("pass: %+v", st)
	}
	if st.Report.Disks[0].BytesCopied < 8*B {
		t.Fatalf("the worker's running total went missing: %+v", st.Report.Disks[0])
	}
	w.editSource(w.srcData, 1, 62)
	w.tracker.stamp(1, 1)
	st = w.do(guestlink.Command{Op: guestlink.OpCompare, Planned: w.planned()})
	if st.Error != "" || st.Report.Disks[0].Sent != 0 || st.Report.Disks[1].Sent != B {
		t.Fatalf("compare: %+v", st.Report.Disks)
	}
}

func TestACheckCommandReportsTheSystemsFactsAndTouchesNoDisk(t *testing.T) {
	w := newWorld(t, true)
	w.cfg.System = func() guestlink.SystemFacts {
		return guestlink.SystemFacts{Kernel: "3.10.0", NoTracker: "kernel 3.10 is older than 5.14", HungTaskPanic: true,
			Unfreezable: []guestlink.Unfreezable{{Path: "/data", FSType: "zfs"}}}
	}
	w.start()
	st := w.do(guestlink.Command{Op: guestlink.OpCheck})
	f := st.Report.System
	if st.Error != "" || f == nil || f.Kernel != "3.10.0" || !f.HungTaskPanic || len(f.Unfreezable) != 1 || f.NoTracker == "" {
		t.Fatalf("status %+v", st)
	}
	if boot, _ := os.ReadFile(w.dstBoot); boot[0] != 0xEE {
		t.Fatal("a check wrote to the target")
	}
}

func TestACheckCommandOnAnAgentThatCannotReadTheSystemFails(t *testing.T) {
	w := newWorld(t, true)
	w.start()
	if st := w.do(guestlink.Command{Op: guestlink.OpCheck}); st.Error == "" || st.Report.System != nil {
		t.Fatalf("status %+v", st)
	}
}

type countMapper struct{ calls int }

func (m *countMapper) Used(guestcopy.Partition) ([]guestcopy.Extent, error) {
	m.calls++
	return []guestcopy.Extent{{Offset: 0, Length: 4 * B}}, nil
}

func TestTheFinalPassListsWithTheMapperOfAFrozenFilesystem(t *testing.T) {
	w := newWorld(t, false)
	running, frozen := &countMapper{}, &countMapper{}
	w.cfg.Mapper, w.cfg.FinalMapper = running, frozen
	w.cfg.Disks = func() ([]guestcopy.Disk, error) {
		return []guestcopy.Disk{
			{Name: "vdb", Path: w.srcData, Size: 4 * B, Major: 8, Minor: 16},
			{Name: "vda", Path: w.srcBoot, Size: 8 * B, Major: 8, Minor: 0, Parts: []guestcopy.Partition{{Start: 0, Length: 8 * B, FSType: "ext4", Mount: "/"}}},
		}, nil
	}
	w.start()
	w.do(guestlink.Command{Op: guestlink.OpFirstCopy, Planned: w.planned()})
	before := running.calls
	st := w.do(guestlink.Command{Op: guestlink.OpStop, Planned: w.planned(),
		Stop: &guestlink.StopSettings{Fence: true, Quiesce: true, WatchdogSeconds: 60}})
	if st.Error != "" || frozen.calls == 0 || running.calls != before {
		t.Fatalf("status %+v; frozen mapper called %d times, running mapper %d times during the stop", st, frozen.calls, running.calls-before)
	}
}
