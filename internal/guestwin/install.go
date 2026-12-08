package guestwin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
)

// Names on the guest. The data folder holds the program (the push script runs `uninstall` from it, as
// internal/guestpush expects), the ledger, the state and the session's files.
const (
	DataDir     = `C:\ProgramData\v2v-guest`
	BinaryName  = "v2v-guest.exe"
	ServiceName = "v2v-guest"
	ledgerName  = "ledger.json"
)

// ErrInUse is returned by FileSystem.Remove and RemoveAll for a file that is a running program, which Windows cannot delete.
var ErrInUse = errors.New("the file is a running program")

// Services is the Windows service manager. The Windows implementation uses golang.org/x/sys/windows/svc/mgr.
type Services interface {
	// Create adds an automatic-start service that runs exe with args as LocalSystem.
	Create(name, display, exe string, args ...string) error
	Start(name string) error
	// Stop stops the service and waits until it has stopped; a service that is not running is not an error.
	Stop(name string) error
	// Delete removes the service; one that is gone is not an error.
	Delete(name string) error
}

// FileSystem is the file system as the agent needs it.
type FileSystem interface {
	Exists(path string) (bool, error)
	// CheckFolder returns an error unless the existing folder is owned by SYSTEM or Administrators, has the protected
	// access list of SYSTEM and Administrators only (CheckProtectedSDDL), and is not a link, and every entry below it is
	// not a link or reparse point, is owned by SYSTEM or Administrators and grants only them (CheckEntrySDDL).
	CheckFolder(path string) error
	// MkdirNew creates the folder in one call, owned by Administrators with that access list from the start, and fails if
	// it already exists.
	MkdirNew(path string) error
	WriteFile(path string, data []byte) error
	ReadFile(path string) ([]byte, error)
	Remove(path string) error
	RemoveAll(path string) error
	// RemoveAfterExit schedules the removal of paths under the data folder for the next restart, which is the earliest
	// Windows lets go of a running program; it takes no other path.
	RemoveAfterExit(paths ...string) error
}

// Journals are the NTFS volumes' USN journals. The agent needs one on every volume to say anything at a reboot; it makes
// one where a volume has none, records it, and deletes only those at uninstall.
type Journals interface {
	Volumes() ([]string, error)
	Active(volume string) (bool, error)
	Create(volume string) error
	// Delete deletes the journal; a volume with none is not an error.
	Delete(volume string) error
}

// Options say where to install and how to reach the system. Tests replace every field that calls Windows.
type Options struct {
	Dir      string // the data folder; DataDir unless a test says otherwise
	Binary   []byte // the per-move file (program plus settings), installed as the service's program
	Services Services
	FS       FileSystem
	Session  Session
	Journals Journals
	IsAdmin  func() bool
	Version  func() (major, minor, build uint32)
}

// Ledger kinds, besides the "dir" and "file" of guestinstall.
const (
	KindService = "service"
	KindSession = "etw-session"
	KindJournal = "usn-journal"
)

func (o Options) ledgerPath() string { return filepath.Join(o.Dir, ledgerName) }

