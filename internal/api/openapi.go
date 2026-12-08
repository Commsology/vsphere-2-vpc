// Copied from veeam-vpc-restore@14e0e58 internal/api/openapi.go; changed: none.

package api

import (
	_ "embed"
	"net/http"
)

// OpenAPI is the description of the API, served at GET /api/v1/openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPI []byte

func (s *Server) openAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(OpenAPI)
}
