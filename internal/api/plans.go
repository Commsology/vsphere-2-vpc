// Copied from veeam-vpc-restore@14e0e58 internal/api/plans.go; changed: the plan is proposed by moves.Deps.Propose, which fills the defaults, and saved; a check call; the saved plans are listed and read; a Veeam plan is proposed by the same call, and moves.Deps.Propose chooses its restore point; the VPC check and licence code removed.

package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// readJSON decodes a request body, refusing unknown fields so a typo is not silently ignored.
func (s *Server) readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		s.writeError(w, http.StatusBadRequest, "request-body-invalid", "send a JSON body as described in "+Prefix+"/openapi.yaml", err.Error())
		return false
	}
	return true
}

// startedBy names the caller as a move's record and a saved plan keep it.
func startedBy(r *http.Request) string {
	id := caller(r)
	if id.Email == "" {
		return id.IAMID
	}
	return fmt.Sprintf("%s (%s)", id.Email, id.IAMID)
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// refusalsOf returns the reasons in err when it is a refusal of a plan.
func refusalsOf(err error) (help.Refusals, bool) {
	var rs help.Refusals
	if errors.As(err, &rs) && len(rs) > 0 {
		return rs, true
	}
	return nil, false
}

func (s *Server) proposePlan(w http.ResponseWriter, r *http.Request) {
	var req moves.ProposeRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	p, warnings, err := s.d.Moves.Propose(r.Context(), req)
	if rs, ok := refusalsOf(err); ok {
		s.writeRefused(w, rs)
		return
	}
	if err != nil {
		s.answerError(w, err, "plan-propose-failed", "check the request and try again")
		return
	}
	sp := store.SavedPlan{ID: newID(), Created: time.Now().UTC(), CreatedBy: startedBy(r), Plan: p, Warnings: warnings, SourceName: s.sourceName(p)}
	if err := s.d.Moves.Store.SavePlan(sp); err != nil {
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
		return
	}
	w.Header().Set("Location", Prefix+"/plans/"+sp.ID)
	s.writeJSON(w, http.StatusCreated, sp)
}

func (s *Server) checkPlan(w http.ResponseWriter, r *http.Request) {
	var p plan.Plan
	if !s.readJSON(w, r, &p) {
		return
	}
	warnings, err := s.d.Moves.CheckPlan(r.Context(), p)
	if rs, ok := refusalsOf(err); ok {
		s.writeRefused(w, rs)
		return
	}
	if err != nil {
		s.answerError(w, err, "plan-propose-failed", "check the plan and try again")
		return
	}
	s.writeJSON(w, http.StatusOK, struct {
		Warnings   []help.Message `json:"warnings"`
		SourceName string         `json:"sourceName,omitempty"`
	}{nonNil(warnings), s.sourceName(p)})
}

func (s *Server) listPlans(w http.ResponseWriter, _ *http.Request) {
	plans, err := s.d.Moves.Store.ListPlans()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(plans))
}

func (s *Server) noSuchPlan(w http.ResponseWriter, id string) {
	s.writeError(w, http.StatusNotFound, "plan-not-found", "list the saved plans with GET "+Prefix+"/plans", id)
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sp, err := s.d.Moves.Store.LoadPlan(id)
	if err != nil {
		s.noSuchPlan(w, id)
		return
	}
	s.writeJSON(w, http.StatusOK, sp)
}
