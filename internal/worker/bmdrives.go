package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ramenv"
)

// The worker reaches a bare metal server's drives (spec 3.1, D118): the copy agent serves each drive on a root-only
// Unix socket on the server, the worker forwards a local socket to each through its own SSH connection with the move's
// key, connects each to /dev/nbdN with qemu-nbd, and puts a device-mapper device over it. For the boot drive that
// device takes its first MiB from a file on the worker until WriteHead (spec 3.5, D122), so nothing the copy writes
// reaches the server's partition table before conversion. Every later step sees /dev/bmd<drive>.

// BMDir is the worker's memory-backed folder for the move's SSH key, the server's host key, the forwarded sockets and
// the state of each attached drive. bm-key.sh checks that it is on a tmpfs.
const BMDir = "/run/v2v-bm"

// BMServer is a bare metal server the worker copies onto.
type BMServer struct {
	IP string
	// Login is the user the move's key logs in as: root on IBM's Ubuntu image, vpcuser on its RHEL image (S-354).
	// Commands run through sudo -n either way. Attaching the drives needs root (see AttachDrives). After StartServer
	// the server accepts BMRunLogin, whichever way it started.
	Login string
	// Kexec starts the tool's own environment by kexec instead of moving the stock system to RAM (spec 3.5, D141 to
	// D146), for an image whose kernel keeps the boot drive held after the pivot (RHEL, S-354).
	Kexec bool
	// Drives are the server's drives as StartServer found them: the boot drive first, then each secondary drive.
	Drives []BMDrive
}

// BMDrive is one of the server's drives as its own system names it.
type BMDrive struct {
	Path      string
	SizeBytes int64
}

// BMStart is what StartServer found.
type BMStart struct {
	// Drives is the boot drive, found inside the server's system because the API names none (S-354), then the other
	// NVMe drives in name order. Plan drive N is Drives[N].
	Drives []BMDrive
	// ReleaseRetried is true when freeing the boot drive after the move to RAM needed its one retry.
	ReleaseRetried bool
}

// ErrServerUnreachable is CheckDrives' error when the server does not answer SSH at all, which is what a server that
// restarted during the copy looks like (it has no partition table to boot from).
var ErrServerUnreachable = errors.New("the bare metal server does not answer SSH")

// ErrEnvNotUp is StartServer's error when the server took the kexec but its environment did not answer SSH with this
// start's marker in time. The server is in an unknown state; a reinitialize brings back the stock image (D146).
var ErrEnvNotUp = errors.New("the tool's environment on the bare metal server did not come up after the kexec")

// BMRunLogin is the user every call after StartServer logs in as: the stock login on IBM's Ubuntu image, and the
// login the environment gives root on the others (D143), so the copy agent and the drive forwards run as root.
const BMRunLogin = "root"

var loginRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

func (b BMServer) check() error {
	ip := net.ParseIP(b.IP)
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("the bare metal server's address %q is not an IPv4 address", b.IP)
	}
	if !loginRE.MatchString(b.Login) {
		return fmt.Errorf("the bare metal server's login user %q is not a plain user name", b.Login)
	}
	return nil
}

// runBM runs one of the bm-*.sh worker scripts after the shared SSH settings of bm-ssh.sh.
func (s *Session) runBM(ctx context.Context, name string, env map[string]string) (string, error) {
	common, err := scripts.ReadFile("scripts/bm-ssh.sh")
	if err != nil {
		return "", err
	}
	body, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		return "", err
	}
	return s.R.Run(ctx, envHeader(env)+string(common)+string(body))
}

func (s *Session) uploadBM(ctx context.Context, dest string, body []byte, mode string) error {
	up, err := scripts.ReadFile("scripts/upload.sh")
	if err != nil {
		return err
	}
	if _, err := s.R.RunInput(ctx, envHeader(map[string]string{"DEST": dest, "MODE": mode})+string(up), bytes.NewReader(body)); err != nil {
		return fmt.Errorf("could not put %s on the worker: %w", dest, err)
	}
	return nil
}

