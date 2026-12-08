//go:build !linux

package guesttrack

import (
	"errors"
	"strings"
	"testing"
)

func TestTheTrackerSaysPlainlyThatItNeedsLinux(t *testing.T) {
	k := NewKernel()
	if _, err := k.Attach("x", Layout{}, nil); !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "not supported on this system") {
		t.Fatalf("Attach err = %v", err)
	}
	if _, err := k.Resume("x"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("Resume err = %v", err)
	}
	if err := k.Remove("x"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("Remove err = %v", err)
	}
}

func TestStartOnASystemThatIsNotLinuxFallsBackToCompareOnly(t *testing.T) {
	cfg := config(t, NewKernel(), &ledgerRecorder{})
	tr, mode := Start(cfg)
	if tr != nil || mode.Kind != CompareOnly || !strings.Contains(mode.Warning, "not supported on this system") {
		t.Fatalf("tracker %v mode %+v", tr, mode)
	}
}
