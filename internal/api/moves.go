// Copied from veeam-vpc-restore@14e0e58 internal/api/restores.go; changed: moves for restores; a start request that names a plan or a saved plan; the move view with the predicted and measured stop; switchover, resume and release; no queue, export, serial or ledger calls; the log is redacted again; the move's lock decides who runs it.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// StartRequest starts a move from a plan in the request, a plan v2vd saved, or both. Both is a plan edited after it was
// proposed, sent with the id of the plan it came from, so that an OVA address the page was never shown in full can be put
// back. It is an object, not a bare plan, so a batch and a saved mapping can be named in it later.
type StartRequest struct {
	Mode   string     `json:"mode"`
	Plan   *plan.Plan `json:"plan"`
	PlanID string     `json:"planId"`
}

// MoveView is a move as GET /moves/{id} shows it: its record, which holds every pass's disk, bytes, start, end and
// rate, and what the record cannot say by itself.
type MoveView struct {
	Record store.Record `json:"record"`
	// RunHere is true when v2vd runs the move now; a move that another process runs, or that no process runs, has false.
	RunHere bool `json:"runHere"`
	// Attention is why v2vd did not continue a running move it could not resume.
	Attention *help.Message `json:"attention,omitempty"`
	// Predicted is how long a switchover would stop the VM, worked out from the record; Known is false until a repeat
	// pass has finished.
	Predicted moves.Prediction `json:"predicted"`
	// Measured is how long the VM was stopped, once the new server has answered.
	Measured *time.Duration `json:"measured,omitempty"`
	// SourceName is the source the move started on; empty for a record made before sources were named.
	SourceName string `json:"sourceName,omitempty"`
	// BareMetalBill is what the server of a bare metal move has billed, as of this answer; nil for any other move.
	BareMetalBill *BareMetalBill `json:"bareMetalBill,omitempty"`
}

// BareMetalBill is the server-hours a bare metal server has billed and an estimate of their cost, worked out by the
// record's own ServerHours and EstimatedUSD. HourlyKnown is false when the catalog gave no price, and EstimatedUSD is
// then 0. It is an estimate: the bill is IBM's.
type BareMetalBill struct {
	ServerHours  float64 `json:"serverHours"`
	EstimatedUSD float64 `json:"estimatedUsd"`
	HourlyUSD    float64 `json:"hourlyUsd"`
	HourlyKnown  bool    `json:"hourlyKnown"`
}

func billOf(b *store.BareMetalRecord, now time.Time) *BareMetalBill {
	if b == nil {
		return nil
	}
	usd, _ := b.EstimatedUSD(now)
	return &BareMetalBill{ServerHours: b.ServerHours(now), EstimatedUSD: usd, HourlyUSD: b.HourlyUSD, HourlyKnown: b.HourlyKnown}
}

// MoveItem is a move record as the move list and a start answer it, with the name of the source it started on (empty
// for a record made before sources were named).
type MoveItem struct {
	store.Record
	SourceName string `json:"sourceName,omitempty"`
}

func itemOf(rec store.Record) MoveItem {
	it := MoveItem{Record: rec}
	if rec.Source != nil {
		it.SourceName = rec.Source.Name
	}
	return it
}

