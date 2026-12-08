package guestcompare

import (
	"bytes"
	"testing"
	"time"
)

type clock struct {
	now   time.Time
	slept time.Duration
}

func (c *clock) Now() time.Time        { return c.now }
func (c *clock) Sleep(d time.Duration) { c.slept += d; c.now = c.now.Add(d) }

func TestTheRateCapSleepsSoReadsAverageTheCap(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	r := newThrottle(bytes.NewReader(make([]byte, 4<<20)), 2, c.Now, c.Sleep) // 2 MiB/s
	buf := make([]byte, 1<<20)
	for i := 0; i < 4; i++ {
		if _, err := r.ReadAt(buf, int64(i)<<20); err != nil {
			t.Fatal(err)
		}
	}
	if c.slept < 1900*time.Millisecond || c.slept > 2100*time.Millisecond {
		t.Fatalf("slept %v for 4 MiB at 2 MiB/s", c.slept)
	}
}

func TestNoCapMeansNoSleep(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	src := bytes.NewReader(make([]byte, 1<<20))
	if r := newThrottle(src, 0, c.Now, c.Sleep); r != any(src) {
		t.Fatal("a zero cap must return the reader itself")
	}
}

func TestASlowDiskIsNotSleptFurther(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	slow := slowReader{c: c, per: time.Second}
	r := newThrottle(slow, 1, c.Now, c.Sleep) // 1 MiB/s, and each MiB takes a second to read
	buf := make([]byte, 1<<20)
	for i := 0; i < 3; i++ {
		_, _ = r.ReadAt(buf, 0)
	}
	if c.slept != 3*time.Second {
		t.Fatalf("only the disk's own time should pass: %v", c.slept)
	}
}

type slowReader struct {
	c   *clock
	per time.Duration
}

func (s slowReader) ReadAt(p []byte, _ int64) (int, error) { s.c.Sleep(s.per); return len(p), nil }
