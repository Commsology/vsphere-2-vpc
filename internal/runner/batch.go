package runner

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// batchPoll is how often the scheduler looks at the saved batches when nothing woke it: a move that ends wakes it
// at once, so this is the backstop for an end it did not see, such as a move another process ran.
const batchPoll = 5 * time.Second

// EntryView is one entry of a batch with the move it started and that move's status.
type EntryView struct {
	Index  int    `json:"index"`
	Wave   int    `json:"wave"`
	Mode   string `json:"mode"`
	VM     string `json:"vm"`
	MoveID string `json:"moveID,omitempty"`
	// State is waiting, started, failed (the start was refused; Reason says why) or cancelled.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Status is the move's status once it has started, and Step the step it is in.
	Status string `json:"status,omitempty"`
	Step   string `json:"step,omitempty"`
}

// View is a batch as it is now.
type View struct {
	ID         string      `json:"id"`
	Created    time.Time   `json:"created"`
	StartedBy  string      `json:"startedBy,omitempty"`
	Switchover bool        `json:"switchover,omitempty"`
	Cancelled  bool        `json:"cancelled,omitempty"`
	Finished   bool        `json:"finished"`
	Entries    []EntryView `json:"entries"`
}

// StartBatch saves a batch that passed batch.Check and returns its id at once. The scheduler starts its moves: a cold
// move of wave N when every move of the earlier waves has ended, whatever way each ended; a warm move whatever its
// wave, because copying does not touch the source; and each only when the move limit and the NFC and Veeam limits
// leave room beside the running moves, otherwise it waits and starts as moves end.
func (r *Runner) StartBatch(checked []batch.Checked, startedBy string) (string, error) {
	if len(checked) == 0 {
		return "", help.Errorf("batch-invalid", "the batch has no entries")
	}
	b := store.SavedBatch{ID: r.cfg.NewBatchID(), Created: r.cfg.Now().UTC(), StartedBy: startedBy}
	for i, c := range checked {
		wave := c.Entry.Wave
		if wave < 1 {
			wave = 1
		}
		b.Entries = append(b.Entries, store.BatchEntry{Index: i + 1, Wave: wave, Mode: c.Plan.Mode, Plan: c.Plan, SourceName: c.SourceName, State: store.BatchWaiting})
	}
	r.batchMu.Lock()
	err := r.cfg.Moves.Store.SaveBatch(b)
	r.batchMu.Unlock()
	if err != nil {
		return "", err
	}
	r.wake()
	return b.ID, nil
}

// ResumeBatches wakes the scheduler when a saved batch has entries still to start or a switchover still to make. It
// returns at once. ResumeAll calls it after it has resumed the running moves.
func (r *Runner) ResumeBatches() {
	list, err := r.cfg.Moves.Store.ListBatches()
	if err != nil {
		r.journal("the saved batches cannot be listed: %v", err)
		return
	}
	for _, b := range list {
		if b.Cancelled {
			continue
		}
		open := b.Switchover
		for _, e := range b.Entries {
			open = open || e.State == store.BatchWaiting
		}
		if open {
			r.wake()
			return
		}
	}
}

// wake starts the scheduler if it is not running and asks it for a pass.
func (r *Runner) wake() {
	r.schedOnce.Do(func() {
		r.wg.Add(1)
		go r.scheduler()
	})
	r.kick()
}

func (r *Runner) kick() {
	select {
	case r.kickCh <- struct{}{}:
	default:
	}
}

func (r *Runner) scheduler() {
	defer r.wg.Done()
	t := time.NewTicker(batchPoll)
	defer t.Stop()
	for {
		select {
		case <-r.base.Done():
			return
		case <-r.kickCh:
		case <-t.C:
		}
		r.schedule()
	}
}

// schedule is one pass over the saved batches that are not finished.
func (r *Runner) schedule() {
	r.batchMu.Lock()
	defer r.batchMu.Unlock()
	list, err := r.cfg.Moves.Store.ListBatches()
	if err != nil {
		r.journal("the saved batches cannot be listed: %v", err)
		return
	}
	// oldest first, so an older batch has the first claim on room
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	for _, b := range list {
		if r.base.Err() != nil {
			return
		}
		if r.batchFinished[b.ID] || b.Cancelled {
			continue
		}
		r.scheduleBatch(b)
	}
}

