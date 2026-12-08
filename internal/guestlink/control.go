package guestlink

import "time"

// Op is what the worker asks the agent to do. The worker sends a Command as the JSON payload of a TControl frame and the
// agent answers with a Report in the same way. The agent takes no other command than the fixed set of spec 9; the stop
// of the source (freeze, fence, power off, thaw) is added to this set by the task that builds the final pass.
type Op string

const (
	// OpFirstCopy copies every disk of the guest, reading used blocks only (spec 8.3).
	OpFirstCopy Op = "first-copy"
	// OpPass sends the blocks that changed since the last pass (spec 7.1 step 1).
	OpPass Op = "pass"
	// OpCompare runs the block checksum compare that also checks the tracker (spec 5, D254).
	OpCompare Op = "compare"
	// OpStop runs the final pass and stops the source: fence, hook, freeze of every filesystem, last pass, the worker's
	// confirmation, power-off (spec 7.1 steps 3 to 5, D256).
	OpStop Op = "stop"
	// OpRelease thaws every filesystem and removes the fence. It is safe at any time while the agent runs.
	OpRelease Op = "release"
	// OpCheck reads the facts about the system that only the agent can see (SystemFacts) and changes nothing. The tool sends it
	// once, when the agent first connects and before the first copy, so a limit of the system refuses the move before any
	// byte is copied.
	OpCheck Op = "check"
)

// Command is one request to the agent.
type Command struct {
	Op Op `json:"op"`
	// Planned is the size in bytes of each disk of the plan, in plan order, which the first copy pairs with the guest's
	// disks by size and role, not by name (spec 4.1).
	Planned []uint64 `json:"planned,omitempty"`
	// Stop carries the settings of OpStop.
	Stop *StopSettings `json:"stop,omitempty"`
}

// StopSettings are the plan's settings for the stop of the source (spec 7.1).
type StopSettings struct {
	// Fence drops all inbound traffic to the source except the worker's address, for the final pass.
	Fence bool `json:"fence"`
	// Quiesce runs Hook and freezes every filesystem for the final pass.
	Quiesce bool `json:"quiesce"`
	// Hook is a program already on the source, run before the freeze. Empty runs none.
	Hook string `json:"hook,omitempty"`
	// WatchdogSeconds is how long the worker may take to confirm the final pass before the agent thaws and unfences the
	// source and the switchover is abandoned (D258).
	WatchdogSeconds int `json:"watchdogSeconds"`
}

// The tracker states of a disk (spec 8.4).
const (
	// TrackerTracking says the tracker has marked every write since the last pass, so a pass sends only marked blocks.
	TrackerTracking = "tracking"
	// TrackerUntrusted says one write was found that the tracker did not mark, so every pass on the disk is a compare.
	TrackerUntrusted = "untrusted"
	// TrackerCompare says the disk has no tracker (an old kernel, lockdown, or a lost event) and each pass is a compare.
	TrackerCompare = "compare"
)

// WatchdogReason is the Report.Error of an abandoned stop whose watchdog fired: the worker did not confirm the final pass in
// time. An abandoned stop with any other Error never froze the source.
const WatchdogReason = "the worker did not confirm the final pass in time"

// DiskReport is what the agent says about one disk (spec 8.4).
type DiskReport struct {
	// Disk is the disk's number in plan order.
	Disk int `json:"disk"`
	// BytesCopied is what the worker has confirmed for the disk since the move began; BytesDirty is what the tracker holds
	// marked, which the next pass will send.
	BytesCopied uint64 `json:"bytesCopied"`
	BytesDirty  uint64 `json:"bytesDirty"`
	// Sent is what the disk's last pass or compare sent, as the agent counts it: unlike BytesCopied the worker does not replace
	// it, so the move can show what one pass did (#643).
	Sent uint64 `json:"sent,omitempty"`
	// Rate is the bytes per second of the disk's last pass.
	Rate float64 `json:"rate,omitempty"`
	// Pass is the number of the disk's last pass: 1 is the first copy.
	Pass       int    `json:"pass"`
	Tracker    string `json:"tracker"`
	LostEvents uint64 `json:"lostEvents,omitempty"`
	// LastConfirmed is when the worker last confirmed a range of the disk as written and flushed.
	LastConfirmed time.Time `json:"lastConfirmed,omitempty"`
	// ZeroRanges and ZeroBytes say how much of what the first copy covered went as zero ranges instead of data: the number of
	// runs of zero blocks and their total length. They are a part of BytesCopied, not an addition to it.
	ZeroRanges uint64 `json:"zeroRanges,omitempty"`
	ZeroBytes  uint64 `json:"zeroBytes,omitempty"`
	// Unmarked is how many blocks a compare found that differed, lay in written regions and had not been marked by the
	// tracker; FirstUnmarked is the number of the first of them (a block is 64 KiB). Any makes the disk's Tracker untrusted
	// (D254).
	Unmarked      uint64 `json:"unmarked,omitempty"`
	FirstUnmarked uint64 `json:"firstUnmarked,omitempty"`
}

// Report is what the agent says when a command ends: the pass it ran, the bytes that pass sent over all disks and the time
// it took, then each disk.
type Report struct {
	Pass  int           `json:"pass"`
	Bytes uint64        `json:"bytes"`
	Took  time.Duration `json:"took"`
	Disks []DiskReport  `json:"disks"`
	// Final is set once the worker has confirmed the final pass as written and flushed. The agent sends it before it powers
	// the source off, so it is the last report of a stop that worked.
	Final bool `json:"final,omitempty"`
	// Abandoned is set when the agent left the source running and unfenced: the final pass could not be made ready or was
	// not confirmed in time. Error says why.
	Abandoned bool   `json:"abandoned,omitempty"`
	Error     string `json:"error,omitempty"`
	// System answers OpCheck. It is nil in the report of every other command.
	System *SystemFacts `json:"system,omitempty"`
	// Log is what the agent did during the stop, kept in memory while the source is frozen and sent here (spec 7.1).
	Log []string `json:"log,omitempty"`
}

// SystemFacts are the facts of the guest that the Classic API cannot give and only the agent can read: the answer to OpCheck.
// The agent reports facts; the plan decides which of them refuse the move or warn (plan.CheckAgentSystem).
type SystemFacts struct {
	// Kernel is the kernel release, for messages.
	Kernel string `json:"kernel"`
	// NoTracker says why the eBPF tracker cannot be used, in the words of the tracker's own mode selection: a kernel older than
	// 5.14, kernel lockdown, an unreadable release. Empty when the tracker can run.
	NoTracker string `json:"noTracker,omitempty"`
	// HungTaskPanic is set when kernel.hung_task_panic is 1: a freeze that outlasts the hung-task timeout would reboot the source.
	HungTaskPanic bool `json:"hungTaskPanic,omitempty"`
	// Unfreezable lists the writable filesystems on a local disk that fsfreeze cannot freeze. Swap is not a mounted filesystem
	// and is not listed.
	Unfreezable []Unfreezable `json:"unfreezable,omitempty"`
}

// Unfreezable is a mounted filesystem that cannot be frozen.
type Unfreezable struct {
	Path   string `json:"path"`
	FSType string `json:"fsType"`
}
