//go:build !windows

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classiccopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestagent"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcheck"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcutover"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guesttrack"
)

func options(file []byte) guestinstall.Options {
	return guestinstall.Options{
		Root:   "/",
		Binary: file,
		Systemctl: func(args ...string) error {
			if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
				return fmt.Errorf("systemctl %v: %v: %s", args, err, out)
			}
			return nil
		},
		IsRoot: func() bool { return os.Geteuid() == 0 },
	}
}

func install() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s, file, err := readOwnFile(self)
	if err != nil {
		return err
	}
	l, err := guestinstall.Install(options(file))
	if err != nil {
		return err
	}
	fmt.Printf("installed for %s:\n", s)
	for _, o := range l.Objects {
		fmt.Printf("  %s %s\n", o.Kind, o.Path)
	}
	return nil
}

func uninstall() error {
	removed, err := guestinstall.Uninstall(options(nil))
	for _, o := range removed {
		fmt.Printf("removed %s %s\n", o.Kind, o.Path)
	}
	return err
}

func serve() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s, _, err := readOwnFile(self)
	if err != nil {
		return err
	}
	cert, err := tls.X509KeyPair([]byte(s.ClientCertPEM), []byte(s.ClientKeyPEM))
	if err != nil {
		return errors.New("the move's agent certificate is unusable: " + err.Error())
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	link(ctx, s, cert)
	return nil
}

// agentConfig is the agent's view of the running system: its disks from /sys/block, the kernel's extent lists, the eBPF
// tracker pinned under /sys/fs/bpf, and the stop of the source by nftables, FIFREEZE and the reboot system call.
func agentConfig(s guestlink.Settings, cert tls.Certificate) guestagent.Config {
	// The kernel's list is checked against the filesystem's own bitmaps (D331). The first copy and the compare freeze the
	// filesystem for the check; the final pass already holds every freeze.
	checked := guestcopy.Verified{Inner: guestcopy.Fsmap{}, Bitmaps: deviceBitmaps}
	running := checked
	freezer := &guestcutover.LinuxFreezer{}
	running.Quiesce = func(p guestcopy.Partition) (func() error, error) {
		m := guestcutover.Mount{Path: p.Mount, FSType: p.FSType}
		if err := freezer.Freeze(m); err != nil {
			return nil, err // a freeze that failed froze nothing; thawing after EBUSY would undo another tool's freeze
		}
		return func() error { return freezer.Thaw(m) }, nil
	}
	return guestagent.Config{Settings: s, Cert: cert, Disks: listDisks, Mapper: running, FinalMapper: checked, Tracker: startTracker, NewCutover: guestcutover.NewSystem, System: systemFacts}
}

// deviceBitmaps reads the used blocks of the ext4 filesystem on the partition's own block device, through the page cache so
// that it sees what the frozen filesystem has flushed.
func deviceBitmaps(p guestcopy.Partition) ([]guestcopy.Extent, error) {
	f, err := os.Open(fmt.Sprintf("/dev/block/%d:%d", p.Major, p.Minor))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	res, err := classiccopy.Ext4Used(f, p.Length)
	return res.Extents, err
}

// systemFacts reads the kernel, lockdown, hung-task setting and mounts of the running system for the tool's check.
func systemFacts() guestlink.SystemFacts {
	mi, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return guestcheck.Read(os.ReadFile, strings.NewReader(""))
	}
	defer mi.Close()
	return guestcheck.Read(os.ReadFile, mi)
}

func listDisks() ([]guestcopy.Disk, error) {
	mi, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer mi.Close()
	return guestcopy.ListDisks("/sys/block", mi)
}

// startTracker loads the tracker, or finds the one an earlier agent pinned. A system that cannot run it is compare-only, and
// the reason is logged once.
func startTracker(disks []guesttrack.Disk) guestagent.Tracker {
	t, mode := guesttrack.Start(guesttrack.SystemConfig(options(nil), disks))
	if t == nil {
		fmt.Fprintln(os.Stderr, "v2v-guest:", mode.Warning)
		return nil
	}
	return t
}
