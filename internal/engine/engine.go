// Copied from veeam-vpc-restore@14e0e58 internal/engine/engine.go; changed: the VBR interface is Backup and the restore worker interface is RestoreWorker, both used only by a Veeam move (restore.go holds the present, copy-and-convert and release steps); the worker interface follows the cold-move steps; the record is the move record; the ledger, stepVolumes, lowering, stepVSI, stepConfirm and tidy logic are kept, and the tidy-up withdraws a vbr-publish entry first; import paths.

// Package engine runs one move, cold (spec section 5.2 steps 1, 2, 3 and 7 to 11) or warm (all of section 5.2): a record
// with the time of every step, a fall-back that keeps the target volumes, and a tidy-up driven by the resource ledger.
package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classicimage"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/objectstore"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/rescue"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// Worker is what the engine needs from the worker session: the methods of worker.Session plus the SSH runner's
// Upload and Forward. The command composes the two.
type Worker interface {
	WaitReady(ctx context.Context, timeout time.Duration) error
	Devices(ctx context.Context) ([]worker.Device, error)
	// Upload puts the reader binary on the worker.
	Upload(ctx context.Context, path string, r io.Reader, mode os.FileMode) error
	// Forward serves h on the worker's 127.0.0.1:remotePort through the worker's own SSH connection.
	Forward(ctx context.Context, remotePort int, h http.Handler) (stop func(), err error)
	StartReader(ctx context.Context, j reader.Job) error
	ReaderStatus(ctx context.Context, device string) (reader.Status, error)
	// StartInPlace converts the guest on devs; root is the guest's chosen root from ChooseRoot, or empty.
	StartInPlace(ctx context.Context, domain string, devs []string, windows bool, root string) error
	// ChooseRoot inspects the disks before conversion and returns the one real root to give the conversion tools, or
	// empty for a guest with a single root. A guest with two or more real roots is refused (guest-multi-boot).
	ChooseRoot(ctx context.Context, devs []string) (string, error)
	// ConversionLog reads the log of the virt-v2v-in-place run.
	ConversionLog(ctx context.Context) (string, error)
	InPlaceStatus(ctx context.Context) (worker.ConvertStatus, error)
	// FixGuest applies the Linux guest fixes; f.ResetRegistration is sles or empty (spec 5.7).
	FixGuest(ctx context.Context, bootDev string, f worker.GuestFix) ([]help.Message, error)
	// ReadGuestNet reads the converted guest's network files, read-only, for the MAC rewrite (spec 14.5).
	ReadGuestNet(ctx context.Context, bootDev, root string) (guestnet.Guest, error)
	// FixWindowsGuest fixes the written volumes, boot volume first, and returns what it left as written.
	FixWindowsGuest(ctx context.Context, devs []string, licence, bitlocker string) ([]help.Message, error)
	Flush(ctx context.Context, devs []string) error
	// InspectGuest reads the guest's operating system from the disks, read-only (spec 5.7 and 3.2 of the guest systems spec).
	InspectGuest(ctx context.Context, devs []string) (worker.GuestOS, error)
	// UploadKeys puts the disk keys in the worker's memory-backed key folder over standard input, and RemoveKeys deletes
	// the folder; from the upload on, the libguestfs tools of the session are given options that name the key files.
	UploadKeys(ctx context.Context, keys []worker.KeyFile) error
	RemoveKeys(ctx context.Context) error
	// EncryptedVolumes lists the LUKS and BitLocker volumes on devs, without opening them.
	EncryptedVolumes(ctx context.Context, devs []string) ([]worker.EncryptedVolume, error)
	// BitLockerState says whether the BitLocker volume part (such as sdb2) has its protection suspended, and which
	// cryptsetup the worker runs, which decides whether it can open such a volume. It reads the header only.
	BitLockerState(ctx context.Context, part string) (worker.BitLockerState, error)
}

// Backup is what a Veeam move needs from VBR: the restore point's disks, and presenting them to the worker alone.
type Backup interface {
	RestorePointDisks(ctx context.Context, restorePointID string) ([]vbr.Disk, error)
	Publish(ctx context.Context, restorePointID, allowedIP string, diskNames []string, reason string) (string, error)
	WaitMounted(ctx context.Context, mountID string, timeout time.Duration) (vbr.Mount, error)
	Unpublish(ctx context.Context, mountID string) error
}

// RestoreWorker is a Worker that can also read a backup VBR presents over iSCSI. A Veeam move needs it for every
// plan; a dialled worker that is not one is the help code worker-no-windows-support.
type RestoreWorker interface {
	Worker
	LoginISCSI(ctx context.Context, portal string, port int, mountID string) error
	Logout(ctx context.Context) error
	BootLayout(ctx context.Context, dev string) (string, error)
	StartConvert(ctx context.Context, c worker.ConvertSpec) error
	ConvertStatus(ctx context.Context) (worker.ConvertStatus, error)
	// RestoreConversionLog reads the log of the virt-v2v run on the presented backup.
	RestoreConversionLog(ctx context.Context) (string, error)
	// ClearTails zeroes what lies after the first written[i] bytes of each device devs[i]: the volumes can be larger than the
	// disks virt-v2v wrote. It returns the bytes zeroed on each device.
	ClearTails(ctx context.Context, devs []string, written []int64) ([]uint64, error)
	// IOLog is the disk and CPU samples taken while virt-v2v ran.
	IOLog(ctx context.Context) (string, error)
	// PrepareWindowsSources makes the copy-on-write overlays virt-v2v reads, one per device, in order.
	PrepareWindowsSources(ctx context.Context, devs []string) ([]string, error)
	// FixRestoredWindowsGuest writes the guest's disk identity back, then applies the Windows fixes.
	FixRestoredWindowsGuest(ctx context.Context, devs []string, licence string) ([]help.Message, error)
}

// RemoteDrives is what a bare metal move needs from the worker: the server's drives as the worker's own block devices
// (spec 3.1, D118). worker.Session is the real one. StartServer runs the server from RAM and prepares the drives the
// plan uses, once per run from RAM; AttachDrives returns the devices by plan disk name, as MatchTargets does for
// volumes, and can be run again; nothing reaches the boot drive's first MiB until WriteHead (spec 3.5, D122).
type RemoteDrives interface {
	StartServer(ctx context.Context, srv worker.BMServer, key, agent []byte, disks []plan.BareMetalDisk) (worker.BMStart, error)
	AttachDrives(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) (map[string]worker.Device, error)
	// CheckDrives is nil when every attached drive can be reached; worker.ErrServerUnreachable when the server does
	// not answer SSH at all.
	CheckDrives(ctx context.Context, srv worker.BMServer) error
	WriteHead(ctx context.Context, srv worker.BMServer) error
	// DiscardPast discards each drive's range past its source disk; it is safe while the copy runs.
	DiscardPast(ctx context.Context, srv worker.BMServer, disks []plan.Disk, bm []plan.BareMetalDisk) error
	// StopReaders ends the readers that still have the devices open, so DetachDrives can remove them.
	StopReaders(ctx context.Context, devices []string) error
	DetachDrives(ctx context.Context) error
	StopAgent(ctx context.Context, srv worker.BMServer) error
}

// OVAWorker is a Worker that can fetch an OVA: download it to the worker's scratch volume, check it, and write each of
// its disks onto a target volume. An OVA move needs it for every plan; a dialled worker that is not one is the help code
// worker-no-ova-support.
type OVAWorker interface {
	Worker
	// StartOVAFetch starts the detached fetch. The OVA's address goes to the worker on standard input only.
	StartOVAFetch(ctx context.Context, f worker.OVAFetch) error
	OVAStatus(ctx context.Context) (worker.OVAStatus, error)
	// RemoveOVAScratch stops a fetch that still runs and removes its downloaded and extracted files and the address.
	RemoveOVAScratch(ctx context.Context) error
}

// HyperVWorker is a Worker that can read a Hyper-V VM's disks over SMB: mount the host's share read-only and write each
// disk onto a target volume. A Hyper-V move needs it for every plan; a dialled worker that is not one is the help code
// worker-no-hyperv-support.
type HyperVWorker interface {
	Worker
	// StartHyperVFetch starts the detached fetch. The share, the login and the disk paths go to the worker on standard input only.
	StartHyperVFetch(ctx context.Context, f worker.HyperVFetch) error
	HyperVStatus(ctx context.Context) (worker.HyperVStatus, error)
	// RemoveHyperVFetch stops a fetch that still runs, removes the credentials file and unmounts the share.
	RemoveHyperVFetch(ctx context.Context) error
}

// OCPVWorker is a Worker that can read an OpenShift Virtualization VM's disks from the VM's export: download each disk
// image and write it onto a target volume. An OpenShift move needs it for every plan; a dialled worker that is not one is
// the help code worker-no-ocpv-support.
type OCPVWorker interface {
	Worker
	// StartOCPVFetch starts the detached fetch. The export's token goes to the worker on standard input only.
	StartOCPVFetch(ctx context.Context, f worker.OCPVFetch) error
	OCPVStatus(ctx context.Context) (worker.OCPVStatus, error)
	// RemoveOCPVFetch stops a fetch that still runs and removes the token file.
	RemoveOCPVFetch(ctx context.Context) error
}

// OCPVCluster is the OpenShift cluster of an OpenShift Virtualization move: the VM as it is now, its power, and its export.
// *ocpv.Client is the real one.
type OCPVCluster interface {
	DescribeVM(ctx context.Context, namespace, name string) (ocpv.VM, error)
	// Stop asks the cluster to stop the VM; WaitStopped returns when its instance is gone. legacy says the VM sets spec.running.
	Stop(ctx context.Context, namespace, name string, legacy bool) error
	WaitStopped(ctx context.Context, namespace, name string, limit time.Duration) error
	// Start gives the VM back the run strategy it had, or spec.running true when legacy.
	Start(ctx context.Context, namespace, name, strategy string, legacy bool) error
	// CreateExport makes the export (an export that exists is kept), WaitExportReady waits for it, ExportLinks reads its
	// addresses and token, and DeleteExport removes it; an export that is gone is deleted.
	CreateExport(ctx context.Context, namespace, name, vm string) error
	WaitExportReady(ctx context.Context, namespace, name string, limit time.Duration) error
	ExportLinks(ctx context.Context, namespace, name string) (ocpv.ExportLinks, error)
	DeleteExport(ctx context.Context, namespace, name string) error
}

