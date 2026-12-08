package api

import (
	"net/http"
	"strconv"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// InstallCommandHeader carries the one command that installs the downloaded agent file.
const InstallCommandHeader = "X-Install-Command"

// AgentFiles holds each move's per-move agent file for the customer-run install (spec 8.2).
type AgentFiles interface {
	AgentFile(moveID string) (guestpush.Download, error)
}

// agentFile sends the move's per-move agent file. The file holds the move's client key, so it goes only to a signed-in
// caller, is not cached, and is not passed through the secret filter, which would damage it.
func (s *Server) agentFile(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	var d guestpush.Download
	err := help.Errorf("agent-file-unavailable", rec.ID)
	if s.d.AgentFiles != nil {
		d, err = s.d.AgentFiles.AgentFile(rec.ID)
	}
	if err != nil {
		s.writeCoded(w, http.StatusNotFound, err, "the file exists while a move that installs the agent is running; GET "+Prefix+"/moves/"+rec.ID+" shows the move's state")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+d.Name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(d.Data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(InstallCommandHeader, d.Install)
	_, _ = w.Write(d.Data)
}