// Install checks the system, writes the program and the data folder, adds the service and starts it. Every object is in
// the ledger before it is made, so a failure part way leaves nothing that uninstall does not know. The ETW session is
// started by the service when it runs; it is in the ledger from here.
func Install(o Options) (guestinstall.Ledger, error) {
	if !o.IsAdmin() {
		return guestinstall.Ledger{}, errors.New("the agent installs from an administrator prompt: run it as Administrator")
	}
	if err := CheckVersion(o.Version()); err != nil {
		return guestinstall.Ledger{}, err
	}
	// Anyone can make a folder under ProgramData and would own it, and an owner can rewrite its access list and swap the
	// program a LocalSystem service runs. An existing folder is the agent's only if its owner and access list are the
	// ones the agent sets and its ledger names nothing foreign: a ledger alone proves nothing, since the folder's maker
	// could have written it.
	var l guestinstall.Ledger
	exists, err := o.FS.Exists(o.Dir)
	if err != nil {
		return l, err
	}
	if exists {
		if err := o.FS.CheckFolder(o.Dir); err != nil {
			return l, fmt.Errorf("%s already exists and is not safe to reuse (%w): check who made it, remove it, and run install again", o.Dir, err)
		}
		if l, err = o.load(); err == nil {
			err = o.validate(l)
		}
		if err != nil || len(l.Objects) == 0 {
			return guestinstall.Ledger{}, fmt.Errorf("%s already exists and was not made by this agent: check who made it, remove it, and run install again", o.Dir)
		}
	} else {
		if err := o.FS.MkdirNew(o.Dir); err != nil {
			return l, err
		}
		l.Objects = []guestinstall.Object{{Kind: "dir", Path: o.Dir}}
		if err := o.save(l); err != nil {
			return l, err
		}
	}
	bin := filepath.Join(o.Dir, BinaryName)
	for _, obj := range []guestinstall.Object{{Kind: "file", Path: bin}, {Kind: KindSession, Path: SessionName}, {Kind: KindService, Path: ServiceName}} {
		if !slices.Contains(l.Objects, obj) {
			if err := record(o, obj); err != nil {
				return l, err
			}
			l.Objects = append(l.Objects, obj)
		}
		switch obj.Kind {
		case "file":
			if err := o.FS.WriteFile(bin, o.Binary); err != nil {
				return l, err
			}
		case KindService:
			if err := o.Services.Create(ServiceName, "Move agent", bin, "run"); err != nil {
				return l, err
			}
		}
	}
	return l, o.Services.Start(ServiceName)
}

// Removed is one object uninstall took away. AfterExit is true for an object Windows cannot delete while the program
// runs: its removal is scheduled for the next restart.
type Removed struct {
	guestinstall.Object
	AfterExit bool
}

// Uninstall stops and removes every object in the ledger, last made first, and returns what it removed. With no ledger it
// does nothing.
func Uninstall(o Options) ([]Removed, error) {
	if !o.IsAdmin() {
		return nil, errors.New("the agent uninstalls from an administrator prompt: run it as Administrator")
	}
	if exists, err := o.FS.Exists(o.Dir); err != nil || !exists {
		return nil, err
	}
	// The same check as install, before the ledger is read: the folder and everything in it must be owned and
	// writable by SYSTEM and Administrators only and hold no link, or its ledger could point removal anywhere.
	if err := o.FS.CheckFolder(o.Dir); err != nil {
		return nil, fmt.Errorf("%s is not safe to remove from (%w): refusing to remove anything", o.Dir, err)
	}
	l, err := o.load()
	if err == nil {
		err = o.validate(l)
	}
	if err != nil || len(l.Objects) == 0 {
		return nil, err
	}
	var removed []Removed
	var later []string
	for _, obj := range slices.Backward(l.Objects) {
		var err error
		afterExit := false
		switch obj.Kind {
		case KindService:
			if err = o.Services.Stop(obj.Path); err == nil {
				err = o.Services.Delete(obj.Path)
			}
		case KindSession:
			err = o.Session.Stop()
		case KindJournal:
			err = o.Journals.Delete(obj.Path)
		case "file":
			err = o.FS.Remove(obj.Path)
		case "dir":
			err = o.FS.RemoveAll(obj.Path)
		default:
			err = fmt.Errorf("unknown object kind %q", obj.Kind)
		}
		if errors.Is(err, ErrInUse) {
			later, afterExit, err = append(later, obj.Path), true, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, fmt.Errorf("remove %s %s: %w", obj.Kind, obj.Path, err)
		}
		removed = append(removed, Removed{obj, afterExit})
	}
	if len(later) > 0 {
		return removed, o.FS.RemoveAfterExit(later...)
	}
	return removed, nil
}

// validate refuses a ledger that names anything the agent does not make: the data folder, files under it, the agent's
// service and session, and journals of drive letters. The ledger is a file in the data folder; uninstall runs as an
// administrator and must not delete what a forged entry points to.
func (o Options) validate(l guestinstall.Ledger) error {
	for _, obj := range l.Objects {
		ok := false
		switch obj.Kind {
		case "dir":
			ok = sameDir(obj.Path, o.Dir)
		case "file":
			ok = UnderDir(o.Dir, obj.Path)
		case KindService:
			ok = obj.Path == ServiceName
		case KindSession:
			ok = obj.Path == SessionName
		case KindJournal:
			ok = len(obj.Path) == 2 && obj.Path[1] == ':' && (obj.Path[0]|0x20) >= 'a' && (obj.Path[0]|0x20) <= 'z'
		default:
			return fmt.Errorf("unknown object kind %q in the ledger", obj.Kind)
		}
		if !ok {
			return fmt.Errorf("the ledger names %s %q, which the agent does not make: refusing to remove anything", obj.Kind, obj.Path)
		}
	}
	return nil
}

