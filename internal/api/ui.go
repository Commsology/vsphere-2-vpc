// Copied from veeam-vpc-restore@14e0e58 internal/api/ui.go; changed: a path outside assets/ with no file is a page link, whatever its last segment holds; built files are cached for good; the error is written by the server's own writeError, so it passes the secret filter.

package api

import (
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

// contentSecurityPolicy lets the page load only from its own origin. Carbon sets some inline styles, so
// style-src allows them; no script is ever inline or from elsewhere.
const contentSecurityPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// servePage serves the built web interface: the file the path names, or index.html for any other
// non-API path, so a page link still works after a reload.
func (s *Server) servePage(w http.ResponseWriter, r *http.Request) bool {
	if s.d.UI == nil || strings.HasPrefix(r.URL.Path, Prefix+"/") || r.URL.Path == Prefix {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeError(w, http.StatusMethodNotAllowed, "method-not-allowed", "use GET", r.URL.Path)
		return true
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if f, err := s.d.UI.Open(name); err == nil {
		if st, err := f.Stat(); err == nil && !st.IsDir() {
			s.sendFile(w, r, name, f)
			return true
		}
		f.Close()
	}
	if strings.HasPrefix(name, "assets/") { // a missing built file is a 404, not the page; any other path is a page link, and a move id may hold a dot
		return false
	}
	f, err := s.d.UI.Open("index.html")
	if err != nil {
		return false
	}
	s.sendFile(w, r, "index.html", f)
	return true
}

func (s *Server) sendFile(w http.ResponseWriter, r *http.Request, name string, f fs.File) {
	defer f.Close()
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("Referrer-Policy", "no-referrer")
	// Built files carry a hash of their content in their names, so one never changes; the page names them and must be asked again.
	if strings.HasPrefix(name, "assets/") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else if name == "index.html" {
		h.Set("Cache-Control", "no-cache")
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, f)
}
