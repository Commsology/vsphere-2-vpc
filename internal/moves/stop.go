package moves

import (
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// The stop's parts, in the spec's section 5.4: a clean shutdown, the conversion, and the creation and boot of the
// new server. The wait for the next pass and the pass itself are worked out from the record.
const (
	stopShutdown = time.Minute
	stopConvert  = 2 * time.Minute
	stopCreate   = 90 * time.Second
)

// LastPass returns the bytes and the duration of the last pass: the trailing records that name each disk once.
func LastPass(passes []store.Pass) (bytes int64, dur time.Duration) {
	seen := map[string]bool{}
	var first, last time.Time
	for i := len(passes) - 1; i >= 0; i-- {
		p := passes[i]
		if seen[p.Disk] {
			break
		}
		seen[p.Disk] = true
		bytes += p.Bytes
		if first.IsZero() || p.Start.Before(first) {
			first = p.Start
		}
		if p.End.After(last) {
			last = p.End
		}
	}
	if !last.IsZero() {
		dur = last.Sub(first)
	}
	return bytes, dur
}

// PassFigures returns the bytes and the duration of pass number pass of a warm move, from the records that name that
// pass, one for each disk: a disk read twice, because the pass was dropped and made again, counts its latest record.
// found is false when no record names the pass, as in a record made before records named their pass.
func PassFigures(passes []store.Pass, pass int) (bytes int64, dur time.Duration, found bool) {
	latest := map[string]store.Pass{}
	for _, p := range passes {
		if p.Pass == pass {
			latest[p.Disk] = p
		}
	}
	var first, last time.Time
	for _, p := range latest {
		found = true
		bytes += p.Bytes
		if first.IsZero() || p.Start.Before(first) {
			first = p.Start
		}
		if p.End.After(last) {
			last = p.End
		}
	}
	if !last.IsZero() {
		dur = last.Sub(first)
	}
	return bytes, dur, found
}

// Prediction is the stop of a switchover, worked out from a warm move's record: the VM is down for Total, the sum of
// the other four parts. FinalPass is taken as long as the last pass. Known is false until a repeat pass has finished,
// because the first copy reads every block in use and its length says nothing about the final pass.
type Prediction struct {
	Total     time.Duration `json:"total"`
	Shutdown  time.Duration `json:"shutdown"`
	FinalPass time.Duration `json:"finalPass"`
	Convert   time.Duration `json:"convert"`
	Create    time.Duration `json:"create"`
	Known     bool          `json:"known"`
}

// PredictStop predicts the stop of a warm move from its record.
func PredictStop(rec store.Record) Prediction {
	wm := rec.Warm
	if wm == nil {
		return Prediction{}
	}
	// the last finished pass, by the records that name it; a record made before they did falls back to the trailing records
	_, dur, found := PassFigures(rec.Passes, wm.Passes)
	if !found {
		_, dur = LastPass(rec.Passes)
	}
	if wm.Passes < 2 || dur == 0 {
		return Prediction{}
	}
	return Prediction{Total: stopShutdown + dur + stopConvert + stopCreate, Shutdown: stopShutdown, FinalPass: dur,
		Convert: stopConvert, Create: stopCreate, Known: true}
}

// MeasuredStop is how long the VM was stopped, from the stop to the new server's first answer. It is false until
// the new server has answered.
func MeasuredStop(rec store.Record) (time.Duration, bool) {
	wm := rec.Warm
	if wm == nil || wm.Stop == nil || wm.Stop.Started.IsZero() || wm.Stop.Answered.IsZero() {
		return 0, false
	}
	return wm.Stop.Answered.Sub(wm.Stop.Started), true
}
