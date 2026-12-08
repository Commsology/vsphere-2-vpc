package guestwin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// StateFile is the agent's saved state in its data folder.
const StateFile = "state.json"

// Position says how much of the session's files the agent has consumed: the file, and how many events of it (every event
// the file holds counts, whatever its kind).
type Position struct {
	File   string `json:"file"`
	Events uint64 `json:"events"`
}

// Losses are the session's counts of events and buffers it dropped. Any increase between two passes makes the pass a
// checksum compare.
type Losses struct {
	Events   uint32 `json:"events"`
	Buffers  uint32 `json:"buffers"`
	RealTime uint32 `json:"real_time"`
}

// Run is a run of equal stamps.
type Run struct {
	Stamp byte   `json:"s"`
	Count uint64 `json:"n"`
}

// DiskState is one disk's saved stamps.
type DiskState struct {
	Number    uint32 `json:"number"`
	Size      uint64 `json:"size"`
	Untrusted bool   `json:"untrusted,omitempty"`
	Stamps    []Run  `json:"stamps"`
}

// State is everything the agent keeps between runs. A restarted agent resumes the session's files at Position with these
// stamps, so what it marked before it stopped is not lost.
type State struct {
	Gen         byte         `json:"gen"`
	ClosedUpTo  int64        `json:"closed_up_to"`
	Position    Position     `json:"position"`
	Baseline    Losses       `json:"baseline"`
	Lost        bool         `json:"lost,omitempty"` // events were lost while the agent was away; the next pass compares
	Disks       []DiskState  `json:"disks"`
	Checkpoints []Checkpoint `json:"usn,omitempty"`
}

// Export copies the stamps and the generation into a State. Position, Baseline and Lost are the caller's.
func (c *Core) Export() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := State{Gen: c.gen, ClosedUpTo: c.closedUpTo}
	for i, d := range c.disks {
		st.Disks = append(st.Disks, DiskState{Number: d.Number, Size: d.Size, Untrusted: c.untrusted[i], Stamps: encode(c.stamps[i])})
	}
	return st
}

// Restore loads stamps saved by Export. A disk that is new, gone or of another size starts again with nothing marked, and
// Restore returns true: that disk needs a checksum compare, which copies new space whole (spec 6).
func (c *Core) Restore(st State) (mismatch bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st.Gen != 0 {
		c.gen = st.Gen
	}
	c.closedUpTo = st.ClosedUpTo
	mismatch = len(st.Disks) != len(c.disks)
	for i, d := range c.disks {
		var saved *DiskState
		for j := range st.Disks {
			if st.Disks[j].Number == d.Number {
				saved = &st.Disks[j]
			}
		}
		if saved == nil || saved.Size != d.Size {
			mismatch = true
			continue
		}
		stamps, ok := decode(saved.Stamps, uint64(len(c.stamps[i])))
		if !ok {
			mismatch = true
			continue
		}
		c.stamps[i] = stamps
		c.untrusted[i] = saved.Untrusted
	}
	return mismatch
}

func encode(stamps []byte) []Run {
	var runs []Run
	for _, s := range stamps {
		if n := len(runs); n > 0 && runs[n-1].Stamp == s {
			runs[n-1].Count++
			continue
		}
		runs = append(runs, Run{Stamp: s, Count: 1})
	}
	return runs
}

func decode(runs []Run, blocks uint64) ([]byte, bool) {
	out := make([]byte, 0, blocks)
	for _, r := range runs {
		if uint64(len(out))+r.Count > blocks {
			return nil, false
		}
		for range r.Count {
			out = append(out, r.Stamp)
		}
	}
	return out, uint64(len(out)) == blocks
}

// SaveState writes the state through a temporary file, so a crash leaves the old state or the new one, never half.
func SaveState(dir string, st State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, StateFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, StateFile))
}

// LoadState reads the saved state; ok is false when there is none.
func LoadState(dir string) (st State, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, StateFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	return st, true, json.Unmarshal(b, &st)
}
