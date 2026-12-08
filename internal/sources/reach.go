package sources

import (
	"context"
	"sync"
	"time"
)

// ReachTTL is how long a reachability check is kept before the sources list checks again.
const ReachTTL = 30 * time.Second

// CheckTimeout bounds one round of reachability checks.
const CheckTimeout = 10 * time.Second

// Reach is the last reachability check of one source.
type Reach struct {
	Reachable bool
	CheckedAt time.Time
	// Problem is why the check failed. It is the check's own error text, which names a host and port, never a login.
	Problem string
}

// Checker keeps the reachability of each source for ReachTTL and checks the stale ones in parallel. Check must only
// look up the name and open a connection: it never logs in.
type Checker struct {
	Check func(ctx context.Context, s Source) error
	Now   func() time.Time

	mu   sync.Mutex
	last map[string]reachEntry
}

type reachEntry struct {
	address string
	reach   Reach
}

// Status is the reachability of each of srcs, by name. Sources not checked within ReachTTL, or whose address changed,
// are checked now, all at once.
func (c *Checker) Status(ctx context.Context, srcs []Source) map[string]Reach {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]reachEntry{}
	}
	now := c.Now()
	var stale []Source
	for _, s := range srcs {
		e, ok := c.last[s.Name]
		if !ok || e.address != s.Address || now.Sub(e.reach.CheckedAt) >= ReachTTL {
			stale = append(stale, s)
		}
	}
	// The check is shared by every caller that finds the same stale sources, so it must not end when this caller leaves:
	// a cancelled call would otherwise record every source as down for ReachTTL.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CheckTimeout)
	defer cancel()
	results := make([]Reach, len(stale))
	var wg sync.WaitGroup
	for i, s := range stale {
		wg.Add(1)
		go func(i int, s Source) {
			defer wg.Done()
			r := Reach{Reachable: true, CheckedAt: now}
			if err := c.Check(checkCtx, s); err != nil {
				r = Reach{CheckedAt: now, Problem: err.Error()}
			}
			results[i] = r
		}(i, s)
	}
	wg.Wait()
	for i, s := range stale {
		c.last[s.Name] = reachEntry{address: s.Address, reach: results[i]}
	}
	out := make(map[string]Reach, len(srcs))
	for _, s := range srcs {
		out[s.Name] = c.last[s.Name].reach
	}
	return out
}