// statusOf is the HTTP status of a coded refusal or failure from a move call.
func statusOf(code string) int {
	switch {
	case code == "move-limit-reached":
		return http.StatusTooManyRequests
	case code == "vm-not-found", code == "batch-not-found":
		return http.StatusNotFound
	case code == "source-unreachable":
		return http.StatusBadGateway
	case code == "switchover-not-warm", code == "batch-no-warm-moves", code == "move-not-running", code == "resume-move-finished", code == "move-already-running",
		code == "move-target-in-use", code == "move-vm-in-use", code == "bm-reuse-in-use", strings.HasPrefix(code, "release-move-"), code == "source-removed":
		return http.StatusConflict
	}
	if e, ok := help.Lookup(code); ok && e.Kind == help.Refusal {
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// answerError answers an error from a move or plan call. An error with a code is shown as it is, with the status its
// code gives; any other is shown under fallbackCode, whose template takes args and then the error's text.
func (s *Server) answerError(w http.ResponseWriter, err error, fallbackCode, next string, args ...any) {
	if code := help.CodeOf(err); code != "" {
		s.writeCoded(w, statusOf(code), err, next)
		return
	}
	s.writeError(w, http.StatusInternalServerError, fallbackCode, next, append(args, err.Error())...)
}

func (s *Server) noSuchMove(w http.ResponseWriter, id string) {
	s.writeError(w, http.StatusNotFound, "move-not-found", "v2v move status needs a move id: GET "+Prefix+"/moves lists every move, and the folders under the data directory's moves folder are named by id", id)
}

// record loads the move of the path, or answers that there is none.
func (s *Server) record(w http.ResponseWriter, r *http.Request) (store.Record, bool) {
	id := r.PathValue("id")
	rec, err := s.d.Moves.Store.LoadRecord(id)
	if err != nil {
		s.noSuchMove(w, id)
		return store.Record{}, false
	}
	return rec, true
}

// current is the record as it stands now, or fallback when it cannot be read.
func (s *Server) current(id string, fallback store.Record) store.Record {
	if rec, err := s.d.Moves.Store.LoadRecord(id); err == nil {
		return rec
	}
	return fallback
}

// planToStart is the plan a start request runs, and the source a saved plan was proposed from. A plan named by its id is
// the stored one, with its full OVA address, which is shown to nobody. A plan sent in the request is used as sent, with
// one exception: when the request also names a saved plan, and the sent plan's OVA address is that saved plan's address
// without its query, the saved plan's full address is put back. No other plan is read, so one caller cannot pick up
// another's pre-signed address. A plan that came from a saved plan starts on the source that plan was proposed from, so
// a change of default before the start never moves it from another source. It is false when the saved plan is not found.
func (s *Server) planToStart(req StartRequest) (plan.Plan, string, bool) {
	if req.Plan == nil {
		sp, err := s.d.Moves.Store.LoadPlan(req.PlanID)
		if err != nil {
			return plan.Plan{}, "", false
		}
		return sp.Plan, sp.SourceName, true
	}
	if req.PlanID == "" {
		return *req.Plan, "", true
	}
	sp, err := s.d.Moves.Store.LoadPlan(req.PlanID)
	if err != nil {
		return plan.Plan{}, "", false
	}
	if sp.Plan.OVA == nil {
		return *req.Plan, sp.SourceName, true
	}
	return req.Plan.WithSavedOVA(*sp.Plan.OVA), sp.SourceName, true
}

func (s *Server) startMove(w http.ResponseWriter, r *http.Request) {
	var req StartRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Plan == nil && req.PlanID == "" {
		s.writeError(w, http.StatusUnprocessableEntity, "move-start-needs-one-plan", "send the plan in the request, or the id of a saved plan from POST "+Prefix+"/plans, or both for a plan edited after it was proposed")
		return
	}
	if req.Mode != plan.ModeCold && req.Mode != plan.ModeWarm {
		s.writeError(w, http.StatusUnprocessableEntity, "move-needs-cold-or-warm", `set mode to "cold" or "warm"`)
		return
	}
	p, sourceName, ok := s.planToStart(req)
	if !ok {
		s.noSuchPlan(w, req.PlanID)
		return
	}
	if req.Mode == plan.ModeWarm && p.SourceKind() == plan.SourceVeeam {
		s.writeError(w, http.StatusUnprocessableEntity, "plan-veeam-cold-only", "start the plan with mode cold: a Veeam move restores a backup and is never warm")
		return
	}
	if p.Mode != req.Mode {
		s.writeError(w, http.StatusUnprocessableEntity, "move-mode-mismatch", "make them match: change mode in the request, or propose the plan again with warm set to match", req.Mode, p.Mode)
		return
	}
	// one set of sources for the whole start: the check, the choice of source and the login (spec 3.4a)
	md := s.d.Moves.Pinned()
	checked := p
	if checked.SourceName == "" {
		checked.SourceName = sourceName
	}
	if _, err := md.CheckPlan(r.Context(), checked); err != nil {
		if rs, ok := refusalsOf(err); ok {
			s.writeRefused(w, rs)
			return
		}
		s.answerError(w, err, "move-start-failed", "try again; if it persists, tell v2vd's administrator")
		return
	}
	rec, err := s.d.Runner.StartWith(req.Mode, p, startedBy(r), runner.StartOptions{SourceName: sourceName, Sources: md.Sources.Current()})
	if err != nil {
		s.answerError(w, err, "move-start-failed", "wait for a running move to end, or change the plan, and try again")
		return
	}
	w.Header().Set("Location", Prefix+"/moves/"+rec.ID)
	s.writeJSON(w, http.StatusAccepted, itemOf(rec))
}

// listMoves answers every move record, or with ?source=<name> the records of the moves from that source. A record made
// before sources were named counts as from the source its plan means now.
func (s *Server) listMoves(w http.ResponseWriter, r *http.Request) {
	recs, err := s.d.Moves.Store.ListRecords()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
		return
	}
	if name := r.URL.Query().Get("source"); name != "" {
		kept := recs[:0]
		for _, rec := range recs {
			if s.d.Moves.RecordFrom(rec, name) {
				kept = append(kept, rec)
			}
		}
		recs = kept
	}
	items := make([]MoveItem, 0, len(recs))
	for _, rec := range recs {
		items = append(items, itemOf(rec))
	}
	s.writeJSON(w, http.StatusOK, items)
}

func (s *Server) getMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	view := MoveView{Record: rec, RunHere: s.d.Runner.Running(rec.ID), Predicted: moves.PredictStop(rec), SourceName: itemOf(rec).SourceName, BareMetalBill: billOf(rec.BareMetal, time.Now())}
	if m, ok := s.d.Runner.Attention(rec.ID); ok {
		view.Attention = &m
	}
	if d, ok := moves.MeasuredStop(rec); ok {
		view.Measured = &d
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) switchoverMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	if _, err := moves.Switchover(s.d.Moves.Store, rec.ID); err != nil {
		s.answerError(w, err, "records-unreadable", "check v2vd's data directory")
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.current(rec.ID, rec))
}

