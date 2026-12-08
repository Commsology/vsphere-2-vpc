// Package moves holds every action on a move: the real systems a move runs on, the plan proposal, and the
// requests that switch over, cancel, resume and release a move. The v2v command line and the v2vd server both call
// it, so the two cannot differ in what a move does.
package moves

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classicimage"
	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestpush"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/objectstore"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// VMSource is the vSphere side a move needs: the engine's source and the lookup of a VM by name.
type VMSource interface {
	source.Source
	source.Finder
}

// VPC is the IBM Cloud side a move needs: the engine's client and the lists a plan is made from.
type VPC interface {
	vpc.Client
	// SerialConsoleTail reads a serial console as opt says, keeping only its last opt.Max bytes.
	SerialConsoleTail(ctx context.Context, instanceID string, listen time.Duration, opt vpc.ConsoleRead) (string, error)
	Profiles(ctx context.Context) ([]vpc.Profile, error)
	Images(ctx context.Context) ([]vpc.Image, error)
	SubnetByID(ctx context.Context, id string) (vpc.SubnetDetail, error)
	// RegionSubnets lists every subnet of the region, so a mapping can name a subnet by name.
	RegionSubnets(ctx context.Context) ([]vpc.Subnet, error)
}

// Mover is the engine as the callers use it.
type Mover interface {
	Move(ctx context.Context, p plan.Plan, opts engine.Options) (store.Record, error)
	MoveWarm(ctx context.Context, p plan.Plan, opts engine.Options) (store.Record, error)
	Resume(ctx context.Context, id string, opts engine.Options) (store.Record, error)
	Tidy(ctx context.Context, id string) error
	Release(ctx context.Context, id string) error
	// ClosePublish closes a Veeam move's publish entry that the operator withdrew by hand in VBR, and finishes the tidy-up.
	ClosePublish(ctx context.Context, id, by string) error
}

// Locks are the lock on a move's pid file and the signal to the process that holds it. Lock writes the pid file and
// holds a lock on it while the move runs; Held says whether a live process still holds that lock, so a pid that the
// system has since given to another process is never signalled.
type Locks struct {
	Lock   func(path string, pid int) (release func(), err error)
	Held   func(path string) bool
	Signal func(pid int) error
	Pid    func() int
}

// Deps are the outside systems, replaced in tests.
type Deps struct {
	Store     *store.FileStore
	Getenv    func(string) string
	NewSource func(ctx context.Context, cfg nfc.VCenterConfig) (VMSource, error)
	NewVPC    func(apiKey, region string) (VPC, error)
	NewEngine func(src source.Source, v vpc.Client, st *store.FileStore) Mover
	// NewBackup logs in to VBR. The value it returns also lists machines and restore points (BackupLister) when a plan
	// is proposed or the backups are listed.
	NewBackup func(cfg vbr.Config) (engine.Backup, error)
	// NewVeeamEngine is the engine of a Veeam move: it has VBR and no vSphere source.
	NewVeeamEngine func(bk engine.Backup, v vpc.Client, st *store.FileStore) Mover
	// NewOVAEngine is the engine of an OVA move: it has neither a vSphere source nor VBR.
	NewOVAEngine func(v vpc.Client, st *store.FileStore) Mover
	// NewHyperVEngine is the engine of a Hyper-V move: the host and the share's login, IBM Cloud, no vCenter and no VBR. The
	// source is nil when the settings are not there, which only a record being ended or released can do.
	NewHyperVEngine func(src *engine.HyperVSource, v vpc.Client, st *store.FileStore) Mover
	// NewOCPVEngine is the engine of an OpenShift Virtualization move: the cluster, IBM Cloud, no vCenter and no VBR. The
	// source is nil when the settings are not there, which only a record being ended or released can do.
	NewOCPVEngine func(src *engine.OCPVSource, v vpc.Client, st *store.FileStore) Mover
	// NewClassicEngine is the engine of a Classic move: the Classic account and its rescue login, IBM Cloud, no vCenter and
	// no VBR. The source is nil when the settings are not there, which only a record being ended or released can do.
	NewClassicEngine func(src *engine.ClassicSource, v vpc.Client, st *store.FileStore) Mover
	// NewHyperV connects to the Hyper-V host of a Hyper-V plan.
	NewHyperV func(cfg hyperv.Config) (HyperV, error)
	// NewOCPV connects to the cluster of an OpenShift Virtualization plan.
	NewOCPV func(cfg ocpv.Config) (OCPV, error)
	// NewClassic connects to the Classic account of a Classic plan.
	NewClassic func(cfg classic.Config) (Classic, error)
	// NewClassicImage makes the image calls of the Classic account (cfg.COSAPIKey is the key Classic exports with), and
	// NewObjectStore the client of the Object Storage instance in the region of the move; a plan that reads by image needs both.
	NewClassicImage func(cfg classic.Config) (engine.ClassicImageAPI, error)
	NewObjectStore  func(region, instance, key string) (engine.ClassicObjects, error)
	// ControlAddr is the address this server (the control VSI) has toward a subnet range, for the worker's SSH rule
	// check; nil means the address the operating system would use, and "" means it is not known.
	ControlAddr func(cidr string) string
	// Reader returns the v2v-reader binary built into this program.
	Reader func() []byte
	Locks  Locks
	// ListVMs lists the VMs under a vCenter folder for the web interface; it logs in and out of vCenter itself.
	ListVMs func(ctx context.Context, cfg nfc.VCenterConfig, folder string) ([]vsphere.VM, error)
	// VCenterLoginTimeout bounds the vCenter login of a proposal, a move's start and a cancel; zero means 30 seconds.
	VCenterLoginTimeout time.Duration
	// Reach checks that a source answers: a name lookup and a connection, never a login. A listing or proposal that
	// fails is checked with it, so a source that does not answer is named (source-unreachable). Nil checks nothing.
	Reach func(ctx context.Context, src sources.Source) error
	// HTTPClient reads the descriptor of an OVA; nil means the default client.
	HTTPClient *http.Client
	// Sources holds the sources in force. Every secret filter reads it at each call, so a login a reload brings in is
	// hidden at once. Nil holds none.
	Sources *sources.Holder
	// SourcesFault is why the sources could not be loaded, for a v2v --local whose sources file has a fault; every
	// request that needs a source returns it.
	SourcesFault error
	// Log receives lines for the operator of v2vd, such as why a disk key is unavailable; nil means the standard logger.
	Log func(string)

	// source is the source this copy was made for (forSource); it is empty when the settings are read as before
	// sources were named.
	source sources.Source
}

