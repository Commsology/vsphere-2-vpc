// Copied from veeam-vpc-restore@14e0e58 internal/vpc/vpc_test.go; changed: none.

package vpc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitForReturnsWhenDone(t *testing.T) {
	n := 0
	err := WaitFor(context.Background(), time.Second, time.Millisecond, "thing", func() (bool, error) {
		n++
		return n == 3, nil
	})
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestWaitForTimesOut(t *testing.T) {
	err := WaitFor(context.Background(), 20*time.Millisecond, time.Millisecond, "the worker to start", func() (bool, error) { return false, nil })
	var te *TimeoutError
	if !errors.As(err, &te) || te.What != "the worker to start" {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForStopsOnError(t *testing.T) {
	boom := errors.New("boom")
	err := WaitFor(context.Background(), time.Second, time.Millisecond, "x", func() (bool, error) { return false, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := WaitFor(ctx, time.Second, time.Millisecond, "x", func() (bool, error) { return false, nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestSerialIsFirst20CharsOfAttachmentID(t *testing.T) {
	// the console and boot checks rely on the serial being the first 20 characters of the attachment id (P-05)
	if got := SerialOf("02d7-7ca23cde-a4ef-4e06-bc5b-4e252ef83db6"); got != "02d7-7ca23cde-a4ef-4" {
		t.Fatalf("serial %q", got)
	}
	if got := SerialOf("short"); got != "short" {
		t.Fatalf("short id: %q", got)
	}
}
