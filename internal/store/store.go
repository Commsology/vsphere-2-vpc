// Copied from veeam-vpc-restore@14e0e58 internal/store/store.go; changed: keeps move records only (no restore statuses, queue, licence or volume records, log, serial, I/O log or export); the record holds the move plan, steps, per-disk passes, ledger and outcome; import path; the request files (cancel, switchover) are written 0644 because they hold no secret.

// Package store keeps move records as one JSON file per move, written atomically.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// Outcome statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusFellBack  = "fell-back"
)

// Ledger entry states.
const (
	EntryPlanned    = "planned" // written before the create call
	EntryCreated    = "created" // the create call returned an id
	EntryKept       = "kept"    // part of the finished target; tidy-up leaves it
	EntryDeleted    = "deleted"
	EntryTidyFailed = "tidy-failed" // tidy-up could not remove it; it needs a person
)

// LedgerBareMetalServer is the ledger entry type of a bare metal server a move orders. A running bare metal move with
// no such entry that has an id has not ordered its server yet, and counts toward the account's limit on its own.
const LedgerBareMetalServer = "bare-metal-server"

// Step is one step of a move with its times.
type Step struct {
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end,omitempty"`
	Err   string    `json:"error,omitempty"`
}

// Pass is one copy pass over one disk.
type Pass struct {
	// Pass is the number of the pass of a warm move this record belongs to: 1 is the first copy. A pass that was dropped
	// and made again has the same number. It is 0 for a cold move.
	Pass  int       `json:"pass,omitempty"`
	Disk  string    `json:"disk"`
	Bytes int64     `json:"bytes"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end,omitempty"`
	// Rate is bytes per second.
	Rate float64 `json:"rate,omitempty"`
	// ZeroRanges and ZeroBytes are, for the first copy of an agent move, how many runs of zero blocks went as zero ranges and
	// how many bytes they cover. They are a part of Bytes, which counts everything the copy covered.
	ZeroRanges int64 `json:"zeroRanges,omitempty"`
	ZeroBytes  int64 `json:"zeroBytes,omitempty"`
}

// Entry is one resource the move creates.
type Entry struct {
	Type  string    `json:"type"`
	Name  string    `json:"name"`
	ID    string    `json:"id,omitempty"`
	State string    `json:"state"`
	Time  time.Time `json:"time"`
	Note  string    `json:"note,omitempty"`
}

// Ledger is the resource ledger of one move.
type Ledger struct {
	Entries []Entry `json:"entries"`
}

// Outcome is how a move ended, or that it is still running.
type Outcome struct {
	Status     string `json:"status"`
	FailedStep string `json:"failedStep,omitempty"`
	Error      string `json:"error,omitempty"`
	// ErrorCode is the help code of Error.
	ErrorCode        string `json:"errorCode,omitempty"`
	TargetInstanceID string `json:"targetInstanceId,omitempty"`
	TargetIP         string `json:"targetIp,omitempty"`
}

// Stop is the stop of a warm move: the source is stopped at Started and answered as stopped at Answered. The measured
// stop is Answered minus Started (spec section 8).
type Stop struct {
	Method   string    `json:"method"`
	Started  time.Time `json:"started"`
	Answered time.Time `json:"answered,omitempty"`
}

// ClassicStop is what the tool did to a Classic server, so a fall-back puts it back as it was. Method is "pending" until
// the stop is known to have worked and "stopped" after. WasOff is true when the server was already off, so it is left off.
// RescueStarted is true once the tool asked for the rescue system, so a fall-back ends it.
type ClassicStop struct {
	Method        string    `json:"method"`
	Started       time.Time `json:"started"`
	WasOff        bool      `json:"wasOff,omitempty"`
	RescueStarted bool      `json:"rescueStarted,omitempty"`
}

// ClassicImage is what a Classic move that reads by image capture (way I) made in the Classic account and in Object
// Storage, so that tidy-up removes it whatever happens. Each field is saved before the call that makes the thing, so a
// control process that dies in the call still knows what to remove. Name is the image template's name, ImageID its id once
// found (0 until then), Bucket the move's own bucket and Prefix the start of its exported objects' names. Region is the
// Object Storage region of the bucket.
type ClassicImage struct {
	Name    string `json:"name"`
	ImageID int    `json:"imageId,omitempty"`
	Bucket  string `json:"bucket,omitempty"`
	Prefix  string `json:"prefix,omitempty"`
	Region  string `json:"region,omitempty"`
}