// DefaultDeps are the real systems, with the move records kept under dataDir.
func DefaultDeps(dataDir string) Deps {
	// every engine keeps its logs through a filter that reads this holder, which v2vd fills with the sources in force
	held := sources.NewHolder(nil)
	redact := func() func(string) string { return SecretFilter(os.Getenv, held) }
	return Deps{
		Store:   store.NewFileStore(dataDir),
		Getenv:  os.Getenv,
		Sources: held,
		NewSource: func(ctx context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
			s, err := source.New(ctx, cfg)
			if err != nil {
				return nil, err
			}
			f, ok := s.(VMSource)
			if !ok {
				return nil, help.Errorf("vm-not-found", "", "the vSphere source cannot look up names")
			}
			return f, nil
		},
		NewBackup: func(cfg vbr.Config) (engine.Backup, error) {
			c, err := vbr.New(cfg)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewVeeamEngine: func(bk engine.Backup, v vpc.Client, st *store.FileStore) Mover {
			return NewBackupEngine(bk, v, st, embeddedReader(), redact())
		},
		NewOVAEngine: func(v vpc.Client, st *store.FileStore) Mover { return NewOVAEngine(v, st, redact()) },
		NewHyperVEngine: func(src *engine.HyperVSource, v vpc.Client, st *store.FileStore) Mover {
			return NewHyperVEngine(src, v, st, redact())
		},
		NewOCPVEngine: func(src *engine.OCPVSource, v vpc.Client, st *store.FileStore) Mover {
			return NewOCPVEngine(src, v, st, redact())
		},
		NewClassicEngine: func(src *engine.ClassicSource, v vpc.Client, st *store.FileStore) Mover {
			return NewClassicEngine(src, v, st, redact())
		},
		NewHyperV: func(cfg hyperv.Config) (HyperV, error) {
			c, err := hyperv.New(cfg)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewOCPV: func(cfg ocpv.Config) (OCPV, error) {
			c, err := ocpv.New(cfg)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewClassic: func(cfg classic.Config) (Classic, error) {
			c, err := classic.New(cfg)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewClassicImage: func(cfg classic.Config) (engine.ClassicImageAPI, error) {
			c, err := classicimage.New(cfg, cfg.COSAPIKey)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewObjectStore: func(region, instance, key string) (engine.ClassicObjects, error) {
			c, err := objectstore.New(objectstore.Config{Region: region, InstanceID: instance, APIKey: key})
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		NewVPC: func(apiKey, region string) (VPC, error) { return vpc.NewSDKClient(apiKey, region, vpc.Endpoints{}) },
		NewEngine: func(src source.Source, v vpc.Client, st *store.FileStore) Mover {
			return NewEngine(src, v, st, embeddedReader(), redact())
		},
		Reader:  embeddedReader,
		ListVMs: listVMs,
		Locks:   Locks{Lock: LockPid, Held: PidFileHeld, Signal: SignalMove, Pid: os.Getpid},
	}
}

// NewEngine is the real engine, with the worker reached over SSH and every log kept through the secret filter redact
// (SecretFilter).
func NewEngine(src source.Source, v vpc.Client, st *store.FileStore, reader []byte, redact func(string) string) Mover {
	d := bareMetalDeps(v)
	d.Source, d.VPC, d.Store, d.Reader, d.WorkerSubnet = src, v, st, reader, workerSubnet()
	d.Dial, d.Probe, d.HostKey, d.Redact, d.ReadKeys, d.Hooks = dialWorker, probe, hostKey, redact, DiskKeyReader(st.Dir()), engine.DirHooks{Dir: hook.Dir(st.Dir())}
	return engine.New(d)
}

// bareMetalDeps are the parts of an engine's deps that let it move onto a bare metal server: the client's bare metal calls
// when it has them, an agent built into this program, the package mirrors and the setting that allows reusing a server this
// tool did not make. An engine without them refuses a bare metal plan at its first step.
func bareMetalDeps(v vpc.Client) engine.Deps {
	bm, _ := v.(vpc.BareMetal)
	var agent []byte
	if a := embeddedAgent(); checkAgent(a) == nil {
		agent = a
	}
	return engine.Deps{BareMetal: bm, Agent: agent, PackageMirrors: pkgmirror.OperatorHosts(os.Getenv(pkgmirror.Setting)),
		AllowUnownedReuse: strings.EqualFold(strings.TrimSpace(os.Getenv(ReuseAllowUnownedSetting)), "true")}
}

// NewBackupEngine is the engine of a Veeam move: VBR and IBM Cloud, no vCenter, with the same worker session and secret filter.
func NewBackupEngine(bk engine.Backup, v vpc.Client, st *store.FileStore, reader []byte, redact func(string) string) Mover {
	return engine.New(engine.Deps{Backup: bk, VPC: v, Store: st, Reader: reader, WorkerSubnet: workerSubnet(), Dial: dialWorker, Probe: probe, HostKey: hostKey, Redact: redact, ReadKeys: DiskKeyReader(st.Dir()), Hooks: engine.DirHooks{Dir: hook.Dir(st.Dir())}})
}

// NewOVAEngine is the engine of an OVA move: IBM Cloud only, no vCenter and no VBR, with the same worker session and
// secret filter, and the bare metal calls when the client has them, for a plan whose target is a bare metal server. The
// OVA's address is hidden by the engine itself, from the plan it moves.
func NewOVAEngine(v vpc.Client, st *store.FileStore, redact func(string) string) Mover {
	d := bareMetalDeps(v)
	d.VPC, d.Store, d.WorkerSubnet = v, st, workerSubnet()
	d.Dial, d.Probe, d.HostKey, d.Redact, d.ReadKeys, d.Hooks = dialWorker, probe, hostKey, redact, DiskKeyReader(st.Dir()), engine.DirHooks{Dir: hook.Dir(st.Dir())}
	return engine.New(d)
}

// NewHyperVEngine is the engine of a Hyper-V move: the Hyper-V host and IBM Cloud, no vCenter and no VBR, with the same
// worker session and secret filter, and the bare metal calls when the client has them, for a plan whose target is a bare
// metal server. The host's password is hidden by the engine itself, from the settings it is given.
func NewHyperVEngine(src *engine.HyperVSource, v vpc.Client, st *store.FileStore, redact func(string) string) Mover {
	d := bareMetalDeps(v)
	d.HyperV, d.VPC, d.Store, d.WorkerSubnet = src, v, st, workerSubnet()
	d.Dial, d.Probe, d.HostKey, d.Redact, d.ReadKeys, d.Hooks = dialWorker, probe, hostKey, redact, DiskKeyReader(st.Dir()), engine.DirHooks{Dir: hook.Dir(st.Dir())}
	return engine.New(d)
}

// NewOCPVEngine is the engine of an OpenShift Virtualization move: the cluster and IBM Cloud, no vCenter and no VBR, with
// the same worker session and secret filter, and the bare metal calls when the client has them, for a plan whose target is a
// bare metal server. The cluster's token and the export's token are hidden by the engine itself.
func NewOCPVEngine(src *engine.OCPVSource, v vpc.Client, st *store.FileStore, redact func(string) string) Mover {
	d := bareMetalDeps(v)
	d.OCPV, d.VPC, d.Store, d.WorkerSubnet = src, v, st, workerSubnet()
	d.Dial, d.Probe, d.HostKey, d.Redact, d.ReadKeys, d.Hooks = dialWorker, probe, hostKey, redact, DiskKeyReader(st.Dir()), engine.DirHooks{Dir: hook.Dir(st.Dir())}
	return engine.New(d)
}

// NewClassicEngine is the engine of a Classic move: the Classic account and IBM Cloud, no vCenter and no VBR, with the same
// worker session and secret filter. The engine reads the root password only for the login to the rescue system and hides it
// from everything the move logs or records.
func NewClassicEngine(src *engine.ClassicSource, v vpc.Client, st *store.FileStore, redact func(string) string) Mover {
	return engine.New(classicDeps(src, v, st, redact))
}

// classicDeps are the dependencies of a Classic move, an agent move's among them: the guest agent to push, the reader that is
// also the worker's receiver, and the cutover that stops the source.
func classicDeps(src *engine.ClassicSource, v vpc.Client, st *store.FileStore, redact func(string) string) engine.Deps {
	d := bareMetalDeps(v)
	d.Classic, d.VPC, d.Store, d.WorkerSubnet = src, v, st, workerSubnet()
	d.Dial, d.Probe, d.HostKey, d.Redact, d.ReadKeys, d.Hooks = dialWorker, probe, hostKey, redact, DiskKeyReader(st.Dir()), engine.DirHooks{Dir: hook.Dir(st.Dir())}
	d.GuestLinux, d.AgentFiles = embeddedGuest(), AgentFiles(st.Dir())
	d.Reader, d.AgentCutover = embeddedReader(), engine.AgentStopper{}
	return d
}

// AgentFiles is the store of per-move agent files in the data directory. The engine puts a move's file in it and removes it
// when the move ends; the API offers the same file to a customer who installs it by hand.
func AgentFiles(dataDir string) *guestpush.Store {
	return guestpush.NewStore(filepath.Join(dataDir, "agents"))
}

// liveWorker is a worker session over SSH: the session's steps and the runner's upload and forward.
type liveWorker struct {
	*worker.Session
	*worker.SSHRunner
}

// StartAgentReceiver starts the receiver of an agent move on the worker. The engine's disks are device names as lsblk shows
// them, and the receiver listens on every address at the port.
func (w liveWorker) StartAgentReceiver(ctx context.Context, job engine.AgentReceiver) (string, error) {
	disks := make([]guestrecv.DiskJob, len(job.Disks))
	for i, d := range job.Disks {
		disks[i] = guestrecv.DiskJob{Device: "/dev/" + strings.TrimPrefix(d.Device, "/dev/"), SkipZeros: d.SkipZeros, Size: d.Size}
	}
	info, err := w.Session.StartAgentReceiver(ctx, guestrecv.Job{MoveID: job.MoveID, Addr: ":" + strconv.Itoa(job.Port), Disks: disks, Rehash: job.Rehash})
	return info.Fingerprint, err
}

func dialWorker(ip string, kp worker.KeyPair) engine.Worker {
	r := &worker.SSHRunner{Addr: net.JoinHostPort(ip, "22"), User: "ubuntu", Signer: kp.Signer}
	return liveWorker{Session: &worker.Session{R: r}, SSHRunner: r}
}

func probe(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// hostKey reads the SSH host key fingerprint of the server at addr. It starts the SSH handshake, records the key the
// server offers and stops; it logs in as nobody and sends nothing secret.
func hostKey(ctx context.Context, addr string) (string, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	var fp string
	cfg := &ssh.ClientConfig{
		User: "v2v-hostkey",
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			fp = ssh.FingerprintSHA256(k)
			return help.Errorf("ssh-host-key-read")
		},
	}
	_, _, _, err = ssh.NewClientConn(c, addr, cfg)
	if fp == "" {
		return "", err
	}
	return fp, nil
}

func (d Deps) env(name string) (string, error) {
	v := d.Getenv(name)
	if v == "" {
		return "", help.Errorf("cli-credential-missing", name)
	}
	return v, nil
}

// vcenterConfig reads the vCenter login of the source d is for. Its address may be a host name or a full address.
func (d Deps) vcenterConfig() (nfc.VCenterConfig, error) {
	raw, user, password, thumbprint, err := sources.VCenterLogin(d.Getenv)
	if err != nil {
		return nfc.VCenterConfig{}, err
	}
	return nfc.VCenterConfig{URL: sdkURL(raw), User: user, Password: password, Thumbprint: thumbprint}, nil
}

// sdkURL makes vCenter's SDK address of what a vCenter's address holds: vc.example, https://vc.example or https://vc.example/sdk.
func sdkURL(raw string) string {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/sdk"
	}
	u.User = nil
	return u.String()
}

func (d Deps) vpcClient(region string) (VPC, error) {
	key, err := d.env("IC_API_KEY")
	if err != nil {
		return nil, err
	}
	return d.NewVPC(key, region)
}

// The variables that make up each source, as the messages name them.
const (
	vcenterSettingNames = "GOVC_URL, GOVC_USERNAME, GOVC_PASSWORD and GOVC_THUMBPRINT"
	vbrSettingNames     = "VBR_URL, VBR_USERNAME and VBR_PASSWORD"
)

// vcenterSet says whether any vCenter setting has a value. A group with none set is not configured; a group with some
// set is configured, and vcenterConfig names what is missing.
func (d Deps) vcenterSet() bool { return sources.VCenterSet(d.Getenv) }

// vbrConfig reads the VBR login of the source d is for. A source that is not configured is source-not-configured, worded for
// what the caller was doing: subject is "a Veeam plan" or "listing Veeam backups".
func (d Deps) vbrConfig(subject string) (vbr.Config, error) {
	cfg, set, err := sources.VBRConfig(d.Getenv, d.source)
	if err != nil {
		return vbr.Config{}, err
	}
	if !set {
		return vbr.Config{}, help.Errorf("source-not-configured", subject, "VBR", vbrSettingNames)
	}
	return cfg, nil
}

// backup logs in to VBR. subject is what the caller was doing, for source-not-configured.
func (d Deps) backup(subject string) (engine.Backup, error) {
	cfg, err := d.vbrConfig(subject)
	if err != nil {
		return nil, err
	}
	return d.NewBackup(cfg)
}

// sourceCheck is the check that the source a plan of this kind needs is configured, made before any login.
func (d Deps) sourceCheck(kind string) error {
	if kind == plan.SourceVeeam {
		_, err := d.vbrConfig("a Veeam plan")
		return err
	}
	if !d.vcenterSet() {
		return help.Errorf("source-not-configured", "a vSphere plan", "vCenter", vcenterSettingNames)
	}
	return nil
}

// Prepare builds the mover for a move of plan p: the reader is checked, IBM Cloud and the one source the plan means
// are logged in to, and the engine is made. ref is the source the move's record names: a resume uses it, and a move
// about to start passes what SourceOf gave; with none, the source is the one the plan means. A Veeam plan never logs in
// to vCenter and a vSphere plan never logs in to VBR; an OVA plan logs in to neither. It is the one place a mover is
// built for a move that runs.
func (d Deps) Prepare(ctx context.Context, p plan.Plan, ref *store.SourceRef) (Mover, error) {
	d, _, err := d.atRecord(p, ref)
	if err != nil {
		return nil, err
	}
	m, err := d.prepare(ctx, p.SourceKind(), p.Target.Region)
	return m, d.unreachable(ctx, err)
}

func (d Deps) prepare(ctx context.Context, kind, region string) (Mover, error) {
	if kind == plan.SourceClassicVSI || kind == plan.SourceClassicBM {
		// the worker reads the disks from the server's rescue system: no vCenter, no VBR and no reader to upload
		cfg, err := d.classicConfig("a Classic plan")
		if err != nil {
			return nil, err
		}
		cloud, err := d.vpcClient(region)
		if err != nil {
			return nil, err
		}
		src, err := d.classicSource(cfg, region)
		if err != nil {
			return nil, err
		}
		return d.NewClassicEngine(src, cloud, d.Store), nil
	}
	if kind == plan.SourceHyperV {
		// the worker reads the disks over SMB: no vCenter, no VBR and no reader to upload
		cfg, err := d.hypervConfig("a Hyper-V plan")
		if err != nil {
			return nil, err
		}
		cloud, err := d.vpcClient(region)
		if err != nil {
			return nil, err
		}
		src, err := d.hypervSource(cfg)
		if err != nil {
			return nil, err
		}
		return d.NewHyperVEngine(src, cloud, d.Store), nil
	}
	if kind == plan.SourceOCPV {
		// the worker reads the disks from the VM's export: no vCenter, no VBR and no reader to upload
		cfg, err := d.ocpvConfig("an OpenShift Virtualization plan")
		if err != nil {
			return nil, err
		}
		cloud, err := d.vpcClient(region)
		if err != nil {
			return nil, err
		}
		src, err := d.ocpvSource(cfg)
		if err != nil {
			return nil, err
		}
		return d.NewOCPVEngine(src, cloud, d.Store), nil
	}
	if kind == plan.SourceOVA {
		// the worker fetches the file itself: no vCenter, no VBR and no reader to upload
		cloud, err := d.vpcClient(region)
		if err != nil {
			return nil, err
		}
		return d.NewOVAEngine(cloud, d.Store), nil
	}
	if err := checkReader(d.Reader()); err != nil {
		return nil, err
	}
	if err := d.sourceCheck(kind); err != nil {
		return nil, err
	}
	if kind == plan.SourceVeeam {
		cloud, err := d.vpcClient(region)
		if err != nil {
			return nil, err
		}
		bk, err := d.backup("a Veeam plan")
		if err != nil {
			return nil, err
		}
		return d.NewVeeamEngine(bk, cloud, d.Store), nil
	}
	cfg, err := d.vcenterConfig()
	if err != nil {
		return nil, err
	}
	cloud, err := d.vpcClient(region)
	if err != nil {
		return nil, err
	}
	src, err := d.connectVCenter(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return sessionMover{Mover: d.NewEngine(src, cloud, d.Store), src: src}, nil
}

// sessionMover is the mover of a vSphere move, with the vCenter session it was built with, so End can log out (#167).
type sessionMover struct {
	Mover
	src source.Source
}

// End ends the vCenter session the mover from Prepare holds, once the move has ended or will not run (#167). A mover
// that holds no session, such as a Veeam move's, has nothing to end.
func End(m Mover, log func(string)) {
	if sm, ok := m.(sessionMover); ok {
		logout(sm.src, log)
	}
}

// PidPath is the file in the move's record folder that holds the pid of the process running the move.
func PidPath(dataDir, id string) string { return filepath.Join(dataDir, "moves", id, "pid") }

// Switchover asks a running warm move to stop the source and finish, by writing the request file the move's process
// reads between steps.
func Switchover(st *store.FileStore, id string) (store.Record, error) {
	rec, err := st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if rec.Warm == nil {
		return rec, help.Errorf("switchover-not-warm", id)
	}
	if rec.Outcome.Status != store.StatusRunning {
		return rec, help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	return rec, st.SetRequest(id, "switchover")
}

// CancelRequest writes the cancel request of a running move.
func CancelRequest(st *store.FileStore, id string) (store.Record, error) {
	rec, err := st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if rec.Outcome.Status != store.StatusRunning {
		return rec, help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	return rec, st.SetRequest(id, "cancel")
}

// CheckResume loads a move that may be resumed: one that is still running and that no live process holds the lock of.
func CheckResume(st *store.FileStore, l Locks, id string) (store.Record, error) {
	rec, err := st.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if rec.Outcome.Status != store.StatusRunning {
		return rec, help.Errorf("resume-move-finished", id, rec.Outcome.Status)
	}
	if l.Held(PidPath(st.Dir(), id)) {
		return rec, help.Errorf("move-already-running", id)
	}
	return rec, nil
}

// CancelFromRecord ends a move whose process is gone. A warm move takes the move's lock, so no resume runs it at the
// same time, and is resumed with the cancel request in place: it never falls back to a plain tidy-up, which would leave
// the VM off and its snapshots behind, so if vCenter or VPC cannot be reached the request stays and the call fails. A
// Veeam move and a cold vSphere move are ended by cancelCold. It returns the record as it ended, or an empty record when nothing ran.
func (d Deps) CancelFromRecord(ctx context.Context, id string, log func(string)) (store.Record, error) {
	rec, err := d.Store.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	if rec.Warm == nil {
		return d.cancelCold(ctx, rec, log)
	}
	vd, _, err := d.atRecord(rec.Plan, rec.Source)
	if err != nil {
		return store.Record{}, help.Errorf("move-cancel-failed", id, err)
	}
	cfg, err := vd.vcenterConfig()
	if err != nil {
		return store.Record{}, help.Errorf("move-cancel-failed", id, err)
	}
	cloud, err := d.vpcClient(rec.Plan.Target.Region)
	if err != nil {
		return store.Record{}, help.Errorf("move-cancel-failed", id, err)
	}
	src, err := d.NewSource(ctx, cfg)
	if err != nil {
		return store.Record{}, help.Errorf("move-cancel-failed", id, err)
	}
	pidPath := PidPath(d.Store.Dir(), id)
	release, err := d.Locks.Lock(pidPath, d.Locks.Pid())
	if err != nil {
		return store.Record{}, help.Errorf("move-already-running", id)
	}
	defer release()
	defer logout(src, log)
	rec, err = d.NewEngine(src, cloud, d.Store).Resume(ctx, id, engine.Options{ID: id, Log: log})
	if rec.Outcome.Status != store.StatusRunning && rec.Outcome.ErrorCode == "move-cancelled" {
		return rec, nil
	}
	if err == nil {
		err = help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	return rec, help.Errorf("move-cancel-failed", id, err)
}

// cancelCold ends a cold vSphere move or a Veeam move from its record by the same rule as a restart (D50, D54): it takes
// the move's lock, so no resume runs it at the same time, and the engine's Resume ends it with the cancel request in
// place. A move whose new server passed its confirm step is finished, not cancelled; any other move has everything it
// made removed, the kept server included. A plain tidy-up would not remove a kept server (#127).
func (d Deps) cancelCold(ctx context.Context, rec store.Record, log func(string)) (store.Record, error) {
	id := rec.ID
	cloud, err := d.vpcClient(rec.Plan.Target.Region)
	if err != nil {
		return store.Record{}, help.Errorf("move-cancel-failed", id, err)
	}
	var mover Mover
	if kind := rec.Plan.SourceKind(); kind == plan.SourceVeeam || kind == plan.SourceOVA || kind == plan.SourceHyperV || kind == plan.SourceOCPV || rec.Plan.IsClassic() {
		if mover, err = d.recordEngine(rec, cloud); err != nil {
			return store.Record{}, help.Errorf("move-cancel-failed", id, err)
		}
	}
	pidPath := PidPath(d.Store.Dir(), id)
	release, err := d.Locks.Lock(pidPath, d.Locks.Pid())
	if err != nil {
		return store.Record{}, help.Errorf("move-already-running", id)
	}
	defer release()
	if mover == nil {
		// the lock is held first, so vCenter is not logged in to for a move another process is running
		src := d.recordSource(ctx, rec, log)
		defer logout(src, log)
		mover = d.NewEngine(src, cloud, d.Store)
	}
	rec, err = mover.Resume(ctx, id, engine.Options{ID: id, Log: log})
	// a cold move ends a cancel with the cancel as its error
	if rec.Outcome.Status != store.StatusRunning && (err == nil || rec.Outcome.ErrorCode == "move-cancelled") {
		return rec, nil
	}
	if err == nil {
		err = help.Errorf("move-not-running", id, rec.Outcome.Status)
	}
	return rec, help.Errorf("move-cancel-failed", id, err)
}

// defaultVCenterLoginTimeout bounds a vCenter login of a listing, a proposal or a cancel, so a vCenter that does not
// answer cannot hold it.
const defaultVCenterLoginTimeout = 30 * time.Second

// cancelSource is the vSphere source of d that a cancel of a cold move ends with (recordSource). When vCenter is not
// configured or does not answer it returns nil.
func (d Deps) cancelSource(ctx context.Context, log func(string)) source.Source {
	if !d.vcenterSet() {
		log("vCenter is not configured, so the tool's snapshot is not removed from the source VM")
		return nil
	}
	cfg, err := d.vcenterConfig()
	if err != nil {
		log(fmt.Sprintf("the vCenter settings are incomplete, so the tool's snapshot is not removed from the source VM: %v", err))
		return nil
	}
	src, err := d.connectVCenter(ctx, cfg)
	if err != nil {
		log(fmt.Sprintf("vCenter could not be reached, so the tool's snapshot is not removed from the source VM: %s", strings.ReplaceAll(err.Error(), cfg.Password, "****")))
		return nil
	}
	return src
}

// logoutTimeout bounds the logout of a vCenter session, so a vCenter that stops answering cannot hold the move's end.
const logoutTimeout = 10 * time.Second

// logout ends the vCenter session a move or a cancel opened (#134, #167), once the engine is done with the source. A source that holds
// no session, or none at all (nil), has nothing to end. A failed logout is logged: the session expires on its own.
func logout(src source.Source, log func(string)) {
	lo, ok := src.(interface{ Logout(context.Context) error })
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), logoutTimeout)
	defer cancel()
	if err := lo.Logout(ctx); err != nil {
		log(fmt.Sprintf("the vCenter session was not ended and will expire on its own: %v", err))
	}
}

// recordEngine is the engine that ends or releases an existing record. It has no vCenter, which neither needs; a Veeam
// record's engine has VBR, because its ledger may hold a publish that only VBR can withdraw.
//
// The source is the record's (atRecord). A Hyper-V or OpenShift record whose source is gone or at another address is
// ended without it, as one with no settings is; a Veeam record's needs it.
func (d Deps) recordEngine(rec store.Record, cloud vpc.Client) (Mover, error) {
	sd, _, srcErr := d.atRecord(rec.Plan, rec.Source)
	if rec.Plan.SourceKind() == plan.SourceHyperV {
		// the engine starts the VM again when a move the tool stopped it for is cancelled; without the settings it has no host
		// to do that with, and says so in the record instead
		var src *engine.HyperVSource
		if cfg, set, err := sources.HyperVConfig(sd.Getenv, sd.source); srcErr == nil && err == nil && set {
			src, _ = d.hypervSource(cfg)
		}
		return d.NewHyperVEngine(src, cloud, d.Store), nil
	}
	if rec.Plan.IsClassic() {
		// the engine puts the server back when a move the tool stopped it for is cancelled; without the settings it has no
		// account to do that with, and says so in the record instead
		var src *engine.ClassicSource
		if cfg, set, err := sources.ClassicConfig(sd.Getenv, sd.source); srcErr == nil && err == nil && set {
			src, _ = d.classicSource(cfg, rec.Plan.Target.Region)
		}
		return d.NewClassicEngine(src, cloud, d.Store), nil
	}
	if rec.Plan.SourceKind() == plan.SourceOCPV {
		// the engine deletes the export and starts the VM again when a move the tool stopped it for is cancelled; without the
		// settings it has no cluster to do that with, and says so in the record instead
		var src *engine.OCPVSource
		if cfg, set, err := sources.OCPVConfig(sd.Getenv, sd.source); srcErr == nil && err == nil && set {
			src, _ = d.ocpvSource(cfg)
		}
		return d.NewOCPVEngine(src, cloud, d.Store), nil
	}
	if rec.Plan.SourceKind() == plan.SourceOVA {
		return d.NewOVAEngine(cloud, d.Store), nil
	}
	if rec.Plan.SourceKind() != plan.SourceVeeam {
		return d.NewEngine(nil, cloud, d.Store), nil
	}
	if srcErr != nil {
		return nil, srcErr
	}
	bk, err := sd.backup("a Veeam move")
	if err != nil {
		return nil, err
	}
	return d.NewVeeamEngine(bk, cloud, d.Store), nil
}

// Release deletes what the move's ledger holds as kept after a move that fell back: its target volumes. The engine
// refuses a move that succeeded, because the new server is that move's result.
func (d Deps) Release(ctx context.Context, id string) error {
	rec, err := d.Store.LoadRecord(id)
	if err != nil {
		return err
	}
	cloud, err := d.vpcClient(rec.Plan.Target.Region)
	if err != nil {
		return err
	}
	mover, err := d.recordEngine(rec, cloud)
	if err != nil {
		return err
	}
	return mover.Release(ctx, id)
}

// KeepFailed moves the deletion time of a kept failed bare metal server to hours from now, up to 24 hours from its
// failure, and returns the record. Only the engine of a bare metal move keeps a server, so any other record is refused.
func (d Deps) KeepFailed(ctx context.Context, id string, hours int) (store.Record, error) {
	rec, err := d.Store.LoadRecord(id)
	if err != nil {
		return rec, err
	}
	cloud, err := d.vpcClient(rec.Plan.Target.Region)
	if err != nil {
		return rec, err
	}
	mover, err := d.recordEngine(rec, cloud)
	if err != nil {
		return rec, err
	}
	k, ok := mover.(interface {
		KeepFailed(ctx context.Context, id string, hours int) (store.Record, error)
	})
	if !ok {
		return rec, help.Errorf("bm-keep-not-kept", id)
	}
	return k.KeepFailed(ctx, id, hours)
}

// Swept is one kept failed server a sweep tried to delete: Err is nil when the release went through.
type Swept struct {
	ID  string
	Err error
}

// SweepKept deletes every kept failed bare metal server whose deletion time is not after now, by the same release a
// person asks for, and returns what it tried. The deletion times are in the records, so a v2vd that was stopped when
// a time came deletes the server on its next sweep. A server whose confirm passed is never due (engine.KeptDue).
func (d Deps) SweepKept(ctx context.Context, now time.Time) ([]Swept, error) {
	recs, err := d.Store.ListRecords()
	if err != nil {
		return nil, err
	}
	var out []Swept
	for _, rec := range recs {
		if engine.KeptDue(rec, now) {
			out = append(out, Swept{ID: rec.ID, Err: d.Release(ctx, rec.ID)})
		}
	}
	return out, nil
}

// ClosePublish records that the operator withdrew by hand the VBR publish of a Veeam move whose answer was lost, and
// finishes the move's tidy-up. by names the operator who confirmed it.
func (d Deps) ClosePublish(ctx context.Context, id, by string) error {
	rec, err := d.Store.LoadRecord(id)
	if err != nil {
		return err
	}
	cloud, err := d.vpcClient(rec.Plan.Target.Region)
	if err != nil {
		return err
	}
	mover, err := d.recordEngine(rec, cloud)
	if err != nil {
		return err
	}
	return mover.ClosePublish(ctx, id, by)
}

// V2vdPidPath is the file in the data directory that v2vd locks at start and writes its pid to; a process that
// finds it locked knows v2vd runs against this data directory.
func V2vdPidPath(dataDir string) string { return filepath.Join(dataDir, "v2vd.pid") }
