// Copied from veeam-vpc-restore@14e0e58 internal/worker/session.go; changed: Runner gains RunInput; the iSCSI login, boot layout, virt-v2v start and status, I/O log, overlay and logout methods are back; the comment on Session says a move.

package worker

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
)

//go:embed scripts/*.sh
var scripts embed.FS

// Runner runs a shell script on the worker as root and returns what it printed.
// A script that exits non-zero returns an error that holds the exit code and the error output.
type Runner interface {
	Run(ctx context.Context, script string) (string, error)
	// RunInput runs a script that reads stdin. Secrets go here, never in the script text.
	RunInput(ctx context.Context, script string, stdin io.Reader) (string, error)
}

// Session is one move's view of its worker.
type Session struct {
	R    Runner
	Poll time.Duration // wait between retries
	// UnreachableAfter is how long WaitReady lets every connection attempt time out before it gives up and names the
	// security group; zero means 5 minutes.
	UnreachableAfter time.Duration
	// Resolve looks up the addresses of a package source's host (pkgmirror); nil means net.LookupIP.
	Resolve pkgmirror.Resolver
	// overlays is set once PrepareWindowsSources has run, so Logout releases them.
	overlays bool

	mu sync.Mutex
	// keyArgs is the --key options for the key files UploadKeys wrote; empty when there are none. It holds worker file
	// paths only.
	keyArgs string
}

var envKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func quote(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }

// envHeader makes shell assignments for the values a script reads.
func envHeader(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if !envKeyRE.MatchString(k) {
			panic("worker: bad variable name " + k)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, quote(env[k]))
	}
	return b.String()
}

func (s *Session) run(ctx context.Context, name string, env map[string]string) (string, error) {
	body, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		return "", err
	}
	if scriptsWithKeys[name] {
		withKeys := map[string]string{"KEY_ARGS": s.keyOpts()}
		for k, v := range env {
			withKeys[k] = v
		}
		env = withKeys
	}
	return s.R.Run(ctx, envHeader(env)+string(body))
}

func (s *Session) poll() time.Duration {
	if s.Poll > 0 {
		return s.Poll
	}
	return 10 * time.Second
}

// WaitReady waits until cloud-init has installed the tools. SSH refusing connections while the worker boots is expected.
// A worker whose port 22 never answers at all (every attempt times out) is almost always behind a security group that
// does not let this server in, so after UnreachableAfter the wait ends with an error that says so, instead of waiting
// out the whole timeout.
func (s *Session) WaitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	unreachable := s.UnreachableAfter
	if unreachable == 0 {
		unreachable = 5 * time.Minute
	}
	var silentSince time.Time // when the attempts started all timing out
	var last error
	for {
		out, err := s.run(ctx, "wait-ready.sh", nil)
		if err == nil && strings.Contains(out, "ready") {
			return nil
		}
		last = err
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) >= unreachable {
				return fmt.Errorf("the worker did not answer on SSH for %s (last error: %v); the likely cause is its security group, which must have an inbound rule for tcp port 22 from this server's address", time.Since(silentSince).Round(time.Second), err)
			}
		} else {
			silentSince = time.Time{}
		}
		if time.Now().After(deadline) {
			if last != nil {
				return fmt.Errorf("the worker was not ready after %s (last error: %v)", timeout, last)
			}
			return fmt.Errorf("the worker was not ready after %s: cloud-init has not finished installing the tools", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.poll()):
		}
	}
}

// LoginISCSI logs in to the target of a published restore point.
func (s *Session) LoginISCSI(ctx context.Context, portal string, port int, mountID string) error {
	_, err := s.run(ctx, "iscsi-login.sh", map[string]string{"PORTAL": portal, "PORT": strconv.Itoa(port), "MOUNT_ID": mountID})
	if err != nil {
		return fmt.Errorf("iSCSI login to %s:%d failed: %w", portal, port, err)
	}
	return nil
}

// Devices lists the worker's disks.
func (s *Session) Devices(ctx context.Context) ([]Device, error) {
	out, err := s.run(ctx, "list-devices.sh", nil)
	if err != nil {
		return nil, fmt.Errorf("could not list the worker's disks: %w", err)
	}
	return ParseDevices(out)
}