// Warm is the state of a warm move that the engine keeps between passes. A cold move has none.
type Warm struct {
	LastSnapshot *vsphere.MoveSnapshot `json:"lastSnapshot,omitempty"`
	Passes       int                   `json:"passes"`
	NextPassAt   time.Time             `json:"nextPassAt,omitempty"`
	LastRate     float64               `json:"lastRate,omitempty"`
	// LastTook is how long the agent's last pass or compare took. A disk that every pass reads whole makes the final pass
	// take about as long.
	LastTook        time.Duration `json:"lastTook,omitempty"`
	EnabledTracking bool          `json:"enabledTracking,omitempty"`
	Stop            *Stop         `json:"stop,omitempty"`
	// Switchover is "", "requested", "catching-up", "abandoned", or "completed" once the move has succeeded.
	Switchover string `json:"switchover,omitempty"`
	// Checked is true once a repeat pass was checked byte for byte against the source and matched (D33);
	// FullCopyNext is true when the next pass reads every disk whole, after a check found a difference.
	Checked      bool `json:"checked,omitempty"`
	FullCopyNext bool `json:"fullCopyNext,omitempty"`
	// InFlight is the snapshot of the pass whose readers are running, so a resumed move can rejoin them and then
	// remove it. Nil between passes.
	InFlight *vsphere.MoveSnapshot `json:"inFlight,omitempty"`
	// InFlightStart is when the pass in flight started, so a resumed move names that pass, not its step, in a message.
	InFlightStart time.Time `json:"inFlightStart,omitempty"`
	// InFlightPass is the id of the pass in flight, which its readers' statuses carry; PassSeq numbers the passes.
	InFlightPass string `json:"inFlightPass,omitempty"`
	// Activity says what the pass in flight is doing, for the status text; empty between passes.
	Activity string `json:"activity,omitempty"`
	PassSeq  int    `json:"passSeq,omitempty"`
	// CatchUpPasses is how many catch-up passes the current switchover has made, so a resume keeps counting (D32).
	CatchUpPasses int `json:"catchUpPasses"`
	// Agent is what the agent last reported about each disk of an agent move, in plan order. Each report replaces it, so the
	// record does not grow with every pass.
	Agent []AgentDisk `json:"agent,omitempty"`
}

// AgentDisk is what an agent move shows of one disk (spec docs/specs/2026-12-04-warm-agent.md, 8.4).
type AgentDisk struct {
	Name        string `json:"name"`
	BytesCopied int64  `json:"bytesCopied"`
	BytesDirty  int64  `json:"bytesDirty"`
	// Rate is bytes per second of the disk's last pass.
	Rate float64 `json:"rate,omitempty"`
	// Pass is the number of the disk's last pass: 1 is the first copy.
	Pass int `json:"pass"`
	// Tracker is tracking, untrusted or compare.
	Tracker       string    `json:"tracker"`
	LostEvents    int64     `json:"lostEvents,omitempty"`
	LastConfirmed time.Time `json:"lastConfirmed,omitempty"`
	// ZeroRanges and ZeroBytes are what the first copy sent as zero ranges (a part of BytesCopied). Unmarked is how many
	// blocks the last compare found that differed without the tracker having marked them; FirstUnmarked is the first block.
	ZeroRanges    int64  `json:"zeroRanges,omitempty"`
	ZeroBytes     int64  `json:"zeroBytes,omitempty"`
	Unmarked      int64  `json:"unmarked,omitempty"`
	FirstUnmarked uint64 `json:"firstUnmarked,omitempty"`
}

// AgentInstall says what the tool put on the source of an agent move, so a tidy-up, even one made by a later process, can
// take it off again. HostKey is the server's SSH host key as a known_hosts line, which the uninstall pins; it is not secret.
type AgentInstall struct {
	Installed bool   `json:"installed"`
	HostKey   string `json:"hostKey,omitempty"`
}