// OCPVSource is what an OpenShift Virtualization move needs: the cluster. Token is OCPV_TOKEN; the engine hides it, and the
// export's token, from everything the move logs or records.
type OCPVSource struct {
	Cluster OCPVCluster
	Token   string
}

// ClassicWorker is a Worker that can read a Classic server's disks from its rescue system: the control side opens the one
// login through DialThrough and ClassicPrepare gives the worker the move's key and the pinned host key; ClassicAttach
// makes each disk a read-only device, and the fetch writes each onto its target. A worker that is not one fails the move
// with worker-no-classic-support. The root password never reaches it.
type ClassicWorker interface {
	Worker
	// DialThrough opens a TCP connection to addr from the worker, for the control side's one login.
	DialThrough(ctx context.Context, addr string) (net.Conn, error)
	ClassicPrepare(ctx context.Context, key []byte, hostKey string) error
	ClassicAttach(ctx context.Context, srv worker.ClassicServer, drives []worker.ClassicDrive) ([]string, error)
	ClassicDetach(ctx context.Context, srv worker.ClassicServer) error
	StartClassicFetch(ctx context.Context, f worker.ClassicFetch) error
	ClassicStatus(ctx context.Context) (worker.ClassicStatus, error)
	StopClassicFetch(ctx context.Context) error
}

// ClassicAPI is the Classic account of a Classic move: the server as it is now, its power, its rescue system and its root
// password. *classic.Client is the real one.
type ClassicAPI interface {
	Describe(ctx context.Context, kind classic.Kind, id int) (classic.Server, error)
	PowerOffSoft(ctx context.Context, kind classic.Kind, id int) error
	PowerOff(ctx context.Context, kind classic.Kind, id int) error
	PowerOn(ctx context.Context, kind classic.Kind, id int) error
	StartRescue(ctx context.Context, kind classic.Kind, id int) error
	EndRescue(ctx context.Context, kind classic.Kind, id int) error
	RootPassword(ctx context.Context, kind classic.Kind, id int) ([]byte, error)
}

// ClassicImageAPI is the image calls of the Classic account, which a move that reads a virtual server by image capture (way
// I) makes: *classicimage.Client is the real one.
type ClassicImageAPI interface {
	BlockDevices(ctx context.Context, id classicimage.ServerID) ([]classicimage.BlockDevice, error)
	Capture(ctx context.Context, id classicimage.ServerID, name, note string, devices []int) error
	FindImage(ctx context.Context, name string) (classicimage.Image, error)
	Export(ctx context.Context, id classicimage.ImageID, uri string) error
	DeleteImage(ctx context.Context, id classicimage.ImageID) error
}

// ClassicObjects is the Object Storage instance that holds the move's own bucket: *objectstore.Client is the real one. Token
// is an IAM access token for the worker's download; Region is the region of the bucket, whose direct endpoint the worker uses.
type ClassicObjects interface {
	Region() string
	Token(ctx context.Context) (string, error)
	CreateBucket(ctx context.Context, bucket string) error
	List(ctx context.Context, bucket, prefix string) ([]objectstore.Object, error)
	DiskSize(ctx context.Context, bucket, key string) (int64, error)
	DeleteObject(ctx context.Context, bucket, key string) error
	DeleteBucket(ctx context.Context, bucket string) error
}

// ClassicImageWorker is a Worker that can download an exported disk from Object Storage and convert it onto a volume: one
// fetch for each disk, with a token for that fetch only. ClassicStatus and StopClassicFetch are the rescue fetch's. A worker
// that is not one fails the move with worker-no-classic-support.
type ClassicImageWorker interface {
	Worker
	StartClassicImageFetch(ctx context.Context, f worker.ClassicImageFetch) error
	ClassicStatus(ctx context.Context) (worker.ClassicStatus, error)
	StopClassicFetch(ctx context.Context) error
}

// ClassicSource is what a Classic move needs: the account, whether the setting lets the tool use the rescue system
// (CLASSIC_ALLOW_RESCUE), and the login to the rescue system, which is rescue.Prepare in production. Image and Objects are what
// a plan that reads by image needs, and are nil when the control process has no Object Storage settings.
type ClassicSource struct {
	API         ClassicAPI
	AllowRescue bool
	Login       func(ctx context.Context, cfg rescue.Config) (rescue.Result, error)
	Image       ClassicImageAPI
	Objects     ClassicObjects
}

// HyperVHost is the Hyper-V host of a Hyper-V move: the VM as it is now, and its power. *hyperv.Client is the real one.
type HyperVHost interface {
	DescribeVM(ctx context.Context, name string) (hyperv.VM, error)
	// Stop stops the VM and returns when it is Off; see hyperv.Client.Stop.
	Stop(ctx context.Context, name string, graceful bool, turnOffAfter time.Duration) error
	Start(ctx context.Context, name string) error
}

// HyperVSource is what a Hyper-V move needs: the host, and the login and share the worker reads the disks with. The
// password is the host's (HYPERV_PASSWORD); the engine hides it from everything the move logs or records.
type HyperVSource struct {
	Host HyperVHost
	// Share is HYPERV_SHARE, the SMB path that holds the VM folders, such as \\host\VMShare or \\host\VMShare\VMs.
	Share              string
	Username, Password string
	// NoEncryption mounts the share without SMB encryption (HYPERV_SMB_NO_ENCRYPTION).
	NoEncryption bool
	// KrbRealm and KrbConf are set with HYPERV_AUTH=kerberos: the realm and the text of the krb5.conf the worker uses.
	KrbRealm, KrbConf string
	// HostAddr is HYPERV_HOST_ADDR: the IP address the worker pins the share's host name to. Empty means no pin.
	HostAddr string
}

// Store is where the engine saves the move record.
type Store interface {
	SaveRecord(store.Record) error
	LoadRecord(id string) (store.Record, error)
	// SaveLog keeps a log of the move in the move's folder.
	SaveLog(id, name string, data []byte) error
	// SaveKey, LoadKey and DeleteKey keep the worker's SSH key (PEM) in the move's folder; SaveToken, LoadToken and
	// DeleteToken keep the ticket endpoint's bearer token. Both are needed to resume a move, and both go at tidy-up.
	SaveKey(id string, pem []byte) error
	LoadKey(id string) ([]byte, error)
	DeleteKey(id string) error
	SaveToken(id, token string) error
	LoadToken(id string) (string, error)
	DeleteToken(id string) error
	// Request reports whether the move has a request file ("switchover" or "cancel"); ClearRequest removes one.
	Request(id, name string) (bool, error)
	ClearRequest(id, name string) error
}

// Timeouts bound every wait. Poll is the wait between polls and Unreachable how long a worker
// may stay silent during the copy or the conversion before the move fails.
type Timeouts struct {
	Instance, Volume, WorkerReady, Attach, Copy, Convert, Boot, Console, Tidy time.Duration
	// Retype is how long the confirm step of a BitLocker guest waits for Windows after typing the recovery key before it
	// types once more; zero means a third of Boot.
	Retype            time.Duration
	Poll, Unreachable time.Duration
	// TagRetry is the wait between tries to tag a resource that the tagging index may not list yet.
	TagRetry time.Duration
	// SourceStop is how long a graceful stop of a Hyper-V VM waits before it turns the VM off, when the plan allows that,
	// and how long the cluster is given to stop an OpenShift VM's instance; zero means ten minutes.
	SourceStop time.Duration
	// Rescue is how long a Classic server in its rescue system is given to accept the login; zero means 30 minutes.
	Rescue time.Duration
	// Capture is how long the capture of a Classic server's image template is given to end; zero means one hour. ImageExport is
	// how long Classic's export of the image to Object Storage is given to make every object; zero means eight hours.
	Capture, ImageExport time.Duration
	// Export is how long an OpenShift export is given to become ready; zero means ten minutes.
	Export time.Duration
	// Publish is how long a Veeam move waits for VBR to present the restore point.
	Publish time.Duration
	// Withdraw is how long a stop of the control process waits for VBR to withdraw the presentation of a Veeam move,
	// before it leaves the rest to the next start.
	Withdraw time.Duration
	// KeyCreate, IPCreate, ServerCreate and AttachCreate bound the VPC create calls of a move: the SSH key, the
	// reserved IP, a server (worker, short-lived or new) and a volume attachment. A create call is not cancelled with
	// the move, so each ends at its own limit instead (#123).
	KeyCreate, IPCreate, ServerCreate, AttachCreate time.Duration
	// BareMetal is how long a bare metal server is given to run after its order or a reinitialize (19 and 17 minutes in
	// finding S-354), and to stop.
	BareMetal time.Duration
}

// DefaultTimeouts are generous: a copy over NFC of a large disk takes hours.
func DefaultTimeouts() Timeouts {
	return Timeouts{
		Instance: 10 * time.Minute, Volume: 10 * time.Minute, WorkerReady: 20 * time.Minute,
		Attach: 3 * time.Minute, Copy: 24 * time.Hour, Convert: 12 * time.Hour, Boot: 15 * time.Minute, Console: 15 * time.Second, Tidy: 20 * time.Minute,
		Retype: 5 * time.Minute, Poll: 15 * time.Second, Unreachable: 5 * time.Minute, TagRetry: 5 * time.Second, Publish: 10 * time.Minute, Withdraw: time.Minute,
		KeyCreate: time.Minute, IPCreate: time.Minute, ServerCreate: 5 * time.Minute, AttachCreate: time.Minute, BareMetal: time.Hour,
	}
}

