package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The worker reads a Classic server's disks from its rescue system (spec 5.2 steps 5 and 6). The control side has already
// logged in once with the root password and put the move's key and the copy agent on the rescue system (internal/rescue);
// the worker never sees the password. The agent serves each disk read-only on a root-only socket; the worker forwards one
// socket per disk over SSH with the move's key, connects each to a /dev/nbdN device with qemu-nbd --read-only, and links
// it as /dev/csrc<n>. A detached fetch then writes the used blocks of each source device onto its target device (D326).

// ClassicServer is a Classic server in its rescue system. Marker is what rescue.Prepare wrote to the rescue system's memory:
// every call checks it, so a server that restarted into its own system is never read.
type ClassicServer struct {
	IP     string
	Marker string
}

func (c ClassicServer) check() error {
	if ip := net.ParseIP(c.IP); ip == nil || ip.To4() == nil {
		return fmt.Errorf("the Classic server's address %q is not an IPv4 address", c.IP)
	}
	if !classicMarkerRE.MatchString(c.Marker) {
		return errors.New("the Classic server's marker is not one the worker accepts")
	}
	return nil
}

var (
	classicMarkerRE = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	classicDevRE    = regexp.MustCompile(`^/dev/[a-z0-9]{1,32}$`)
	classicSrcRE    = regexp.MustCompile(`^csrc[0-9]{1,3}$`)
	classicDstRE    = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
)

// ClassicDrive is one disk of the rescue system and the number the worker gives it.
type ClassicDrive struct {
	Index int
	Path  string
}

// ClassicPrepare puts the move's private key and the rescue system's host key on the worker, in its memory-backed folder.
// Every later connection to the rescue system must present that host key. hostKey is one known_hosts line.
func (s *Session) ClassicPrepare(ctx context.Context, key []byte, hostKey string) error {
	if _, err := ssh.ParsePrivateKey(key); err != nil {
		return fmt.Errorf("the move's SSH key cannot be read: %w", err)
	}
	if hostKey == "" || strings.ContainsAny(hostKey, "\n\r") || len(strings.Fields(hostKey)) != 3 {
		return errors.New("the rescue system's host key is not one known_hosts line")
	}
	keyScript, err := scripts.ReadFile("scripts/bm-key.sh")
	if err != nil {
		return err
	}
	if _, err := s.R.RunInput(ctx, string(keyScript), bytes.NewReader(key)); err != nil {
		return fmt.Errorf("could not put the move's SSH key on the worker: %w", err)
	}
	return s.uploadBM(ctx, BMDir+"/known_hosts", []byte(hostKey+"\n"), "0600")
}

// runClassic runs one of the classic-*.sh worker scripts after the SSH settings of bm-ssh.sh and classic-ssh.sh.
func (s *Session) runClassic(ctx context.Context, name string, env map[string]string) (string, error) {
	var text bytes.Buffer
	for _, n := range []string{"bm-ssh.sh", "classic-ssh.sh", name} {
		b, err := scripts.ReadFile("scripts/" + n)
		if err != nil {
			return "", err
		}
		text.Write(b)
	}
	return s.R.Run(ctx, envHeader(env)+text.String())
}

// ClassicAttach starts the copy agent on the rescue system, read-only, and makes each drive a block device on the worker. It
// returns the device names, csrc<n>. Run again, it keeps what is attached.
func (s *Session) ClassicAttach(ctx context.Context, srv ClassicServer, drives []ClassicDrive) ([]string, error) {
	if err := srv.check(); err != nil {
		return nil, err
	}
	if len(drives) == 0 {
		return nil, errors.New("no drive to attach")
	}
	sorted := append([]ClassicDrive(nil), drives...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })
	specs := make([]string, len(sorted))
	for i, d := range sorted {
		if d.Index < 0 || d.Index > 99 || !classicDevRE.MatchString(d.Path) {
			return nil, fmt.Errorf("the drive %d (%q) is not one the worker accepts", d.Index, d.Path)
		}
		specs[i] = fmt.Sprintf("%d=%s", d.Index, d.Path)
	}
	out, err := s.runClassic(ctx, "classic-attach.sh", map[string]string{"SERVER": srv.IP, "LOGIN": "root", "MARKER": srv.Marker, "DRIVES": strings.Join(specs, " ")})
	if err != nil {
		return nil, fmt.Errorf("could not attach the drives of the Classic server at %s: %w", srv.IP, err)
	}
	names := make([]string, len(sorted))
	for i, d := range sorted {
		names[i] = fmt.Sprintf("csrc%d", d.Index)
		if !strings.Contains(out, "attached "+names[i]+"\n") {
			return nil, fmt.Errorf("the worker did not attach %s: %q", names[i], tail(out, 400))
		}
	}
	return names, nil
}

