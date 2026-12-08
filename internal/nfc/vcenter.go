package nfc

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// VCenterConfig says how to reach and log in to vCenter.
type VCenterConfig struct {
	// URL is vCenter's SDK address, for example https://vcenter.example/sdk.
	URL      string
	User     string
	Password string
	// Thumbprint pins vCenter's certificate by its SHA-1 or SHA-256, in hex
	// with or without colons. Empty means the certificate must chain to a
	// root this machine trusts. There is no setting that trusts any
	// certificate.
	Thumbprint string
	// KeepAliveEvery is how often an idle session asks vCenter for the time, so that
	// vCenter does not end it while a copy reads a disk for hours without another call.
	// Zero means every five minutes, well inside vCenter's default 30-minute timeout.
	KeepAliveEvery time.Duration
}

const defaultKeepAliveEvery = 5 * time.Minute

// String prints the config without the password, and without any user
// information written into the URL.
func (c VCenterConfig) String() string {
	return fmt.Sprintf("{URL:%s User:%s Password:%s Thumbprint:%s}", redactURL(c.URL), c.User, redactedIfSet(c.Password), c.Thumbprint)
}

// GoString is String, so that %#v does not print the password either.
func (c VCenterConfig) GoString() string { return "nfc.VCenterConfig" + c.String() }

func redactedIfSet(s string) string {
	if s == "" {
		return ""
	}
	return "xxxxx"
}

// redactURL removes user information from an address. An address that does not
// parse, or has no host, is not echoed at all, because any part of it might be a password.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if scheme, _, found := strings.Cut(raw, "://"); found && !strings.ContainsAny(scheme, "/@:") {
			return scheme + "://[unparseable URL]"
		}
		return "[unparseable URL]"
	}
	if strings.Contains(u.Path+u.Opaque+u.RawQuery+u.Fragment, "@") || (u.User == nil && strings.Contains(raw, "@")) {
		return u.Scheme + "://[unparseable URL]"
	}
	if u.User != nil {
		u.User = url.User("xxxxx")
	}
	return u.String()
}

// VCenter is a logged-in vCenter session. It hands out NFC tickets and says
// which file holds a disk as it was at a snapshot.
type VCenter struct {
	cfg    VCenterConfig
	client *vim25.Client

	mu sync.Mutex // serialises logging in again
}

// Client is the logged-in vCenter session, for calls that are not NFC's. A
// session lost and logged in again stays the same client.
func (v *VCenter) Client() *vim25.Client { return v.client }

// DiskFile is a disk as it was when a snapshot was taken.
type DiskFile struct {
	// Path is the datastore path NFC opens, from the snapshot's own device
	// list. It is never built from a naming pattern.
	Path string
	// Size is the disk's capacity in bytes at the snapshot.
	Size int64
}

// Login logs in to vCenter.
func Login(ctx context.Context, cfg VCenterConfig) (*VCenter, error) {
	u, err := soap.ParseURL(cfg.URL)
	if err != nil {
		// url.Error repeats the whole address, password included, so only
		// the reason is kept.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("nfc: vCenter URL %s: %w", redactURL(cfg.URL), err)
	}
	if u == nil {
		return nil, errors.New("nfc: vCenter URL is empty")
	}
	u.User = nil
	sc := soap.NewClient(u, false)
	if cfg.Thumbprint != "" {
		sc.SetThumbprint(u.Host, normaliseThumbprint(cfg.Thumbprint))
	}
	c, err := vim25.NewClient(ctx, sc)
	if err != nil {
		return nil, fmt.Errorf("nfc: connect to vCenter %s: %w", u.Host, err)
	}
	every := cfg.KeepAliveEvery
	if every <= 0 {
		every = defaultKeepAliveEvery
	}
	c.RoundTripper = session.KeepAlive(c.RoundTripper, every)
	v := &VCenter{cfg: cfg, client: c}
	if err := v.login(ctx); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *VCenter) login(ctx context.Context) error {
	if err := session.NewManager(v.client).Login(ctx, url.UserPassword(v.cfg.User, v.cfg.Password)); err != nil {
		return fmt.Errorf("nfc: log in to vCenter as %s: %w", v.cfg.User, err)
	}
	return nil
}

// Logout ends the vCenter session.
func (v *VCenter) Logout(ctx context.Context) error {
	return session.NewManager(v.client).Logout(ctx)
}

// normaliseThumbprint writes a thumbprint the way govmomi compares it:
// upper-case hex pairs joined by colons.
func normaliseThumbprint(s string) string {
	h := strings.ToUpper(strings.ReplaceAll(s, ":", ""))
	var pairs []string
	for i := 0; i+1 < len(h); i += 2 {
		pairs = append(pairs, h[i:i+2])
	}
	return strings.Join(pairs, ":")
}