// StartServer runs a newly ordered (or reinitialized) server from RAM and prepares the drives the plan uses. It puts
// the move's private key in BMDir on the worker (on standard input only) and forgets any earlier host key: the first
// SSH connection to this server records its host key, and every later one, including after the move to RAM, must
// present the same key. Then it runs bm-ram.sh start (or, for srv.Kexec, kexec) and release (release retried once, as
// S-354 needs), lists the
// drives and zeroes the first and last MiB of each drive the plan uses (once per run from RAM: the server refuses a
// second time, because after a copy that would destroy copied data). The worker keeps a zeroed first MiB for the
// boot disk, which the copy fills.
func (s *Session) StartServer(ctx context.Context, srv BMServer, key, agent []byte, disks []plan.BareMetalDisk) (BMStart, error) {
	if err := srv.check(); err != nil {
		return BMStart{}, err
	}
	if !srv.Kexec && srv.Login != BMRunLogin {
		return BMStart{}, fmt.Errorf("the server's login user is %s, not root; a server that moves to RAM keeps its own login, and the copy agent serves only root, so it must start by kexec", srv.Login)
	}
	if _, err := ssh.ParsePrivateKey(key); err != nil {
		return BMStart{}, fmt.Errorf("the move's SSH key cannot be read: %w", err)
	}
	if len(agent) == 0 {
		return BMStart{}, errors.New("no copy agent to put on the server")
	}
	if err := checkDriveNumbers(disks); err != nil {
		return BMStart{}, err
	}
	keyScript, err := scripts.ReadFile("scripts/bm-key.sh")
	if err != nil {
		return BMStart{}, err
	}
	if _, err := s.R.RunInput(ctx, string(keyScript), bytes.NewReader(key)); err != nil {
		return BMStart{}, fmt.Errorf("could not put the move's SSH key on the worker: %w", err)
	}
	if err := s.uploadBM(ctx, BMDir+"/v2v-agent", agent, "0700"); err != nil {
		return BMStart{}, err
	}
	ram, err := scripts.ReadFile("scripts/bm-ram.sh")
	if err != nil {
		return BMStart{}, err
	}
	if err := s.uploadBM(ctx, BMDir+"/bm-ram.sh", ram, "0600"); err != nil {
		return BMStart{}, err
	}
	env := map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login}
	if srv.Kexec {
		marker, err := ramenv.NewMarker()
		if err != nil {
			return BMStart{}, err
		}
		env["KEXEC"], env["MARKER"] = "1", marker
	}
	out, err := s.runBM(ctx, "bm-start.sh", env)
	if err != nil {
		if srv.Kexec && strings.Contains(err.Error(), "env-not-up") {
			return BMStart{}, fmt.Errorf("%w (server %s): %w", ErrEnvNotUp, srv.IP, err)
		}
		return BMStart{}, fmt.Errorf("could not run the bare metal server at %s from RAM: %w", srv.IP, err)
	}
	delete(env, "KEXEC")
	delete(env, "MARKER")
	env["LOGIN"] = BMRunLogin
	var st BMStart
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "release-retried" {
			st.ReleaseRetried = true
		}
		rest, ok := strings.CutPrefix(line, "drive=")
		if !ok {
			continue
		}
		path, size, _ := strings.Cut(rest, " ")
		n, err := strconv.ParseInt(size, 10, 64)
		if err != nil || !strings.HasPrefix(path, "/dev/") {
			return BMStart{}, fmt.Errorf("could not read the server's drive list: %q", line)
		}
		st.Drives = append(st.Drives, BMDrive{Path: path, SizeBytes: n})
	}
	if len(st.Drives) == 0 {
		return BMStart{}, fmt.Errorf("the server at %s listed no drives", srv.IP)
	}
	var used []string
	for _, d := range disks {
		if d.Drive >= len(st.Drives) {
			return BMStart{}, fmt.Errorf("the plan puts disk %s on drive %d, but the server has %d drives", d.Label(), d.Drive, len(st.Drives))
		}
		// The API does not say which device is which drive (S-354), so the order is the worker's own rule; a size that
		// is not the profile's (within 5%) means the rule picked the wrong device, and nothing is zeroed.
		got, want := float64(st.Drives[d.Drive].SizeBytes), float64(d.DriveGB)*1e9
		if d.DriveGB > 0 && (got < want*0.95 || got > want*1.05) {
			return BMStart{}, fmt.Errorf("drive %d of the server (%s) has %d bytes, but the profile lists %d GB for it", d.Drive, st.Drives[d.Drive].Path, st.Drives[d.Drive].SizeBytes, d.DriveGB)
		}
	}
	for i, d := range st.Drives {
		for _, bd := range disks {
			if bd.Drive == i {
				used = append(used, d.Path)
				break
			}
		}
	}
	env["DRIVES"] = strings.Join(used, " ")
	if _, err := s.runBM(ctx, "bm-prepare.sh", env); err != nil {
		return BMStart{}, fmt.Errorf("could not prepare the drives of the server at %s: %w", srv.IP, err)
	}
	return st, nil
}

