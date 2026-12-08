package warm

import (
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

const (
	mb = int64(1000 * 1000)
	gb = 1000 * mb
)

var settings = plan.WarmSettings{IntervalMinutes: 60, FinalPassMinutes: 5, MaxCatchUpPasses: 8, StopWaitMinutes: 10}

// tenMBps is a pass that moved 1000 MB in 100 s: 10 MB/s.
var tenMBps = &Pass{Bytes: 1000 * mb, Took: 100 * time.Second}

func TestNoSpeedMakesPassUnlessNothingChanged(t *testing.T) {
	if got := Decide(0, 5*gb, nil, settings); got != MakePass {
		t.Errorf("changed with no speed: got %v, want MakePass", got)
	}
	if got := Decide(0, 0, nil, settings); got != StopAndFinalPass {
		t.Errorf("nothing changed with no speed: got %v, want StopAndFinalPass", got)
	}
}

func TestWithinLimitStops(t *testing.T) {
	if got := Decide(1, 1*gb, tenMBps, settings); got != StopAndFinalPass {
		t.Errorf("got %v, want StopAndFinalPass", got)
	}
}

func TestOverLimitMakesPass(t *testing.T) {
	if got := Decide(1, 10*gb, tenMBps, settings); got != MakePass {
		t.Errorf("got %v, want MakePass", got)
	}
}

func TestEighthPassOverLimitAbandons(t *testing.T) {
	if got := Decide(8, 10*gb, tenMBps, settings); got != Abandon {
		t.Errorf("got %v, want Abandon", got)
	}
	if got := Decide(7, 10*gb, tenMBps, settings); got != MakePass {
		t.Errorf("after 7 passes: got %v, want MakePass", got)
	}
}

func TestCapWithNoKnownSpeedAbandons(t *testing.T) {
	if got := Decide(8, 10*gb, nil, settings); got != Abandon {
		t.Errorf("got %v, want Abandon", got)
	}
}

func TestExactlyAtLimitStops(t *testing.T) {
	// 3000 MB at 10 MB/s is 300 s, exactly 5 minutes.
	if got := Decide(1, 3000*mb, tenMBps, settings); got != StopAndFinalPass {
		t.Errorf("got %v, want StopAndFinalPass", got)
	}
	if got := Decide(1, 3001*mb, tenMBps, settings); got != MakePass {
		t.Errorf("one MB over: got %v, want MakePass", got)
	}
}

func TestNothingChangedStops(t *testing.T) {
	if got := Decide(8, 0, tenMBps, settings); got != StopAndFinalPass {
		t.Errorf("got %v, want StopAndFinalPass", got)
	}
}

func TestPredict(t *testing.T) {
	if d, ok := Predict(1*gb, tenMBps); !ok || d != 100*time.Second {
		t.Errorf("got %v, %v; want 100s, true", d, ok)
	}
	if _, ok := Predict(1*gb, nil); ok {
		t.Error("no last pass: want no speed")
	}
	if _, ok := Predict(1*gb, &Pass{Bytes: 0, Took: time.Second}); ok {
		t.Error("last pass moved nothing: want no speed")
	}
}

// An agent move's final pass limit is in seconds. The decision is Decide's rule with another limit.
func TestDecideWithinUsesTheLimitGivenInPlaceOfTheMinutes(t *testing.T) {
	// 600 MB at 10 MB/s is 60 s: exactly the agent's limit stops, one MB more does not.
	if got := DecideWithin(1, 600*mb, tenMBps, 60*time.Second, 8); got != StopAndFinalPass {
		t.Errorf("exactly 60 s: got %v, want StopAndFinalPass", got)
	}
	if got := DecideWithin(1, 601*mb, tenMBps, 60*time.Second, 8); got != MakePass {
		t.Errorf("one MB over 60 s: got %v, want MakePass", got)
	}
	if got := DecideWithin(8, 601*mb, tenMBps, 60*time.Second, 8); got != Abandon {
		t.Errorf("over the limit after 8 passes: got %v, want Abandon", got)
	}
	if got := DecideWithin(8, 0, nil, 60*time.Second, 8); got != StopAndFinalPass {
		t.Errorf("nothing changed: got %v, want StopAndFinalPass", got)
	}
}

// Decide keeps its answers for every vSphere input: it is DecideWithin with the settings' minutes.
func TestDecideAndDecideWithinAgreeForVSphereSettings(t *testing.T) {
	for passes := 0; passes <= 9; passes++ {
		for _, changed := range []int64{0, 1, 2999 * mb, 3000 * mb, 3001 * mb, 50 * gb} {
			for _, last := range []*Pass{nil, tenMBps, {Bytes: 0, Took: time.Second}} {
				want := DecideWithin(passes, changed, last, 5*time.Minute, 8)
				if got := Decide(passes, changed, last, settings); got != want {
					t.Errorf("passes %d changed %d last %v: Decide %v, DecideWithin %v", passes, changed, last, got, want)
				}
			}
		}
	}
}
