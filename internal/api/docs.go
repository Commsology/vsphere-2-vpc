package api

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// docsPrefix is where the interactive API reference is served. It is outside Prefix so that it needs no login:
// the page and its files are fixed and hold no data, and the calls it makes carry the user's own session.
const docsPrefix = "/api/docs"

// docsFiles is the interactive API reference: Swagger UI (swagger-ui-dist, Apache License 2.0, with its LICENSE and
// NOTICE), a small starter and a page. Nothing loads from outside the program.
//
//go:embed apidocs
var docsFiles embed.FS

func (s *Server) docs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeError(w, http.StatusMethodNotAllowed, "method-not-allowed", "use GET", r.URL.Path)
		return
	}
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, docsPrefix), "/")
	if name == "" {
		name = "index.html"
	}
	if name != path.Base(name) { // the files are flat; a path inside is never one of them
		s.writeError(w, http.StatusNotFound, "no-such-call", "see "+docsPrefix+" for the API reference", r.URL.Path)
		return
	}
	f, err := docsFiles.Open("apidocs/" + name)
	if err != nil {
		s.writeError(w, http.StatusNotFound, "no-such-call", "see "+docsPrefix+" for the API reference", r.URL.Path)
		return
	}
	if st, err := f.Stat(); err != nil || st.IsDir() {
		f.Close()
		s.writeError(w, http.StatusNotFound, "no-such-call", "see "+docsPrefix+" for the API reference", r.URL.Path)
		return
	}
	s.sendFile(w, r, name, f.(fs.File))
}