// Record is the move record (spec section 8).
type Record struct {
	ID string `json:"id"`
	// StartedBy is the e-mail and IAM id of the caller who started the move; empty for a move started with --local.
	StartedBy string    `json:"startedBy,omitempty"`
	Started   time.Time `json:"started,omitempty"`
	Ended     time.Time `json:"ended,omitempty"`
	Plan      plan.Plan `json:"plan"`
	Steps     []Step    `json:"steps"`
	Passes    []Pass    `json:"passes,omitempty"`
	Ledger    Ledger    `json:"ledger"`
	Outcome   Outcome   `json:"outcome"`
	// Warnings and Notes are the messages the move gathered, as the VBR helper's record kept them.
	Warnings []string `json:"warnings,omitempty"`
	Notes    []string `json:"notes,omitempty"`

	// Step is the step the move is in now. Resume continues from it.
	Step string `json:"step,omitempty"`
	// Warm is the warm move's state; nil for a cold move.
	Warm *Warm `json:"warm,omitempty"`
	// Attachments is the attachment id of each target volume on the worker, by plan disk name.
	Attachments map[string]string `json:"attachments,omitempty"`
	// Snapshot and EnabledTracking are what the cold move's snapshot step prepared on the source.
	Snapshot        *vsphere.MoveSnapshot `json:"snapshot,omitempty"`
	EnabledTracking bool                  `json:"enabledTracking,omitempty"`
	// ResetRegistration is sles when the guest's old SUSE registration must be removed.
	ResetRegistration string `json:"resetRegistration,omitempty"`
	// ConvertStarted is true once the worker was asked to convert, so a resume polls it instead of starting it again.
	ConvertStarted bool `json:"convertStarted,omitempty"`
	// BitLockerClearKey is true when the BitLocker volume of the guest's boot disk had its protection suspended on the
	// source and the worker opened it with its clear key, so the new server starts with no recovery screen and nothing
	// is typed.
	BitLockerClearKey bool `json:"bitlockerClearKey,omitempty"`
	// HookRuns is each hook the move ran, in order.
	HookRuns []HookRun `json:"hookRuns,omitempty"`
	// HyperVStop is set when the tool has started to stop a Hyper-V VM: Method is "pending" until the stop is known to have
	// worked and "stopped" after. A fall-back starts the VM again only when this is set, so a VM that was already off stays off.
	HyperVStop *Stop `json:"hypervStop,omitempty"`
	// OCPVStop is set when the tool has started to stop an OpenShift Virtualization VM, with the run state the VM had, so a
	// fall-back gives the VM back exactly that. Method is "pending" until the stop is known to have worked and "stopped" after.
	OCPVStop *OCPVStop `json:"ocpvStop,omitempty"`
	// ClassicStop is set when the tool has started to stop a Classic server for the move; see ClassicStop.
	ClassicStop *ClassicStop `json:"classicStop,omitempty"`
	// ClassicImage is set when a move that reads a Classic server by image capture has begun to make its image template or
	// bucket; it is cleared when both are removed.
	ClassicImage *ClassicImage `json:"classicImage,omitempty"`
	// Agent is what an agent move put on its source; nil for any other move.
	Agent *AgentInstall `json:"agent,omitempty"`
	// Source is the source the move started on, as it was then. Every later step of the move uses that source by name
	// and refuses it at another address. A record made before sources were named has none.
	Source *SourceRef `json:"source,omitempty"`
	// BareMetal is what a move onto a bare metal server keeps beyond its plan; nil for any other move.
	BareMetal *BareMetalRecord `json:"bareMetal,omitempty"`
}

