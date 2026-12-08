// Copied from veeam-vpc-restore@14e0e58 internal/api/settings.go; changed: v2vd's settings, with the vCenter and VBR hosts and no VBR server list, Tags or worker image.

package api

import "net/http"

// Settings are what v2vd was started with that the web interface may show. It holds no credential: v2vd builds it field
// by field, so a new secret setting does not appear here by accident. VCenter, VBR, HyperV, OCPV and Classic are the host each source is
// reached at, and empty when that source is not set.
type Settings struct {
	DefaultRegion        string `json:"defaultRegion"`
	DefaultWorkerProfile string `json:"defaultWorkerProfile"`
	DefaultWorkerBootGB  int    `json:"defaultWorkerBootGB"`
	MaxMoves             int    `json:"maxMoves"`
	MaxVeeamMoves        int    `json:"maxVeeamMoves"`
	AccessGroup          string `json:"accessGroup"`
	VCenter              string `json:"vcenter"`
	VBR                  string `json:"vbr"`
	HyperV               string `json:"hyperv"`
	OCPV                 string `json:"ocpv"`
	Classic              string `json:"classic"`
	PrivateEndpoints     bool   `json:"privateEndpoints"`
	// DefaultTags fill the plan form's Tags field when it is blank; empty means none.
	DefaultTags []string `json:"defaultTags"`
	Version     string   `json:"version"`
}

func (s *Server) settings(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.d.Settings)
}
