package guesttrack

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/features"
	"github.com/cilium/ebpf/link"
)

const (
	maxDisks      = 8  // MAXD in bpf/trk.bpf.c
	baselineSlotA = 14 // slots of the stats map the agent writes
	baselineSlotB = 15
	confirmedSlot = 13
)

// diskRecord is struct disk in bpf/trk.bpf.c.
type diskRecord struct {
	Dev     uint32
	Used    uint32
	Base    uint64
	Nblocks uint64
}

type kernel struct{}

// NewKernel returns the Linux implementation of Kernel, built on github.com/cilium/ebpf.
func NewKernel() Kernel { return kernel{} }

func (kernel) Attach(pinDir string, layout Layout, disks []Disk) (Session, error) {
	if len(disks) == 0 || len(disks) > maxDisks {
		return nil, fmt.Errorf("the tracker follows 1 to %d disks, not %d", maxDisks, len(disks))
	}
	if err := features.HaveProgramHelper(ebpf.TracePoint, asm.FnLoop); err != nil {
		return nil, fmt.Errorf("this kernel has no bpf_loop helper (%w)", err)
	}
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(Object))
	if err != nil {
		return nil, err
	}
	spec.Maps["marks"].MaxEntries = max(layout.Pages(), 1)
	for _, name := range []string{"disks", "gen", "marks", "stats"} {
		spec.Maps[name].Pinning = ebpf.PinByName
	}
	coll, err := ebpf.NewCollectionWithOptions(spec, ebpf.CollectionOptions{Maps: ebpf.MapOptions{PinPath: pinDir}})
	if err != nil {
		return nil, fmt.Errorf("load the tracker: %w", err)
	}
	s := &session{maps: coll.Maps, progs: [2]*ebpf.Program{coll.Programs["on_rq_a"], coll.Programs["on_rq_b"]}}
	if err := s.start(pinDir, layout, disks); err != nil {
		s.Close()
		_ = kernel{}.Remove(pinDir)
		return nil, err
	}
	return s, nil
}

func (s *session) start(pinDir string, layout Layout, disks []Disk) error {
	for i, d := range disks {
		e := layout.Disks[i]
		k := uint32(i)
		if err := s.maps["disks"].Update(&k, &diskRecord{Dev: d.Dev, Used: 1, Base: e.Base, Nblocks: e.Blocks}, ebpf.UpdateAny); err != nil {
			return err
		}
	}
	if err := s.SetGeneration(1); err != nil {
		return err
	}
	for i, name := range []string{"a", "b"} {
		if err := s.progs[i].Pin(filepath.Join(pinDir, "prog_"+name)); err != nil {
			return err
		}
		l, err := link.AttachTracing(link.TracingOptions{Program: s.progs[i]})
		if err != nil {
			return fmt.Errorf("attach program %s: %w", name, err)
		}
		err = l.Pin(filepath.Join(pinDir, "link_"+name))
		l.Close() // the pin keeps the attachment
		if err != nil {
			return err
		}
	}
	return nil
}

func (kernel) Resume(pinDir string) (Session, error) {
	present := 0
	for _, n := range PinNames {
		if _, err := os.Stat(filepath.Join(pinDir, n)); err == nil {
			present++
		}
	}
	if present == 0 {
		return nil, ErrNoTracker
	}
	if present != len(PinNames) {
		// An earlier attach died half way: it tracks nothing reliable, so start again.
		if err := (kernel{}).Remove(pinDir); err != nil {
			return nil, err
		}
		return nil, ErrNoTracker
	}
	s := &session{maps: map[string]*ebpf.Map{}}
	for _, n := range []string{"disks", "gen", "marks", "stats"} {
		m, err := ebpf.LoadPinnedMap(filepath.Join(pinDir, n), nil)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.maps[n] = m
	}
	for i, n := range []string{"prog_a", "prog_b"} {
		p, err := ebpf.LoadPinnedProgram(filepath.Join(pinDir, n), nil)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.progs[i] = p
	}
	return s, nil
}

func (kernel) Remove(pinDir string) error {
	for _, n := range PinNames {
		if err := os.Remove(filepath.Join(pinDir, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

type session struct {
	maps  map[string]*ebpf.Map
	progs [2]*ebpf.Program
}

func (s *session) Disks() []Disk {
	var out []Disk
	for i := uint32(0); i < maxDisks; i++ {
		var r diskRecord
		if err := s.maps["disks"].Lookup(&i, &r); err != nil || r.Used == 0 {
			break
		}
		out = append(out, Disk{Dev: r.Dev, Size: r.Nblocks * BlockSize})
	}
	return out
}

func (s *session) Generation() (byte, error) {
	var k, g uint32
	if err := s.maps["gen"].Lookup(&k, &g); err != nil {
		return 0, err
	}
	return byte(g), nil
}

func (s *session) SetGeneration(g byte) error {
	var k uint32
	v := uint32(g)
	return s.maps["gen"].Update(&k, &v, ebpf.UpdateAny)
}

func (s *session) Misses() ([2]uint64, error) {
	var out [2]uint64
	for i, p := range s.progs {
		st, err := p.Stats()
		if err != nil {
			return out, fmt.Errorf("read the miss counter: %w", err)
		}
		out[i] = st.RecursionMisses
	}
	return out, nil
}

func (s *session) MissBaseline() ([2]uint64, error) {
	var out [2]uint64
	for i, slot := range []uint32{baselineSlotA, baselineSlotB} {
		if err := s.maps["stats"].Lookup(&slot, &out[i]); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s *session) SetMissBaseline(b [2]uint64) error {
	for i, slot := range []uint32{baselineSlotA, baselineSlotB} {
		if err := s.maps["stats"].Update(&slot, &b[i], ebpf.UpdateAny); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Confirmed() (byte, error) {
	var v uint64
	slot := uint32(confirmedSlot)
	if err := s.maps["stats"].Lookup(&slot, &v); err != nil {
		return 0, err
	}
	return byte(v), nil
}

func (s *session) SetConfirmed(g byte) error {
	slot, v := uint32(confirmedSlot), uint64(g)
	return s.maps["stats"].Update(&slot, &v, ebpf.UpdateAny)
}

func (s *session) Stamps(e DiskExtent) ([]byte, error) {
	out := make([]byte, 0, e.Blocks)
	var page [PageEntries]byte
	for at, end := e.Base, e.Base+e.Blocks; at < end; {
		k := uint32(at / PageEntries)
		if err := s.maps["marks"].Lookup(&k, &page); err != nil {
			return nil, fmt.Errorf("read the stamps: %w", err)
		}
		from := at % PageEntries
		to := min(uint64(PageEntries), from+(end-at))
		out = append(out, page[from:to]...)
		at += to - from
	}
	return out, nil
}

func (s *session) Close() error {
	var errs []error
	for _, m := range s.maps {
		errs = append(errs, m.Close())
	}
	for _, p := range s.progs {
		if p != nil {
			errs = append(errs, p.Close())
		}
	}
	return errors.Join(errs...)
}
