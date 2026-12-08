package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const (
	reusedName = "v2v-lab-bm"
	reusedID   = "bm-existing"
)

// reusePlan is bmTestPlan that reinitializes the server reusedName instead of ordering one.
func reusePlan() plan.Plan {
	p := bmTestPlan()
	p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ReuseServerID = reusedName, reusedID
	return p
}

// reuseWorld is a bare metal world that holds the server reusedName at the plan's address, in the given status.
func reuseWorld(t *testing.T, status string) (*bmWorld, *Engine) {
	t.Helper()
	w, e := newBMWorld(t)
	w.bm.seed(reusedName, "10.0.0.50", status)
	// VPC lists the address a server holds as a reserved address of its subnet
	w.vpc.mu.Lock()
	if w.vpc.rips == nil {
		w.vpc.rips = map[string]*frip{}
	}
	w.vpc.rips["rip-existing"] = &frip{id: "rip-existing", name: "v2v-old-ip", addr: "10.0.0.50", bound: reusedName}
	w.vpc.mu.Unlock()
	return w, e
}

// stillThere says that the reused server was not deleted and is in the given status.
func stillThere(t *testing.T, w *bmWorld, status string) {
	t.Helper()
	if w.index("DeleteBareMetal") >= 0 {
		t.Fatalf("the tool deleted a server it did not order: %v", w.calls)
	}
	s, err := w.bm.server(reusedID)
	if err != nil {
		t.Fatalf("the reused server is gone: %v", err)
	}
	if s.status != status {
		t.Fatalf("the reused server is %s, want %s", s.status, status)
	}
}

