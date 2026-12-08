// Copied from veeam-vpc-restore@14e0e58 internal/api/read.go (the VBR listings only); changed: the machines and their restore points come from moves.Deps, which logs in to VBR with the settings in v2vd's environment; no VBR server list, VPC listings or region and VPC query; VBR settings that are missing answer 409 source-not-configured; every answer passes the secret filter.

package api

import (
	"net/http"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// backupsFailed answers a failed VBR listing. A coded error keeps its code: source-not-configured and the VBR settings
// errors are the administrator's to fix, so they are 409, and the codes the VBR client gives are 502 because VBR answered badly or not at all. Any other
// error is vbr-request-failed.
func (s *Server) backupsFailed(w http.ResponseWriter, err error) {
	if s.sourceRefused(w, err) {
		return
	}
	switch code := help.CodeOf(err); code {
	case "":
		s.writeError(w, http.StatusBadGateway, "vbr-request-failed", "check that the VBR server is running and that the VBR login in v2vd's environment still works, then try again", err.Error())
	case "source-not-configured", "vbr-settings-incomplete", "vbr-tls-both-settings", "vbr-ca-file-unusable", "v2vd-setting-invalid":
		s.writeCoded(w, http.StatusConflict, err, "set the VBR settings in v2vd's environment and restart v2vd")
	default:
		s.writeCoded(w, http.StatusBadGateway, err, "check that the VBR server is running and that the VBR login in v2vd's environment still works, then try again")
	}
}

func (s *Server) vbrVMs(w http.ResponseWriter, r *http.Request) {
	vms, err := s.d.Moves.Backups(r.Context(), r.URL.Query().Get("source"))
	if err != nil {
		s.backupsFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(vms))
}

// vbrRestorePoints answers the restore points of a machine, newest first. The machine is named by the name VBR gives
// it, because ids change on every import.
func (s *Server) vbrRestorePoints(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("name")
	views, err := s.d.Moves.RestorePoints(r.Context(), r.URL.Query().Get("source"), machine)
	if err != nil {
		s.backupsFailed(w, err)
		return
	}
	if len(views) == 0 {
		s.writeError(w, http.StatusNotFound, "no-restore-points",
			"list the machines VBR has with GET "+Prefix+"/vbr/vms (v2v backups list) and use one of those names", `"`+machine+`"`)
		return
	}
	s.writeJSON(w, http.StatusOK, views)
}
