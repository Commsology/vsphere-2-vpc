package api

import (
	"net/http"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// HelpEntry is one row of the help table: a message's code, what kind of message it is, its text as a format, and
// the path of its entry in the errors reference.
type HelpEntry struct {
	Code     string `json:"code"`
	Kind     string `json:"kind"`
	Template string `json:"template"`
	Link     string `json:"link"`
}

func helpEntry(e help.Entry) HelpEntry {
	return HelpEntry{Code: e.Code, Kind: string(e.Kind), Template: e.Template, Link: help.Link(e.Code)}
}

func (s *Server) helpList(w http.ResponseWriter, _ *http.Request) {
	entries := help.Entries()
	out := make([]HelpEntry, len(entries))
	for i, e := range entries {
		out[i] = helpEntry(e)
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *Server) helpOne(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	e, ok := help.Lookup(code)
	if !ok {
		s.writeError(w, http.StatusNotFound, "help-code-unknown", "list every code with GET "+Prefix+"/help", code)
		return
	}
	s.writeJSON(w, http.StatusOK, helpEntry(e))
}
