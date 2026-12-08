// Package guestcheck reads, inside the guest, the facts about the running system that the Classic API cannot give: the
// kernel, whether the tracker can run, the hung-task setting and the filesystems that cannot be frozen. The agent reports them
// to the tool when it first connects (guestlink.OpCheck) and the plan decides what they mean (plan.CheckAgentSystem).
package guestcheck

import (
	"io"
	"slices"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcutover"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

// HungTaskPanicPath is the kernel setting that reboots the system when a task is stuck longer than the hung-task time limit.
const HungTaskPanicPath = "/proc/sys/kernel/hung_task_panic"

// bootFAT are the mounts of a FAT filesystem that hold only the boot loader: the final pass does not need them frozen, because
// nothing writes to them while the server runs, and every UEFI guest has one.
var bootFAT = []string{"/boot", "/boot/efi", "/efi"}

// Read gathers the facts. readFile reads a file of the running system and mountinfo is /proc/self/mountinfo; both are
// parameters so a test can give a system.
func Read(readFile func(string) ([]byte, error), mountinfo io.Reader) guestlink.SystemFacts {
	release, _ := readFile(guesttrack.KernelReleasePath)
	lockdown, _ := readFile(guesttrack.LockdownPath)
	panicSetting, _ := readFile(HungTaskPanicPath)
	f := guestlink.SystemFacts{
		Kernel:        strings.TrimSpace(string(release)),
		NoTracker:     guesttrack.SelectMode(string(release), string(lockdown)).Warning,
		HungTaskPanic: strings.TrimSpace(string(panicSetting)) == "1",
	}
	_, skipped := guestcutover.SelectMounts(mountinfo)
	for _, s := range skipped {
		if (s.FSType == "vfat" || s.FSType == "msdos") && slices.Contains(bootFAT, s.Path) {
			continue
		}
		f.Unfreezable = append(f.Unfreezable, guestlink.Unfreezable{Path: s.Path, FSType: s.FSType})
	}
	return f
}
