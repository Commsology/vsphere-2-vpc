package api

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// ConsoleMaxBytes is the most of the console's output the call answers: the last part of what was read.
const ConsoleMaxBytes = 256 * 1024

// consoleMargin is read beyond ConsoleMaxBytes, more than the longest secret. A read that was cut loses its partial
// first line before the filter runs, so a secret cut at the head does not show; the filter runs, then the text is cut
// to ConsoleMaxBytes.
const consoleMargin = 4 * 1024

// consoleListen is how long one call reads the console; for a wake it counts from the return, which is sent once the
// console has attached (up to 3 seconds after it opens). IBM's console sends no earlier output when it is opened, only
// its banner and what the guest prints from then on (B-9), so a plain read shows only what arrives while it listens.
const consoleListen = 5 * time.Second

// consoleServer finds the server of a move that the console call reads. which is "target" (the new server) or
// "worker". It returns the server's id, or says in code why there is none.
func consoleServer(rec store.Record, which string) (id, code string) {
	if which == "target" && rec.Plan.Target.IsBareMetal() {
		return bareMetalConsoleServer(rec)
	}
	for _, en := range rec.Ledger.Entries {
		if en.Type != "instance" {
			continue
		}
		switch which {
		case "target":
			if en.Name != rec.Plan.Target.Name {
				continue
			}
		default:
			if !strings.HasSuffix(en.Name, "-"+rec.ID+"-worker") {
				continue
			}
		}
		switch {
		case en.State == store.EntryDeleted:
			return "", "console-server-gone"
		case en.ID != "":
			return en.ID, ""
		}
	}
	if which == "target" && rec.Outcome.TargetInstanceID != "" {
		return rec.Outcome.TargetInstanceID, ""
	}
	return "", "console-server-not-created"
}

// bareMetalConsoleServer finds the bare metal server of a move: the server ledger entry the move made.
func bareMetalConsoleServer(rec store.Record) (id, code string) {
	for _, en := range rec.Ledger.Entries {
		if en.Type != store.LedgerBareMetalServer {
			continue
		}
		switch {
		case en.State == store.EntryDeleted:
			return "", "console-server-gone"
		case en.ID != "":
			return en.ID, ""
		}
	}
	if rec.Outcome.TargetInstanceID != "" {
		return rec.Outcome.TargetInstanceID, ""
	}
	return "", "console-server-not-created"
}

// tail returns the last max bytes of text, cut at the start of a character.
func tail(text string, max int) string {
	if len(text) <= max {
		return text
	}
	text = text[len(text)-max:]
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text
}

// moveConsole answers with the serial console output of the move's new server, or of its worker with ?server=worker.
// It only listens: it takes the console from no other session and types nothing into the guest, so a console another
// session holds answers 409 console-in-use. ?copy=saved answers the new server's console that the engine saved in the
// confirm step, marked with the header X-Console-Saved: true; with no ?copy, that copy is answered for a move that ended
// without success and whose new server is gone, and a server that exists is read live.
func (s *Server) moveConsole(w http.ResponseWriter, r *http.Request) {
	s.answerConsole(w, r, false)
}

// wakeConsole is moveConsole that first sends a return, so a login prompt prints. It types into the guest, so it is a
// POST, and it still takes the console from no other session.
func (s *Server) wakeConsole(w http.ResponseWriter, r *http.Request) {
	s.answerConsole(w, r, true)
}

func (s *Server) answerConsole(w http.ResponseWriter, r *http.Request, wake bool) {
	rec, ok := s.record(w, r)
	if !ok {
		return
	}
	which := r.URL.Query().Get("server")
	if which == "" {
		which = "target"
	}
	if which != "target" && which != "worker" {
		s.writeError(w, http.StatusBadRequest, "console-server-invalid", "use ?server=target for the new server or ?server=worker for the worker, or leave it out", which)
		return
	}
	copyWanted := r.URL.Query().Get("copy")
	if copyWanted != "" && copyWanted != "saved" && copyWanted != "live" {
		s.writeError(w, http.StatusBadRequest, "console-copy-invalid", "use ?copy=saved for the copy v2vd saved, ?copy=live to read the console now, or leave it out", copyWanted)
		return
	}
	bareMetal := which == "target" && rec.Plan.Target.IsBareMetal()
	if bareMetal && wake {
		s.writeError(w, http.StatusBadRequest, "console-wake-bare-metal", "a bare metal server's console takes no keys from the view; read it with GET "+Prefix+"/moves/"+rec.ID+"/console", rec.ID)
		return
	}
	writeSaved := func(text string) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Console-Saved", "true")
		_, _ = w.Write([]byte(text))
	}
	if !wake && copyWanted == "saved" {
		text, ok := "", false
		if which == "target" {
			text, ok = s.savedConsole(rec.ID)
		}
		if !ok {
			s.writeError(w, http.StatusNotFound, "console-not-saved", "read the console now with ?copy=live, or read the move's log, GET "+Prefix+"/moves/"+rec.ID+"/log", which, rec.ID)
			return
		}
		writeSaved(text)
		return
	}
	// a bare metal server's console is the one saved copy once the move has ended; ?copy=live reads the server
	if bareMetal && copyWanted == "" && rec.Outcome.Status != store.StatusRunning {
		if text, ok := s.savedConsole(rec.ID); ok {
			writeSaved(text)
			return
		}
	}
	id, code := consoleServer(rec, which)
	// with no choice, a move that ended without success and whose new server cannot be read answers the saved copy
	if code != "" && !wake && copyWanted == "" && which == "target" && rec.Outcome.Status != store.StatusRunning && rec.Outcome.Status != store.StatusSucceeded {
		if text, ok := s.savedConsole(rec.ID); ok {
			writeSaved(text)
			return
		}
	}
	switch code {
	case "console-server-not-created":
		s.writeError(w, http.StatusConflict, code, "the server is made part way through the move; watch the move with GET "+Prefix+"/moves/"+rec.ID+" and try again once it exists", which, rec.ID)
		return
	case "console-server-gone":
		s.writeError(w, http.StatusGone, code, "the console of a deleted server cannot be read; the move's log, GET "+Prefix+"/moves/"+rec.ID+"/log, says what happened", which, rec.ID)
		return
	}
	var text string
	var err error
	if bareMetal {
		text, err = s.d.Moves.ReadBareMetalConsole(r.Context(), rec.Plan.Target.Region, id, consoleListen, ConsoleMaxBytes+consoleMargin)
	} else {
		text, err = s.d.Moves.ReadConsole(r.Context(), rec.Plan.Target.Region, id, consoleListen, vpc.ConsoleRead{Max: ConsoleMaxBytes + consoleMargin, Wake: wake})
	}
	if errors.Is(err, vpc.ErrConsoleInUse) {
		s.writeError(w, http.StatusConflict, "console-in-use", "close the other serial console session, or wait for it to end: VPC ends an idle session after 10 minutes and any session after 60; then try again", which)
		return
	}
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "console-read-failed", "check that the server still exists and is running, and v2vd's IBM Cloud access, then try again", which, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(tail(s.redact(vpc.DropPartialHead(text, ConsoleMaxBytes+consoleMargin)), ConsoleMaxBytes)))
}

// savedConsole is the console output the engine saved for the move, filtered again, or false when none was saved.
func (s *Server) savedConsole(id string) (string, bool) {
	p, err := s.d.Moves.Store.LogPath(id, store.ConsoleFile)
	if err != nil {
		return "", false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	return tail(s.redact(vpc.DropPartialHead(string(b), ConsoleMaxBytes)), ConsoleMaxBytes), true
}
