package guesttrack

import (
	"fmt"
	"strconv"
	"strings"
)

// Files the mode is read from.
const (
	KernelReleasePath = "/proc/sys/kernel/osrelease"
	LockdownPath      = "/sys/kernel/security/lockdown"
)

// ModeKind says how a guest's changes are found.
type ModeKind int

const (
	// TrackWithBPF uses the eBPF tracker.
	TrackWithBPF ModeKind = iota
	// CompareOnly hashes every block on every pass (spec section 5).
	CompareOnly
)

// Mode is the result of SelectMode. Warning is empty when the tracker is used, and otherwise says why it is not, for the plan.
type Mode struct {
	Kind    ModeKind
	Warning string
}

// SelectMode chooses the tracker or compare-only from the kernel release (for example "6.8.0-1069-ibm") and the content
// of the lockdown file ("none [integrity] confidentiality", the active mode in brackets; empty when the file is absent).
// Kernels below 5.14 are compare-only (D271). Lockdown in confidentiality mode refuses the tracing programs (D247).
func SelectMode(kernelRelease, lockdown string) Mode {
	major, minor, ok := parseRelease(kernelRelease)
	if !ok {
		return Mode{CompareOnly, fmt.Sprintf("the kernel release %q is not understood, so changes are found by comparing every block", strings.TrimSpace(kernelRelease))}
	}
	if major < 5 || major == 5 && minor < 14 {
		return Mode{CompareOnly, fmt.Sprintf("kernel %d.%d is older than 5.14, so changes are found by comparing every block and the final stop reads the whole disk", major, minor)}
	}
	if activeLockdown(lockdown) == "confidentiality" {
		return Mode{CompareOnly, "kernel lockdown is in confidentiality mode and refuses the tracing programs, so changes are found by comparing every block"}
	}
	return Mode{Kind: TrackWithBPF}
}

func parseRelease(r string) (major, minor int, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(r), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(leadingDigits(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func activeLockdown(content string) string {
	for _, f := range strings.Fields(content) {
		if strings.HasPrefix(f, "[") && strings.HasSuffix(f, "]") {
			return strings.Trim(f, "[]")
		}
	}
	return ""
}

func leadingDigits(s string) string {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return s[:n]
}