// moveEnded says whether the move of a started entry has ended: its record says anything but running.
func (r *Runner) moveEnded(e store.BatchEntry) bool {
	rec, err := r.cfg.Moves.Store.LoadRecord(e.MoveID)
	return err != nil || rec.Outcome.Status != store.StatusRunning
}

func ended(e store.BatchEntry, moveEnded func(store.BatchEntry) bool) bool {
	switch e.State {
	case store.BatchWaiting:
		return false
	case store.BatchStarted:
		return moveEnded(e)
	}
	return true
}

// isRoom says whether a refusal is only that the running moves leave no room now.
func isRoom(err error) bool {
	switch help.CodeOf(err) {
	case "move-limit-reached", "nfc-connections-over-limit", "vbr-moves-at-limit":
		return true
	}
	return false
}

func entryName(p plan.Plan) string {
	if p.SourceKind() == plan.SourceVeeam && p.Backup != nil {
		return p.Backup.Machine
	}
	return p.VM.Name
}

func (r *Runner) scheduleBatch(b store.SavedBatch) {
	done := make([]bool, len(b.Entries))
	open, openWarm := 0, 0 // the lowest wave with a move not ended, and the lowest with a warm move not ended
	for i, e := range b.Entries {
		done[i] = ended(e, r.moveEnded)
		if done[i] {
			continue
		}
		if open == 0 || e.Wave < open {
			open = e.Wave
		}
		if e.Mode == plan.ModeWarm && (openWarm == 0 || e.Wave < openWarm) {
			openWarm = e.Wave
		}
	}
	order := make([]int, len(b.Entries))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(x, y int) bool { return b.Entries[order[x]].Wave < b.Entries[order[y]].Wave })
	for _, i := range order {
		e := &b.Entries[i]
		if e.State != store.BatchWaiting || r.base.Err() != nil {
			continue
		}
		if e.Mode != plan.ModeWarm && e.Wave != open {
			continue
		}
		if !r.startEntry(&b, e) {
			continue
		}
		if err := r.cfg.Moves.Store.SaveBatch(b); err != nil {
			r.journal("batch %s cannot be saved: %v", b.ID, err)
			return
		}
	}
	if b.Switchover && openWarm > 0 {
		for i, e := range b.Entries {
			if e.Mode != plan.ModeWarm || e.Wave != openWarm || e.State != store.BatchStarted || done[i] {
				continue
			}
			if asked, _ := r.cfg.Moves.Store.Request(e.MoveID, "switchover"); asked {
				continue
			}
			if _, err := moves.Switchover(r.cfg.Moves.Store, e.MoveID); err != nil {
				r.journal("batch %s: the switchover of move %s was not requested: %v", b.ID, e.MoveID, err)
			}
		}
	}
	finished := true
	for _, e := range b.Entries {
		finished = finished && ended(e, r.moveEnded)
	}
	if finished {
		r.batchFinished[b.ID] = true
	}
}

// startEntry starts the entry's move through Start, as a single move starts. It returns true when the entry changed:
// started, or failed because the start was refused for a reason other than room.
func (r *Runner) startEntry(b *store.SavedBatch, e *store.BatchEntry) bool {
	// room is looked at before Start, which opens the vCenter or VBR session, so an entry that waits costs nothing; the
	// room is that of the entry's own source, and the start uses the same snapshot of the sources
	md := r.cfg.Moves.Pinned()
	named := e.Plan
	if named.SourceName == "" {
		named.SourceName = e.SourceName
	}
	ref, err := md.SourceOf(named)
	if err == nil {
		r.startMu.Lock()
		err = r.checkStart(md.SourceSet(), moves.RunningMove{Plan: e.Plan, Source: ref})
		r.startMu.Unlock()
	}
	var rec store.Record
	if err == nil {
		rec, err = r.StartWith(e.Mode, e.Plan, b.StartedBy, StartOptions{SourceName: e.SourceName, Sources: md.SourceSet()})
	}
	switch {
	case err == nil:
		e.State, e.MoveID = store.BatchStarted, rec.ID
	case isRoom(err):
		return false
	case errors.Is(err, context.Canceled) && r.base.Err() != nil:
		return false
	default:
		e.State = store.BatchFailed
		e.Reason = r.redact(help.Text("batch-entry-start-refused", e.Index, entryName(e.Plan), err))
		r.journal("batch %s: %s", b.ID, e.Reason)
	}
	return true
}