// Deps are the outside systems. Each sits behind an interface so the engine is tested with fakes.
type Deps struct {
	// Source is the vSphere source; nil for an engine that runs Veeam moves only.
	Source source.Source
	// Backup is VBR; nil for an engine that runs vSphere moves only.
	Backup Backup
	// HyperV is the Hyper-V host and its share login; nil for an engine that does not run Hyper-V moves.
	HyperV *HyperVSource
	// OCPV is the OpenShift cluster; nil for an engine that does not run OpenShift Virtualization moves.
	OCPV *OCPVSource
	// Classic is the Classic account and the rescue login; nil for an engine that does not run Classic moves.
	Classic *ClassicSource
	VPC     vpc.Client
	// BareMetal is VPC's bare metal calls; nil for an engine that cannot make bare metal moves.
	BareMetal vpc.BareMetal
	// BareMetalConsole opens a bare metal server's serial console and holds it until Close; nil means BareMetal's own.
	BareMetalConsole func(ctx context.Context, serverID string) (BMConsole, error)
	Store            Store
	// Reader is the v2v-reader binary that is uploaded to the worker.
	Reader []byte
	// Agent is the v2v-agent binary that the worker puts on a bare metal server (spec 3.1).
	Agent []byte
	// GuestLinux is the v2v-guest binary for Linux that an agent move puts on the source with the move's settings appended
	// (warm-agent spec 8.2). Nil refuses an agent move at step 1.
	GuestLinux []byte
	// AgentFiles keeps each agent move's per-move file for the customer-run install while the move runs; nil keeps none.
	AgentFiles AgentFileStore
	// AgentCutover stops the source of an agent move after the final pass; nil refuses an agent move at step 1.
	AgentCutover AgentCutover
	// PushAgent and UninstallAgent put the agent on a server and take it off, over SSH. Nil means guestpush.PushLinux and
	// guestpush.UninstallLinux.
	PushAgent      func(ctx context.Context, cfg guestpush.SSHConfig, file []byte) (guestpush.Result, error)
	UninstallAgent func(ctx context.Context, cfg guestpush.SSHConfig) (string, error)
	// NewKey makes the SSH key of one move. NewRSAKey makes the key of one Windows move: VPC accepts only RSA
	// keys on Windows images. When nil, an ed25519 key and an RSA key are made.
	NewKey    func() (worker.KeyPair, error)
	NewRSAKey func() (worker.KeyPair, error)
	// NewToken makes the bearer token of one move's ticket endpoint: 32 hex characters from crypto/rand when nil.
	NewToken func() string
	// Dial opens a session on the worker at an address.
	Dial func(ip string, kp worker.KeyPair) Worker
	// Probe tries once to connect to host:port.
	Probe func(ctx context.Context, addr string) error
	// HostKey returns the SSH host key fingerprint of the server answering at host:port, without logging in. A bare
	// metal move reads it from the stock image's RAM environment before the restart, and the confirm step passes only
	// when the address answers with a different one (the guest's).
	HostKey func(ctx context.Context, addr string) (string, error)
	Now     func() time.Time
	// ConfirmNow is the clock of the confirm step's boot limit and key retype wait; nil is the wall clock. It is apart from
	// Now so that a test can move it by the number of probes made, whatever it does with Now.
	ConfirmNow func() time.Time
	// After waits as time.After does; a warm move waits for its timer through it, so tests can drive the clock.
	After func(time.Duration) <-chan time.Time
	NewID func() string
	// Redact removes secret values from a log before it is kept; nil keeps the text as it is.
	Redact func(string) string
	// ReadKeys reads the disk keys a plan names, on the machine that runs the move, and gives the move's filter that hides
	// their values. Nil is for an engine that cannot read keys: a plan that names one is refused.
	ReadKeys KeyReader
	// Hooks runs the hooks a plan names at the four points of a move; nil is for an engine that has no hooks folder,
	// where a plan that names a hook fails at its first point.
	Hooks HookRunner
	// ResolveOVA resolves the host of an OVA's address and refuses one that now points at a refused address (loopback,
	// link-local, unspecified, multicast, unique-local); it returns the address to pin the download to. Nil means ova.ResolveChecked.
	ResolveOVA func(ctx context.Context, rawURL string) (string, error)
	// ResolveExport resolves the host of an OpenShift export's address as ResolveOVA does an OVA's, refuses an address the
	// worker may not read from, and returns the address to pin the download to. Nil means ova.ResolveChecked, with its
	// refusals worded for an export.
	ResolveExport func(ctx context.Context, rawURL string) (string, error)
	// WorkerSubnet is the name of a subnet, in the target's VPC and zone, that every worker is placed in instead of
	// the target's subnet (V2V_WORKER_SUBNET). Empty places the worker in the target's subnet.
	WorkerSubnet string
	// PackageMirrors are the operator's own package mirror host names (V2V_BM_PACKAGE_MIRRORS), which the bare metal
	// driver check may contact beside the guest distribution's mirrors.
	PackageMirrors []string
	// AllowUnownedReuse is V2V_REUSE_ALLOW_UNOWNED: only when it is on does a plan's confirmWipe let a move wipe a bare metal
	// server this tool did not make.
	AllowUnownedReuse bool
	// NamePrefix starts the name of every resource the move creates.
	NamePrefix string
	Timeouts   Timeouts
}

// Options are per move.
type Options struct {
	// ID, when set, is the id of the move; otherwise the engine makes one.
	ID string
	// StartedBy is the e-mail and IAM id of the caller who started the move; empty for --local. Move and MoveWarm copy
	// it into the new record, so the first save has it.
	StartedBy string
	// Source is the source the move starts on; Move and MoveWarm copy it into the new record, so the first save has it.
	Source *store.SourceRef
	// OnRecord, when set, receives a copy of the record each time it is saved.
	OnRecord func(store.Record)
	// Log, when set, receives every log line.
	Log func(string)
}

