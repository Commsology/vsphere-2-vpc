package guestwin

import (
	"testing"
	"time"
)

func TestFileTimeIsTheWindowsClockOfTheSession(t *testing.T) {
	if got := FileTime(time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("1601 is %d", got)
	}
	if got := FileTime(time.Unix(0, 0)); got != 116444736000000000 {
		t.Fatalf("the Unix epoch is %d", got)
	}
	if got := FileTime(time.Unix(1, 200)); got != 116444736000000000+10_000_000+2 {
		t.Fatalf("%d", got)
	}
}
