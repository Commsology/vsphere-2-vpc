package api

import (
	"net/http"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
)

func (s *Server) mappings() *mapping.Store { return mapping.NewStore(s.d.Moves.Store.Dir()) }

// mappingError answers with the status that fits the code of a mapping error.
func (s *Server) mappingError(w http.ResponseWriter, err error) {
	switch help.CodeOf(err) {
	case "mapping-not-found":
		s.writeCoded(w, http.StatusNotFound, err, "list the saved mappings with GET "+Prefix+"/mappings")
	case "mapping-invalid", "mapping-source-unknown":
		s.writeCoded(w, http.StatusUnprocessableEntity, err, "fix the mapping and send it again")
	default:
		s.writeError(w, http.StatusInternalServerError, "records-unreadable", "check v2vd's data directory", err.Error())
	}
}

func (s *Server) listMappings(w http.ResponseWriter, _ *http.Request) {
	all, err := s.mappings().List()
	if err != nil {
		s.mappingError(w, err)
		return
	}
	if all == nil {
		all = []mapping.Mapping{}
	}
	s.writeJSON(w, http.StatusOK, all)
}

func (s *Server) getMapping(w http.ResponseWriter, r *http.Request) {
	m, err := s.mappings().Load(r.PathValue("name"))
	if err != nil {
		s.mappingError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, m)
}

// putMapping saves the mapping of the name in the path. A body with no name takes the name from the path; a body
// with another name is refused.
func (s *Server) putMapping(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var m mapping.Mapping
	if !s.readJSON(w, r, &m) {
		return
	}
	if m.Name == "" {
		m.Name = name
	}
	if m.Name != name {
		s.writeError(w, http.StatusUnprocessableEntity, "mapping-invalid", "send the mapping to the path of its own name",
			"the mapping is named "+m.Name+" but the path names "+name)
		return
	}
	if err := s.d.Moves.CheckMappingSources(m); err != nil {
		s.mappingError(w, err)
		return
	}
	if err := s.mappings().Save(m); err != nil {
		s.mappingError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, m)
}

func (s *Server) deleteMapping(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.mappings().Delete(name); err != nil {
		s.mappingError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, struct {
		Deleted string `json:"deleted"`
	}{name})
}
