package sources

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReachabilityIsCheckedInParallelAndKeptFor30Seconds(t *testing.T) {
	srcs := []Source{{Name: "a", Address: "https://a.example"}, {Name: "b", Address: "https://b.example"}, {Name: "c", Address: "https://c.example"}}
	var started sync.WaitGroup
	started.Add(len(srcs))
	var calls atomic.Int32
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := &Checker{
		Now: func() time.Time { return now },
		Check: func(ctx context.Context, s Source) error {
			calls.Add(1)
			started.Done()
			started.Wait() // returns only when every check has started, so a check in series would never end
			if s.Name == "b" {
				return errors.New("b does not answer")
			}
			return nil
		},
	}
	done := make(chan map[string]Reach)
	go func() { done <- c.Status(context.Background(), srcs) }()
	var got map[string]Reach
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the checks did not run in parallel")
	}
	if !got["a"].Reachable || got["b"].Reachable || got["b"].Problem != "b does not answer" || !got["c"].CheckedAt.Equal(now) {
		t.Fatalf("%+v", got)
	}
	started.Add(len(srcs))
	now = now.Add(29 * time.Second)
	got = c.Status(context.Background(), srcs)
	if calls.Load() != 3 || !got["a"].CheckedAt.Equal(now.Add(-29*time.Second)) {
		t.Fatalf("a second call within 30 seconds checked again: %d calls", calls.Load())
	}
	now = now.Add(2 * time.Second)
	got = c.Status(context.Background(), srcs)
	if calls.Load() != 6 || !got["a"].CheckedAt.Equal(now) {
		t.Fatalf("a call after 30 seconds did not check again: %d calls", calls.Load())
	}
}

func TestReachabilityOfASourceWhoseAddressChangedIsCheckedAgain(t *testing.T) {
	var calls atomic.Int32
	c := &Checker{Now: time.Now, Check: func(context.Context, Source) error { calls.Add(1); return nil }}
	c.Status(context.Background(), []Source{{Name: "a", Address: "https://a.example"}})
	c.Status(context.Background(), []Source{{Name: "a", Address: "https://a2.example"}})
	if calls.Load() != 2 {
		t.Fatalf("%d", calls.Load())
	}
}

// One caller leaving must not record every source as down for 30 seconds: the shared check does not end with the call.
func TestACancelledCallStillRecordsTheRealAnswers(t *testing.T) {
	c := &Checker{Now: time.Now, Check: func(ctx context.Context, s Source) error { return ctx.Err() }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := c.Status(ctx, []Source{{Name: "a", Address: "https://a.example"}})
	if !got["a"].Reachable {
		t.Fatalf("%+v", got)
	}
}