func TestReusedServerIsReinitializedNotOrderedAndKeptWhenTheMoveSucceeds(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	rec, err := e.Move(context.Background(), reusePlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.index("CreateBareMetal") >= 0 {
		t.Fatalf("a server was ordered: %v", w.calls)
	}
	if len(w.bm.reinit) != 1 || !strings.HasPrefix(w.bm.reinit[0], reusedID+"|img-ubuntu|") {
		t.Fatalf("reinitialize calls %q, want one for the reused server with the move's image", w.bm.reinit)
	}
	mustBefore(t, w.world, "ReinitializeBareMetal", "RestartBareMetal")
	stillThere(t, w, "running")
	// the only address the move reserves and deletes is the worker's own
	if r := w.vpc.rips["rip-existing"]; len(w.vpc.rips) != 1 || r == nil || r.bound != reusedName || w.count("ReserveIP") != 1 || w.count("DeleteReservedIP") != 1 {
		t.Fatalf("the move touched the server's address: %v", w.calls)
	}
	if rec.Outcome.TargetInstanceID != reusedID || rec.Outcome.TargetIP != "10.0.0.50" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	b := rec.BareMetal
	if b == nil || !b.Reused || b.ServerID != reusedID || !b.Ordered.IsZero() || b.Running.IsZero() {
		t.Fatalf("record %+v", b)
	}
	if h := b.ServerHours(time.Now().Add(100 * time.Hour)); h != 0 {
		t.Fatalf("a reused server adds %v server-hours of ordering", h)
	}
	for _, en := range rec.Ledger.Entries {
		if en.Type == store.LedgerBareMetalServer && en.State != store.EntryKept {
			t.Fatalf("ledger entry %+v, want kept", en)
		}
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind %v", left)
	}
}

func TestReusedServerThatRunsIsStoppedBeforeItIsReinitialized(t *testing.T) {
	w, e := reuseWorld(t, "running")
	if _, err := e.Move(context.Background(), reusePlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	mustBefore(t, w.world, "StopBareMetal", "ReinitializeBareMetal")
	stillThere(t, w, "running")
}

// What the plan check saw can change before the move starts, so the engine looks again, and changes nothing when it
// finds a server it must not reinitialize.
func TestReusedServerThatChangedSinceThePlanCheckEndsTheMoveBeforeAnythingIsChanged(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(*bmWorld)
		code  string
	}{
		"gone":      {func(w *bmWorld) { delete(w.bm.servers, reusedID) }, "bm-reuse-not-found"},
		"busy":      {func(w *bmWorld) { w.bm.servers[reusedID].status = "starting" }, "bm-reuse-busy"},
		"new IP":    {func(w *bmWorld) { w.bm.servers[reusedID].ip = "10.0.0.77" }, "bm-reuse-ip-mismatch"},
		"restarted": {func(w *bmWorld) { w.bm.servers[reusedID].status = "restarting" }, "bm-reuse-busy"},
	} {
		w, e := reuseWorld(t, "stopped")
		c.setup(w)
		rec, err := e.Move(context.Background(), reusePlan(), Options{})
		if err == nil || rec.Outcome.ErrorCode != c.code {
			t.Errorf("%s: err %v outcome %+v", name, err, rec.Outcome)
		}
		if w.count("StopBareMetal") != 0 || w.count("ReinitializeBareMetal") != 0 || w.count("CreateBareMetal") != 0 || w.count("DeleteBareMetal") != 0 {
			t.Errorf("%s: the engine changed a server it refused: %v", name, w.calls)
		}
	}
}

// The server holds wiped or partial data until the guest runs on it, so a failure stops it and leaves it for the next
// move; the tool never deletes it (D163 to D168).
func TestReusedServerIsStoppedAndNeverDeletedWhenTheMoveFailsBeforeTheRestart(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	w.bw.facts.EFI = "none" // the after-first-copy check refuses the guest, before anything is restarted
	rec, err := e.Move(context.Background(), reusePlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if !strings.Contains(strings.Join(rec.Notes, "|"), "still bills") {
		t.Fatalf("the status text does not say a stopped server bills: %v", rec.Notes)
	}
	if rec.BareMetal == nil || !rec.BareMetal.DeleteAt.IsZero() || !rec.BareMetal.Reused {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("what the move made besides the server is left behind: %v", left)
	}
}

func TestReusedServerIsStoppedAndNeverDeletedWhenTheMoveIsCancelledBeforeTheSwitchover(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	ctx, cancel := context.WithCancel(context.Background())
	w.source.onPrepare = cancel
	rec, err := e.Move(ctx, reusePlan(), Options{})
	if !errors.Is(err, context.Canceled) || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped")
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// After the restart the guest ran on the server, so the keep timer does not apply and the server is never deleted, at
// the end of keepFailedHours or by release or by the sweep.
func TestReusedServerIsNeverDeletedWhenTheConfirmFails(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	w.probeErr = help.Errorf("target-not-answering", "x", "y", "z")
	h := 0
	p := reusePlan()
	p.Target.BareMetal.KeepFailedHours = &h // 0 would delete an ordered server at once
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "10-bm-confirm" {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	stillThere(t, w, "stopped") // stopped, so that it cannot run beside the source that was powered on again
	mustBefore(t, w.world, "StopBareMetal", "DeleteInstance:worker")
	if rec.BareMetal == nil || !rec.BareMetal.DeleteAt.IsZero() || KeptDue(rec, time.Now().Add(1000*time.Hour)) {
		t.Fatalf("record %+v: a reused server has no deletion time", rec.BareMetal)
	}
	if !strings.Contains(strings.Join(rec.Notes, "|"), "still bills") {
		t.Fatalf("notes %v", rec.Notes)
	}
	// release is how a person tidies a failed move; it must not delete the reused server either
	if err := e.Release(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	stillThere(t, w, "stopped")
	done, _ := e.d.Store.LoadRecord(rec.ID)
	for _, en := range done.Ledger.Entries {
		if en.Type == store.LedgerBareMetalServer && (en.State == store.EntryDeleted || en.State == store.EntryCreated) {
			t.Fatalf("ledger entry %+v after release", en)
		}
	}
}

// A move that stopped while it ran is not continued; its tidy-up leaves the reused server, stopped.
func TestReusedServerIsNeverDeletedWhenAnInterruptedMoveIsTidiedOnResume(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	rec, err := e.Move(context.Background(), reusePlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Steps = rec.Steps[:7]
	rec.Step = rec.Steps[6].Name
	rec.Steps[6].End = time.Time{}
	for i := range rec.Ledger.Entries {
		rec.Ledger.Entries[i].State = store.EntryCreated
	}
	w.vpc.mu.Lock()
	w.vpc.insts["inst-worker"] = &finst{id: "inst-worker", name: "v2v-t-r1-worker", kind: "worker"}
	w.vpc.mu.Unlock()
	for i, en := range rec.Ledger.Entries {
		if en.Type == "instance" {
			rec.Ledger.Entries[i].ID = "inst-worker"
		}
	}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	got, err := e.Resume(context.Background(), rec.ID, Options{})
	if help.CodeOf(err) != "bm-move-interrupted" || got.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v outcome %+v", err, got.Outcome)
	}
	stillThere(t, w, "stopped")
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The tidy-up of a record that holds a reused server as an open entry, as a crash before the move marked it leaves it,
// never deletes it.
func TestTidyNeverDeletesAReusedServer(t *testing.T) {
	w, e := reuseWorld(t, "running")
	rec := store.Record{ID: "m-reuse", Plan: reusePlan(), Outcome: store.Outcome{Status: store.StatusRunning},
		BareMetal: &store.BareMetalRecord{Reused: true, ServerID: reusedID},
		Ledger:    store.Ledger{Entries: []store.Entry{{Type: store.LedgerBareMetalServer, Name: "v2v-m-reuse-" + "x", ID: reusedID, State: store.EntryCreated}}}}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := e.Tidy(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	stillThere(t, w, "stopped")
	done, _ := w.st.LoadRecord(rec.ID)
	if got := done.Ledger.Entries[0].State; got != store.EntryKept {
		t.Fatalf("ledger entry is %s, want kept", got)
	}
}

// A record written before the reused flag was kept is still safe: the plan names the server too.
func TestTidyNeverDeletesAServerThePlanReusesEvenWithNoReusedFlagInTheRecord(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	rec := store.Record{ID: "m-reuse2", Plan: reusePlan(), Outcome: store.Outcome{Status: store.StatusRunning},
		Ledger: store.Ledger{Entries: []store.Entry{{Type: store.LedgerBareMetalServer, Name: "x", ID: reusedID, State: store.EntryCreated}}}}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := e.Tidy(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	stillThere(t, w, "stopped")
}

func TestOneMoveThenAnotherReusesTheSameServer(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	for i := 0; i < 2; i++ {
		if rec, err := e.Move(context.Background(), reusePlan(), Options{}); err != nil || rec.Outcome.Status != store.StatusSucceeded {
			t.Fatalf("move %d: err %v outcome %+v", i+1, err, rec.Outcome)
		}
		stillThere(t, w, "running")
		w.restartsBefore = w.count("RestartBareMetal")
	}
	if w.count("ReinitializeBareMetal") != 2 || w.index("CreateBareMetal") >= 0 {
		t.Fatalf("calls %v", w.calls)
	}
}

// The engine asks again whether the server is the plan's and is the tool's own, so a plan alone, or a server that was
// renamed or replaced after the plan check, cannot make it wipe a server it did not make.
func TestReusedServerThatIsNotTheOneCheckedOrIsRefusedBeforeAnythingIsChanged(t *testing.T) {
	for name, c := range map[string]struct {
		setup   func(*bmWorld, *plan.Plan, *Engine)
		allowed bool
	}{
		"another id": {func(w *bmWorld, p *plan.Plan, _ *Engine) { p.Target.BareMetal.ReuseServerID = "bm-other" }, true},
		"renamed": {func(w *bmWorld, p *plan.Plan, _ *Engine) {
			w.bm.servers[reusedID].name = "prod-db"
			p.Target.BareMetal.ReuseServer = "prod-db"
		}, true},
		"another resource group": {func(w *bmWorld, p *plan.Plan, _ *Engine) { w.bm.servers[reusedID].rg = "other-rg" }, true},
		"confirmed in the plan but not allowed by the administrator": {func(w *bmWorld, p *plan.Plan, _ *Engine) {
			w.bm.servers[reusedID].name = "prod-db"
			p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ConfirmWipe = "prod-db", true
		}, false},
	} {
		w, e := reuseWorld(t, "stopped")
		e.d.AllowUnownedReuse = c.allowed
		p := reusePlan()
		c.setup(w, &p, e)
		rec, err := e.Move(context.Background(), p, Options{})
		if err == nil || rec.Outcome.ErrorCode != "bm-reuse-not-ours" {
			t.Errorf("%s: err %v outcome %+v", name, err, rec.Outcome)
		}
		if w.count("StopBareMetal") != 0 || w.count("ReinitializeBareMetal") != 0 || w.count("DeleteBareMetal") != 0 {
			t.Errorf("%s: the engine changed the server: %v", name, w.calls)
		}
	}
}

func TestReusedServerThePlanConfirmsAndTheAdministratorAllowsIsWiped(t *testing.T) {
	w, e := reuseWorld(t, "stopped")
	e.d.AllowUnownedReuse = true
	w.bm.servers[reusedID].name = "prod-db"
	p := reusePlan()
	p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ConfirmWipe = "prod-db", true
	if rec, err := e.Move(context.Background(), p, Options{}); err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
}

// The resource list names the server by its own name, not by the name an order would have given it.
func TestReusedServerIsNamedByItsOwnNameInTheResourceList(t *testing.T) {
	_, e := reuseWorld(t, "stopped")
	rec, err := e.Move(context.Background(), reusePlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	for _, en := range rec.Ledger.Entries {
		if en.Type == store.LedgerBareMetalServer && en.Name != reusedName {
			t.Errorf("the ledger names the reused server %q, want %q", en.Name, reusedName)
		}
	}
}
