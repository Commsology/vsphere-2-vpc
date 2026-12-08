package engine

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A fetch onto a bare metal server writes the whole drive, so the worker counts the drive's bytes. The note about a
// disk written and the progress line show the bytes of the source disk instead (#478).
func TestABareMetalFetchShowsTheSizeOfTheSourceDiskNotTheDrive(t *testing.T) {
	const drive0, drive1 = int64(480036519936), int64(7680000000000)
	_, ow, e := newBMOVAWorld(t)
	ow.statuses = []worker.OVAStatus{
		{Phase: "write", Bytes: drive0 / 2, Total: drive0 + drive1},
		{Done: true, Phase: "done", Bytes: drive0 + drive1, Total: drive0 + drive1, Disks: []worker.OVADiskDone{
			{Device: "bmd0", Bytes: drive0}, {Device: "bmd1", Bytes: drive1}}},
	}
	var log []string
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{Log: func(s string) { log = append(log, s) }})
	if err != nil {
		t.Fatal(err)
	}
	notes, lines := strings.Join(rec.Notes, "\n"), strings.Join(log, "\n")
	for _, bad := range []string{"480036519936", "7680000000000"} {
		if strings.Contains(notes, bad) || strings.Contains(lines, bad) {
			t.Errorf("drive size %s shown\nnotes: %s\nlog: %s", bad, notes, lines)
		}
	}
	if !strings.Contains(notes, "web01-disk1.vmdk of the OVA was written onto its volume (32212254720 bytes)") {
		t.Errorf("notes %s", notes)
	}
	if !strings.Contains(lines, "of 37580963840 bytes") {
		t.Errorf("progress log %s", lines)
	}
	if len(rec.Passes) != 2 || rec.Passes[0].Bytes != 30*gib || rec.Passes[1].Bytes != 5*gib {
		t.Errorf("passes %+v", rec.Passes)
	}
}

// Each step of a cold bare metal move has a number of its own, in order.
func TestTheStepsOfEveryBareMetalMoveHaveOneNumberEach(t *testing.T) {
	for name, sd := range map[string]*stepSet{"cold": bmColdSteps, "ova": bmOVASteps, "hyperv": bmHyperVSteps, "ocpv": bmOCPVSteps} {
		seen := map[int]string{}
		last := 0
		for _, s := range sd.order {
			n, err := strconv.Atoi(strings.SplitN(s, "-", 2)[0])
			if err != nil {
				t.Fatalf("%s: step %q has no number", name, s)
			}
			if prev, dup := seen[n]; dup {
				t.Errorf("%s: steps %q and %q share the number %d", name, prev, s, n)
			}
			if n < last {
				t.Errorf("%s: step %q is out of order", name, s)
			}
			seen[n], last = s, n
		}
	}
}