// BootLayout reads the partition table of a presented device.
func (s *Session) BootLayout(ctx context.Context, dev string) (string, error) {
	out, err := s.run(ctx, "layout.sh", map[string]string{"DEV": dev})
	if err != nil {
		return "", fmt.Errorf("could not read the boot disk's partition table: %w", err)
	}
	return ParseBootLayout(out)
}

// ConvertSpec says what virt-v2v converts and where it writes. Both lists are in guest order, boot disk first.
type ConvertSpec struct {
	Name       string // domain name, see DomainName
	SourceDevs []string
	TargetDevs []string
	// Windows adds the options a Windows guest needs. Overlays are then the copy-on-write files
	// virt-v2v reads in place of SourceDevs, in the same order (see PrepareWindowsSources).
	Windows  bool
	Overlays []string
	// Root is the guest's chosen root (see ChooseRoot), or empty when it has one root.
	Root string
}

// windowsV2VOptions: VPC presents a first-generation Windows boot volume as virtio-SCSI, and with the
// default options the guest stops with INACCESSIBLE BOOT DEVICE (P-04b).
const windowsV2VOptions = "--block-driver virtio-scsi"

// StartConvert starts virt-v2v (Method A, P-06) detached on the worker.
func (s *Session) StartConvert(ctx context.Context, c ConvertSpec) error {
	if len(c.SourceDevs) != len(c.TargetDevs) || len(c.SourceDevs) == 0 {
		return fmt.Errorf("the conversion needs the same number of source and target disks")
	}
	rootArgs, err := RootArgs(c.Root)
	if err != nil {
		return err
	}
	xml, opts := LibvirtXML(c.Name, c.SourceDevs), strings.Join(rootArgs, " ")
	if c.Windows {
		if len(c.Overlays) != len(c.SourceDevs) {
			return fmt.Errorf("the conversion of a Windows guest needs one overlay for each source disk")
		}
		xml, opts = LibvirtXMLFiles(c.Name, c.Overlays), strings.TrimSpace(windowsV2VOptions+" "+opts)
	}
	_, err = s.run(ctx, "v2v-start.sh", map[string]string{
		"NAME":       c.Name,
		"DOMAIN_XML": xml,
		"LINKS":      OutputLinks(c.Name, c.TargetDevs),
		"V2V_OPTS":   opts,
	})
	if err != nil {
		return fmt.Errorf("could not start virt-v2v: %w", err)
	}
	return nil
}

// ConvertStatus reads the state of the detached virt-v2v run on a presented backup. The type is shared with
// InPlaceStatus, so Err treats a run that installed no virtio drivers as failed here too (D16).
func (s *Session) ConvertStatus(ctx context.Context) (ConvertStatus, error) {
	out, err := s.run(ctx, "v2v-status.sh", nil)
	if err != nil {
		return ConvertStatus{}, err
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(out), "\n")
	st := ConvertStatus{Presented: true, Tail: strings.TrimSpace(rest), NoVirtio: strings.Contains(rest, noVirtioText)}
	if first == "running" {
		return st, nil
	}
	if code, ok := strings.CutPrefix(first, "exit "); ok {
		n, err := strconv.Atoi(strings.TrimSpace(code))
		if err != nil {
			return st, fmt.Errorf("unreadable virt-v2v status %q", first)
		}
		st.Done, st.ExitCode = true, n
		return st, nil
	}
	return st, fmt.Errorf("unreadable virt-v2v status %q", first)
}

// IOLog returns the disk and CPU samples taken while virt-v2v ran, the last 4 MB at most.
func (s *Session) IOLog(ctx context.Context) (string, error) {
	out, err := s.run(ctx, "io-log.sh", nil)
	if err != nil {
		return "", fmt.Errorf("could not read the copy's I/O samples: %w", err)
	}
	return out, nil
}

// RestoreConversionLog reads the log of the virt-v2v run on a presented backup from the worker, the last 16 MiB at most.
func (s *Session) RestoreConversionLog(ctx context.Context) (string, error) {
	return s.run(ctx, "restore-convert-log.sh", nil)
}

