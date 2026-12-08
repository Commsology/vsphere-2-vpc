package api

import (
	"bytes"
	"net/http"
	"strconv"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/export"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/version"
)

// ExportCountHeader carries the number of moves in an export.
const ExportCountHeader = "X-Move-Count"

// exportMoves answers with the records of the moves named by the id parameter, which may repeat, or of every move
// when there is none, limited to the moves from the source named by the source parameter when there is one, as one .tar.gz archive. The archive is made whole before anything is sent, so a failure is
// answered as an error and not as a broken file. Every file in it passes the same secret filter as every other answer.
func (s *Server) exportMoves(w http.ResponseWriter, r *http.Request) {
	ids := r.URL.Query()["id"]
	var buf bytes.Buffer
	now := time.Now()
	var keep func(store.Record) bool
	if name := r.URL.Query().Get("source"); name != "" {
		keep = func(rec store.Record) bool { return s.d.Moves.RecordFrom(rec, name) }
	}
	n, err := export.WriteWhere(&buf, s.d.Moves.Store, ids, keep, s.redact, version.Version, now)
	if err != nil {
		if help.CodeOf(err) == "move-not-found" {
			s.writeCoded(w, http.StatusNotFound, err, "GET "+Prefix+"/moves lists every move")
			return
		}
		s.writeError(w, http.StatusInternalServerError, "moves-export-failed",
			"check that the data directory is readable and its volume is not full", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+export.FileName(ids, now)+`"`)
	w.Header().Set(ExportCountHeader, strconv.Itoa(n))
	_, _ = w.Write(buf.Bytes())
}
