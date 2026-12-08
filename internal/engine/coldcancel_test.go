package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// A cold vSphere move cancelled at or after its new server's create, before the confirm step passes, removes the new
// server and everything else the move made, and leaves the source as the operator had it (#127). The wait honours the
// cancel, as the real one does, so the move ends through the cancel and the outcome is what is checked.
func TestColdMoveCancelledAfterTheServerIsCreatedRemovesIt(t *testing.T) {
	cases := []struct {
		name   string
		cancel func(w *world, e *Engine, cancel context.CancelFunc)
	}{
		{"during the server's create call", func(w *world, e *Engine, cancel context.CancelFunc) {
			w.vpc.onCreate = func(call string) {
				if call == "CreateTarget" {
					cancel()
				}
			}
		}},
		{"during the confirm step", func(w *world, e *Engine, cancel context.CancelFunc) {
			e.d.Probe = func(ctx context.Context, addr string) error {
				cancel()
				return ctx.Err()
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newWorld(t)
			w.vpc.waitHonoursCancel = true
			ctx, cancel := context.WithCancel(context.Background())
			c.cancel(w, e, cancel)
			rec, err := e.Move(ctx, testPlan(), Options{})
			if err == nil {
				t.Fatalf("the move finished: %+v", rec.Outcome)
			}
			if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
				t.Fatalf("outcome %+v", rec.Outcome)
			}
			if w.vpc.target() != nil {
				t.Error("the new server is still in VPC")
			}
			if lo := w.vpc.leftovers(); len(lo) != 0 {
				t.Errorf("left behind in VPC: %v", lo)
			}
			if rec.Outcome.TargetInstanceID != "" || rec.Outcome.TargetIP != "" {
				t.Errorf("the record still names the removed server: %+v", rec.Outcome)
			}
			for _, en := range rec.Ledger.Entries {
				if en.State != store.EntryDeleted {
					t.Errorf("ledger entry not deleted: %+v", en)
				}
			}
			// D31: the tool never stopped a cold move's source, so it is not powered on
			if w.index("PowerOn") >= 0 {
				t.Errorf("the source was powered on: %v", w.calls)
			}
			if !strings.Contains(strings.Join(w.calls, ","), "DeleteInstance:target") {
				t.Errorf("the new server was not deleted: %v", w.calls)
			}
		})
	}
}

// A cold move that passed its confirm step has a working server: a cancel pending when the control side restarts does
// not remove it, as for a Veeam move (D50); the move finishes.
func TestResumeColdMoveWithCancelAfterConfirmPassedKeepsTheServer(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepFinish)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusSucceeded || rec.Outcome.ErrorCode != "" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if w.vpc.target() == nil || rec.Outcome.TargetInstanceID == "" {
		t.Errorf("the working server was removed: %+v", rec.Outcome)
	}
}

// A cancel pending on a cold move stopped before its confirm step passed removes the new server too.
func TestResumeColdMoveWithCancelBeforeConfirmRemovesTheServer(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepConfirm)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("resume: %v", err)
	}
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if w.vpc.target() != nil {
		t.Error("the new server is still in VPC")
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind in VPC: %v", lo)
	}
}

// A cancel pending on a cold move that took its snapshot removes the tool's snapshot from the source, by the snapshot the
// record holds, and switches tracking off only if the tool switched it on (#131).
func TestResumeColdMoveCancelRemovesTheToolsSnapshotFromTheSource(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepConfirm)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.Resume(context.Background(), id, Options{})
	if rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if len(w.source.finished) != 1 || w.source.finished[0].MoveID != id || w.source.finished[0].Snapshot.Moref == "" {
		t.Fatalf("Finish got %+v", w.source.finished)
	}
	for _, n := range rec.Notes {
		if strings.Contains(n, "remove it") {
			t.Errorf("a note tells the operator to remove a snapshot the tool removed: %q", n)
		}
	}
}

// With no vCenter to reach, the same cancel still removes everything the move made in VPC and ends the move, and its
// notes name the snapshot to remove and the VM it is on (#131).
func TestResumeColdMoveCancelWithoutVCenterNamesTheSnapshotToRemove(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepConfirm)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	snapName := w.source.prepared[0].Snapshot.Name
	e.d.Source = nil
	rec, _ := e.Resume(context.Background(), id, Options{})
	if rec.Outcome.Status != store.StatusFailed || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if w.vpc.target() != nil {
		t.Error("the new server is still in VPC")
	}
	if lo := w.vpc.leftovers(); len(lo) != 0 {
		t.Errorf("left behind in VPC: %v", lo)
	}
	notes := strings.Join(rec.Notes, "\n")
	if snapName == "" || !strings.Contains(notes, snapName) || !strings.Contains(notes, testPlan().VM.MoRef) || !strings.Contains(notes, `"`+testPlan().VM.Name+`"`) {
		t.Errorf("notes do not name snapshot %q on VM %q (%s): %q", snapName, testPlan().VM.Name, testPlan().VM.MoRef, notes)
	}
	if w.source.prepared[0].EnabledTracking && !strings.Contains(notes, "change tracking") {
		t.Errorf("notes do not mention change tracking: %q", notes)
	}
}

// A move that never reached its snapshot step has nothing on the source to remove, so no note is written.
func TestResumeColdMoveCancelBeforeTheSnapshotWritesNoSnapshotNote(t *testing.T) {
	w, e := newWorld(t)
	id := crashedAt(t, w, e, stepAttach)
	if err := w.st.SetRequest(id, "cancel"); err != nil {
		t.Fatal(err)
	}
	e.d.Source = nil
	rec, _ := e.Resume(context.Background(), id, Options{})
	if len(rec.Notes) != 0 {
		t.Errorf("notes %q", rec.Notes)
	}
}