// DiskAtSnapshot says which file holds disk diskKey (VirtualDisk.key, 2000 for
// the first disk) as it was at the snapshot, and how big it was. It reads the
// snapshot's own device list, as CDI and forklift do, because the VM's current
// list names the file the VM writes to now.
func (v *VCenter) DiskAtSnapshot(ctx context.Context, vm, snapshot string, diskKey int32) (DiskFile, error) {
	var s mo.VirtualMachineSnapshot
	ref := types.ManagedObjectReference{Type: "VirtualMachineSnapshot", Value: snapshot}
	if err := property.DefaultCollector(v.client).RetrieveOne(ctx, ref, []string{"vm", "config.hardware.device"}, &s); err != nil {
		return DiskFile{}, fmt.Errorf("nfc: read snapshot %s: %w", snapshot, err)
	}
	if s.Vm.Value != vm {
		return DiskFile{}, fmt.Errorf("nfc: snapshot %s belongs to %s, not %s", snapshot, s.Vm.Value, vm)
	}
	for _, d := range s.Config.Hardware.Device {
		disk, ok := d.(*types.VirtualDisk)
		if !ok || disk.Key != diskKey {
			continue
		}
		b, ok := disk.Backing.(types.BaseVirtualDeviceFileBackingInfo)
		if !ok {
			return DiskFile{}, fmt.Errorf("nfc: disk %d at snapshot %s is not backed by a file", diskKey, snapshot)
		}
		size := disk.CapacityInBytes
		if size == 0 {
			size = disk.CapacityInKB * 1024
		}
		return DiskFile{Path: b.GetVirtualDeviceFileBackingInfo().FileName, Size: size}, nil
	}
	return DiskFile{}, fmt.Errorf("nfc: snapshot %s has no disk with key %d", snapshot, diskKey)
}

// Tickets returns a TicketSource that asks vCenter for a new NFC ticket for vm
// each time. The call is NfcGetVmFiles on the NfcService object "nfcService",
// which VDDK uses for read-only opens (nfc_auth.md, "Stage 2"). It is missing
// from the public WSDL, so the request is written out here.
func (v *VCenter) Tickets(vm string) TicketSource {
	return TicketFunc(func(ctx context.Context) (Ticket, error) {
		t, err := v.ticket(ctx, vm)
		if err != nil && notAuthenticated(err) {
			if lerr := v.relogin(ctx); lerr != nil {
				return Ticket{}, lerr
			}
			t, err = v.ticket(ctx, vm)
		}
		return t, err
	})
}

func (v *VCenter) relogin(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.login(ctx)
}

// notAuthenticated reports whether vCenter refused the call because the
// session is gone.
func notAuthenticated(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if soap.IsSoapFault(err) {
			_, ok := soap.ToSoapFault(err).VimFault().(types.NotAuthenticated)
			return ok
		}
	}
	return false
}

type nfcGetVMFilesRequest struct {
	This types.ManagedObjectReference `xml:"_this"`
	VM   types.ManagedObjectReference `xml:"vm"`
}

type nfcGetVMFilesResponse struct {
	Returnval types.HostServiceTicket `xml:"returnval"`
}

type nfcGetVMFilesBody struct {
	Req    *nfcGetVMFilesRequest  `xml:"urn:vim25 NfcGetVmFiles,omitempty"`
	Res    *nfcGetVMFilesResponse `xml:"urn:vim25 NfcGetVmFilesResponse,omitempty"`
	Fault_ *soap.Fault            `xml:"http://schemas.xmlsoap.org/soap/envelope/ Fault,omitempty"`
}

func (b *nfcGetVMFilesBody) Fault() *soap.Fault { return b.Fault_ }

func (v *VCenter) ticket(ctx context.Context, vm string) (Ticket, error) {
	body := nfcGetVMFilesBody{Req: &nfcGetVMFilesRequest{
		This: types.ManagedObjectReference{Type: "NfcService", Value: "nfcService"},
		VM:   types.ManagedObjectReference{Type: "VirtualMachine", Value: vm},
	}}
	if err := v.client.RoundTrip(ctx, &body, &body); err != nil {
		return Ticket{}, fmt.Errorf("nfc: NfcGetVmFiles for %s: %w", vm, err)
	}
	if body.Res == nil {
		return Ticket{}, errors.New("nfc: NfcGetVmFiles returned no ticket")
	}
	r := body.Res.Returnval
	t := Ticket{Host: r.Host, Port: int(r.Port), SessionID: r.SessionId, SSLThumbprint: r.SslThumbprint, Service: r.Service}
	if t.Port == 0 {
		t.Port = 902
	}
	if t.Host == "" || t.SessionID == "" || t.Service == "" {
		return Ticket{}, fmt.Errorf("nfc: NfcGetVmFiles returned an incomplete ticket (host %q, service %q)", t.Host, t.Service)
	}
	return t, nil
}

// OpenAtSnapshot opens disk diskKey of vm as it was at snapshot, read-only.
// cfg's Tickets, Path and Size are filled in from vCenter; its other fields
// are used as given.
func (v *VCenter) OpenAtSnapshot(ctx context.Context, vm, snapshot string, diskKey int32, cfg Config) (*Disk, error) {
	f, err := v.DiskAtSnapshot(ctx, vm, snapshot, diskKey)
	if err != nil {
		return nil, err
	}
	cfg.Tickets, cfg.Path, cfg.Size = v.Tickets(vm), f.Path, f.Size
	return Open(ctx, cfg)
}
