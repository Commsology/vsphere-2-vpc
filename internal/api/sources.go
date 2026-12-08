package api

import (
	"net/http"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// sourceName is the name of the source a plan means in the set in force, or "" when it has none (an OVA plan, a kind
// with no source, or a plan whose source cannot be chosen).
func (s *Server) sourceName(p plan.Plan) string {
	ref, err := s.d.Moves.SourceOf(p)
	if err != nil || ref == nil {
		return ""
	}
	return ref.Name
}

// sourceRefused answers a request whose source could not be chosen or did not answer, and says whether it did. A name
// that is not known, of another kind, or missing where it is needed is the caller's to fix (400); a source being removed
// takes no new work (409); a source that does not answer is 502.
func (s *Server) sourceRefused(w http.ResponseWriter, err error) bool {
	switch help.CodeOf(err) {
	case "source-unknown", "source-kind-mismatch", "source-name-required", "source-address-mismatch":
		s.writeCoded(w, http.StatusBadRequest, err, "name a source of the right kind with ?source=<name>; GET "+Prefix+"/sources lists them")
	case "source-removing", "source-removed":
		s.writeCoded(w, http.StatusConflict, err, "use another source; GET "+Prefix+"/sources lists them")
	case "source-unreachable":
		s.writeCoded(w, http.StatusBadGateway, err, "try again when the source answers; GET "+Prefix+"/sources shows each source's last check")
	default:
		return false
	}
	return true
}

// SourceView is one source as GET /sources shows it. It is built field by field from the source, which holds no login,
// and its address has no login, path or default port.
type SourceView struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Address     string `json:"address"`
	Certificate string `json:"certificate"`
	Default     bool   `json:"default"`
	State       string `json:"state"`
	// Reachable, CheckedAt and Problem are the last reachability check, absent when v2vd has no check to run.
	Reachable *bool      `json:"reachable,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Problem   string     `json:"problem,omitempty"`
}

// listSources answers the sources in force with their last reachability check: a name lookup and a connection, made at
// most every 30 seconds and for every source at once, never a login.
func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	out := []SourceView{}
	set := s.d.Sources.Current()
	if set == nil {
		s.writeJSON(w, http.StatusOK, out)
		return
	}
	all := set.All()
	var reach map[string]sources.Reach
	if s.d.SourceCheck != nil {
		reach = s.d.SourceCheck.Status(r.Context(), all)
	}
	for _, src := range all {
		v := SourceView{Name: src.Name, Kind: string(src.Kind), Address: src.Address, Certificate: src.Certificate(),
			Default: src.Default, State: string(src.State)}
		if rc, ok := reach[src.Name]; ok {
			ok, at := rc.Reachable, rc.CheckedAt
			v.Reachable, v.CheckedAt, v.Problem = &ok, &at, rc.Problem
		}
		out = append(out, v)
	}
	s.writeJSON(w, http.StatusOK, out)
}
