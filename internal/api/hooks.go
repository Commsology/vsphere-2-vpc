package api

import (
	"net/http"

	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
)

// listHooks answers the names of the hooks installed in v2vd's hooks folder, which a plan's hooks section may name.
func (s *Server) listHooks(w http.ResponseWriter, _ *http.Request) {
	names, err := hook.List(hook.Dir(s.d.Moves.Store.Dir()))
	if err != nil {
		s.writeCoded(w, http.StatusConflict, err, "fix the hooks folder in v2vd's data directory so that only its owner can write to it")
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(names))
}
