package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

type releaseLog struct {
	moves.Mover
	mu  *sync.Mutex
	ids *[]string
}

func (r releaseLog) Release(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.ids = append(*r.ids, id)
	return nil
}

func keptRecord(id, status string, deleteAt time.Time) store.Record {
	p := testPlan("a", "vm-1", "", 1)
	p.Target.Kind = plan.TargetBareMetal
	return store.Record{ID: id, Plan: p, Outcome: store.Outcome{Status: status},
		BareMetal: &store.BareMetalRecord{FailedAt: deleteAt.Add(-2 * time.Hour), DeleteAt: deleteAt}}
}

// A v2vd that starts after a kept server's time has passed deletes it at once; one that starts before leaves it, and
// deletes it at its time. A move that succeeded is never released, whatever its record holds.
func TestSweepKeptReleasesOnlyDueFailedServersAndSurvivesARestart(t *testing.T) {
	h := setup(t, 0)
	due := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, rec := range []store.Record{keptRecord("due", store.StatusFellBack, due), keptRecord("later", store.StatusFellBack, due.Add(time.Hour)),
		keptRecord("ok", store.StatusSucceeded, due.Add(-time.Hour))} {
		if err := h.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var released []string
	d := h.deps
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) moves.Mover { return releaseLog{h.fm, &mu, &released} }
	clock := due.Add(-time.Minute)
	newRunner := func() *Runner {
		r := New(context.Background(), Config{Moves: d, DataDir: h.dir, Now: func() time.Time { return clock }})
		t.Cleanup(func() { r.Terminate(); r.Wait() })
		return r
	}
	r := newRunner()
	r.SweepKept()
	if len(released) != 0 {
		t.Fatalf("released early: %v", released)
	}
	// v2vd restarts after the time has passed: a new runner, the same records
	clock = due.Add(30 * time.Minute)
	r = newRunner()
	r.SweepKept()
	if strings.Join(released, ",") != "due" {
		t.Fatalf("released %v, want only due", released)
	}
}

func TestKeepSweepingSweepsAtStartAndAgain(t *testing.T) {
	h := setup(t, 0)
	due := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var released []string
	d := h.deps
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) moves.Mover { return releaseLog{h.fm, &mu, &released} }
	r := New(context.Background(), Config{Moves: d, DataDir: h.dir, Now: func() time.Time { return due }})
	t.Cleanup(func() { r.Terminate(); r.Wait() })
	if err := h.st.SaveRecord(keptRecord("one", store.StatusFellBack, due)); err != nil {
		t.Fatal(err)
	}
	r.KeepSweeping(10 * time.Millisecond)
	waitFor := func(n int) {
		t.Helper()
		for i := 0; i < 500; i++ {
			mu.Lock()
			got := len(released)
			mu.Unlock()
			if got >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("released %v, want %d", released, n)
	}
	waitFor(1)
	if err := h.st.SaveRecord(keptRecord("two", store.StatusFellBack, due)); err != nil {
		t.Fatal(err)
	}
	waitFor(2)
}