// cancelMove asks the runner to cancel. The runner ends the move under its own context, so a caller that goes away
// never cuts a cancel or a fallback short; the request carries no timeout of its own.
func (s *Server) cancelMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	out, err := s.d.Runner.Cancel(r.Context(), rec.ID)
	if err != nil {
		s.answerError(w, err, "move-cancel-failed", "try again; the move's cancel request is kept", rec.ID)
		return
	}
	if out.ID == "" {
		out = rec
	}
	s.writeJSON(w, http.StatusAccepted, s.current(rec.ID, out))
}

func (s *Server) resumeMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	out, err := s.d.Runner.Resume(rec.ID)
	if err != nil {
		s.answerError(w, err, "move-resume-failed", "see why in GET "+Prefix+"/moves/"+rec.ID, rec.ID)
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.current(rec.ID, out))
}

func (s *Server) releaseMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	// Release deletes cloud resources one after another, so it runs to its end whether or not the caller stays.
	if err := s.d.Moves.Release(context.WithoutCancel(r.Context()), rec.ID); err != nil {
		s.answerError(w, err, "move-release-failed", "check the move's state with GET "+Prefix+"/moves/"+rec.ID+" and try again", rec.ID)
		return
	}
	s.writeJSON(w, http.StatusOK, s.current(rec.ID, rec))
}

// keepRequest is the body of a keep call: how many hours from now a kept failed bare metal server stays.
type keepRequest struct {
	Hours int `json:"hours"`
}

// keepMove moves the deletion time of a failed bare metal server that is kept stopped, up to 24 hours from its failure.
func (s *Server) keepMove(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	var req keepRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	out, err := s.d.Moves.KeepFailed(context.WithoutCancel(r.Context()), rec.ID, req.Hours)
	if err != nil {
		s.answerError(w, err, "move-release-failed", "check the move's state with GET "+Prefix+"/moves/"+rec.ID+" and try again", rec.ID)
		return
	}
	s.writeJSON(w, http.StatusOK, s.current(rec.ID, out))
}

// closePublish records that the operator withdrew a VBR publish by hand, and finishes the move's tidy-up.
func (s *Server) closePublish(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	if err := s.d.Moves.ClosePublish(context.WithoutCancel(r.Context()), rec.ID, startedBy(r)); err != nil {
		s.answerError(w, err, "move-release-failed", "check the move's state with GET "+Prefix+"/moves/"+rec.ID+" and try again", rec.ID)
		return
	}
	out, _ := s.d.Moves.Store.LoadRecord(rec.ID)
	s.writeJSON(w, http.StatusOK, s.current(rec.ID, out))
}

func (s *Server) moveLog(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	// a move that has written nothing yet has no log file; its log is empty
	text, _ := s.d.Moves.Store.ReadLog(rec.ID)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(s.redact(text)))
}

func finished(status string) bool { return status != store.StatusRunning }

// sendEvent sends one event; its data passes the secret filter like every JSON answer.
func (s *Server) sendEvent(w http.ResponseWriter, fl http.Flusher, name string, v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, s.redact(redactPlans(string(b)))); err != nil {
		return false
	}
	fl.Flush()
	return true
}

// moveEvents streams a move as server-sent events: "record" each time the record changes, "log" for each log line (a
// JSON string), and "end" with the final record. A stream opened late starts with the log lines so far. A stream
// opened on a finished move sends the record and then the end.
func (s *Server) moveEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	fl, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "streaming-unsupported", "use GET "+Prefix+"/moves/"+id+" instead")
		return
	}
	history, events, cancel := s.d.Runner.Subscribe(id)
	defer cancel()
	rec, err := s.d.Moves.Store.LoadRecord(id)
	if err != nil {
		s.noSuchMove(w, id)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if !s.sendEvent(w, fl, "record", rec) {
		return
	}
	if finished(rec.Outcome.Status) {
		s.sendEvent(w, fl, "end", rec)
		return
	}
	for _, line := range history {
		if !s.sendEvent(w, fl, "log", s.redact(line)) {
			return
		}
	}
	// A stream that a cookie session authorised ends when the session does: the check at connect is not enough for an
	// 8-hour session. A bearer stream has no session to end.
	recheck := time.NewTicker(streamRecheck)
	defer recheck.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-recheck.C:
			if s.sessionEnded(r) {
				return
			}
		case ev, open := <-events:
			if !open { // the stream fell behind or the move ended between two reads
				if cur, err := s.d.Moves.Store.LoadRecord(id); err == nil && finished(cur.Outcome.Status) {
					s.sendEvent(w, fl, "end", cur)
				}
				return
			}
			switch ev.Kind {
			case runner.EventLog:
				if !s.sendEvent(w, fl, "log", s.redact(ev.Line)) {
					return
				}
			case runner.EventRecord:
				if !s.sendEvent(w, fl, "record", ev.Record) {
					return
				}
			case runner.EventEnd:
				s.sendEvent(w, fl, "end", ev.Record)
				return
			}
		}
	}
}
