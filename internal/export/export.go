// Copied from veeam-vpc-restore@14e0e58 internal/store/export.go; changed: a package of its own; an allowlist of the
// four files a move keeps that are safe to export; every file goes through a redaction function before its checksum;
// chosen move ids; a readable summary of each move; folders that cannot be read are listed; the manifest names the tool
// and its moves; whole files are read, so a move still running exports cleanly.

// Package export writes move records as one gzip-compressed tar archive.
package export

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// Store is what an export reads. *store.FileStore satisfies it.
type Store interface {
	ListRecordsReport() ([]store.Record, []store.Unreadable, error)
	LoadRecord(id string) (store.Record, error)
	LogPath(id, name string) (string, error)
}

// File is one file listed in the manifest.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest is manifest.json, the last file of an archive: what made it, when, and a checksum of every other file.
type Manifest struct {
	ToolVersion string    `json:"toolVersion"`
	ExportedAt  time.Time `json:"exportedAt"`
	Moves       int       `json:"moves"`
	Files       []File    `json:"files"`
	Unreadable  []string  `json:"unreadable"`
	// MoveList names the source of each move in the archive.
	MoveList []MoveEntry `json:"moveList"`
}

// MoveEntry is one move of an archive with the name of the source it started on, or NoSource for a record made before
// sources were named.
type MoveEntry struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	// Target and BareMetal are set only for a move onto a bare metal server.
	Target    string          `json:"target,omitempty"`
	BareMetal *BareMetalFacts `json:"bareMetal,omitempty"`
}

// NoSource is what an export says of a move whose record has no source block.
const NoSource = "(before several sources)"

// The only files of a move's folder that an export reads. The worker key, the ticket token, the request files and a
// half-written record are never read.
const recordFile = "record.json"

var logFiles = []string{"log", "convert.log", "io.log", store.ConsoleFile}

// FileName is the name to give an archive made now: v2v-records-<UTC time>.tar.gz, or v2v-record-<id>-<UTC time>.tar.gz
// for one id.
func FileName(ids []string, now time.Time) string {
	ts := now.UTC().Format("20060102T150405Z")
	if len(ids) == 1 {
		return "v2v-record-" + ids[0] + "-" + ts + ".tar.gz"
	}
	return "v2v-records-" + ts + ".tar.gz"
}

// Write writes the moves with the given ids, or every move when ids is empty, to w. Each move gets a folder holding
// record.json, summary.txt and whichever of its logs exist; manifest.json comes last. Every file passes through
// redact before its checksum is taken. An unknown id returns move-not-found before anything is written. It returns
// the number of moves.
func Write(w io.Writer, st Store, ids []string, redact func(string) string, version string, now time.Time) (int, error) {
	return WriteWhere(w, st, ids, nil, redact, version, now)
}

// WriteWhere is Write for the moves that keep accepts, or every move when keep is nil: with ids, the chosen moves that
// keep accepts; without, every move that keep accepts. An unknown id is still an error, whatever keep says.
func WriteWhere(w io.Writer, st Store, ids []string, keep func(store.Record) bool, redact func(string) string, version string, now time.Time) (int, error) {
	if redact == nil {
		return 0, errors.New("export needs a redaction function")
	}
	var chosen []string
	var unreadable []string
	if len(ids) == 0 {
		recs, bad, err := st.ListRecordsReport()
		if err != nil {
			return 0, err
		}
		if chosen, err = folderNames(st, recs); err != nil {
			return 0, err
		}
		for _, u := range bad {
			unreadable = append(unreadable, redact(u.ID+": "+u.Err.Error()))
		}
		sort.Strings(unreadable)
	} else {
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			rec, err := st.LoadRecord(id)
			if err != nil {
				return 0, help.Errorf("move-not-found", id)
			}
			if keep != nil && !keep(rec) {
				continue
			}
			chosen = append(chosen, id)
		}
		sort.Strings(chosen)
	}

	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	m := Manifest{ToolVersion: version, ExportedAt: now.UTC(), Files: []File{}, Unreadable: []string{}, MoveList: []MoveEntry{}}
	m.Unreadable = append(m.Unreadable, unreadable...)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: now}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	// moveRedact is redact plus the rule for the move's OVA link: wherever the link appears, in a record, a summary or a
	// log, only the address without its query, user information and fragment is kept.
	var moveRedact func(string) string
	addRedacted := func(name string, data []byte) error {
		data = []byte(moveRedact(string(data)))
		sum := sha256.Sum256(data)
		m.Files = append(m.Files, File{Path: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
		return add(name, data)
	}
	read := func(id, name string) ([]byte, error) {
		p, err := st.LogPath(id, name)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(p)
	}

	for _, id := range chosen {
		raw, err := read(id, recordFile)
		if err != nil {
			return 0, err
		}
		var rec store.Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			return 0, fmt.Errorf("move %s: %w", id, err)
		}
		if keep != nil && !keep(rec) {
			continue
		}
		moveRedact = redactOVALink(redact, rec)
		src := NoSource
		if rec.Source != nil {
			src = rec.Source.Name
		}
		entry := MoveEntry{ID: id, Source: moveRedact(src)}
		if f := bareMetalFacts(rec, now, moveRedact); f != nil {
			entry.Target, entry.BareMetal = TargetBareMetal, f
		}
		m.MoveList = append(m.MoveList, entry)
		if err := addRedacted(id+"/"+recordFile, raw); err != nil {
			return 0, err
		}
		if err := addRedacted(id+"/summary.txt", []byte(SummaryAt(rec, now))); err != nil {
			return 0, err
		}
		for _, name := range logFiles {
			data, err := read(id, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, err
			}
			if err := addRedacted(id+"/"+name, data); err != nil {
				return 0, err
			}
		}
		m.Moves++
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := add("manifest.json", append(mb, '\n')); err != nil {
		return 0, err
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	return m.Moves, zw.Close()
}

// folderNames returns the ids of the moves by the names of their folders, which name the files an export reads. A
// record's own id field is not trusted: one that is empty, or names another folder, would export a move twice or fail.
// A store that does not say where its folders are is trusted for the ids of its records.
func folderNames(st Store, recs []store.Record) ([]string, error) {
	d, ok := st.(interface{ Dir() string })
	if !ok {
		var ids []string
		for _, r := range recs {
			ids = append(ids, r.ID)
		}
		return ids, nil
	}
	ents, err := os.ReadDir(filepath.Join(d.Dir(), "moves"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := st.LoadRecord(e.Name()); err == nil {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// redactOVALink returns redact with one more step for a move that has an OVA link: the link is replaced by the link
// without its query, user information and fragment, in plain and JSON-escaped form, and every secret part of the link is
// hidden wherever it stands alone.
func redactOVALink(redact func(string) string, rec store.Record) func(string) string {
	if rec.Plan.OVA == nil || rec.Plan.OVA.URL == "" {
		return redact
	}
	full := rec.Plan.OVA.URL
	safe := ova.SafeURL(full)
	secrets := ova.Secrets(full)
	if u, err := url.Parse(full); err == nil && u.User != nil {
		secrets = append(secrets, u.User.String())
	}
	escape := func(v string) string {
		b, err := json.Marshal(v)
		if err != nil {
			return v
		}
		return string(b[1 : len(b)-1])
	}
	return func(text string) string {
		text = strings.ReplaceAll(text, full, safe)
		text = strings.ReplaceAll(text, escape(full), escape(safe))
		return redact(ova.Redact(text, secrets))
	}
}
