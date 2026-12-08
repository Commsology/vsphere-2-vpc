package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// Entry states of a saved batch.
const (
	BatchWaiting   = "waiting"   // not started: its wave or the move limit has not given it a turn
	BatchStarted   = "started"   // a move was started for it; MoveID names it
	BatchFailed    = "failed"    // its start was refused for a reason other than room; Reason says why
	BatchCancelled = "cancelled" // the batch was cancelled before it started
)

// BatchEntry is one move of a saved batch.
type BatchEntry struct {
	Index int       `yaml:"index"`
	Wave  int       `yaml:"wave"`
	Mode  string    `yaml:"mode"`
	Plan  plan.Plan `yaml:"plan"`
	// SourceName is the source the entry's plan was checked against when the batch was made; every wave starts the plan
	// on it. Empty for an OVA entry and a batch saved before sources were named.
	SourceName string `yaml:"sourceName,omitempty"`
	MoveID     string `yaml:"moveID,omitempty"`
	State      string `yaml:"state"`
	// Reason is why a failed entry was not started.
	Reason string `yaml:"reason,omitempty"`
}

// SavedBatch is a batch v2vd runs: its entries with the plans they run, and the state each has reached.
type SavedBatch struct {
	ID        string       `yaml:"id"`
	Created   time.Time    `yaml:"created"`
	StartedBy string       `yaml:"startedBy,omitempty"`
	Entries   []BatchEntry `yaml:"entries"`
	// Switchover is true once a batch switchover was asked for; Cancelled once the batch was cancelled.
	Switchover bool `yaml:"switchover,omitempty"`
	Cancelled  bool `yaml:"cancelled,omitempty"`
}

var batchIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *FileStore) batchPath(id string) (string, error) {
	if !batchIDRE.MatchString(id) {
		return "", fmt.Errorf("batch id %q is not valid", id)
	}
	return filepath.Join(s.dir, "batches", id+".yaml"), nil
}

// SaveBatch keeps a batch in <dir>/batches/<id>.yaml, readable by the owner only. The write is atomic.
func (s *FileStore) SaveBatch(b SavedBatch) error {
	p, err := s.batchPath(b.ID)
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(b)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadBatch reads one saved batch.
func (s *FileStore) LoadBatch(id string) (SavedBatch, error) {
	p, err := s.batchPath(id)
	if err != nil {
		return SavedBatch{}, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return SavedBatch{}, fmt.Errorf("no batch with id %s", id)
	}
	if err != nil {
		return SavedBatch{}, err
	}
	var b SavedBatch
	return b, yaml.Unmarshal(data, &b)
}

// ListBatches lists all saved batches, newest first. A file that is not a batch is skipped.
func (s *FileStore) ListBatches() ([]SavedBatch, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "batches"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SavedBatch
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".yaml")
		if e.IsDir() || !ok {
			continue
		}
		b, err := s.LoadBatch(id)
		if err != nil {
			continue
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}
