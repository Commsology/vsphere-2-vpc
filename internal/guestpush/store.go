package guestpush

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Store keeps each move's per-move file for the customer-run install. The file holds the move's client key, so the
// folder and the files are owner-only, and the engine removes a file when its move ends.
type Store struct{ dir string }

// NewStore keeps files in dir, which is made when the first file is put.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Download is a file offered to the customer.
type Download struct {
	// Name is the file name to save it as.
	Name string
	// Install is the one command that installs it.
	Install string
	Data    []byte
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// systems maps a system to the suffix of its stored file, its download name and its install command.
var systems = []struct{ goos, name, install string }{
	{"linux", "v2v-guest", CustomerInstallLinux},
	{"windows", WindowsAgentName, CustomerInstallWindows},
}

func (s *Store) path(moveID, goos string) (string, bool) {
	if !plainName.MatchString(moveID) || moveID == ".." {
		return "", false
	}
	return filepath.Join(s.dir, moveID+"."+goos), true
}

// Put keeps the move's file for goos, "linux" or "windows", replacing an earlier one.
func (s *Store) Put(moveID, goos string, data []byte) error {
	p, ok := s.path(moveID, goos)
	if !ok {
		return help.Errorf("agent-file-invalid", "the move id is not a plain name")
	}
	known := false
	for _, sys := range systems {
		known = known || sys.goos == goos
	}
	if !known {
		return help.Errorf("agent-file-invalid", "the system must be linux or windows")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return help.Errorf("agent-file-invalid", err)
	}
	_ = os.Remove(p)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return help.Errorf("agent-file-invalid", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return help.Errorf("agent-file-invalid", err)
	}
	if err := f.Close(); err != nil {
		return help.Errorf("agent-file-invalid", err)
	}
	return nil
}

// AgentFile returns the move's file, or agent-file-unavailable when it has none.
func (s *Store) AgentFile(moveID string) (Download, error) {
	for _, sys := range systems {
		p, ok := s.path(moveID, sys.goos)
		if !ok {
			break
		}
		if data, err := os.ReadFile(p); err == nil {
			return Download{Name: sys.name, Install: sys.install, Data: data}, nil
		}
	}
	return Download{}, help.Errorf("agent-file-unavailable", moveID)
}

// Remove deletes the move's file; a move with none is not an error.
func (s *Store) Remove(moveID string) error {
	for _, sys := range systems {
		p, ok := s.path(moveID, sys.goos)
		if !ok {
			return nil
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return help.Errorf("agent-file-invalid", err)
		}
	}
	return nil
}
