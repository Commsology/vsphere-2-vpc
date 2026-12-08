package api

import (
	"net/http"

	"github.com/neil1taylor/vsphere-2-vpc/internal/batch"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// BatchRequest is a batch as the API takes it: the batch itself, and Plans, the plans that its plan: entries name.
// A plan file is read by the command line, never by v2vd, so the command line sends each plan it read here, under the
// path the entry names; an entry whose path has no plan here is refused.
type BatchRequest struct {
	batch.Batch
	Plans map[string]plan.Plan `json:"plans,omitempty"`
}

// BatchCheckEntry is one entry that passed the check: the plan it would run and that plan's warnings.
type BatchCheckEntry struct {
	// Index counts from 1, as the reasons of a refusal do.
	Index    int            `json:"index"`
	VM       string         `json:"vm"`
	Wave     int            `json:"wave"`
	Mode     string         `json:"mode"`
	Plan     plan.Plan      `json:"plan"`
	Warnings []help.Message `json:"warnings"`
}

// BatchCheck is what POST /batches/check answers when every entry passes.
type BatchCheck struct {
	Entries []BatchCheckEntry `json:"entries"`
}

// BatchStarted is what POST /batches answers: the id to follow the batch with.
type BatchStarted struct {
	ID string `json:"id"`
}

// runningMoves are the moves whose record says running, and whether a process holds each, as the runner counts them
// before it starts a move.
func (s *Server) runningMoves() ([]moves.RunningMove, error) {
	recs, err := s.d.Moves.Store.ListRecords()
	if err != nil {
		return nil, err
	}
	var out []moves.RunningMove
	for _, rec := range recs {
		if rec.Outcome.Status != store.StatusRunning {
			continue
		}
		live := s.d.Runner.Running(rec.ID)
		if !live && s.d.Moves.Locks.Held != nil {
			live = s.d.Moves.Locks.Held(moves.PidPath(s.d.Moves.Store.Dir(), rec.ID))
		}
		out = append(out, moves.RunningMove{ID: rec.ID, Plan: rec.Plan, Source: rec.Source, Live: live})
	}
	return out, nil
}

// checkBatch reads the request and checks it. It answers the refusal or failure itself and returns false when the
// batch did not pass.
func (s *Server) checkBatch(w http.ResponseWriter, r *http.Request) ([]batch.Checked, bool) {
	var req BatchRequest
	if !s.readJSON(w, r, &req) {
		return nil, false
	}
	running, err := s.runningMoves()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
		return nil, false
	}
	readPlan := func(path string) (plan.Plan, error) {
		p, ok := req.Plans[path]
		if !ok {
			return plan.Plan{}, help.Errorf("batch-invalid", "a plan file is read by the command line: v2v move start --batch reads "+path+" and sends the plan; send it under plans, or name the VM instead")
		}
		return p, nil
	}
	// one set of sources for every entry of the check (spec 3.4a)
	checked, err := batch.Check(r.Context(), s.d.Moves.Pinned(), req.Batch, running, readPlan, s.d.SourceCheck)
	if rs, ok := refusalsOf(err); ok {
		s.writeBatchRefused(w, rs)
		return nil, false
	}
	if err != nil {
		s.answerError(w, err, "plan-propose-failed", "fix the batch and try again")
		return nil, false
	}
	return checked, true
}

// writeBatchRefused answers a batch that would be refused, with every reason.
func (s *Server) writeBatchRefused(w http.ResponseWriter, refusals help.Refusals) {
	clean := make(help.Refusals, len(refusals))
	for i, m := range refusals {
		m.Message = s.redact(m.Message)
		clean[i] = m
	}
	s.writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: "the batch would be refused: " + clean.Error(),
		Next: "fix every reason listed and try again: POST " + Prefix + "/batches/check shows what is wrong with a batch without starting anything",
		Code: clean.HelpCode(), Help: help.Link(clean.HelpCode()), Refusals: clean})
}

func (s *Server) checkBatchCall(w http.ResponseWriter, r *http.Request) {
	checked, ok := s.checkBatch(w, r)
	if !ok {
		return
	}
	out := BatchCheck{Entries: make([]BatchCheckEntry, len(checked))}
	for i, c := range checked {
		label := c.Entry.VM
		if label == "" {
			label = c.Plan.VM.Name
		}
		out.Entries[i] = BatchCheckEntry{Index: i + 1, VM: label, Wave: c.Entry.Wave, Mode: c.Plan.Mode, Plan: c.Plan, Warnings: nonNil(c.Warnings)}
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *Server) startBatch(w http.ResponseWriter, r *http.Request) {
	checked, ok := s.checkBatch(w, r)
	if !ok {
		return
	}
	id, err := s.d.Runner.StartBatch(checked, startedBy(r))
	if err != nil {
		s.answerError(w, err, "move-start-failed", "try again; if it persists, tell v2vd's administrator")
		return
	}
	w.Header().Set("Location", Prefix+"/batches/"+id)
	s.writeJSON(w, http.StatusAccepted, BatchStarted{ID: id})
}

func (s *Server) listBatches(w http.ResponseWriter, _ *http.Request) {
	list, err := s.d.Runner.Batches()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(list))
}

func (s *Server) getBatch(w http.ResponseWriter, r *http.Request) {
	v, err := s.d.Runner.Batch(r.PathValue("id"))
	if err != nil {
		s.batchError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

func (s *Server) batchError(w http.ResponseWriter, err error) {
	s.answerError(w, err, "records-unreadable", "list the batches with GET "+Prefix+"/batches")
}

func (s *Server) switchoverBatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.d.Runner.SwitchoverBatch(id); err != nil {
		s.batchError(w, err)
		return
	}
	v, err := s.d.Runner.Batch(id)
	if err != nil {
		s.batchError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, v)
}

// cancelBatch cancels under the runner's own context, as cancelMove does, so a caller that goes away never cuts it short.
func (s *Server) cancelBatch(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Runner.CancelBatch(r.Context(), r.PathValue("id")); err != nil {
		s.batchError(w, err)
		return
	}
	v, err := s.d.Runner.Batch(r.PathValue("id"))
	if err != nil {
		s.batchError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, v)
}