// checkDriveNumbers refuses a drive list with no boot drive or with two disks on one drive.
func checkDriveNumbers(disks []plan.BareMetalDisk) error {
	seen := map[int]bool{}
	for _, d := range disks {
		if d.Drive < 0 || seen[d.Drive] {
			return fmt.Errorf("drive %d is given to more than one disk", d.Drive)
		}
		seen[d.Drive] = true
	}
	if !seen[0] {
		return errors.New("no disk goes to the boot drive")
	}
	return nil
}

// mapsAny says whether a drive entry is for one of the plan's disks.
func mapsAny(e plan.BareMetalDisk, disks []plan.Disk) bool {
	for _, d := range disks {
		if e.Maps(d) {
			return true
		}
	}
	return false
}

// matchDrives finds, for each plan disk, the device the worker gives its drive: /dev/bmd<drive>. It takes the place
// of MatchTargets for a bare metal target. The boot disk must be on drive 0 and nothing else may be.
func matchDrives(drives []BMDrive, disks []plan.Disk, bm []plan.BareMetalDisk) (map[string]Device, error) {
	if err := checkDriveNumbers(bm); err != nil {
		return nil, err
	}
	// Every drive entry must belong to a disk of the plan and to a drive the server has: the entries come from a plan
	// file, and the callers index the server's drives by them.
	for _, e := range bm {
		switch {
		case !mapsAny(e, disks):
			return nil, fmt.Errorf("a drive entry names disk %s, which the plan does not have", e.Label())
		case e.Drive < 0 || e.Drive >= len(drives):
			return nil, fmt.Errorf("disk %s is on drive %d, but the server has %d drives", e.Label(), e.Drive, len(drives))
		}
	}
	out := map[string]Device{}
	for _, d := range disks {
		var drive *plan.BareMetalDisk
		for i := range bm {
			if bm[i].Maps(d) {
				drive = &bm[i]
			}
		}
		switch {
		case drive == nil:
			return nil, fmt.Errorf("disk %s has no drive on the server", d.Name)
		case (d.Role == plan.RoleBoot) != (drive.Drive == 0):
			return nil, fmt.Errorf("disk %s is on drive %d; the boot disk, and only the boot disk, goes on drive 0", d.Name, drive.Drive)
		case drive.Drive >= len(drives):
			return nil, fmt.Errorf("disk %s is on drive %d, but the server has %d drives", d.Name, drive.Drive, len(drives))
		}
		out[d.Name] = Device{Name: fmt.Sprintf("bmd%d", drive.Drive), SizeBytes: drives[drive.Drive].SizeBytes}
	}
	return out, nil
}

// AttachDrives makes each drive the plan uses a block device on the worker, and returns them by plan disk name, as
// MatchTargets does for volumes. It starts the copy agent if it is not running, one SSH forward per drive (each
// restarts by itself when its connection drops), qemu-nbd on each (which waits for the forward to come back), and the
// device-mapper devices. It can be run again: what is already attached is kept. The boot disk's first MiB is the
// worker's file until WriteHead.
//
// The agent serves only root, and an SSH forward to a Unix socket connects as the login user, so the forwards need a
// root login: IBM's Ubuntu image gives one; its RHEL image does not (S-354), and a vpcuser login is refused here.
func (s *Session) AttachDrives(ctx context.Context, srv BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) (map[string]Device, error) {
	if err := srv.check(); err != nil {
		return nil, err
	}
	if srv.Login != "root" {
		return nil, fmt.Errorf("the server's login user is %s, not root; the copy agent serves only root, so its drives cannot be forwarded to the worker", srv.Login)
	}
	devs, err := matchDrives(srv.Drives, disks, bm)
	if err != nil {
		return nil, err
	}
	sorted := append([]plan.BareMetalDisk(nil), bm...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Drive < sorted[j].Drive })
	specs := make([]string, len(sorted))
	for i, d := range sorted {
		specs[i] = fmt.Sprintf("%d=%s", d.Drive, srv.Drives[d.Drive].Path)
	}
	out, err := s.runBM(ctx, "bm-attach.sh", map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login, "DRIVES": strings.Join(specs, " ")})
	if err != nil {
		return nil, fmt.Errorf("could not attach the drives of the server at %s: %w", srv.IP, err)
	}
	for _, d := range devs {
		if !strings.Contains(out, "attached "+d.Name+"\n") {
			return nil, fmt.Errorf("the worker did not attach %s: %q", d.Name, tail(out, 400))
		}
	}
	return devs, nil
}