// FixGuest applies the Linux guest fixes to the written boot volume. f.ResetRegistration is "sles" to remove that
// distribution's old registration offline (licence ibm, spec 5.7), or empty to leave it. f.Net holds the rewritten
// network files, the backups of the originals and the files to remove; they go in the same virt-customize call,
// before guest-fix.sh runs, so a static file that was rewritten still ends as DHCP.
func (s *Session) FixGuest(ctx context.Context, bootDev string, f GuestFix) ([]help.Message, error) {
	fix, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		return nil, err
	}
	netTar, netRemove, err := netEnv(f.Net)
	if err != nil {
		return nil, fmt.Errorf("the guest fixes were not run: %w", err)
	}
	if _, err := RootArgs(f.Root); err != nil {
		return nil, fmt.Errorf("the guest fixes were not run: %w", err)
	}
	env := map[string]string{"BOOT_DEV": "/dev/" + bootDev, "FIX_SCRIPT": string(fix), "RESET_REGISTRATION": f.ResetRegistration, "NET_TAR": netTar, "NET_REMOVE": netRemove, "ROOT": f.Root}
	if f.BareMetal {
		env["BARE_METAL"] = "1"
	}
	if f.Driver != nil {
		if !f.BareMetal {
			return nil, fmt.Errorf("the guest fixes were not run: the network card driver step is for a bare metal move only")
		}
		de, err := driverEnv(*f.Driver)
		if err != nil {
			return nil, fmt.Errorf("the guest fixes were not run: %w", err)
		}
		for k, v := range de {
			env[k] = v
		}
	}
	out, err := s.run(ctx, "fix-guest.sh", env)
	if err != nil {
		return nil, fmt.Errorf("the guest fixes failed: %w", err)
	}
	if why := luksInitramfsFailure(out); why != "" {
		return nil, fmt.Errorf("the guest fixes failed: the encrypted root was not made to unlock at boot, and the new server would stop in (initramfs) without asking for its passphrase: %s", why)
	}
	if f.Driver != nil {
		if pkg, guest, fetched, newer := driverGuestNewer(out); newer {
			return nil, help.Errorf("bm-driver-guest-newer", pkg, guest, fetched)
		}
		if why := driverFailure(out); why != "" {
			return nil, fmt.Errorf("the guest fixes failed: the network card driver was not installed: %s", why)
		}
	}
	if f.BareMetal {
		if why := bareMetalFixFailure(out); why != "" {
			return nil, fmt.Errorf("the guest fixes failed: %s", why)
		}
	}
	msgs := serialConsoleMessages(out)
	if strings.Contains(out, "VVR_RELABEL=failed") {
		msgs = append(msgs, help.New("serial-console-relabel-failed"))
	}
	return msgs, nil
}

// bareMetalFixFailure returns the reason guest-fix.sh gave when the fallback loader or the network definition for a bare
// metal server could not be written, or an empty string. Either leaves a server that cannot start or cannot be reached.
func bareMetalFixFailure(out string) string {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if why, ok := strings.CutPrefix(l, "VVR_BM_LOADER=failed:"); ok {
			return "the guest's fallback boot loader could not be set up: " + why
		}
		if why, ok := strings.CutPrefix(l, "VVR_BM_NET=failed:"); ok {
			return "the network definition by interface name could not be written: " + why
		}
	}
	return ""
}

// luksInitramfsFailure returns the reason guest-fix.sh gave when the initramfs of a guest with an encrypted root has no
// unlock settings, or an empty string.
func luksInitramfsFailure(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if why, ok := strings.CutPrefix(strings.TrimSpace(l), "VVR_LUKS_INITRAMFS=failed:"); ok {
			return why
		}
	}
	return ""
}

