// Package warm holds the decisions of a warm move that need no I/O: how each catch-up pass of the
// switchover is chosen (VVM move spec section 4.2, step 4).
package warm

import (
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// Pass is one finished copy pass: how many bytes it moved and how long it took.
type Pass struct {
	Bytes int64
	Took  time.Duration
}

// Predict returns the time to copy changed bytes at the speed of last. It returns false when no speed is
// known: there is no earlier pass, or the earlier pass moved no bytes or took no time.
func Predict(changed int64, last *Pass) (time.Duration, bool) {
	if last == nil || last.Bytes <= 0 || last.Took <= 0 {
		return 0, false
	}
	// Floating point avoids overflowing int64 when multiplying a large byte count by a long duration.
	return time.Duration(float64(changed) * float64(last.Took) / float64(last.Bytes)), true
}

// Decision is what the switchover does next.
type Decision int

const (
	// MakePass runs another catch-up pass with the source still running.
	MakePass Decision = iota
	// StopAndFinalPass stops the source and runs the final pass.
	StopAndFinalPass
	// Abandon gives up the switchover without stopping the source.
	Abandon
)

// Decide chooses the next step before a catch-up pass. passesMade is the number of catch-up passes already
// made, changed is the bytes changed since the last pass, and last is the last pass, or nil if none.
// Nothing changed, or a predicted time within FinalPassMinutes (the limit itself counts as within), stops
// the source. Otherwise, after MaxCatchUpPasses passes the switchover is abandoned; else another pass is made.
func Decide(passesMade int, changed int64, last *Pass, s plan.WarmSettings) Decision {
	return DecideWithin(passesMade, changed, last, time.Duration(s.FinalPassMinutes)*time.Minute, s.MaxCatchUpPasses)
}

// DecideWithin is Decide's rule with the final pass limit and the catch-up pass limit given directly, for a move whose
// limit is not in whole minutes: an agent move's final pass limit is 60 seconds.
func DecideWithin(passesMade int, changed int64, last *Pass, limit time.Duration, maxCatchUpPasses int) Decision {
	if changed == 0 {
		return StopAndFinalPass
	}
	if d, ok := Predict(changed, last); ok && d <= limit {
		return StopAndFinalPass
	}
	if passesMade >= maxCatchUpPasses {
		return Abandon
	}
	return MakePass
}
