package moves

import (
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// Key is the value of one disk key, read on the machine that runs the move. It must never reach a log, a record, a
// plan file or a message: every value goes into the move's KeyRedaction as it is read.
type Key struct {
	Device string
	Kind   string
	Value  string
}

// KeyRedaction holds the key values of one move and hides them in anything that passes through it. It is safe for
// concurrent use. Its filter sits after the filter for the passwords and the API key.
type KeyRedaction struct {
	mu     sync.Mutex
	values []string
}

// Add makes the filter hide these values from now on.
func (r *KeyRedaction) Add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		if v != "" {
			r.values = append(r.values, v)
		}
	}
}

func (r *KeyRedaction) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.values...)
}

// Redact replaces every key value in text with ****, in the forms NewRedactWriter knows.
func (r *KeyRedaction) Redact(text string) string { return redactString(text, r.snapshot()...) }

// Func is the filter an engine takes as Deps.Redact: base first (nil for none), then the key values, which are read at
// the time of each call, so a value added later is hidden from then on.
func (r *KeyRedaction) Func(base func(string) string) func(string) string {
	return func(text string) string {
		if base != nil {
			text = base(text)
		}
		return r.Redact(text)
	}
}

// Writer wraps w so that key values written to it come out as ****, including those added after the call.
func (r *KeyRedaction) Writer(w io.Writer) io.Writer { return keyWriter{r: r, w: w} }

type keyWriter struct {
	r *KeyRedaction
	w io.Writer
}

