package engine

import (
	"context"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A bare metal move that fails before the restart asks for the server's deletion at once, and starts the source VM as
// soon as the server is stopped and the delete is accepted. It does not wait for the server to be gone first: VPC takes
// minutes to stop and delete a server, and the guest never ran on it, so the source has no reason to stay off for that
// wait (#456, spec 3.9).
func TestABareMetalMoveThatFailsBeforeTheRestartStartsTheSourceWithoutWaitingForTheDeleteToFinish(t *testing.T) {
	w, hw, _, e := newBMHyperVWorld(t)
	hw.statuses = []worker.HyperVStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 3, Tail: "mount error(13): Permission denied"}}}
	rec, err := e.Move(context.Background(), bmHyperVPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	mustBefore(t, w.world, "DeleteBareMetal", "HyperVStart")
	mustBefore(t, w.world, "HyperVStart", "WaitBareMetalGone")
	if rec.BareMetal == nil || rec.BareMetal.Deleted.IsZero() {
		t.Fatalf("the record has no deletion time: %+v", rec.BareMetal)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}