// BareMetalRecord is what a move onto a bare metal server keeps beyond its plan.
type BareMetalRecord struct {
	// ServerID is the server the move ordered, and ImageID the image it was ordered with, which a reinitialize writes
	// again (spec 3.5).
	ServerID string `json:"serverId,omitempty"`
	ImageID  string `json:"imageId,omitempty"`
	// Profile and ImageName are the profile the server was ordered with and the name of the image; Licence is the
	// plan's licence choice (spec 3.10).
	Profile   string `json:"profile,omitempty"`
	ImageName string `json:"imageName,omitempty"`
	Licence   string `json:"licence,omitempty"`
	// HourlyUSD is the hourly price of the server (profile and licence line) as the catalog gave it when the move
	// started; HourlyKnown is false when the catalog did not give it, and HourlyUSD is then 0.
	HourlyUSD   float64 `json:"hourlyUsd,omitempty"`
	HourlyKnown bool    `json:"hourlyKnown,omitempty"`
	// Reused says the move reinitialized a server that already existed (plan reuseServer) instead of ordering one, so
	// ServerID is that server and the tool never deletes it. Ordered stays zero, so the move bills no server-hours.
	Reused bool `json:"reused,omitempty"`
	// Ordered is when the server was ordered, and Running when VPC first reported it running.
	Ordered time.Time `json:"ordered,omitempty"`
	Running time.Time `json:"running,omitempty"`
	// ConsolePath is the file in the move's folder that holds the serial console output of the restart; empty when
	// none was saved.
	ConsolePath string `json:"consolePath,omitempty"`
	// RAMHostKey is the SSH host key fingerprint of the stock image's RAM environment, read before the restart; the
	// confirm step passes only when the address answers with a different one.
	RAMHostKey string `json:"ramHostKey,omitempty"`
	// RAMRetried says that freeing the boot drive after the move to RAM needed its one retry.
	RAMRetried bool `json:"ramRetried,omitempty"`
	// RestartedDuringCopy says that the server restarted during the copy and was reinitialized and copied again.
	RestartedDuringCopy bool `json:"restartedDuringCopy,omitempty"`
	// Reinit is how far the reinitialize after a restart got (started, reinitialized, in-ram, attached), or empty when
	// none is under way and the copy after it has run; a resumed move goes on from it.
	Reinit string `json:"reinit,omitempty"`
	// Drives are the server's drives as the run from RAM found them, boot drive first, so a warm move that v2vd
	// resumes attaches the same drives again.
	Drives []BareMetalDrive `json:"drives,omitempty"`
	// Kernel is the kernel the guest boots by default, as the after-first-copy check read it; a warm move reads it
	// again from the latest copy before it stops the source, and checks and fetches again when it changed.
	Kernel string `json:"kernel,omitempty"`
	// Driver is the network card driver step (spec 3.7), or nil when the guest's kernel has the driver.
	Driver *DriverRecord `json:"driver,omitempty"`
	// PromptSeen and DriverLoadSeen say that the serial console showed the guest's login prompt and the ionic driver
	// loading after the restart. Both are false when the console was not open (spec 3.8).
	PromptSeen     bool `json:"promptSeen,omitempty"`
	DriverLoadSeen bool `json:"driverLoadSeen,omitempty"`
	// FailedAt is when a server that failed after the source was stopped was hard stopped and kept, and DeleteAt when
	// the tool deletes it (spec 3.9, D132). DeleteAt is zero for a server that is not kept, and once it is deleted;
	// Deleted is when a kept server was deleted. The bill runs from the order until the delete, kept or not.
	FailedAt time.Time `json:"failedAt,omitempty"`
	DeleteAt time.Time `json:"deleteAt,omitempty"`
	Deleted  time.Time `json:"deleted,omitempty"`
}

// ServerHours is how long the server has billed at now: from its order until it was deleted, or until now while it
// exists, stopped or not. It is 0 for a server that was never ordered.
func (b BareMetalRecord) ServerHours(now time.Time) float64 {
	if b.Ordered.IsZero() {
		return 0
	}
	end := now
	if !b.Deleted.IsZero() {
		end = b.Deleted
	}
	if end.Before(b.Ordered) {
		return 0
	}
	return end.Sub(b.Ordered).Hours()
}

// EstimatedUSD is the server-hours at the hourly price read when the move started. The second value is false when
// the catalog gave no price. It is an estimate: the bill is IBM's.
func (b BareMetalRecord) EstimatedUSD(now time.Time) (float64, bool) {
	if !b.HourlyKnown {
		return 0, false
	}
	return b.ServerHours(now) * b.HourlyUSD, true
}

// BareMetalDrive is one of a bare metal server's drives as its own system names it.
type BareMetalDrive struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// DriverRecord is the network card driver step: the packages fetched into the worker's cache before switchover and
// added to the guest after the final pass.
type DriverRecord struct {
	// Mode is same-kernel or newer-kernel; KernelBefore is the kernel the guest booted before the step.
	Mode         string `json:"mode"`
	KernelBefore string `json:"kernelBefore"`
	// Packages is every package the step adds to the guest.
	Packages []DriverPackage `json:"packages"`
	// BootKernel is the kernel the guest boots after the step, once the step is verified to have given it the driver.
	BootKernel string `json:"bootKernel,omitempty"`
}

