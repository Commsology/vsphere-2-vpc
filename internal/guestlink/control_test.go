package guestlink

import (
	"encoding/json"
	"testing"
	"time"
)

func TestACommandAndAReportSurviveTheirJSONForm(t *testing.T) {
	c := Command{Op: OpFirstCopy, Planned: []uint64{30 << 30, 5 << 30}}
	b, _ := json.Marshal(c)
	var got Command
	if err := json.Unmarshal(b, &got); err != nil || got.Op != OpFirstCopy || len(got.Planned) != 2 || got.Planned[1] != 5<<30 {
		t.Fatalf("%v %+v", err, got)
	}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	r := Report{Pass: 3, Bytes: 100, Took: 2 * time.Second, Disks: []DiskReport{{Disk: 0, BytesCopied: 1 << 30, BytesDirty: 4096, Rate: 50, Pass: 3, Tracker: TrackerTracking, LostEvents: 2, LastConfirmed: now}}}
	b, _ = json.Marshal(r)
	var back Report
	if err := json.Unmarshal(b, &back); err != nil || back.Disks[0] != r.Disks[0] || back.Took != 2*time.Second || back.Pass != 3 {
		t.Fatalf("%v %+v", err, back)
	}
}

func TestTheFixedCommandsAreNamedForWhatTheyAsk(t *testing.T) {
	for op, want := range map[Op]string{OpFirstCopy: "first-copy", OpPass: "pass", OpCompare: "compare"} {
		if string(op) != want {
			t.Errorf("%q is not %q", op, want)
		}
	}
	for tr, want := range map[string]string{TrackerTracking: "tracking", TrackerUntrusted: "untrusted", TrackerCompare: "compare"} {
		if tr != want {
			t.Errorf("%q is not %q", tr, want)
		}
	}
}
