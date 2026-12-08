// Copied from veeam-vpc-restore@14e0e58 internal/engine/ledger.go; changed: the ledger lives in the move record and is saved through a callback instead of its own store files; import path.

package engine

import (
	"context"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// ledger is the resource ledger of one move. Every change is saved before the call
// returns, and a resource is written as planned before its create call is made,
// so a crash leaves a row to clean up (spec 6.4).
type ledger struct {
	mu    sync.Mutex
	flush func(store.Ledger) error
	now   func() time.Time
	l     store.Ledger
}

// newLedger starts from the entries a record already holds. flush saves the whole ledger.
func newLedger(start store.Ledger, flush func(store.Ledger) error, now func() time.Time) *ledger {
	return &ledger{flush: flush, now: now, l: store.Ledger{Entries: append([]store.Entry(nil), start.Entries...)}}
}

func (l *ledger) save() error {
	return l.flush(store.Ledger{Entries: append([]store.Entry(nil), l.l.Entries...)})
}

func (l *ledger) indexLocked(typ, name string) int {
	for i, e := range l.l.Entries {
		if e.Type == typ && e.Name == name {
			return i
		}
	}
	return -1
}

// Plan records a resource that is about to be created.
func (l *ledger) Plan(typ, name, note string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := l.indexLocked(typ, name); i >= 0 {
		return nil
	}
	l.l.Entries = append(l.l.Entries, store.Entry{Type: typ, Name: name, State: store.EntryPlanned, Time: l.now().UTC(), Note: note})
	return l.save()
}

// Created records the id the create call returned.
func (l *ledger) Created(typ, name, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := l.indexLocked(typ, name)
	if i < 0 {
		l.l.Entries = append(l.l.Entries, store.Entry{Type: typ, Name: name})
		i = len(l.l.Entries) - 1
	}
	l.l.Entries[i].ID, l.l.Entries[i].State, l.l.Entries[i].Time = id, store.EntryCreated, l.now().UTC()
	return l.save()
}

// Create plans the resource, runs the create call, then records its id. A failed
// create leaves the planned row, so the tidy-up can look for the resource by name.
func (l *ledger) Create(ctx context.Context, typ, name, note string, create func() (string, error)) (string, error) {
	if err := l.Plan(typ, name, note); err != nil {
		return "", err
	}
	id, err := create()
	if err != nil {
		return "", err
	}
	return id, l.Created(typ, name, id)
}

// Mark sets the state and note of an entry.
func (l *ledger) Mark(typ, name, state, note string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := l.indexLocked(typ, name)
	if i < 0 {
		return nil
	}
	l.l.Entries[i].State, l.l.Entries[i].Time = state, l.now().UTC()
	if note != "" {
		l.l.Entries[i].Note = note
	}
	return l.save()
}

// Find returns an entry.
func (l *ledger) Find(typ, name string) (store.Entry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := l.indexLocked(typ, name); i >= 0 {
		return l.l.Entries[i], true
	}
	return store.Entry{}, false
}

// Open lists entries the tidy-up still has to remove: neither deleted nor kept.
func (l *ledger) Open() []store.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []store.Entry
	for _, e := range l.l.Entries {
		if e.State == store.EntryPlanned || e.State == store.EntryCreated || e.State == store.EntryTidyFailed {
			out = append(out, e)
		}
	}
	return out
}
