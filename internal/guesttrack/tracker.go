package guesttrack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
)

// DefaultPinDir is where the tracker's objects are pinned in the BPF filesystem. They keep marking writes after the
// agent exits (kernels 5.14 and later, tested in S-515 L1).
const DefaultPinDir = "/sys/fs/bpf/v2v-guest"

// PinNames are the files the kernel code pins in the pin folder: the four maps, both programs and both attachments.
var PinNames = []string{"disks", "gen", "marks", "stats", "prog_a", "prog_b", "link_a", "link_b"}

// ErrNoTracker is returned by Kernel.Resume when nothing is pinned.
var ErrNoTracker = errors.New("no tracker is pinned")

// Disk is one whole disk to track. Dev is the kernel's number for it (DevNumber of its major and minor).
type Disk struct {
	Name string
	Dev  uint32
	Size uint64
}

// Kernel loads, finds and removes the tracker in the kernel. The Linux implementation uses github.com/cilium/ebpf; tests
// use a fake.
type Kernel interface {
	// Attach loads both programs, pins every object in PinNames under pinDir and attaches the programs.
	Attach(pinDir string, layout Layout, disks []Disk) (Session, error)
	// Resume opens what an earlier agent pinned. It returns ErrNoTracker when nothing is pinned.
	Resume(pinDir string) (Session, error)
	// Remove unpins everything under pinDir, which detaches the programs once nothing else holds them.
	Remove(pinDir string) error
}

// Session is an open tracker.
type Session interface {
	// Disks are the disks the pinned tracker was set up for.
	Disks() []Disk
	Generation() (byte, error)
	SetGeneration(byte) error
	// Misses are the recursion_misses counters of program a and program b.
	Misses() ([2]uint64, error)
	// MissBaseline is the pair of counters last handled by a pass. It is stored in the pinned stats map so that a
	// restarted agent sees misses counted while it was away.
	MissBaseline() ([2]uint64, error)
	SetMissBaseline([2]uint64) error
	// Confirmed is the generation of the last pass the worker confirmed, kept in the pinned stats map so that a restarted agent
	// carries on from it; 0 when none was.
	Confirmed() (byte, error)
	SetConfirmed(byte) error
	Stamps(DiskExtent) ([]byte, error)
	// Close releases this process's descriptors. The pinned objects keep tracking.
	Close() error
}

// Config says what to track and how to reach the system.
type Config struct {
	PinDir   string
	Disks    []Disk
	Kernel   Kernel
	Record   func(guestinstall.Object) error // adds an object to the install ledger
	ReadFile func(string) ([]byte, error)    // reads the kernel release and the lockdown file
}

// Tracker finds the blocks that changed since the last confirmed pass.
type Tracker struct {
	s      Session
	layout Layout
}

// Pass is one raise of the generation.
type Pass struct {
	// Gen is the generation the pass raised to.
	Gen byte
	// Confirmed is the generation of the last pass the worker confirmed, as given to Tracker.Pass.
	Confirmed byte
	// ForceCompare is true when a program was skipped since the last pass: the stamps cannot be trusted, so this pass
	// must compare every block (D273).
	ForceCompare bool
}

// Start picks the mode and, on a system that supports it, loads the tracker or finds the one an earlier agent pinned. It
// returns a nil Tracker with a warning for the plan when the system is compare-only or the kernel refuses the programs.
func Start(cfg Config) (*Tracker, Mode) {
	release, _ := cfg.ReadFile(KernelReleasePath)
	lockdown, _ := cfg.ReadFile(LockdownPath)
	mode := SelectMode(string(release), string(lockdown))
	if mode.Kind != TrackWithBPF {
		return nil, mode
	}
	t, err := open(cfg)
	if err != nil {
		return nil, Mode{CompareOnly, "the eBPF tracker could not be started (" + err.Error() + "), so changes are found by comparing every block"}
	}
	return t, mode
}

func open(cfg Config) (*Tracker, error) {
	sizes := make([]uint64, len(cfg.Disks))
	for i, d := range cfg.Disks {
		sizes[i] = d.Size
	}
	layout := NewLayout(sizes)
	s, err := cfg.Kernel.Resume(cfg.PinDir)
	switch {
	case err == nil && sameDisks(s.Disks(), cfg.Disks):
		return &Tracker{s: s, layout: layout}, nil
	case err == nil:
		s.Close()
		if err := cfg.Kernel.Remove(cfg.PinDir); err != nil {
			return nil, err
		}
	case !errors.Is(err, ErrNoTracker):
		return nil, err
	}
	if err := recordPins(cfg); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.PinDir, 0o700); err != nil {
		return nil, err
	}
	if s, err = cfg.Kernel.Attach(cfg.PinDir, layout, cfg.Disks); err != nil {
		return nil, err
	}
	t := &Tracker{s: s, layout: layout}
	m, err := s.Misses()
	if err == nil {
		err = s.SetMissBaseline(m)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return t, nil
}

// sameDisks compares what the kernel can store: the device number and the number of blocks. Names live only in the agent.
func sameDisks(a, b []Disk) bool {
	return slices.EqualFunc(a, b, func(x, y Disk) bool { return x.Dev == y.Dev && blocks(x.Size) == blocks(y.Size) })
}