// WriteHead is the first write of conversion (spec 3.6 step 6): it lets the agent write the boot drive's first MiB,
// writes the held-back MiB there, makes /dev/bmd0 the drive alone, and moves the backup GPT to the end of the drive
// (sgdisk -e). It refuses a boot disk with no GPT. Run again, it does only the last step again.
func (s *Session) WriteHead(ctx context.Context, srv BMServer) error {
	if err := srv.check(); err != nil {
		return err
	}
	if _, err := s.runBM(ctx, "bm-head.sh", map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login}); err != nil {
		return fmt.Errorf("could not write the first MiB of the boot disk to the server at %s: %w", srv.IP, err)
	}
	return nil
}

// DetachDrives flushes each attached drive and removes its device-mapper device, qemu-nbd connection and SSH forward.
// It can be run again, and when nothing is attached. The move's key stays on the worker until the worker is deleted.
func (s *Session) DetachDrives(ctx context.Context) error {
	if _, err := s.runBM(ctx, "bm-detach.sh", nil); err != nil {
		return fmt.Errorf("could not detach the server's drives from the worker: %w", err)
	}
	return nil
}

// StopAgent stops the copy agent on the server, which flushes and closes the drives. Run DetachDrives first.
func (s *Session) StopAgent(ctx context.Context, srv BMServer) error {
	if err := srv.check(); err != nil {
		return err
	}
	if _, err := s.runBM(ctx, "bm-agent-stop.sh", map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login}); err != nil {
		return fmt.Errorf("could not stop the copy agent on the server at %s: %w", srv.IP, err)
	}
	return nil
}

// DiscardPast discards, on each drive the plan uses, the range from its source disk's size (rounded up to 1 MiB) to the
// last MiB, so the stock image's data there is gone (#418). The copy writes only inside the source size and Prepare
// zeroed the last MiB, so this can run while the copy runs. The agent on the server does it, one drive after another.
func (s *Session) DiscardPast(ctx context.Context, srv BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) error {
	if err := srv.check(); err != nil {
		return err
	}
	var specs []string
	for _, e := range bm {
		size, ok := int64(0), false
		for _, d := range disks {
			if e.Maps(d) {
				size, ok = d.SizeBytes, true
			}
		}
		switch {
		case !ok:
			return fmt.Errorf("a drive entry names disk %s, which the plan does not have", e.Label())
		case e.Drive < 0 || e.Drive >= len(srv.Drives):
			return fmt.Errorf("disk %s is on drive %d, but the server has %d drives", e.Label(), e.Drive, len(srv.Drives))
		}
		specs = append(specs, fmt.Sprintf("%s=%d", srv.Drives[e.Drive].Path, size))
	}
	if len(specs) == 0 {
		return nil
	}
	if _, err := s.runBM(ctx, "bm-discard.sh", map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login, "SPECS": strings.Join(specs, " ")}); err != nil {
		return fmt.Errorf("could not discard the unused part of the drives of the server at %s: %w", srv.IP, err)
	}
	return nil
}

// CheckDrives says whether every attached drive can still be reached: the server answers SSH, its agent runs, and
// each drive's forward and qemu-nbd connection are up. A forward that dropped restarts by itself, so a drive found
// down may come back; one that stays down fails the copy reading it.
func (s *Session) CheckDrives(ctx context.Context, srv BMServer) error {
	if err := srv.check(); err != nil {
		return err
	}
	out, err := s.runBM(ctx, "bm-links.sh", map[string]string{"SERVER": srv.IP, "LOGIN": srv.Login})
	if err != nil {
		return fmt.Errorf("could not check the server's drives: %w", err)
	}
	var problems []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		word, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch word {
		case "ok", "":
		case "server-unreachable":
			return fmt.Errorf("%w at %s: %s", ErrServerUnreachable, srv.IP, rest)
		case "agent-stopped":
			problems = append(problems, "the copy agent is not running on the server")
		case "tunnel-down":
			n, msg, _ := strings.Cut(rest, " ")
			problems = append(problems, fmt.Sprintf("the SSH forward for drive %s is down (%s)", n, msg))
		case "nbd-down":
			problems = append(problems, fmt.Sprintf("the network block device for drive %s is not connected", rest))
		default:
			problems = append(problems, line)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("the drives of the server at %s cannot all be reached: %s", srv.IP, strings.Join(problems, "; "))
	}
	return nil
}
