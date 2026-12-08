//go:build linux

package guestcompare

import "testing"

func TestWithLowIOPriorityLowersItInsideAndRestoresItAfter(t *testing.T) {
	before, err := ioprioGet()
	if err != nil {
		t.Skip("ioprio_get is not allowed here:", err)
	}
	var inside int
	err = WithLowIOPriority(func() error {
		inside, err = ioprioGet()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if inside != lowPriority {
		t.Fatalf("inside: %#x, want %#x", inside, lowPriority)
	}
	if after, _ := ioprioGet(); after == lowPriority && before != lowPriority {
		t.Fatalf("priority stayed low after the call: %#x", after)
	}
}