func blocks(size uint64) uint64 { return (size + BlockSize - 1) / BlockSize }

// recordPins puts the pin folder and every pin in the install ledger before they exist, folder first so that uninstall
// removes it last, so a failed attach leaves nothing that uninstall does not know.
func recordPins(cfg Config) error {
	if err := cfg.Record(guestinstall.Object{Kind: "dir", Path: cfg.PinDir}); err != nil {
		return err
	}
	for _, n := range PinNames {
		if err := cfg.Record(guestinstall.Object{Kind: "file", Path: filepath.Join(cfg.PinDir, n)}); err != nil {
			return err
		}
	}
	return nil
}

// Generation is the generation the kernel programs are stamping with now.
func (t *Tracker) Generation() (byte, error) { return t.s.Generation() }

// Pass raises the generation by one and reads the miss counters. confirmed is the generation of the last pass the worker
// confirmed, or 0 when there is none. Call Changed for each disk afterwards.
func (t *Tracker) Pass(confirmed byte) (Pass, error) {
	cur, err := t.s.Generation()
	if err != nil {
		return Pass{}, err
	}
	next := Next(cur)
	if err := t.s.SetGeneration(next); err != nil {
		return Pass{}, fmt.Errorf("raise the generation: %w", err)
	}
	// Read the counters after the raise and before any scan: a skipped run seen here is covered by this pass's compare.
	now, err := t.s.Misses()
	if err != nil {
		return Pass{}, err
	}
	base, err := t.s.MissBaseline()
	if err != nil {
		return Pass{}, err
	}
	p := Pass{Gen: next, Confirmed: confirmed, ForceCompare: now != base}
	return p, t.s.SetMissBaseline(now)
}

// Confirmed is the generation of the last pass the worker confirmed, as an earlier agent left it; 0 when none was.
func (t *Tracker) Confirmed() (byte, error) { return t.s.Confirmed() }

// SetConfirmed keeps the generation of a pass the worker confirmed. Zero says nothing is confirmed, as a first copy does.
func (t *Tracker) SetConfirmed(g byte) error { return t.s.SetConfirmed(g) }

// Changed returns the blocks of disk i (the index in Config.Disks) that the pass must copy.
func (t *Tracker) Changed(p Pass, i int) ([]Range, error) {
	if i < 0 || i >= len(t.layout.Disks) {
		return nil, fmt.Errorf("no tracked disk %d", i)
	}
	stamps, err := t.s.Stamps(t.layout.Disks[i])
	if err != nil {
		return nil, err
	}
	return Ranges(stamps, p.Confirmed, p.Gen), nil
}

// Dirty is how many bytes of disk i the programs have stamped with the current generation: what was written since the last pass
// raised it, which the next pass will send. Older stamps belong to passes already made.
func (t *Tracker) Dirty(i int) (uint64, error) {
	if i < 0 || i >= len(t.layout.Disks) {
		return 0, fmt.Errorf("no tracked disk %d", i)
	}
	cur, err := t.s.Generation()
	if err != nil {
		return 0, err
	}
	stamps, err := t.s.Stamps(t.layout.Disks[i])
	if err != nil {
		return 0, err
	}
	var n uint64
	for _, s := range stamps {
		if s == cur {
			n++
		}
	}
	return n * BlockSize, nil
}

// Marked says whether block of disk i is one the next pass would copy, as the tracker stands now: its stamp lies in the
// window that follows the last pass the worker confirmed (confirmed, 0 when none). The compare asks it of a block whose
// content differs from the worker's, because a difference the tracker never marked means it missed a write. It reads the
// stamp of that one block, so it is cheap to ask for each of many blocks.
func (t *Tracker) Marked(i int, block uint64, confirmed byte) (bool, error) {
	if i < 0 || i >= len(t.layout.Disks) {
		return false, fmt.Errorf("no tracked disk %d", i)
	}
	d := t.layout.Disks[i]
	if block >= d.Blocks {
		return false, fmt.Errorf("block %d is past the end of tracked disk %d (%d blocks)", block, i, d.Blocks)
	}
	cur, err := t.s.Generation()
	if err != nil {
		return false, err
	}
	stamps, err := t.s.Stamps(DiskExtent{Base: d.Base + block, Blocks: 1})
	if err != nil {
		return false, err
	}
	return Selected(stamps[0], confirmed, Next(cur)), nil
}

// Close releases the agent's descriptors and leaves the pinned tracker running.
func (t *Tracker) Close() error { return t.s.Close() }

// SystemConfig is the Config for the running system: the real kernel, the real files, and the install ledger of o. The
// pin folder is DefaultPinDir.
func SystemConfig(o guestinstall.Options, disks []Disk) Config {
	return Config{
		PinDir:   DefaultPinDir,
		Disks:    disks,
		Kernel:   NewKernel(),
		Record:   func(obj guestinstall.Object) error { return guestinstall.Record(o, obj) },
		ReadFile: os.ReadFile,
	}
}