// serialConsoleMessages reads the line guest-fix.sh leaves about the serial console: enabled (a note), already set
// up (nothing to say), or skipped, failed, missing or not understood (a warning, because the new server may then have
// no console login).
func serialConsoleMessages(out string) []help.Message {
	for _, l := range strings.Split(out, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "VVR_SERIAL_CONSOLE=")
		if !ok {
			continue
		}
		switch {
		case v == "enabled":
			return []help.Message{help.New("note-serial-console-enabled")}
		case v == "already":
			return nil
		case strings.HasPrefix(v, "skipped:"), strings.HasPrefix(v, "failed:"):
			_, why, _ := strings.Cut(v, ":")
			return []help.Message{help.New("serial-console-not-enabled", why)}
		default:
			return []help.Message{help.New("serial-console-not-enabled", "the guest fix reported "+strconv.Quote(v))}
		}
	}
	return []help.Message{help.New("serial-console-not-enabled", "the guest fix reported nothing about it")}
}

func devPaths(devs []string) string {
	p := make([]string, len(devs))
	for i, d := range devs {
		p[i] = "/dev/" + d
	}
	return strings.Join(p, " ")
}

// Flush writes everything out to the target volumes.
func (s *Session) Flush(ctx context.Context, devs []string) error {
	if _, err := s.run(ctx, "flush.sh", map[string]string{"DEVS": devPaths(devs)}); err != nil {
		return fmt.Errorf("could not flush the written volumes: %w", err)
	}
	return nil
}

// ClearTails zeroes what lies after the first written[i] bytes of each device devs[i], which virt-v2v wrote and which is on a
// volume that can be larger than the disk. It returns the bytes zeroed on each device (#581).
func (s *Session) ClearTails(ctx context.Context, devs []string, written []int64) ([]uint64, error) {
	if len(devs) != len(written) {
		return nil, fmt.Errorf("%d devices but %d written sizes", len(devs), len(written))
	}
	pairs := make([]string, len(devs))
	for i, d := range devs {
		pairs[i] = fmt.Sprintf("/dev/%s:%d", d, written[i])
	}
	body, err := fetchScript("clear-tails.sh")
	if err != nil {
		return nil, err
	}
	out, err := s.R.Run(ctx, envHeader(map[string]string{"DISKS": strings.Join(pairs, " ")})+string(body))
	if err != nil {
		return nil, fmt.Errorf("could not clear what lies after the disks: %w", err)
	}
	cleared := make([]uint64, len(devs))
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != "cleared" {
			continue
		}
		for i, d := range devs {
			if f[1] == "/dev/"+d {
				n, err := strconv.ParseUint(f[2], 10, 64)
				if err != nil {
					return nil, fmt.Errorf("the worker's answer %q is not a byte count", line)
				}
				cleared[i] = n
			}
		}
	}
	return cleared, nil
}

// PrepareWindowsSources makes a copy-on-write overlay over each presented device, clears the NTFS
// "not cleanly unmounted" flag on the overlay, and returns the overlay paths in the order of devs.
// The backup itself is never written.
func (s *Session) PrepareWindowsSources(ctx context.Context, devs []string) ([]string, error) {
	s.overlays = true
	out, err := s.run(ctx, "windows-overlays.sh", map[string]string{"DEVS": devPaths(devs)})
	if err != nil {
		return nil, fmt.Errorf("could not prepare the Windows disks for conversion (clearing the NTFS flag on a copy): %w", err)
	}
	var overlays []string
	for _, line := range strings.Split(out, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			overlays = append(overlays, l)
		}
	}
	if len(overlays) != len(devs) {
		return nil, fmt.Errorf("the worker made %d overlays for %d disks", len(overlays), len(devs))
	}
	return overlays, nil
}

// ReleaseWindowsSources removes the overlays. It can be run again safely.
func (s *Session) ReleaseWindowsSources(ctx context.Context) error {
	if _, err := s.run(ctx, "windows-release.sh", nil); err != nil {
		return fmt.Errorf("could not remove the overlays on the worker: %w", err)
	}
	return nil
}

// Logout releases the Windows overlays, if any, and leaves the iSCSI sessions.
func (s *Session) Logout(ctx context.Context) error {
	if s.overlays {
		if err := s.ReleaseWindowsSources(ctx); err != nil {
			return err
		}
	}
	_, err := s.run(ctx, "logout.sh", nil)
	return err
}
