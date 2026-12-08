package guestcompare

import (
	"io"
	"time"
)

type throttle struct {
	r     io.ReaderAt
	rate  float64 // bytes per second
	now   func() time.Time
	sleep func(time.Duration)
	due   time.Time
}

// newThrottle caps reads from r at mibPerSec on average. A cap of zero or less returns r itself. Time the disk itself
// took counts towards the cap, so a slow disk is not slept on top of.
func newThrottle(r io.ReaderAt, mibPerSec float64, now func() time.Time, sleep func(time.Duration)) io.ReaderAt {
	if mibPerSec <= 0 {
		return r
	}
	return &throttle{r: r, rate: mibPerSec * (1 << 20), now: now, sleep: sleep}
}

func (t *throttle) ReadAt(p []byte, off int64) (int, error) {
	if t.due.IsZero() {
		t.due = t.now()
	}
	n, err := t.r.ReadAt(p, off)
	t.due = t.due.Add(time.Duration(float64(n) / t.rate * float64(time.Second)))
	if wait := t.due.Sub(t.now()); wait > 0 {
		t.sleep(wait)
	}
	return n, err
}