// DriverPackage is one package the driver step adds: its name, version and file in the worker's cache.
type DriverPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	File    string `json:"file"`
}

// SourceRef is a source as a move record keeps it: its name, its kind and its address (the identity of the server).
type SourceRef struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Address string `json:"address"`
}

// OCPVStop is the stop of an OpenShift Virtualization VM. RunStrategy is the VM's run strategy before the stop, or "Always"
// for a VM that used the older spec.running set to true; LegacyRunning says the VM used spec.running, so the VM is given
// back the field it had.
type OCPVStop struct {
	Method        string    `json:"method"`
	Started       time.Time `json:"started"`
	RunStrategy   string    `json:"runStrategy"`
	LegacyRunning bool      `json:"legacyRunning,omitempty"`
}

// HookRun is one run of a hook at a point of the move.
type HookRun struct {
	Point    string    `json:"point"`
	Name     string    `json:"name"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	ExitCode int       `json:"exitCode"`
	TimedOut bool      `json:"timedOut,omitempty"`
}

// FileStore keeps moves under <dir>/moves/<id>/record.json.
type FileStore struct {
	dir string
	mu  sync.Mutex
}

// NewFileStore returns a store rooted at dir.
func NewFileStore(dir string) *FileStore { return &FileStore{dir: dir} }

// Dir is the folder the store is rooted at.
func (s *FileStore) Dir() string { return s.dir }

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *FileStore) path(id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("move id %q is not valid", id)
	}
	return filepath.Join(s.dir, "moves", id, "record.json"), nil
}

// ConsoleFile is the file in a move's folder that holds the serial console output of a new server that failed its
// confirm step, saved before the server is deleted.
const ConsoleFile = "console.log"

// LogPath is where a log of a move is kept: <dir>/moves/<id>/<name>.
func (s *FileStore) LogPath(id, name string) (string, error) {
	p, err := s.path(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), filepath.Base(name)), nil
}

// SaveLog keeps a log of a move in the move's folder.
func (s *FileStore) SaveLog(id, name string, data []byte) error {
	p, err := s.LogPath(id, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// SaveRecord writes the move record. The write is atomic: a reader sees the old record or the new one.
func (s *FileStore) SaveRecord(r Record) error {
	p, err := s.path(r.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadRecord reads one move record.
func (s *FileStore) LoadRecord(id string) (Record, error) {
	p, err := s.path(id)
	if err != nil {
		return Record{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, fmt.Errorf("no move with id %s", id)
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	return r, json.Unmarshal(b, &r)
}

// Unreadable is a move folder whose record exists but cannot be read.
type Unreadable struct {
	ID  string
	Err error
}

// ListRecords lists all moves, newest first.
func (s *FileStore) ListRecords() ([]Record, error) {
	recs, _, err := s.ListRecordsReport()
	return recs, err
}

// ListRecordsReport lists all moves, newest first, and also the folders whose record exists but cannot be read, for
// example a record that another user rewrote with a mode this one cannot read. A folder with no record is not a move
// and is not reported.
func (s *FileStore) ListRecordsReport() ([]Record, []Unreadable, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "moves"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var out []Record
	var skipped []Unreadable
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		r, err := s.LoadRecord(e.Name())
		if err != nil {
			if _, statErr := os.Stat(filepath.Join(s.dir, "moves", e.Name(), "record.json")); statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
				skipped = append(skipped, Unreadable{ID: e.Name(), Err: err})
			}
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out, skipped, nil
}

const (
	keyFile   = "worker.key"
	tokenFile = "ticket.token"
	// requests are the names of the request files a person or another process makes in a move's folder.
)

func requestName(name string) error {
	if name != "switchover" && name != "cancel" {
		return fmt.Errorf("%q is not a request a move takes; the requests are switchover and cancel", name)
	}
	return nil
}

func (s *FileStore) writeSecret(id, name string, data []byte) error {
	p, err := s.LogPath(id, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (s *FileStore) readFile(id, name string) ([]byte, error) {
	p, err := s.LogPath(id, name)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

func (s *FileStore) removeFile(id, name string) error {
	p, err := s.LogPath(id, name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// SaveKey keeps the move's worker SSH key (PEM) in the move's folder, readable by the owner only.
func (s *FileStore) SaveKey(id string, pem []byte) error { return s.writeSecret(id, keyFile, pem) }

// LoadKey reads the move's worker key. The error satisfies errors.Is(err, os.ErrNotExist) when none is saved.
func (s *FileStore) LoadKey(id string) ([]byte, error) { return s.readFile(id, keyFile) }

// DeleteKey removes the move's worker key; a key that is already gone is not an error.
func (s *FileStore) DeleteKey(id string) error { return s.removeFile(id, keyFile) }

// SaveToken keeps the bearer token of the move's ticket endpoint, which the running readers hold too.
func (s *FileStore) SaveToken(id, token string) error {
	return s.writeSecret(id, tokenFile, []byte(token))
}

// LoadToken reads the ticket token.
func (s *FileStore) LoadToken(id string) (string, error) {
	b, err := s.readFile(id, tokenFile)
	return string(b), err
}

// DeleteToken removes the ticket token; one that is already gone is not an error.
func (s *FileStore) DeleteToken(id string) error { return s.removeFile(id, tokenFile) }

// Request reports whether the request file name ("switchover" or "cancel", and no other) exists in the move's folder.
func (s *FileStore) Request(id, name string) (bool, error) {
	if err := requestName(name); err != nil {
		return false, err
	}
	_, err := s.readFile(id, name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// SetRequest makes the request file name. A person or another process asks the running move this way.
func (s *FileStore) SetRequest(id, name string) error {
	if err := requestName(name); err != nil {
		return err
	}
	return s.writeRequest(id, name)
}

// writeRequest makes an empty request file that other users can read. It holds no secret, and the person who asks may
// be root on the control VSI while v2vd, which reads it, runs as another user in a folder only it and root can enter.
func (s *FileStore) writeRequest(id, name string) error {
	p, err := s.LogPath(id, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, nil, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ClearRequest removes the request file name; one that is not there is not an error. The engine clears a
// switchover request once it has answered it, so a later request starts switchover again.
func (s *FileStore) ClearRequest(id, name string) error {
	if err := requestName(name); err != nil {
		return err
	}
	return s.removeFile(id, name)
}

const logFile = "log"

// AppendLog adds one line to the move's log, in the move's folder.
func (s *FileStore) AppendLog(id, line string) error {
	p, err := s.LogPath(id, logFile)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(line + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// ReadLog returns the move's log.
func (s *FileStore) ReadLog(id string) (string, error) {
	b, err := s.readFile(id, logFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no log for move %s", id)
	}
	return string(b), err
}

// SavedPlan is a plan the server made and kept, with the warnings it came with.
type SavedPlan struct {
	ID        string         `json:"id"`
	Created   time.Time      `json:"created"`
	CreatedBy string         `json:"createdBy,omitempty"`
	Plan      plan.Plan      `json:"plan"`
	Warnings  []help.Message `json:"warnings,omitempty"`
	// SourceName is the source the plan was proposed from, the default included, which the plan itself names only when it
	// is not the default. Empty for an OVA plan and a plan saved before sources were named.
	SourceName string `json:"sourceName,omitempty"`
}

func (s *FileStore) planPath(id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("plan id %q is not valid", id)
	}
	return filepath.Join(s.dir, "plans", id+".json"), nil
}

// SavePlan keeps a plan in <dir>/plans/<id>.json, readable by the owner only. The write is atomic.
func (s *FileStore) SavePlan(sp SavedPlan) error {
	p, err := s.planPath(sp.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadPlan reads one saved plan.
func (s *FileStore) LoadPlan(id string) (SavedPlan, error) {
	p, err := s.planPath(id)
	if err != nil {
		return SavedPlan{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return SavedPlan{}, fmt.Errorf("no plan with id %s", id)
	}
	if err != nil {
		return SavedPlan{}, err
	}
	var sp SavedPlan
	return sp, json.Unmarshal(b, &sp)
}

// ListPlans lists all saved plans, newest first.
func (s *FileStore) ListPlans() ([]SavedPlan, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "plans"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SavedPlan
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok {
			continue
		}
		sp, err := s.LoadPlan(id)
		if err != nil {
			continue // a file that is not a plan is skipped
		}
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}