// SwitchoverBatch asks for the batch's warm moves to switch over wave by wave: the warm moves of the lowest wave
// first, and those of the next wave only when they have all ended. A cold move needs none; it follows the waves.
func (r *Runner) SwitchoverBatch(id string) error {
	r.batchMu.Lock()
	b, err := r.loadBatch(id)
	if err == nil {
		warm := false
		for _, e := range b.Entries {
			warm = warm || e.Mode == plan.ModeWarm
		}
		switch {
		case !warm:
			err = help.Errorf("batch-no-warm-moves", id)
		case !b.Switchover:
			b.Switchover = true
			err = r.cfg.Moves.Store.SaveBatch(b)
		}
	}
	r.batchMu.Unlock()
	if err != nil {
		return err
	}
	r.wake()
	return nil
}

// CancelBatch cancels the batch's running moves and starts no more: its waiting entries become cancelled.
func (r *Runner) CancelBatch(ctx context.Context, id string) error {
	r.batchMu.Lock()
	b, err := r.loadBatch(id)
	if err != nil {
		r.batchMu.Unlock()
		return err
	}
	var running []string
	for i := range b.Entries {
		switch e := &b.Entries[i]; e.State {
		case store.BatchWaiting:
			e.State = store.BatchCancelled
		case store.BatchStarted:
			if !r.moveEnded(*e) {
				running = append(running, e.MoveID)
			}
		}
	}
	b.Cancelled = true
	err = r.cfg.Moves.Store.SaveBatch(b)
	r.batchMu.Unlock()
	if err != nil {
		return err
	}
	var first error
	for _, mid := range running {
		// a move that ended since is not an error
		if _, err := r.Cancel(ctx, mid); err != nil && help.CodeOf(err) != "move-not-running" && first == nil {
			first = err
		}
	}
	return first
}

func (r *Runner) loadBatch(id string) (store.SavedBatch, error) {
	b, err := r.cfg.Moves.Store.LoadBatch(id)
	if err != nil {
		// an id that is not valid or not saved is simply not a batch
		return b, help.Errorf("batch-not-found", id)
	}
	return b, nil
}

// Batch is the batch now: each entry's wave, mode, VM, move and the move's status.
func (r *Runner) Batch(id string) (View, error) {
	b, err := r.loadBatch(id)
	if err != nil {
		return View{}, err
	}
	return r.view(b), nil
}

// Batches lists the saved batches, newest first.
func (r *Runner) Batches() ([]View, error) {
	list, err := r.cfg.Moves.Store.ListBatches()
	if err != nil {
		return nil, err
	}
	out := make([]View, len(list))
	for i, b := range list {
		out[i] = r.view(b)
	}
	return out, nil
}

func (r *Runner) view(b store.SavedBatch) View {
	v := View{ID: b.ID, Created: b.Created, StartedBy: b.StartedBy, Switchover: b.Switchover, Cancelled: b.Cancelled, Finished: true}
	for _, e := range b.Entries {
		ev := EntryView{Index: e.Index, Wave: e.Wave, Mode: e.Mode, VM: entryName(e.Plan), MoveID: e.MoveID, State: e.State, Reason: e.Reason}
		if e.State == store.BatchStarted {
			if rec, err := r.cfg.Moves.Store.LoadRecord(e.MoveID); err == nil {
				ev.Status = rec.Outcome.Status
				ev.Step = rec.Step
			}
		}
		v.Finished = v.Finished && ended(e, func(store.BatchEntry) bool { return ev.Status != store.StatusRunning })
		v.Entries = append(v.Entries, ev)
	}
	return v
}