// Engine runs moves.
type Engine struct{ d Deps }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// New returns an engine. Missing clock, id source, token source, prefix and timeouts get defaults.
func New(d Deps) *Engine {
	if d.ResolveOVA == nil {
		d.ResolveOVA = ova.ResolveChecked
	}
	if d.ResolveExport == nil {
		d.ResolveExport = resolveExport
	}
	if d.NewKey == nil {
		d.NewKey = worker.NewKeyPair
	}
	if d.NewRSAKey == nil {
		d.NewRSAKey = worker.NewRSAKeyPair
	}
	if d.NewToken == nil {
		d.NewToken = func() string { return randomHex(16) }
	}
	if d.PushAgent == nil {
		d.PushAgent = guestpush.PushLinux
	}
	if d.UninstallAgent == nil {
		d.UninstallAgent = guestpush.UninstallLinux
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.ConfirmNow == nil {
		d.ConfirmNow = time.Now
	}
	if d.After == nil {
		d.After = time.After
	}
	if d.NewID == nil {
		d.NewID = func() string { return randomHex(4) }
	}
	if d.NamePrefix == "" {
		d.NamePrefix = "v2v"
	}
	if d.Timeouts == (Timeouts{}) {
		d.Timeouts = DefaultTimeouts()
	}
	// a caller that sets the waits one by one still gets bounded create calls
	def := DefaultTimeouts()
	for _, l := range []struct {
		got *time.Duration
		def time.Duration
	}{{&d.Timeouts.KeyCreate, def.KeyCreate}, {&d.Timeouts.IPCreate, def.IPCreate},
		{&d.Timeouts.ServerCreate, def.ServerCreate}, {&d.Timeouts.AttachCreate, def.AttachCreate}, {&d.Timeouts.BareMetal, def.BareMetal}} {
		if *l.got == 0 {
			*l.got = l.def
		}
	}
	return &Engine{d: d}
}

// run is the state of one move.
type run struct {
	// consoleSaved says that saveConsole saved the console output.
	consoleSaved bool
	e            *Engine
	ctx          context.Context
	opts         Options
	id           string
	base         string
	rec          store.Record
	led          *ledger
	mu           sync.Mutex

	// tags are the plan's user tags, put on every resource the run creates
	tags    []string
	kp      worker.KeyPair
	keyID   string
	worker  vpc.Instance
	wk      Worker
	vols    map[string]vpc.Volume // by plan disk name
	atts    map[string]string     // attachment id by plan disk name
	targets map[string]worker.Device
	target  vpc.Instance
	// convertStarted is set when step 7 asked the worker to convert, so a conversion log exists to be kept
	convertStarted bool
	// copyVols is how each target volume was made, by plan disk name
	copyVols map[string]plan.CopyVolume
	// hosts maps each ESXi host name to its address, for the reader
	hosts map[string]string
	// prepared is the source after step 5; snapshotTried is true once step 5 has started
	prepared      source.Prepared
	snapshotTried bool
	// resetRegistration is sles when the guest's old SUSE registration must be removed (spec 5.7)
	resetRegistration string
	// sd is the step names of this kind of move; ws is a warm move's copy settings
	sd *stepSet
	// kind is the plan's source kind (plan.SourceVSphere and the others). It is its own field, not read from sd: the bare
	// metal step sets are used by a move of any source kind that can target bare metal.
	kind string
	ws   plan.WarmSettings
	// pollCancel, when set, is asked while readers run; an error stops the wait (a warm move's cancel request)
	pollCancel func() error
	// passLimit, when set, is how long the readers of the pass may take (the warm final pass)
	passLimit time.Duration
	// checkErr is why the check of the last pass did not run, or nil
	checkErr error

	// keys are the disk key values this move read; keyFilter hides them and the secrets of Deps.Redact, keyOnly hides
	// only them; keysUp is the worker that holds the keys now, or nil
	keys      []worker.KeyFile
	keyMu     sync.RWMutex // guards keyFilter and keyOnly, which the confirm step adds a key to
	keyFilter func(string) string
	keyOnly   func(string) string
	keysUp    Worker
	// keyErr is why the keys could not be read when a resumed move loaded them; only a step that needs a key fails on it
	keyErr error
	// standIns are the keys checkEncrypted adds for suspended BitLocker volumes the plan names no key for (#299); they
	// are not secret and are uploaded with keys
	standIns []worker.KeyFile

	// an OVA move: the worker as one that can fetch, whether its scratch files may still be on the worker, and the filter that
	// hides the address's query from everything the move logs or records
	ow             OVAWorker
	ovaScratchLive bool
	// urlFilter hides what an OVA's address or a Hyper-V login would show: it is set for those moves only
	urlFilter func(string) string

	// a Hyper-V move: the worker as one that can read over SMB, and whether the share's mount and credentials may still be on it
	hw          HyperVWorker
	hvFetchLive bool

	// a Classic move: the worker as one that can read from rescue, the server and drives as attached, and whether they may
	// still be attached
	clw          ClassicWorker
	clServer     worker.ClassicServer
	clAttachLive bool
	// a Classic move that reads by image: the worker as one that can download exported disks, whether its fetch's token file and
	// downloaded disk may still be on it, and the exported objects matched to the plan's disks
	cliw           ClassicImageWorker
	clImgFetchLive bool
	imageObjects   []imageObject

	// an OpenShift Virtualization move: the worker as one that can fetch from an export, whether the export's token file may
	// still be on it, and whether the export may still be on the cluster
	ocw            OCPVWorker
	ocpvFetchLive  bool
	ocpvExportLive bool
	// filterMu guards urlFilter, which an OpenShift move extends while it runs, once the export's token is read
	filterMu sync.RWMutex

	// a Veeam move: the restore worker, the mount, the mount's disk names in the order VBR lists them, and the
	// presented disk of each plan disk
	rw         RestoreWorker
	mountID    string
	mountOrder []string
	presented  map[string]worker.Device

	// a bare metal move: the server, the worker as one that reaches its drives, and the console
	bm bmRun

	// an agent move: whether the worker's receiver may still run, whether the per-move file may still be in the store,
	// whether the agent has dialled in, and whether the final pass stopped the source and it has not been started again
	agentReceiverLive bool
	// agentReplaced is how many lost workers this move has replaced
	agentReplaced  int
	agentFileKept  bool
	agentDialled   bool
	agentSourceOff bool
	// the disks of an agent move whose tracker was found untrusted, so the warning is made once for each
	agentUntrusted map[string]bool
}

const (
	stepPlan     = "1-plan-check"
	stepWorker   = "2-worker"
	stepVolumes  = "3-volumes"
	stepAttach   = "4-attach"
	stepSnapshot = "5-snapshot"
	stepCopy     = "6-copy"
	stepConvert  = "7-convert"
	stepDetach   = "8-detach"
	stepFetch    = "6-fetch" // an OVA, Hyper-V or OpenShift move's step in the place of the snapshot and the copy
	// stepExport is an OpenShift move's step that makes the VM's export, before the fetch
	stepExport = "6-export"
	// stopSource is a Hyper-V move's step that shuts the VM down when the plan asks for it
	stepStopSource = "5-stop-source"
	// stepCapture is the step of a Classic move that reads by image capture: the image template of every disk is captured
	stepCapture = "5-capture"
	// stepClassicLogin is a Classic move's step after the server is in rescue: the one login, the disks matched to the plan
	// and attached read-only on the worker
	stepClassicLogin = "5-rescue-login"
	stepVSI          = "9-vsi"
	stepConfirm      = "10-confirm"
	stepFinish       = "11-finish"
)

// The steps of a Veeam move that differ from the cold move's. Steps 1 and 2, the finish step and the new server's
// steps keep their cold names where they do the same work; the present step comes before the volumes, so a boot
// layout the profile cannot start is refused before any volume exists.
const (
	stepPresent     = "3-present"
	stepRVolumes    = "4-volumes"
	stepRAttach     = "5-attach"
	stepCopyConvert = "6-copy-convert"
	stepRDetach     = "7-detach"
	stepRelease     = "8-release"
)

// The steps of a warm move (spec 5.2 steps 3 to 6). Steps 1 to 4 are the cold move's.
const (
	stepFirstCopy = "5-first-copy"
	stepRepeat    = "6-repeat"
	stepCatchUp   = "7-catch-up"
	stepStop      = "8-stop"
	stepFinalPass = "9-final-pass"
	stepWConvert  = "10-convert"
	stepWDetach   = "11-detach"
	stepWVSI      = "12-vsi"
	stepWConfirm  = "13-confirm"
	stepWFinish   = "14-finish"
)

// stepSet is what differs between the steps of a cold and a warm move: the name of the finish step, the steps whose
// failure falls back, and the order of the steps.
type stepSet struct {
	finish string
	// confirm is the step in which the new server must answer; once it has passed, the server holds the move's result
	confirm  string
	fallback map[string]bool
	order    []string
}

// isFirstCopy is whether step is a warm move's first copy, onto a virtual server or a bare metal one.
func isFirstCopy(step string) bool { return step == stepFirstCopy || step == stepBMFirstCopy }

// firstCopy is the name of the first copy step in this set: a warm bare metal move numbers it apart (stepBMFirstCopy).
func (sd *stepSet) firstCopy() string {
	if sd == bmWarmSteps {
		return stepBMFirstCopy
	}
	return stepFirstCopy
}

// stepSetOf is the step set a move's record was made under, from its plan and whether it is warm.
func stepSetOf(rec store.Record) *stepSet {
	p := rec.Plan
	switch {
	case bareMetalMove(p) && rec.Warm != nil:
		return bmWarmSteps
	case bareMetalMove(p):
		return bmColdStepsOf(p)
	case p.IsAgent():
		return agentSteps
	case rec.Warm != nil:
		return warmSteps
	}
	switch p.SourceKind() {
	case plan.SourceVeeam:
		return restoreSteps
	case plan.SourceOVA:
		return ovaSteps
	case plan.SourceHyperV:
		return hypervSteps
	case plan.SourceOCPV:
		return ocpvSteps
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		if p.Classic != nil && p.Classic.ReadsByImage() {
			return classicImageSteps
		}
		return classicSteps
	}
	return coldSteps
}

func (s *stepSet) index(name string) int {
	for i, n := range s.order {
		if n == name {
			return i
		}
	}
	return -1
}

var coldSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: fallbackSteps, order: []string{stepPlan, stepWorker, stepVolumes, stepAttach,
	stepSnapshot, stepCopy, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// warmSteps fall back from the stop on: by then the source may be off, and the fallback powers it on again if the tool
// stopped it (D31).
var warmSteps = &stepSet{finish: stepWFinish, confirm: stepWConfirm,
	fallback: map[string]bool{stepStop: true, stepFinalPass: true, stepWConvert: true, stepWDetach: true, stepWVSI: true, stepWConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepFirstCopy, stepRepeat, stepCatchUp, stepStop, stepFinalPass,
		stepWConvert, stepWDetach, stepWVSI, stepWConfirm, stepWFinish}}

// restoreSteps are a Veeam move's steps. None falls back: there is no source to put back, so a failure or a cancel
// removes everything the move made, except that a server that failed its confirm step is kept stopped (conclude).
var restoreSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: map[string]bool{}, order: []string{stepPlan, stepWorker, stepPresent, stepRVolumes,
	stepRAttach, stepCopyConvert, stepRDetach, stepRelease, stepVSI, stepConfirm, stepFinish}}

// ovaSteps are an OVA move's steps: the vSphere cold move's, with the fetch in place of the snapshot and the copy. Its
// failure from the conversion on falls back, as the cold move's does, but there is no source to put back: the fall-back
// deletes what the move made, the new server and its volumes too (conclude).
var ovaSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: fallbackSteps, order: []string{stepPlan, stepWorker, stepVolumes, stepAttach,
	stepFetch, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// hypervSteps are a Hyper-V move's steps: the OVA move's, with the stop of the source before the fetch. A failure of the
// stop or the fetch falls back only once the tool has started to stop the VM (fallsBack); a failure from the conversion on
// falls back as the cold move's does, and the fall-back starts the VM again if the tool stopped it.
var hypervSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: map[string]bool{stepStopSource: true, stepFetch: true, stepConvert: true, stepDetach: true, stepVSI: true, stepConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepStopSource, stepFetch, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// ocpvSteps are an OpenShift Virtualization move's steps: the Hyper-V move's, with the VM's export made before the fetch. A
// failure of the stop, the export or the fetch falls back only once the tool has started to stop the VM (fallsBack); a
// failure from the conversion on falls back as the cold move's does. The fall-back deletes the export, then starts the VM
// again with the run state it had, if the tool stopped it.
var ocpvSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: map[string]bool{stepStopSource: true, stepExport: true, stepFetch: true, stepConvert: true, stepDetach: true, stepVSI: true, stepConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepStopSource, stepExport, stepFetch, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// classicSteps are a Classic move's steps: the Hyper-V move's, with the rescue login after the stop. A failure of the stop,
// the login or the fetch falls back only once the tool has started to stop the server (fallsBack), and puts the server
// back and deletes what the move made; a failure from the conversion on falls back as the cold move's does.
var classicSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: map[string]bool{stepStopSource: true, stepClassicLogin: true, stepFetch: true, stepConvert: true, stepDetach: true, stepVSI: true, stepConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepStopSource, stepClassicLogin, stepFetch, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// classicImageSteps are the steps of a Classic move that reads by image capture (way I): the server is shut down and captured, the
// image is exported to the move's own bucket and read from there. A failure from the stop on falls back only once the tool has
// started to stop the server (fallsBack), puts the server back, and removes the image template, the objects and the bucket.
var classicImageSteps = &stepSet{finish: stepFinish, confirm: stepConfirm, fallback: map[string]bool{stepStopSource: true, stepCapture: true, stepExport: true, stepFetch: true, stepConvert: true, stepDetach: true, stepVSI: true, stepConfirm: true},
	order: []string{stepPlan, stepWorker, stepVolumes, stepAttach, stepStopSource, stepCapture, stepExport, stepFetch, stepConvert, stepDetach, stepVSI, stepConfirm, stepFinish}}

// veeam is whether this run moves a restore point instead of a vSphere VM.
func (r *run) veeam() bool { return r.kind == plan.SourceVeeam }

// ova is whether this run moves an OVA file.
func (r *run) ova() bool { return r.kind == plan.SourceOVA }

// hyperv is whether this run moves a Hyper-V VM.
func (r *run) hyperv() bool { return r.kind == plan.SourceHyperV }

// classic is whether this run moves a Classic server.
func (r *run) classic() bool {
	return r.kind == plan.SourceClassicVSI || r.kind == plan.SourceClassicBM
}

// ocpv is whether this run moves an OpenShift Virtualization VM.
func (r *run) ocpv() bool { return r.kind == plan.SourceOCPV }

// noVCenter is whether this run has no vSphere source: it makes no call to one and uploads no reader.
func (r *run) noVCenter() bool { return r.veeam() || r.ova() || r.hyperv() || r.ocpv() || r.classic() }

// fallbackSteps are the steps whose failure keeps the target volumes (spec 5.2 step 10). Nothing on the source
// has changed by then, because a cold move never powered it off.
var fallbackSteps = map[string]bool{stepConvert: true, stepDetach: true, stepVSI: true, stepConfirm: true}

// stepFailedCode is the code a step's failure gets when the error has none of its own: the error came from vCenter,
// VPC or the worker, and the entry for the step's code says what the step was doing.
var stepFailedCode = map[string]string{
	stepPlan: "step-plan-failed", stepWorker: "step-create-worker-failed", stepVolumes: "step-create-volumes-failed",
	stepAttach: "step-attach-failed", stepSnapshot: "step-snapshot-failed", stepCopy: "step-copy-failed",
	stepConvert: "step-convert-failed", stepDetach: "step-detach-failed", stepVSI: "step-create-vsi-failed",
	stepStopSource: "step-stop-source-failed", stepClassicLogin: "step-rescue-login-failed", stepExport: "step-export-failed", stepCapture: "step-capture-failed",
	stepConfirm: "step-confirm-failed", stepFinish: "tidy-failed", stepFetch: "step-fetch-failed",
	stepFirstCopy: "step-copy-failed", stepBMFirstCopy: "step-copy-failed", stepRepeat: "step-copy-failed", stepCatchUp: "step-copy-failed", stepStop: "step-stop-failed",
	stepFinalPass: "step-copy-failed", stepWConvert: "step-convert-failed", stepWDetach: "step-detach-failed", stepWVSI: "step-create-vsi-failed",
	stepWConfirm: "step-confirm-failed", stepWFinish: "tidy-failed",
	stepRVolumes: "step-create-volumes-failed", stepRAttach: "step-attach-failed", stepRDetach: "step-detach-failed",
	stepPresent: "step-present-failed", stepCopyConvert: "step-copy-convert-failed", stepRelease: "step-release-failed",
	stepBMOrder: "step-bm-order-failed", stepBMRAM: "step-bm-ram-failed", stepBMSnapshot: "step-snapshot-failed", stepBMCopy: "step-copy-failed",
	stepBMCheck: "step-bm-check-failed", stepBMColdCheck: "step-bm-check-failed", stepBMConvertN: "step-convert-failed", stepBMStop: "step-stop-source-failed", stepBMFetchHyperV: "step-fetch-failed", stepBMExport: "step-export-failed", stepBMRestart: "step-bm-restart-failed", stepBMConfirm: "step-confirm-failed", stepBMFinish: "tidy-failed",
	stepWBMRestart: "step-bm-restart-failed",

	stepAgentInstall: "step-install-agent-failed", stepAgentFirstCopy: "step-copy-failed", stepAgentStream: "step-copy-failed", stepAgentCatchUp: "step-copy-failed",
	stepAgentFinalPass: "step-stop-failed",
}

func (r *run) save() {
	r.mu.Lock()
	rec := r.rec
	rec.Steps = append([]store.Step(nil), rec.Steps...)
	rec.Passes = append([]store.Pass(nil), rec.Passes...)
	rec.Warnings = append([]string(nil), rec.Warnings...)
	rec.Notes = append([]string(nil), rec.Notes...)
	rec.HookRuns = append([]store.HookRun(nil), rec.HookRuns...)
	rec.Ledger = store.Ledger{Entries: append([]store.Entry(nil), rec.Ledger.Entries...)}
	if rec.Warm != nil {
		wc := *rec.Warm
		if wc.Stop != nil {
			st := *wc.Stop
			wc.Stop = &st
		}
		rec.Warm = &wc
	}
	if rec.HyperVStop != nil {
		hs := *rec.HyperVStop
		rec.HyperVStop = &hs
	}
	if rec.OCPVStop != nil {
		oc := *rec.OCPVStop
		rec.OCPVStop = &oc
	}
	if rec.ClassicStop != nil {
		cs := *rec.ClassicStop
		rec.ClassicStop = &cs
	}
	if rec.ClassicImage != nil {
		ci := *rec.ClassicImage
		rec.ClassicImage = &ci
	}
	if rec.BareMetal != nil {
		bm := *rec.BareMetal
		if bm.Driver != nil {
			dr := *bm.Driver
			dr.Packages = append([]store.DriverPackage(nil), dr.Packages...)
			bm.Driver = &dr
		}
		rec.BareMetal = &bm
	}
	r.mu.Unlock()
	_ = r.e.d.Store.SaveRecord(rec)
	if r.opts.OnRecord != nil {
		r.opts.OnRecord(rec)
	}
}

// setLedger is the ledger's save: the ledger is part of the record.
func (r *run) setLedger(l store.Ledger) error {
	r.mu.Lock()
	r.rec.Ledger = l
	r.mu.Unlock()
	r.save()
	return nil
}

func (r *run) logf(format string, a ...any) {
	if r.opts.Log != nil {
		r.opts.Log(r.hide(fmt.Sprintf("%s %s", r.e.d.Now().UTC().Format("2006-01-02T15:04:05Z"), fmt.Sprintf(format, a...))))
	}
}

func (r *run) warn(m help.Message) {
	text := r.hide(m.Message)
	r.mu.Lock()
	r.rec.Warnings = append(r.rec.Warnings, text)
	r.mu.Unlock()
}

// report records messages from the worker: a warning goes in the move record's warnings, anything else in its notes.
func (r *run) report(msgs []help.Message) {
	for _, m := range msgs {
		if e, ok := help.Lookup(m.Code); ok && e.Kind == help.Warning {
			r.warn(m)
		} else {
			r.note(m)
		}
	}
}

func (r *run) note(m help.Message) {
	text := r.hide(m.Message)
	r.mu.Lock()
	r.rec.Notes = append(r.rec.Notes, text)
	r.mu.Unlock()
}

// step runs one step, records its times, and on failure the step and error.
func (r *run) step(name string, fn func() error) error {
	r.mu.Lock()
	// a resumed move continues the step the control process was in when it stopped, so it has one entry
	if n := len(r.rec.Steps); n > 0 && r.rec.Steps[n-1].Name == name && r.rec.Steps[n-1].End.IsZero() {
		r.rec.Step = name
	} else {
		r.rec.Steps = append(r.rec.Steps, store.Step{Name: name, Start: r.e.d.Now().UTC()})
		r.rec.Step = name
	}
	idx := len(r.rec.Steps) - 1
	r.mu.Unlock()
	r.save()
	r.logf("step %s started", name)
	err := r.guarded(name, fn)
	if err != nil {
		if hidden := r.hide(err.Error()); hidden != err.Error() {
			err = hiddenError{err: err, msg: hidden}
		}
	}
	r.mu.Lock()
	r.rec.Steps[idx].End = r.e.d.Now().UTC()
	if err != nil {
		code := help.CodeOf(err)
		if code == "" {
			code = stepFailedCode[name]
		}
		r.rec.Steps[idx].Err = err.Error()
		if r.rec.Outcome.FailedStep == "" {
			r.rec.Outcome.FailedStep, r.rec.Outcome.Error, r.rec.Outcome.ErrorCode = name, err.Error(), code
		}
	}
	r.mu.Unlock()
	r.save()
	if err != nil && r.leaveRunning() {
		// the control process was asked to end: the pass is carried over, so the log does not call it a failure (#114)
		r.logf("step %s left for resume: the control process was asked to end", name)
	} else if err != nil {
		r.logf("step %s failed: %v", name, err)
	} else {
		r.logf("step %s finished", name)
	}
	return err
}

// guarded runs a step and turns a panic in it into an error, so the move ends failed and tidies up instead of
// stopping the process with the record still running. The error carries the panic value only; the stack goes to the log.
func (r *run) guarded(name string, fn func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.logf("step %s panicked: %v\n%s", name, v, debug.Stack())
			err = help.Errorf("step-internal-error", name, v)
		}
	}()
	return fn()
}

// bootFirst returns the plan's disks with the boot disk first, which is the order the guest sees them.
func bootFirst(p plan.Plan) []plan.Disk {
	out := make([]plan.Disk, 0, len(p.Disks))
	for _, d := range p.Disks {
		if d.Role == plan.RoleBoot {
			out = append(out, d)
		}
	}
	for _, d := range p.Disks {
		if d.Role != plan.RoleBoot {
			out = append(out, d)
		}
	}
	return out
}

// checkImages refuses a stock image or worker image that does not exist in the region or is not available (#105).
// Without it a missing stock image fails in step 3, after the plan was accepted.
func (r *run) checkImages(p plan.Plan) error {
	if err := r.checkImage("stock", p.Target.StockImage); err != nil {
		return err
	}
	return r.checkImage("worker", p.Worker.Image)
}

func (r *run) checkImage(role, name string) error {
	status, found, err := r.e.d.VPC.FindImage(r.ctx, name)
	if err != nil {
		return help.Errorf("image-check-failed", role, name, err)
	}
	if err := vpc.CheckImage(role, name, status, found); err != nil {
		return fmt.Errorf("the plan was refused: %w", err)
	}
	return nil
}

// checkSecurityGroups refuses a plan that names a security group, for the new server or for the worker, that the plan's
// VPC does not have. VPC refuses the worker in step 2, or the new server in step 9, after the copy.
func (r *run) checkSecurityGroups(p plan.Plan) error {
	for _, set := range []struct {
		role   string
		groups []string
	}{{"target", p.Target.SecurityGroups}, {"worker", p.Worker.SecurityGroups}} {
		for _, g := range set.groups {
			found, err := r.e.d.VPC.FindSecurityGroup(r.ctx, p.Target.VPC, g)
			if err != nil {
				return help.Errorf("security-group-check-failed", g, p.Target.VPC, err)
			}
			if !found {
				return help.Errorf("security-group-not-found", g, set.role, p.Target.VPC)
			}
		}
	}
	return nil
}

// checkBootMinimum refuses a plan whose boot volume is smaller than the stock image's minimum. VPC refuses that
// volume in step 3, after the worker was built. A bigger volume than the source disk is fine: the copy writes the
// source's bytes and leaves the rest.
func (r *run) checkBootMinimum(p plan.Plan) error {
	min, err := r.e.d.VPC.ImageMinimumGB(r.ctx, p.Target.StockImage)
	if err != nil {
		return help.Errorf("image-check-failed", "stock", p.Target.StockImage, err)
	}
	for _, d := range p.Disks {
		if d.Role == plan.RoleBoot && d.CapacityGB < min {
			return help.Errorf("plan-boot-below-image-minimum", d.Name, d.CapacityGB, p.Target.StockImage, min, min)
		}
	}
	return nil
}

// checkNamesFree refuses a plan whose target server name, or any target volume name, is already in use. VPC would
// refuse the server in step 9, after the copy (#187). The tool never replaces or deletes a resource it did not make.
func (r *run) checkNamesFree(p plan.Plan) error {
	d := r.e.d
	_, taken, err := d.VPC.FindInstance(r.ctx, p.Target.Name)
	if err != nil {
		return help.Errorf("name-check-failed", p.Target.Name, err)
	}
	if taken {
		return help.Errorf("target-name-in-use", p.Target.Name)
	}
	dataCount := 0
	for _, dk := range bootFirst(p) {
		name := volName(r.base, dk, dataCount)
		if dk.Role != plan.RoleBoot {
			dataCount++
		}
		_, taken, err := d.VPC.FindVolume(r.ctx, name)
		if err != nil {
			return help.Errorf("name-check-failed", name, err)
		}
		if taken {
			return help.Errorf("volume-name-in-use", name)
		}
	}
	return nil
}

// checkWindowsKey makes sure target.sshKey exists in VPC and is an RSA key. VPC refuses ed25519 keys on
// Windows images, and encrypts the Administrator password it reports with this key.
func (r *run) checkWindowsKey(name string) error {
	typ, found, err := r.e.d.VPC.FindKeyType(r.ctx, name)
	if err != nil {
		return err
	}
	const why = "a Windows server needs an existing RSA SSH key (2048 or 4096 bits) because VPC encrypts the Administrator password with that key and refuses ed25519 keys on Windows images"
	switch {
	case !found:
		return help.Errorf("ssh-key-not-found", name, why)
	case !strings.EqualFold(typ, "rsa"):
		return help.Errorf("ssh-key-not-rsa", name, typ, why)
	}
	return nil
}

// checkLicence applies spec 5.7 before anything is created. A Windows guest is checked against the stock image
// (a warning when that image is not Windows); a Red Hat or SUSE guest, known from its OS name, against the image
// and the licence choice. Any other guest has no choice to check beyond its value.
func (r *run) checkLicence(p plan.Plan) error {
	family := plan.LicencedOS(p.Guest)
	mode := p.Guest.LicenceMode()
	if family == plan.GuestOther {
		if mode != plan.LicenceIBM && mode != plan.LicenceKeep {
			return help.Errorf("licence-value-invalid", mode)
		}
		return nil
	}
	osName, err := r.e.d.VPC.ImageOS(r.ctx, p.Target.StockImage)
	if err != nil {
		return err
	}
	if family == plan.GuestWindows {
		if w, ok := plan.StockImageWarning(p.Target.StockImage, osName); ok {
			r.warn(w)
		}
	}
	warn, err := plan.CheckLicenceImage(mode, p.Guest.AcceptDoubleCharge, family, osName)
	if warn != nil {
		r.warn(*warn)
	}
	if err != nil {
		return err
	}
	if mode == plan.LicenceIBM && family == plan.GuestSLES {
		r.resetRegistration = plan.GuestSLES
		r.mu.Lock()
		r.rec.ResetRegistration = plan.GuestSLES
		r.mu.Unlock()
	}
	return nil
}

// placement is where a server goes. It carries no fixed address: only the moved server takes the plan's
// address (targetPlacement), by binding the reserved IP that step 2 made before any other server existed. Without
// that reservation VPC gives the planned address to the worker (B-4). The worker takes an address of its own, reserved
// by reserveWorkerIP, never the subnet's next free one (#320).
func placement(p plan.Plan, sgs []string) vpc.Placement {
	return vpc.Placement{Zone: p.Target.Zone, ResourceGroup: p.Target.ResourceGroup, VPC: p.Target.VPC, Subnet: p.Target.Subnet,
		SecurityGroups: sgs}
}

func (r *run) targetPlacement(p plan.Plan) vpc.Placement {
	pl := placement(p, p.Target.SecurityGroups)
	pl.ReservedIPID, _ = r.ledgerID("reserved-ip", r.ipName())
	return pl
}

func (r *run) ipName() string { return r.base + "-ip" }

// reserveTargetIP holds the plan's address for the new server before the worker is created. A move that resumes
// finds its reservation in the ledger and makes no second one; one that crashed between the call and saving the id
// asks again, and VPC answers with the reservation it already made.
func (r *run) reserveTargetIP(p plan.Plan) error {
	if p.Target.IP == "" {
		return nil
	}
	if id, ok := r.ledgerID("reserved-ip", r.ipName()); ok && id != "" {
		return nil
	}
	_, err := r.led.Create(r.ctx, "reserved-ip", r.ipName(), "the new server's planned address, held so the worker cannot take it", func() (string, error) {
		return r.create(r.e.d.Timeouts.IPCreate, func(ctx context.Context) (string, error) {
			return r.e.d.VPC.ReserveIP(ctx, placement(p, nil), r.ipName(), p.Target.IP)
		})
	})
	return err
}

// create runs a VPC create call that the move's cancel does not cancel, and that ends at its own limit. A cancel that
// lands while VPC makes a resource still lets VPC make it, but the reply is lost and the listing may not show it yet,
// so the tidy-up would find nothing to delete (#112, #123). A move that was cancelled before the call starts makes no
// call; the move otherwise sees the cancel at its next check and the tidy-up deletes the resource by its id.
func (r *run) create(limit time.Duration, call func(ctx context.Context) (string, error)) (string, error) {
	return r.createIn(r.ctx, limit, call)
}

// createIn is create under ctx, a context of the move's, such as one parallel cancels when another branch fails.
func (r *run) createIn(ctx context.Context, limit time.Duration, call func(ctx context.Context) (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	return call(ctx)
}

func volName(base string, d plan.Disk, dataIndex int) string {
	if d.Role == plan.RoleBoot {
		return base + "-boot"
	}
	return fmt.Sprintf("%s-data%d", base, dataIndex)
}

// parallel runs the functions at once and returns the first error. The others are cancelled through the context.
func parallel(ctx context.Context, fns ...func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func(i int, fn func(context.Context) error) {
			defer wg.Done()
			if errs[i] = fn(ctx); errs[i] != nil {
				cancel()
			}
		}(i, fn)
	}
	wg.Wait()
	for _, err := range errs { // prefer a real error over the cancellation it caused
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Step 2: the key, the worker, the reader on the worker, and the ESXi addresses the reader needs. The target
// volumes are not made until step 3, after step 1 has refused anything the target cannot take.
func (r *run) stepWorker(p plan.Plan) error {
	d := r.e.d
	if err := r.reserveTargetIP(p); err != nil {
		return err
	}
	volumeShare, err := r.workerVolumeShare(p)
	if err != nil {
		return err
	}
	newKey := d.NewKey
	if p.Guest.IsWindows() {
		newKey = d.NewRSAKey
	}
	if err := r.makeKey(p, newKey); err != nil {
		return err
	}
	return r.makeWorker(r.ctx, p, volumeShare)
}

// makeKey makes the move's SSH key, keeps its private half in the move's folder and puts its public half in VPC.
func (r *run) makeKey(p plan.Plan, newKey func() (worker.KeyPair, error)) error {
	d := r.e.d
	kp, err := newKey()
	if err != nil {
		return err
	}
	r.kp = kp
	if err := d.Store.SaveKey(r.id, kp.Private); err != nil {
		return err
	}
	pl := placement(p, p.Target.SecurityGroups)
	if _, err := r.led.Create(r.ctx, "ssh-key", r.base+"-key", "per-move SSH key for the worker", func() (string, error) {
		return r.create(d.Timeouts.KeyCreate, func(ctx context.Context) (string, error) {
			return d.VPC.CreateKey(ctx, pl, r.base+"-key", kp.AuthorizedKey)
		})
	}); err != nil {
		return err
	}
	r.keyID, _ = r.ledgerID("ssh-key", r.base+"-key")
	if len(r.tags) > 0 {
		crn, err := d.VPC.KeyCRN(r.ctx, r.keyID)
		if err != nil {
			r.warn(help.New("tag-failed", "SSH key "+r.base+"-key", strings.Join(r.tags, ", "), err))
		} else {
			r.tag("SSH key "+r.base+"-key", crn)
		}
	}
	return nil
}

// makeWorker makes the worker with the move's key, waits for it, and puts the reader on it with the ESXi addresses the
// reader needs. volumeShare is the worker's volume bandwidth.
func (r *run) makeWorker(ctx context.Context, p plan.Plan, volumeShare int) error {
	d := r.e.d
	var err error
	workerName := r.base + "-worker"
	_ = r.led.Plan("volume", workerName+"-boot", "worker boot volume, deleted with the worker")
	scratchGB := 0
	if r.ova() || r.classicImage() {
		scratchGB = ovaScratchGB(p)
		_ = r.led.Plan("volume", workerName+"-scratch", "worker scratch volume for the OVA or the exported disks, deleted with the worker")
	}
	if err := r.reserveWorkerIP(p); err != nil {
		return err
	}
	wp := r.workerPlacement(p)
	userData := worker.UserData()
	switch {
	case p.Worker.Prebuilt:
		userData = worker.PrebuiltUserData(p.Guest.IsWindows())
	case p.Guest.IsWindows():
		userData = worker.WindowsUserData()
	}
	var workerInst vpc.Instance
	_, err = r.led.Create(r.ctx, "instance", workerName, "worker", func() (string, error) {
		return r.createIn(ctx, d.Timeouts.ServerCreate, func(ctx context.Context) (string, error) {
			in, err := d.VPC.CreateWorker(ctx, vpc.WorkerSpec{Name: workerName, Image: p.Worker.Image, Profile: p.Worker.Profile,
				KeyID: r.keyID, UserData: userData, BootGB: p.Worker.BootGB, Placement: wp, TotalVolumeBandwidthMbps: volumeShare, ScratchGB: scratchGB})
			workerInst = in
			return in.ID, err
		})
	})
	if err != nil {
		return err
	}
	r.tag("worker "+workerName, workerInst.CRN)
	workerInst, err = d.VPC.WaitRunning(ctx, workerInst.ID, d.Timeouts.Instance)
	if err != nil {
		return err
	}
	r.tag("worker boot volume "+workerName+"-boot", workerInst.BootVolume.CRN)
	for _, v := range workerInst.DataVolumes {
		r.tag("worker scratch volume "+v.Name, v.CRN)
	}
	r.worker = workerInst
	r.wk = d.Dial(workerInst.PrimaryIP, r.kp)
	if err := r.wk.WaitReady(ctx, d.Timeouts.WorkerReady); err != nil {
		return err
	}
	if r.classic() && !p.IsAgent() {
		// the cold Classic fetch lists and copies the used blocks with v2v-reader (#670); there is no ESXi host to name
		return r.wk.Upload(ctx, readerPath, strings.NewReader(string(d.Reader)), 0o755)
	}
	if r.noVCenter() {
		return nil // the worker reads a presented backup or fetches a file: no reader to upload and no ESXi host to name
	}
	if err := r.wk.Upload(ctx, readerPath, strings.NewReader(string(d.Reader)), 0o755); err != nil {
		return err
	}
	r.hosts, err = d.Source.HostAddresses(ctx)
	return err
}

// Step 3: the target volumes, made by a short-lived stock-image server that is then deleted, so that the boot
// volume starts from the stock image and the OS bills correctly (spec 5.2 step 2).
func (r *run) stepVolumes(p plan.Plan) error {
	d := r.e.d
	pl := placement(p, p.Target.SecurityGroups)
	stockName := r.base + "-tmp"
	var specs []vpc.VolumeSpec
	dataCount := 0
	for _, dk := range bootFirst(p) {
		name := volName(r.base, dk, dataCount)
		if dk.Role != plan.RoleBoot {
			dataCount++
		}
		cv := plan.CopyVolumeFor(dk.VolumeProfile, dk.CapacityGB)
		r.copyVols[dk.Name] = cv
		specs = append(specs, vpc.VolumeSpec{Name: name, CapacityGB: dk.CapacityGB, Profile: cv.Profile, IOPS: cv.IOPS, BandwidthMbps: cv.BandwidthMbps})
		_ = r.led.Plan("volume", name, "target volume for disk "+dk.Name)
	}
	var stock vpc.Instance
	_, err := r.led.Create(r.ctx, "instance", stockName, "short-lived server that makes the volumes", func() (string, error) {
		return r.create(d.Timeouts.ServerCreate, func(ctx context.Context) (string, error) {
			in, err := d.VPC.CreateStockInstance(ctx, vpc.StockSpec{Name: stockName, Image: p.Target.StockImage, Profile: p.Target.Profile,
				KeyID: r.keyID, Placement: pl, Boot: specs[0], Data: specs[1:]})
			stock = in
			return in.ID, err
		})
	})
	if err != nil {
		return err
	}
	r.tag("short-lived server "+stockName, stock.CRN)
	// the create call answers before the volumes have ids, so read them once the server runs
	stock, err = d.VPC.WaitRunning(r.ctx, stock.ID, d.Timeouts.Instance)
	if err != nil {
		return err
	}
	vols := append([]vpc.Volume{stock.BootVolume}, stock.DataVolumes...)
	for _, v := range vols {
		r.tag("volume "+v.Name, v.CRN)
	}
	for _, v := range vols {
		_ = r.led.Created("volume", v.Name, v.ID)
	}
	if err := d.VPC.DeleteInstance(r.ctx, stock.ID); err != nil {
		return err
	}
	if err := d.VPC.WaitInstanceGone(r.ctx, stock.ID, d.Timeouts.Instance); err != nil {
		return err
	}
	_ = r.led.Mark("instance", stockName, store.EntryDeleted, "deleted; its volumes were kept")
	for _, v := range vols {
		if err := d.VPC.WaitVolumeFree(r.ctx, v.ID, d.Timeouts.Volume); err != nil {
			return err
		}
	}
	// find each plan disk's volume by the name it was given: the server may list data volumes in any order
	byName := map[string]vpc.Volume{}
	for _, v := range vols {
		byName[v.Name] = v
	}
	dataIdx := 0
	for _, dk := range bootFirst(p) {
		name := volName(r.base, dk, dataIdx)
		if dk.Role != plan.RoleBoot {
			dataIdx++
		}
		v, ok := byName[name]
		if !ok {
			return help.Errorf("vsi-volume-missing", name)
		}
		r.vols[dk.Name] = v
	}
	return nil
}

// workerVolumeShare is the volume share of the worker's bandwidth: the plan's, or the profile's total minus 2,000 Mbps for
// the network. It is 0, VPC's default, when the profile's total cannot be read and the plan names none.
func (r *run) workerVolumeShare(p plan.Plan) (int, error) {
	total, err := r.e.d.VPC.InstanceProfileBandwidth(r.ctx, p.Worker.Profile)
	if err != nil {
		if v := p.Worker.VolumeBandwidthMbps; v != 0 {
			return v, nil
		}
		r.warn(help.New("worker-bandwidth-unread", p.Worker.Profile, err))
		return 0, nil
	}
	return plan.WorkerVolumeBandwidth(total, p.Worker.VolumeBandwidthMbps)
}

func (r *run) ledgerID(typ, name string) (string, bool) {
	e, ok := r.led.Find(typ, name)
	return e.ID, ok
}

// Step 4: attach the new volumes, then tell which volume is which by serial.
func (r *run) stepAttach(p plan.Plan) error {
	d := r.e.d
	var tvs []worker.TargetVolume
	for i, dk := range bootFirst(p) {
		att, err := r.create(d.Timeouts.AttachCreate, func(ctx context.Context) (string, error) {
			return d.VPC.AttachVolume(ctx, r.worker.ID, r.vols[dk.Name].ID, fmt.Sprintf("%s-att%d", r.base, i))
		})
		if err != nil {
			return err
		}
		r.atts[dk.Name] = att
		r.mu.Lock()
		if r.rec.Attachments == nil {
			r.rec.Attachments = map[string]string{}
		}
		r.rec.Attachments[dk.Name] = att
		r.mu.Unlock()
		r.save()
		tvs = append(tvs, worker.TargetVolume{DiskName: dk.Name, AttachmentID: att, CapacityGB: dk.CapacityGB})
	}
	deadline := time.Now().Add(d.Timeouts.Attach)
	for {
		devs, err := r.wk.Devices(r.ctx)
		if err == nil {
			var tgt map[string]worker.Device
			if tgt, err = worker.MatchTargets(devs, tvs); err == nil {
				r.targets = tgt
				return nil
			}
		}
		if time.Now().After(deadline) {
			return help.Errorf("worker-disks-not-matched", err)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// Step 8: flush the written volumes, then lower and detach them. The volumes are not read back: the evidence
// that a move worked is step 10, the new server answering.
func (r *run) stepDetach(p plan.Plan) error {
	d := r.e.d
	ordered := bootFirst(p)
	devs := make([]string, len(ordered))
	for i, dk := range ordered {
		devs[i] = r.targets[dk.Name].Name
	}
	if err := r.wk.Flush(r.ctx, devs); err != nil {
		return err
	}
	r.lowerVolumes(ordered)
	for _, dk := range ordered {
		if err := d.VPC.DetachVolume(r.ctx, r.worker.ID, r.atts[dk.Name]); err != nil {
			return err
		}
	}
	for _, dk := range ordered {
		if err := d.VPC.WaitVolumeFree(r.ctx, r.vols[dk.Name].ID, d.Timeouts.Volume); err != nil {
			return err
		}
	}
	return nil
}

// lowerVolumes changes each volume from its copy profile to the plan's while it is still attached to the running worker,
// which VPC needs for a tiered volume. A change that fails or does not finish is a warning, not a failure: the data
// is intact and the volume only costs more until someone changes it.
func (r *run) lowerVolumes(ordered []plan.Disk) {
	fns := make([]func(context.Context) error, len(ordered))
	for i, dk := range ordered {
		dk := dk
		fns[i] = func(ctx context.Context) error {
			v, cv := r.vols[dk.Name], r.copyVols[dk.Name]
			if cv.Lower {
				if err := r.lower(ctx, v, dk, cv); err != nil {
					r.warn(help.New("volume-not-lowered", v.Name, cv.Profile, err, v.ID, lowerHint(dk.VolumeProfile)))
				}
			}
			return nil
		}
	}
	_ = parallel(r.ctx, fns...)
}

func lowerHint(final string) string {
	if final == "sdp" {
		iops, mbps := plan.SDPDefaults()
		return fmt.Sprintf("--iops %d (then --bandwidth %d)", iops, mbps)
	}
	return "--profile " + final
}

func (r *run) lower(ctx context.Context, v vpc.Volume, dk plan.Disk, cv plan.CopyVolume) error {
	d := r.e.d
	if cv.Profile == "sdp" {
		iops, mbps := plan.SDPDefaults()
		if err := d.VPC.SetVolumeIOPS(ctx, v.ID, iops); err != nil {
			return err
		}
		if err := d.VPC.WaitVolumeAvailable(ctx, v.ID, d.Timeouts.Volume); err != nil {
			return err
		}
		if err := d.VPC.SetVolumeBandwidth(ctx, v.ID, mbps); err != nil {
			return err
		}
		return d.VPC.WaitVolumeAvailable(ctx, v.ID, d.Timeouts.Volume)
	}
	if err := d.VPC.SetVolumeProfile(ctx, v.ID, dk.VolumeProfile); err != nil {
		return err
	}
	return d.VPC.WaitVolumeAvailable(ctx, v.ID, d.Timeouts.Volume)
}

// Step 9: delete the worker and create the new server from the written volumes.
func (r *run) stepVSI(p plan.Plan) error {
	d := r.e.d
	r.keepConversionLog(r.ctx)
	if err := d.VPC.DeleteInstance(r.ctx, r.worker.ID); err != nil {
		return err
	}
	if err := d.VPC.WaitInstanceGone(r.ctx, r.worker.ID, d.Timeouts.Instance); err != nil {
		return err
	}
	_ = r.led.Mark("instance", r.base+"-worker", store.EntryDeleted, "deleted")
	r.releaseWorkerIP(p)
	r.ovaScratchLive = false // the worker's scratch volume went with it

	ordered := bootFirst(p)
	var dataIDs []string
	for _, dk := range ordered[1:] {
		dataIDs = append(dataIDs, r.vols[dk.Name].ID)
	}
	var inst vpc.Instance
	if _, err := r.led.Create(r.ctx, "instance", p.Target.Name, "the new server", func() (string, error) {
		return r.create(d.Timeouts.ServerCreate, func(ctx context.Context) (string, error) {
			in, err := d.VPC.CreateTarget(ctx, vpc.TargetSpec{Name: p.Target.Name, Profile: p.Target.Profile, Placement: r.targetPlacement(p),
				BootVolumeID: r.vols[ordered[0].Name].ID, DataVolumeIDs: dataIDs, KeyName: p.Target.SSHKey, SecureBoot: p.Target.SecureBoot})
			inst = in
			return in.ID, err
		})
	}); err != nil {
		return err
	}
	r.tag("server "+p.Target.Name, inst.CRN)
	_ = r.led.Mark("instance", p.Target.Name, store.EntryKept, "the new server stays")
	r.keepTargetIP(p)
	for _, v := range r.vols {
		_ = r.led.Mark("volume", v.Name, store.EntryKept, "part of the new server")
	}
	r.mu.Lock()
	r.rec.Outcome.TargetInstanceID, r.rec.Outcome.TargetIP = inst.ID, inst.PrimaryIP
	r.mu.Unlock()
	r.save()
	running, err := d.VPC.WaitRunning(r.ctx, inst.ID, d.Timeouts.Instance)
	if err != nil {
		return err
	}
	if running.PrimaryIP == "" || running.PrimaryIP == "0.0.0.0" {
		return help.Errorf("target-no-private-address")
	}
	r.target = running
	r.mu.Lock()
	r.rec.Outcome.TargetIP = running.PrimaryIP
	r.mu.Unlock()
	return nil
}

// keepTargetIP lets the reserved IP stay with the new server. Auto delete goes on so that VPC removes the reservation
// when the server is deleted; a failure to switch it on is a warning, because the move itself has worked.
func (r *run) keepTargetIP(p plan.Plan) {
	id, _ := r.ledgerID("reserved-ip", r.ipName())
	if id == "" {
		return
	}
	_ = r.led.Mark("reserved-ip", r.ipName(), store.EntryKept, "bound to the new server")
	if err := r.e.d.VPC.SetReservedIPAutoDelete(r.ctx, placement(p, nil), id, true); err != nil {
		r.warn(help.New("reserved-ip-auto-delete-failed", r.ipName(), err))
	}
}

// Step 10: the server must answer at its address; the serial console is read too, and an unreadable console is noted.
// A Linux server answers on SSH. A Windows server answers on RDP (3389) or WinRM (5985), whichever comes first:
// P-04b's source had RDP switched off and still answered on 5985. Windows writes little to the serial console.
func (r *run) stepConfirm(p plan.Plan) error {
	d := r.e.d
	ports := []string{"22"}
	if p.Guest.IsWindows() {
		ports = []string{"3389", "5985"}
	}
	addrs := make([]string, len(ports))
	for i, port := range ports {
		addrs[i] = net.JoinHostPort(r.target.PrimaryIP, port)
	}
	// A Windows guest with a BitLocker key waits at the recovery screen, which the move types the key into (#314).
	// A volume opened with its clear key was suspended on the source and starts with no recovery screen (#299), so
	// nothing is typed: a key typed while Windows is still starting would go into its sign-in screen.
	r.mu.Lock()
	clearKey := r.rec.BitLockerClearKey
	r.mu.Unlock()
	var typer *keyTyper
	if p.Guest.IsWindows() && bitLockerKeyIndex(p) >= 0 && !clearKey {
		typer = &keyTyper{}
	}
	deadline := d.ConfirmNow().Add(d.Timeouts.Boot)
	var probeErr error
	answered := ""
poll:
	for {
		for _, addr := range addrs {
			if probeErr = d.Probe(r.ctx, addr); probeErr == nil {
				answered = addr
				break poll
			}
		}
		if d.ConfirmNow().After(deadline) {
			break
		}
		// type the key the first time a poll finds the server silent (a server that already answers is never typed
		// at), and once more if Windows has still not answered after the retype wait
		if typer != nil && typer.wanted(d.ConfirmNow()) {
			if err := r.typeRecoveryKey(p, typer); err != nil {
				return err
			}
			continue
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
	console, cerr := d.VPC.SerialConsole(r.ctx, r.target.ID, d.Timeouts.Console)
	if probeErr != nil {
		saved := r.saveConsole(console, cerr)
		if typer != nil {
			return typer.failure(strings.Join(addrs, " or "), probeErr, saved)
		}
		return help.Errorf("target-not-answering", strings.Join(addrs, " or "), probeErr, saved)
	}
	if typer != nil {
		r.noteBitLocker(p, typer)
	} else if clearKey && p.Guest.IsWindows() {
		r.noteBitLockerArrivedSuspended(p)
	}
	// A server that answers is a success. Only a console that could not be read is worth a note: a guest that does not
	// run a login prompt on the serial port is normal and says nothing about the move (#115).
	if !p.Guest.IsWindows() && cerr != nil {
		r.note(help.New("note-console-unreadable", cerr, answered))
	}
	return nil
}

// saveConsole keeps, filtered, the console output of a new server that failed its confirm step in the move's folder,
// before the server is deleted or stopped, so a person can read why it did not boot. It returns what the outcome
// says about it. The read is bounded by the VPC client, so the copy is at most its last part.
func (r *run) saveConsole(text string, readErr error) string {
	if readErr != nil {
		return fmt.Sprintf("its serial console could not be read either (%v)", readErr)
	}
	// the read keeps its last vpc.ConsoleKeepBytes, so a first line that reaches that limit may hold part of a secret
	text = vpc.DropPartialHead(text, vpc.ConsoleKeepBytes)
	text = r.redact(text)
	if err := r.e.d.Store.SaveLog(r.id, store.ConsoleFile, []byte(text)); err != nil {
		return fmt.Sprintf("its serial console output could not be saved (%v)", err)
	}
	r.consoleSaved = true
	return "its serial console output is saved with the move"
}

// helperName says whether the tool made up this name for the move. A name the user chose, such as the new
// server's, can belong to another server, so the tidy-up never finds a resource by it: it deletes by recorded id only (#187).
func (r *run) helperName(name string) bool {
	return strings.HasPrefix(name, r.base+"-")
}

func (r *run) tidy(ctx context.Context) error {
	d := r.e.d
	var problems []string
	closeEntry := func(e store.Entry, err error) {
		if err != nil {
			_ = r.led.Mark(e.Type, e.Name, store.EntryTidyFailed, err.Error())
			problems = append(problems, fmt.Sprintf("%s %s: %v", e.Type, e.Name, err))
			return
		}
		_ = r.led.Mark(e.Type, e.Name, store.EntryDeleted, "tidy-up")
	}
	// a bare metal server goes first, since it bills the most, and before its reserved address, which is bound to it
	for _, typ := range []string{"vbr-publish", agentPortRuleType, store.LedgerBareMetalServer, "instance", "reserved-ip", "volume", "ssh-key"} {
		for _, e := range r.led.Open() {
			if e.Type != typ {
				continue
			}
			var err error
			switch typ {
			case "vbr-publish":
				// the backup is withdrawn first, so VBR stops presenting it before the worker that reads it goes
				switch {
				case e.ID == "":
					// the publish reply may have been lost after VBR accepted the request: keep the entry open for the operator
					err = help.Errorf("vbr-publish-unknown", r.id, e.Name, publishReason(r.id))
				case d.Backup == nil:
					err = help.Errorf("source-not-configured", "a Veeam plan", "VBR", vbrSettingNames)
				default:
					err = d.Backup.Unpublish(ctx, e.ID)
				}
			case agentPortRuleType:
				err = r.deleteAgentPort(ctx, e)
			case "instance":
				id := e.ID
				if id == "" && r.helperName(e.Name) {
					id, _, err = d.VPC.FindInstance(ctx, e.Name)
				}
				if err == nil && id != "" {
					if err = d.VPC.DeleteInstance(ctx, id); err == nil {
						err = d.VPC.WaitInstanceGone(ctx, id, d.Timeouts.Instance)
					}
				}
			case store.LedgerBareMetalServer:
				if r.bmReused() {
					// a reused server is left stopped and never deleted; one whose confirm step passed is the move's result
					if !r.confirmedBM() {
						err = r.leaveReusedServer(e)
					}
					if err == nil {
						_ = r.led.Mark(e.Type, e.Name, store.EntryKept, "a reused server: left in place, never deleted")
						continue
					}
					break
				}
				err = r.deleteBareMetal(ctx, e)
			case "reserved-ip":
				pl := placement(r.rec.Plan, nil)
				if e.Name == r.workerIPName() {
					pl = r.workerSubnetPlacement(r.rec.Plan)
				}
				id := e.ID
				if id == "" && r.helperName(e.Name) {
					id, _, err = d.VPC.FindReservedIP(ctx, pl, e.Name)
				}
				if err == nil && id != "" {
					err = d.VPC.DeleteReservedIP(ctx, pl, id)
				}
			case "volume":
				id := e.ID
				if id == "" && r.helperName(e.Name) {
					id, _, err = d.VPC.FindVolume(ctx, e.Name)
				}
				if err == nil && id != "" {
					if err = d.VPC.WaitVolumeFree(ctx, id, d.Timeouts.Volume); err == nil {
						err = d.VPC.DeleteVolume(ctx, id)
					}
				}
			case "ssh-key":
				id := e.ID
				if id == "" {
					id, _, err = d.VPC.FindKey(ctx, e.Name)
				}
				if err == nil && id != "" {
					err = d.VPC.DeleteKey(ctx, id)
				}
			}
			closeEntry(e, err)
		}
	}
	if len(problems) > 0 {
		return help.Errorf("tidy-failed", strings.Join(problems, "; "))
	}
	// nothing is left that the key or the token could be needed for
	if err := errors.Join(d.Store.DeleteKey(r.id), d.Store.DeleteToken(r.id)); err != nil {
		return help.Errorf("tidy-failed", err)
	}
	return nil
}

// tagTries is how many times a resource is tagged before the run gives up and warns.
const tagTries = 6

// tag puts the plan's tags on the resource with this CRN. A newly created resource can take seconds to reach the
// tagging index, so a refusal is tried again. A failure is a warning in the record and never fails the move.
// A resource whose CRN is unknown is skipped with a warning too.
func (r *run) tag(what, crn string) {
	if len(r.tags) == 0 {
		return
	}
	var err error
	if crn == "" {
		err = help.Errorf("tag-no-crn")
	}
	for i := 0; crn != "" && i < tagTries; i++ {
		if err = r.e.d.VPC.Tag(r.ctx, []string{crn}, r.tags); err == nil {
			return
		}
		if i < tagTries-1 && r.e.d.Timeouts.TagRetry > 0 {
			select {
			case <-r.ctx.Done():
				i = tagTries
			case <-time.After(r.e.d.Timeouts.TagRetry):
			}
		}
	}
	r.warn(help.New("tag-failed", what, strings.Join(r.tags, ", "), err))
}
