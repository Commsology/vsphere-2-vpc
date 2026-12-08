package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// loseServerOnce makes the first copy or fetch fail and the server stop answering SSH once, so the engine
// reinitializes it and copies again.
func loseServerOnce(w *bmWorld) {
	w.bw.drivesErr = worker.ErrServerUnreachable
	w.bw.onCheckDrives = func() { w.bw.drivesErr, w.bw.onCheckDrives = nil, nil }
}

func disksDone(devs ...string) worker.OVAStatus {
	st := worker.OVAStatus{Done: true, Phase: "done"}
	for _, d := range devs {
		st.Disks = append(st.Disks, worker.OVADiskDone{Device: d, Bytes: 1 << 20})
	}
	return st
}

// The warning after a server was lost during the copy says what the source did, which depends on the source kind
// (#476): an OpenShift or Hyper-V VM was stopped by the tool, a cold vSphere VM was off, an OVA has no VM, and only a
// warm vSphere VM keeps running.
func warningAfterLostServer(t *testing.T, warnings []string) string {
	t.Helper()
	for _, w := range warnings {
		if strings.Contains(w, "restarted during the copy") {
			return w
		}
	}
	t.Fatalf("no warning about the restart in %v", warnings)
	return ""
}

func TestTheWarningAfterALostServerSaysAnOpenShiftVMStaysStopped(t *testing.T) {
	w, ow, _, e := newBMOCPVWorld(t)
	loseServerOnce(w)
	ow.statuses = []worker.OCPVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "write failed"}}, {OVAStatus: disksDone("bmd0", "bmd1")}}
	rec, err := e.Move(context.Background(), bmOCPVPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	got := warningAfterLostServer(t, rec.Warnings)
	if strings.Contains(got, "kept running") || !strings.Contains(got, "the source VM stays stopped") {
		t.Errorf("warning %q", got)
	}
}

func TestTheWarningAfterALostServerSaysAHyperVVMStaysStopped(t *testing.T) {
	w, hw, _, e := newBMHyperVWorld(t)
	loseServerOnce(w)
	hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 6, Tail: "write failed"}}, {OVAStatus: disksDone("bmd0", "bmd1")}}
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	got := warningAfterLostServer(t, rec.Warnings)
	if strings.Contains(got, "kept running") || !strings.Contains(got, "the source VM stays stopped") {
		t.Errorf("warning %q", got)
	}
}

func TestTheWarningAfterALostServerOfAnOVAMoveNamesNoSourceVM(t *testing.T) {
	w, ow, e := newBMOVAWorld(t)
	loseServerOnce(w)
	ow.statuses = []worker.OVAStatus{{Done: true, ExitCode: 6, Tail: "write failed"}, disksDone("bmd0", "bmd1")}
	rec, err := e.Move(context.Background(), bmOVAPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	got := warningAfterLostServer(t, rec.Warnings)
	if strings.Contains(got, "source") {
		t.Errorf("warning %q", got)
	}
}

func TestTheWarningAfterALostServerOfAColdVSphereMoveSaysTheVMStaysOff(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd0": "nbd: connection lost"}
	w.bw.drivesErr = worker.ErrServerUnreachable
	w.bw.onCheckDrives = func() {
		w.bw.readerErr, w.bw.drivesErr, w.bw.onCheckDrives = nil, nil, nil
	}
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	got := warningAfterLostServer(t, rec.Warnings)
	if strings.Contains(got, "kept running") || !strings.Contains(got, "the source VM stays powered off") {
		t.Errorf("warning %q", got)
	}
}
