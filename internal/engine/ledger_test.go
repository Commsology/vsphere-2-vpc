// Copied from veeam-vpc-restore@14e0e58 internal/engine/ledger_test.go; changed: the ledger saves through a callback that the test reads back.

package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// saved is what the ledger last flushed, standing in for the record on disk.
type saved struct{ l store.Ledger }

func (s *saved) flush(l store.Ledger) error { s.l = l; return nil }

func TestLedgerFlushesPlannedRowBeforeCreate(t *testing.T) {
	var s saved
	l := newLedger(store.Ledger{}, s.flush, time.Now)
	sawPlanned := false
	_, err := l.Create(context.Background(), "instance", "v2v-r1-worker", "worker", func() (string, error) {
		// the create call is running: the saved ledger must already show the row
		got := s.l
		if len(got.Entries) == 1 && got.Entries[0].State == store.EntryPlanned && got.Entries[0].Name == "v2v-r1-worker" && got.Entries[0].ID == "" {
			sawPlanned = true
		}
		return "inst-1", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawPlanned {
		t.Fatal("planned row was not saved before the create call")
	}
	if s.l.Entries[0].State != store.EntryCreated || s.l.Entries[0].ID != "inst-1" {
		t.Fatalf("after create: %+v", s.l.Entries[0])
	}
}

func TestLedgerKeepsPlannedRowWhenCreateFails(t *testing.T) {
	var s saved
	l := newLedger(store.Ledger{}, s.flush, time.Now)
	_, err := l.Create(context.Background(), "volume", "v2v-r1-boot", "", func() (string, error) { return "", errors.New("quota") })
	if err == nil {
		t.Fatal("want error")
	}
	if len(s.l.Entries) != 1 || s.l.Entries[0].State != store.EntryPlanned {
		t.Fatalf("ledger must keep the planned row after a failed create: %+v", s.l)
	}
}

func TestLedgerMarks(t *testing.T) {
	var s saved
	l := newLedger(store.Ledger{}, s.flush, time.Now)
	l.Create(context.Background(), "volume", "v", "", func() (string, error) { return "vol-1", nil })
	l.Mark("volume", "v", store.EntryKept, "part of the target")
	if e, _ := l.Find("volume", "v"); e.State != store.EntryKept || e.Note != "part of the target" {
		t.Fatalf("%+v", e)
	}
	if open := l.Open(); len(open) != 0 {
		t.Fatalf("kept entries are not open: %+v", open)
	}
	l.Create(context.Background(), "key", "k", "", func() (string, error) { return "key-1", nil })
	if open := l.Open(); len(open) != 1 || open[0].Name != "k" {
		t.Fatalf("open: %+v", open)
	}
}