func normalize(p string) string { return strings.ToLower(strings.ReplaceAll(p, "/", `\`)) }

func sameDir(a, b string) bool { return normalize(a) == normalize(b) }

// UnderDir reports whether path is dir or a path below it, by Windows rules: either separator, any case, and no ".."
// segment.
func UnderDir(dir, path string) bool {
	p := normalize(path)
	if p == "" || slices.Contains(strings.Split(p, `\`), "..") {
		return false
	}
	d := normalize(dir)
	return p == d || strings.HasPrefix(p, d+`\`)
}

// CheckProtectedSDDL says whether a security descriptor, as a string with at least an owner and an access list, is the
// one the agent gives its folder: owned by SYSTEM or Administrators, protected from inheritance, SYSTEM and
// Administrators with full control inherited by everything below, and no one else.
func CheckProtectedSDDL(sddl string) error {
	const aces = "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	rest, ok := strings.CutPrefix(sddl, "O:")
	if !ok {
		return errors.New("the folder has no owner in its security descriptor")
	}
	owner, tail, _ := strings.Cut(rest, "D:")
	tail = "D:" + tail
	owner, _, _ = strings.Cut(owner, "G:")
	if owner != "BA" && owner != "SY" {
		return fmt.Errorf("the folder is owned by %s, not SYSTEM or Administrators", owner)
	}
	if tail != "D:PAI"+aces && tail != "D:P"+aces { // the system may or may not add the auto-inherited flag
		return fmt.Errorf("the folder's access list is %s, not the protected SYSTEM and Administrators list", tail)
	}
	return nil
}

// CheckEntrySDDL says whether a file or folder inside the data folder is owned by SYSTEM or Administrators and grants
// access to no one else. Its access list may be inherited, so it is not compared as a whole.
func CheckEntrySDDL(sddl string) error {
	rest, ok := strings.CutPrefix(sddl, "O:")
	if !ok {
		return errors.New("no owner in the security descriptor")
	}
	owner, acl, _ := strings.Cut(rest, "D:")
	if owner, _, _ = strings.Cut(owner, "G:"); owner != "BA" && owner != "SY" {
		return fmt.Errorf("owned by %s, not SYSTEM or Administrators", owner)
	}
	if !strings.Contains(sddl, "D:") {
		return errors.New("no access list, which gives everyone access")
	}
	for _, ace := range strings.Split(acl, "(")[1:] {
		f := strings.Split(strings.TrimSuffix(ace, ")"), ";")
		if len(f) != 6 || f[0] != "A" || f[5] != "SY" && f[5] != "BA" {
			return fmt.Errorf("access entry (%s) grants someone other than SYSTEM and Administrators", ace)
		}
	}
	return nil
}

// EnsureJournals makes a USN journal on each NTFS volume that has none, recording each one before it is made so that
// uninstall deletes it. A journal that was there before the agent is left alone, here and at uninstall.
func EnsureJournals(o Options) error {
	vols, err := o.Journals.Volumes()
	if err != nil {
		return err
	}
	for _, v := range vols {
		active, err := o.Journals.Active(v)
		if err != nil {
			return err
		}
		if active {
			continue
		}
		if err := record(o, guestinstall.Object{Kind: KindJournal, Path: v}); err != nil {
			return err
		}
		if err := o.Journals.Create(v); err != nil {
			return fmt.Errorf("create the USN journal of %s: %w", v, err)
		}
	}
	return nil
}

// record adds an object to the ledger so uninstall removes it. Objects made after install, such as files the service
// writes outside the data folder, are recorded the same way.
func record(o Options, obj guestinstall.Object) error {
	l, err := o.load()
	if err != nil {
		return err
	}
	return o.save(guestinstall.Ledger{Objects: append(l.Objects, obj)})
}

func (o Options) save(l guestinstall.Ledger) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return o.FS.WriteFile(o.ledgerPath(), b)
}

func (o Options) load() (guestinstall.Ledger, error) {
	var l guestinstall.Ledger
	b, err := o.FS.ReadFile(o.ledgerPath())
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(b, &l)
}