func (k keyWriter) Write(p []byte) (int, error) {
	if _, err := NewRedactWriter(k.w, k.r.snapshot()...).Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// KeyDir is the key folder of a data directory: the only place a plan's file: key can come from.
func KeyDir(dataDir string) string { return filepath.Join(dataDir, "disk-keys") }

// KeySource is where keys are read from. A plan reaches v2vd from any signed-in user, so a plan may name only a
// variable that starts with plan.KeyEnvPrefix and a file inside Dir.
type KeySource struct {
	// Dir is the key folder, KeyDir of the data directory. Empty means no file key can be read.
	Dir string
	// Getenv reads an environment variable; nil means os.Getenv.
	Getenv func(string) string
	// UID is the user the key folder and key files must belong to; nil means os.Getuid.
	UID func() int
	// Log receives the exact reason a key is unavailable. It is for the operator of v2vd and never goes to a caller;
	// nil means the standard logger.
	Log func(string)
}

func (s KeySource) getenv(name string) string {
	if s.Getenv != nil {
		return s.Getenv(name)
	}
	return os.Getenv(name)
}

func (s KeySource) uid() int {
	if s.UID != nil {
		return s.UID()
	}
	return os.Getuid()
}

// unavailable logs why a key cannot be used and returns the one refusal a caller sees, which does not say whether the
// variable or file is missing, empty or unsafe: otherwise a caller could probe v2vd's environment and files.
func (s KeySource) unavailable(device, from, reason string) error {
	line := fmt.Sprintf("disk key for %s (%s) is unavailable: %s", device, from, reason)
	if s.Log != nil {
		s.Log(line)
	} else {
		log.Print(line)
	}
	return help.Errorf("disk-key-unavailable", device)
}

// ReadKeys reads every key the plan names. Each value is added to red the moment it is read, before anything else can
// use it. A malformed reference stops the read with disk-key-invalid, and a key that cannot be read with
// disk-key-unavailable; neither error text holds a value. An unsafe key file is not read.
func ReadKeys(p plan.Plan, src KeySource, red *KeyRedaction) ([]Key, error) {
	var keys []Key
	for i, k := range p.Guest.DiskKeys {
		scheme, ref, ok := plan.SplitFrom(k.From)
		if !ok {
			return nil, help.Errorf("disk-key-invalid", fmt.Sprintf("guest.diskKeys entry %d", i+1), "from must be env:V2V_DISK_KEY_NAME or file:NAME")
		}
		var value string
		switch scheme {
		case "env":
			value = src.getenv(ref)
			red.Add(value)
			if value == "" {
				return nil, src.unavailable(k.Device, k.From, "the environment variable is not set or is empty")
			}
		case "file":
			b, reason := src.readKeyFile(ref)
			if reason != "" {
				return nil, src.unavailable(k.Device, k.From, reason)
			}
			value = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
			red.Add(value)
			if value == "" {
				return nil, src.unavailable(k.Device, k.From, "the file is empty")
			}
		}
		keys = append(keys, Key{Device: k.Device, Kind: k.KindOrDefault(), Value: value})
	}
	return keys, nil
}

// CheckKeys says whether every key the plan names could be read, without reading a value: an environment variable
// must be set and not empty, and a file must pass the same checks as a read. It returns a disk-key-unavailable refusal
// for each key that fails.
func CheckKeys(p plan.Plan, src KeySource) help.Refusals {
	var r help.Refusals
	for _, k := range p.Guest.DiskKeys {
		scheme, ref, ok := plan.SplitFrom(k.From)
		if !ok {
			continue // plan.Check has refused it as disk-key-invalid
		}
		var err error
		switch scheme {
		case "env":
			if src.getenv(ref) == "" {
				err = src.unavailable(k.Device, k.From, "the environment variable is not set or is empty")
			}
		case "file":
			f, reason := src.openKeyFile(ref)
			if reason != "" {
				err = src.unavailable(k.Device, k.From, reason)
			} else {
				if info, serr := f.Stat(); serr == nil && info.Size() == 0 {
					err = src.unavailable(k.Device, k.From, "the file is empty")
				}
				f.Close()
			}
		}
		if err != nil {
			r = append(r, help.FromError(err))
		}
	}
	return r
}

// keyFolder returns the resolved key folder, or why it cannot be used: it must exist, belong to the current user and
// not be writable by its group or others.
func (s KeySource) keyFolder() (string, string) {
	if s.Dir == "" {
		return "", "no key folder is set"
	}
	real, err := filepath.EvalSymlinks(s.Dir)
	if err != nil {
		return "", "the key folder " + s.Dir + " does not exist"
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", "the key folder " + s.Dir + " is not a folder"
	}
	if modeBitsApply && info.Mode().Perm()&0o022 != 0 {
		return "", "the key folder " + s.Dir + " is writable by its group or by others"
	}
	if !ownedBy(info, s.uid()) {
		return "", "the key folder " + s.Dir + " belongs to another user"
	}
	return real, ""
}

// openKeyFile opens the key file called name in the key folder and checks the open file, not the name, so the file
// cannot change between the check and the read. A symbolic link may only lead to a file inside the folder.
func (s KeySource) openKeyFile(name string) (*os.File, string) {
	real, reason := s.keyFolder()
	if reason != "" {
		return nil, reason
	}
	target, err := filepath.EvalSymlinks(filepath.Join(real, name))
	if err != nil {
		return nil, "the key file " + name + " does not exist"
	}
	if rel, err := filepath.Rel(real, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "the key file " + name + " is a symbolic link to a file outside the key folder"
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, "the key file " + name + " cannot be opened"
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, "the key file " + name + " cannot be examined"
	}
	if reason := unsafeKeyFile(info, s.uid()); reason != "" {
		f.Close()
		return nil, "the key file " + name + ": " + reason
	}
	return f, ""
}

func (s KeySource) readKeyFile(name string) ([]byte, string) {
	f, reason := s.openKeyFile(name)
	if reason != "" {
		return nil, reason
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, "the key file " + name + " cannot be read"
	}
	return b, ""
}

// unsafeKeyFile is why a key file may not be used, or "" when it may: it must be a regular file, owned by uid, that no
// group or other user can access.
func unsafeKeyFile(info fs.FileInfo, uid int) string {
	if !info.Mode().IsRegular() {
		return "it is not a regular file"
	}
	if modeBitsApply && info.Mode().Perm()&0o077 != 0 {
		return "its mode lets other users read or write it"
	}
	if !ownedBy(info, uid) {
		return "it is owned by another user"
	}
	return ""
}

// DiskKeyReader is the engine's ReadKeys for a data directory: it reads the keys of a plan from the environment of this
// process and from the key folder of dataDir, and gives the engine the move's own redaction filter. The values are in
// the filter before ReadKeys returns, also when a later key cannot be read.
func DiskKeyReader(dataDir string) engine.KeyReader {
	return func(p plan.Plan) ([]worker.KeyFile, func(func(string) string) func(string) string, error) {
		red := &KeyRedaction{}
		keys, err := ReadKeys(p, KeySource{Dir: KeyDir(dataDir)}, red)
		files := make([]worker.KeyFile, len(keys))
		for i, k := range keys {
			files[i] = worker.KeyFile{Device: k.Device, Value: k.Value}
		}
		return files, red.Func, err
	}
}