// ClassicDetach disconnects each attached drive, stops the forwards and stops the copy agent on the rescue system. The
// agent's stop is tried even when the disconnect failed, and a failure of either is the error.
func (s *Session) ClassicDetach(ctx context.Context, srv ClassicServer) error {
	if err := srv.check(); err != nil {
		return err
	}
	env := map[string]string{"SERVER": srv.IP, "LOGIN": "root", "MARKER": srv.Marker}
	_, detachErr := s.runClassic(ctx, "classic-detach.sh", env)
	_, stopErr := s.runClassic(ctx, "bm-agent-stop.sh", env)
	if detachErr != nil {
		return fmt.Errorf("could not detach the Classic server's drives from the worker: %w", detachErr)
	}
	if stopErr != nil {
		return fmt.Errorf("could not stop the copy agent on the Classic server at %s: %w", srv.IP, stopErr)
	}
	return nil
}

// ClassicPair is one source device, csrc<n>, and the target device, without /dev, that its disk is written onto. Boot says
// that the disk is the guest's boot disk: on it, the bytes the copy does not write inside the first 64 GiB are zeroed, because
// the target volume is made from a stock image that left its own data there (classiccopy.StockImageBytes).
type ClassicPair struct {
	Source, Target string
	Boot           bool
}

// ClassicFetch is what the worker is asked to copy: each pair in order, boot disk first. The worker copies the blocks that
// each ext4 filesystem of a source uses (from its bitmaps) and every byte outside those filesystems, zeros too; XFS and a disk whose used blocks
// it cannot list is copied whole.
type ClassicFetch struct{ Pairs []ClassicPair }

// StartClassicFetch starts the detached fetch and returns at once, so a dropped connection does not stop a copy that takes
// a long time. It holds no secret.
func (s *Session) StartClassicFetch(ctx context.Context, f ClassicFetch) error {
	if len(f.Pairs) == 0 {
		return errors.New("the Classic fetch names no disks")
	}
	pairs := make([]string, len(f.Pairs))
	for i, p := range f.Pairs {
		if !classicSrcRE.MatchString(p.Source) || !classicDstRE.MatchString(p.Target) {
			return fmt.Errorf("the pair %q to %q is not one the worker accepts", p.Source, p.Target)
		}
		pairs[i] = p.Source + ":" + p.Target + ":0"
		if p.Boot {
			pairs[i] = p.Source + ":" + p.Target + ":1"
		}
	}
	body, err := fetchScript("classic-fetch.sh")
	if err != nil {
		return err
	}
	if _, err := s.R.Run(ctx, envHeader(map[string]string{"PAIRS": strings.Join(pairs, " ")})+string(body)); err != nil {
		return fmt.Errorf("could not start the Classic fetch: %w", err)
	}
	return nil
}

// ClassicStatus is how far the fetch got. It has the fields of an OVA fetch's status; only the meaning of the exit code
// differs.
type ClassicStatus struct{ OVAStatus }

// Err is nil until the fetch is done and succeeded. The worker's exit code says what failed: 4 a download from Object Storage
// that failed (an image fetch only), 5 a source device that cannot be read, 6 writing a disk, 7 a source larger than its target,
// 8 a fetch that stopped without finishing, 9 an exported disk whose size is not the one its footer gave (an image fetch only).
func (c ClassicStatus) Err() error {
	if !c.Done || c.ExitCode == 0 {
		return nil
	}
	switch c.ExitCode {
	case 4:
		return help.Errorf("classic-image-download-failed", c.Tail)
	case 9:
		return help.Errorf("classic-image-size-differs", lastLineOf(c.Tail))
	case 5:
		return help.Errorf("classic-source-unreadable", c.Tail)
	case 6:
		return help.Errorf("classic-disk-write-failed", c.Tail)
	case 7:
		return help.Errorf("classic-disk-too-large", lastLineOf(c.Tail))
	case 8:
		return help.Errorf("classic-fetch-stopped", c.Tail)
	}
	return help.Errorf("classic-fetch-failed", c.ExitCode, c.Tail)
}

// ClassicStatus reads the state of the detached fetch. It works from any Session on the same worker.
func (s *Session) ClassicStatus(ctx context.Context) (ClassicStatus, error) {
	st, err := s.fetchStatus(ctx, "classic-status.sh", "Classic")
	return ClassicStatus{st}, err
}

// StopClassicFetch stops a fetch that is still running. It is safe to run on a worker that has none.
func (s *Session) StopClassicFetch(ctx context.Context) error {
	if _, err := s.run(ctx, "classic-cleanup.sh", nil); err != nil {
		return fmt.Errorf("could not stop the Classic fetch: %w", err)
	}
	return nil
}
