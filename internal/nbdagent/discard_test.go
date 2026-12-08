package nbdagent

import (
	"reflect"
	"strconv"
	"testing"
)

type span struct{ off, n int64 }

func TestDiscardPastSkipsTheCopiedRangeAndTheLastMiB(t *testing.T) {
	var got []span
	d := func(_ string, off, n int64) error { got = append(got, span{off, n}); return nil }
	size := func(string) (int64, error) { return 10 * mib, nil }
	// a source of 2 MiB + 1 byte is rounded up to 3 MiB; the last MiB is left alone
	if err := discardPast([]string{"/dev/x=" + strconv.Itoa(2*mib+1)}, noCheck, size, d, 4*mib); err != nil {
		t.Fatal(err)
	}
	want := []span{{3 * mib, 4 * mib}, {7 * mib, 2 * mib}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discarded %v, want %v", got, want)
	}
}

func TestDiscardPastNothingToDoWhenSourceFillsTheDrive(t *testing.T) {
	called := false
	d := func(string, int64, int64) error { called = true; return nil }
	size := func(string) (int64, error) { return 10 * mib, nil }
	if err := discardPast([]string{"/dev/x=" + strconv.Itoa(9*mib)}, noCheck, size, d, 4*mib); err != nil || called {
		t.Fatalf("err %v called %v", err, called)
	}
}

func TestDiscardPastRefusesBadSpecsBeforeDiscardingAnything(t *testing.T) {
	called := false
	d := func(string, int64, int64) error { called = true; return nil }
	size := func(string) (int64, error) { return 10 * mib, nil }
	for _, bad := range []string{"/dev/x", "/dev/x=abc", "/dev/x=0", "/dev/x=" + strconv.Itoa(mib-1), "/dev/x=-5", "=5"} {
		if err := discardPast([]string{"/dev/y=" + strconv.Itoa(2*mib), bad}, noCheck, size, d, 4*mib); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if called {
		t.Fatal("discarded before every spec was checked")
	}
	if err := discardPast(nil, noCheck, size, d, 4*mib); err == nil {
		t.Fatal("accepted no drive")
	}
}
