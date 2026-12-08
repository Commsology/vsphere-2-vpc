package vpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/platform-services-go-sdk/globalcatalogv1"
	"github.com/IBM/vpc-go-sdk/vpcv1"
	"github.com/gorilla/websocket"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// BareMetalDrives is a group of drives of one size on a bare metal profile.
type BareMetalDrives struct {
	Count     int
	SizeGB    int
	Interface string // nvme, sata or fcp
}

// BareMetalProfile is a bare metal server profile as the VPC API reports it. The tool reads drives from the API and
// never from IBM's pages, which disagree with it (D138).
type BareMetalProfile struct {
	Name     string
	Family   string
	Cores    int
	MemoryGB int
	// Boot is the profile's first disk entry, the drive the image is written to. The SDK does not mark a boot disk;
	// the first entry is the boot disk on every profile read so far (S-109 and the profile listing in the spec).
	Boot BareMetalDrives
	// Secondary are the other disk entries, the drives that data disks can go to.
	Secondary []BareMetalDrives
	// Zones are the zones of the region the profile is offered in. Capacity is a separate, changing answer.
	Zones []string
}

// BareMetalImage is a public image that can be ordered on a bare metal server.
type BareMetalImage struct {
	ID           string
	Name         string
	OS           string // the operating system name, such as ubuntu-24-04-amd64
	Family       string
	Vendor       string
	Version      string
	Architecture string
	Status       string
	// AllowedUse is the expression VPC gives for bare metal in allowed_use.bare_metal_server. An image whose
	// expression is the word false is not returned. An expression about enable_secure_boot is kept for the caller.
	AllowedUse string
}

// BareMetalSpec asks for a bare metal server.
type BareMetalSpec struct {
	Name    string
	Profile string
	// Image is an image id or name. Task 4 gives an id from BareMetalImages.
	Image string
	KeyID string
	// Placement names the zone, resource group, VPC and subnet. ReservedIPID is bound to the primary network
	// attachment's virtual network interface.
	Placement Placement
	// Tags are tried on the server's CRN after the order. A refusal does not fail the order.
	Tags []string
}

// BareMetalDisk is one drive of a server.
type BareMetalDisk struct {
	ID        string
	Name      string
	SizeGB    int
	Interface string
}

// BareMetalServer is a server as the engine needs to see it.
type BareMetalServer struct {
	ID      string
	Name    string
	Status  string
	CRN     string
	Profile string
	Zone    string
	// ResourceGroup is the name of the server's resource group.
	ResourceGroup     string
	PrimaryIP         string
	PrimaryIPID       string
	NetworkAttachID   string
	VirtualNetIfaceID string
	Disks             []BareMetalDisk
	// StatusReasons are VPC's status reasons as "code: message".
	StatusReasons []string
	// TagError is why the project tag was refused after an order, empty when it was attached or none was asked for.
	TagError string
}

// Price is an hourly price in US dollars read from the Global Catalog. An unreadable price is a value: Known is
// false and Why says why, so a plan can say the price is unknown without refusing.
type Price struct {
	USDPerHour float64
	Known      bool
	Why        string
}

// Reason is why the price is unknown, in a few plain words; it is never empty.
func (p Price) Reason() string {
	if p.Why == "" {
		return "the catalog lists no price for this profile"
	}
	return p.Why
}

// BareMetalLicenceLines is the Global Catalog line each licensed image system bills (finding S-109); a system not
// listed adds no licence line to the server's price.
var BareMetalLicenceLines = map[string]string{"rhel": "rhelOS"}

// BareMetalHourly is the hourly price of a server of the profile ordered with the image: the profile's, plus the
// image's licence line when it has one. It is not known when a part of it is not.
func BareMetalHourly(ctx context.Context, bm BareMetal, profile, imageSystem string) Price {
	total := bm.BareMetalProfilePrice(ctx, profile)
	if line := BareMetalLicenceLines[imageSystem]; line != "" {
		lp := bm.BareMetalLicencePrice(ctx, profile, line)
		total.USDPerHour += lp.USDPerHour
		if total.Known && !lp.Known {
			total.Why = lp.Why
		}
		total.Known = total.Known && lp.Known
	}
	return total
}

// BareMetal is what the engine needs from VPC for bare metal servers. It is a separate interface so that the fakes
// of Client keep working.
type BareMetal interface {
	BareMetalProfiles(ctx context.Context) ([]BareMetalProfile, error)
	// BareMetalCapacity names the profiles VPC says have capacity in a zone. The answer is informational and
	// allocates nothing.
	BareMetalCapacity(ctx context.Context, zone string) ([]string, error)
	// BareMetalImages lists the public, available images allowed on bare metal, paging past the first 100.
	BareMetalImages(ctx context.Context) ([]BareMetalImage, error)
	// CountBareMetalServers counts the servers the account has in the region.
	CountBareMetalServers(ctx context.Context) (int, error)

	CreateBareMetal(ctx context.Context, s BareMetalSpec) (BareMetalServer, error)
	GetBareMetal(ctx context.Context, id string) (BareMetalServer, error)
	FindBareMetal(ctx context.Context, name string) (string, bool, error)
	WaitBareMetalRunning(ctx context.Context, id string, timeout time.Duration) (BareMetalServer, error)
	// StopBareMetal stops the server hard and waits until it is stopped.
	StopBareMetal(ctx context.Context, id string, timeout time.Duration) error
	RestartBareMetal(ctx context.Context, id string) error
	// ReinitializeBareMetal writes an image to the stopped server again. It answers when VPC accepts the request;
	// the server's status shows the 11 to 13 minutes it takes.
	ReinitializeBareMetal(ctx context.Context, id, imageID, keyID string) error
	// DeleteBareMetal stops the server, then deletes it, retrying for 20 minutes. A server that is already gone is
	// not an error. A server that cannot be deleted in time is bm-delete-failed.
	DeleteBareMetal(ctx context.Context, id string) error
	WaitBareMetalGone(ctx context.Context, id string, timeout time.Duration) error
	// BareMetalConsole opens the serial console, types console 1 and Enter once at the controller's system> prompt,
	// and from then on only reads. force takes the console from another session.
	BareMetalConsole(ctx context.Context, id string, force bool) (*BareMetalConsoleSession, error)

	// BareMetalProfilePrice is the hourly price of a profile in the client's region.
	BareMetalProfilePrice(ctx context.Context, profile string) Price
	// BareMetalLicencePrice is the hourly price of an operating system licence line of the profile's catalog plan,
	// such as rhelOS (the metric part-is.image.rhelOS).
	BareMetalLicencePrice(ctx context.Context, profile, line string) Price
}

var _ BareMetal = (*SDKClient)(nil)

// bmDeleteTimeout is how long DeleteBareMetal retries.
var bmDeleteTimeout = 20 * time.Minute

func int64Val(v, def *int64) int {
	switch {
	case v != nil:
		return int(*v)
	case def != nil:
		return int(*def)
	}
	return 0
}

func driveGroups(p vpcv1.BareMetalServerProfile) []BareMetalDrives {
	var out []BareMetalDrives
	for _, d := range p.Disks {
		g := BareMetalDrives{Count: 1}
		if q, ok := d.Quantity.(*vpcv1.BareMetalServerProfileDiskQuantity); ok {
			g.Count = int64Val(q.Value, q.Default)
		}
		if s, ok := d.Size.(*vpcv1.BareMetalServerProfileDiskSize); ok {
			g.SizeGB = int64Val(s.Value, s.Default)
		}
		if d.SupportedInterfaceTypes != nil {
			g.Interface = deref(d.SupportedInterfaceTypes.Default)
		}
		out = append(out, g)
	}
	return out
}

func toBareMetalProfile(p vpcv1.BareMetalServerProfile) BareMetalProfile {
	out := BareMetalProfile{Name: deref(p.Name), Family: deref(p.Family)}
	if v, ok := p.CpuCoreCount.(*vpcv1.BareMetalServerProfileCpuCoreCount); ok {
		out.Cores = int64Val(v.Value, v.Default)
	}
	if v, ok := p.Memory.(*vpcv1.BareMetalServerProfileMemory); ok {
		out.MemoryGB = int64Val(v.Value, v.Default)
	}
	if g := driveGroups(p); len(g) > 0 {
		out.Boot, out.Secondary = g[0], g[1:]
	}
	for _, z := range p.Zones {
		out.Zones = append(out.Zones, deref(z.Name))
	}
	return out
}

// BareMetalProfiles lists every bare metal profile of the region with its cores, memory and drives.
func (c *SDKClient) BareMetalProfiles(ctx context.Context) ([]BareMetalProfile, error) {
	var out []BareMetalProfile
	var start *string
	for {
		page, resp, err := c.api.ListBareMetalServerProfilesWithContext(ctx, &vpcv1.ListBareMetalServerProfilesOptions{Start: start})
		if err != nil {
			return nil, apiErr("list bare metal profiles", err, resp)
		}
		for _, p := range page.Profiles {
			out = append(out, toBareMetalProfile(p))
		}
		if page.Next == nil {
			return out, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// BareMetalCapacity names the profiles that have capacity in a zone.
func (c *SDKClient) BareMetalCapacity(ctx context.Context, zone string) ([]string, error) {
	var out []string
	var start *string
	for {
		page, resp, err := c.api.ListBareMetalServerCapacitiesWithContext(ctx, &vpcv1.ListBareMetalServerCapacitiesOptions{ZoneName: &zone, Start: start})
		if err != nil {
			return nil, apiErr("list bare metal capacity in "+zone, err, resp)
		}
		for _, cp := range page.Capacities {
			if cp.Profile != nil {
				out = append(out, deref(cp.Profile.Name))
			}
		}
		if page.Next == nil {
			return out, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// BareMetalImages lists the public images that are available and allowed on bare metal.
func (c *SDKClient) BareMetalImages(ctx context.Context) ([]BareMetalImage, error) {
	var out []BareMetalImage
	var start *string
	for {
		page, resp, err := c.api.ListImagesWithContext(ctx, &vpcv1.ListImagesOptions{Visibility: str("public"), Limit: i64(100), Start: start})
		if err != nil {
			return nil, apiErr("list images", err, resp)
		}
		for _, im := range page.Images {
			if deref(im.Status) != "available" || im.AllowedUse == nil || strings.TrimSpace(deref(im.AllowedUse.BareMetalServer)) == "false" {
				continue
			}
			b := BareMetalImage{ID: deref(im.ID), Name: deref(im.Name), Status: deref(im.Status), AllowedUse: deref(im.AllowedUse.BareMetalServer)}
			if os := im.OperatingSystem; os != nil {
				b.OS, b.Family, b.Vendor, b.Version, b.Architecture = deref(os.Name), deref(os.Family), deref(os.Vendor), deref(os.Version), deref(os.Architecture)
			}
			out = append(out, b)
		}
		if page.Next == nil {
			return out, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// CountBareMetalServers counts the bare metal servers of the account in the region.
func (c *SDKClient) CountBareMetalServers(ctx context.Context) (int, error) {
	n := 0
	var start *string
	for {
		page, resp, err := c.api.ListBareMetalServersWithContext(ctx, &vpcv1.ListBareMetalServersOptions{Start: start})
		if err != nil {
			return 0, apiErr("list bare metal servers", err, resp)
		}
		n += len(page.BareMetalServers)
		if page.Next == nil {
			return n, nil
		}
		start = nextStart(page.Next.Href)
	}
}

func toBareMetalServer(s *vpcv1.BareMetalServer) BareMetalServer {
	out := BareMetalServer{ID: deref(s.ID), Name: deref(s.Name), Status: deref(s.Status), CRN: deref(s.CRN)}
	if s.Profile != nil {
		out.Profile = deref(s.Profile.Name)
	}
	if s.Zone != nil {
		out.Zone = deref(s.Zone.Name)
	}
	if s.ResourceGroup != nil {
		out.ResourceGroup = deref(s.ResourceGroup.Name)
	}
	if a := s.PrimaryNetworkAttachment; a != nil {
		out.NetworkAttachID = deref(a.ID)
		if a.PrimaryIP != nil {
			out.PrimaryIP, out.PrimaryIPID = deref(a.PrimaryIP.Address), deref(a.PrimaryIP.ID)
		}
		if a.VirtualNetworkInterface != nil {
			out.VirtualNetIfaceID = deref(a.VirtualNetworkInterface.ID)
		}
	}
	for _, d := range s.Disks {
		bd := BareMetalDisk{ID: deref(d.ID), Name: deref(d.Name), Interface: deref(d.InterfaceType)}
		if d.Size != nil {
			bd.SizeGB = int(*d.Size)
		}
		out.Disks = append(out.Disks, bd)
	}
	for _, r := range s.StatusReasons {
		out.StatusReasons = append(out.StatusReasons, deref(r.Code)+": "+deref(r.Message))
	}
	return out
}

// CreateBareMetal orders a server with no floating IP. The reserved address is bound to the virtual network
// interface of its primary network attachment. After the order it tries the tags on the server's CRN; a refusal is
// returned in TagError and does not fail the order (D135).
func (c *SDKClient) CreateBareMetal(ctx context.Context, s BareMetalSpec) (BareMetalServer, error) {
	vpcid, err := c.vpcID(ctx, s.Placement.VPC)
	if err != nil {
		return BareMetalServer{}, err
	}
	rg, err := c.resourceGroupID(ctx, s.Placement)
	if err != nil {
		return BareMetalServer{}, err
	}
	img, err := c.imageID(ctx, s.Image)
	if err != nil {
		return BareMetalServer{}, err
	}
	sn, err := c.subnetID(ctx, s.Placement)
	if err != nil {
		return BareMetalServer{}, err
	}
	sgs, err := c.securityGroupIDs(ctx, s.Placement)
	if err != nil {
		return BareMetalServer{}, err
	}
	vni := &vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterfaceVirtualNetworkInterfacePrototypeBareMetalServerNetworkAttachmentContext{
		Subnet: &vpcv1.SubnetIdentityByID{ID: &sn}, SecurityGroups: sgs,
	}
	if s.Placement.ReservedIPID != "" {
		vni.PrimaryIP = &vpcv1.VirtualNetworkInterfacePrimaryIPPrototypeReservedIPIdentityVirtualNetworkInterfacePrimaryIPContextByID{ID: &s.Placement.ReservedIPID}
	}
	proto := &vpcv1.BareMetalServerPrototypeBareMetalServerByNetworkAttachment{
		Name:          &s.Name,
		Profile:       &vpcv1.BareMetalServerProfileIdentityByName{Name: &s.Profile},
		Zone:          &vpcv1.ZoneIdentityByName{Name: &s.Placement.Zone},
		VPC:           &vpcv1.VPCIdentityByID{ID: &vpcid},
		ResourceGroup: &vpcv1.ResourceGroupIdentityByID{ID: &rg},
		Initialization: &vpcv1.BareMetalServerInitializationPrototype{
			Image: &vpcv1.ImageIdentityByID{ID: &img},
			Keys:  []vpcv1.KeyIdentityIntf{&vpcv1.KeyIdentityByID{ID: &s.KeyID}},
		},
		PrimaryNetworkAttachment: &vpcv1.BareMetalServerPrimaryNetworkAttachmentPrototype{
			InterfaceType:           str(vpcv1.BareMetalServerPrimaryNetworkAttachmentPrototypeInterfaceTypePciConst),
			VirtualNetworkInterface: vni,
		},
	}
	srv, resp, err := c.api.CreateBareMetalServerWithContext(ctx, &vpcv1.CreateBareMetalServerOptions{BareMetalServerPrototype: proto})
	if err != nil {
		return BareMetalServer{}, apiErr("create bare metal server "+s.Name, err, resp)
	}
	out := toBareMetalServer(srv)
	if len(s.Tags) > 0 && out.CRN != "" {
		if err := c.Tag(ctx, []string{out.CRN}, s.Tags); err != nil {
			out.TagError = err.Error()
		}
	}
	return out, nil
}

func (c *SDKClient) getBareMetal(ctx context.Context, id string) (*vpcv1.BareMetalServer, *core.DetailedResponse, error) {
	return c.api.GetBareMetalServerWithContext(ctx, &vpcv1.GetBareMetalServerOptions{ID: &id})
}

// ErrBareMetalNotFound is what GetBareMetal returns, wrapped, when VPC has no such server.
var ErrBareMetalNotFound = errors.New("no such bare metal server")

// GetBareMetal reads a server.
func (c *SDKClient) GetBareMetal(ctx context.Context, id string) (BareMetalServer, error) {
	s, resp, err := c.getBareMetal(ctx, id)
	if err != nil {
		if isNotFound(resp) {
			return BareMetalServer{}, fmt.Errorf("read bare metal server %s: %w", id, ErrBareMetalNotFound)
		}
		return BareMetalServer{}, apiErr("read bare metal server "+id, err, resp)
	}
	return toBareMetalServer(s), nil
}

// ResolveBareMetal reads the server that ref names, a name or an id: by name first, then by id. It says false for a
// server VPC does not have, and an error for any other failure.
func ResolveBareMetal(ctx context.Context, bm BareMetal, ref string) (BareMetalServer, bool, error) {
	id, found, err := bm.FindBareMetal(ctx, ref)
	if err != nil {
		return BareMetalServer{}, false, err
	}
	if !found {
		id = ref
	}
	s, err := bm.GetBareMetal(ctx, id)
	switch {
	case errors.Is(err, ErrBareMetalNotFound):
		return BareMetalServer{}, false, nil
	case err != nil:
		return BareMetalServer{}, false, err
	}
	return s, true, nil
}

// FindBareMetal looks a server up by name.
func (c *SDKClient) FindBareMetal(ctx context.Context, name string) (string, bool, error) {
	var start *string
	for {
		page, resp, err := c.api.ListBareMetalServersWithContext(ctx, &vpcv1.ListBareMetalServersOptions{Name: &name, Start: start})
		if err != nil {
			return "", false, apiErr("list bare metal servers", err, resp)
		}
		for _, s := range page.BareMetalServers {
			if deref(s.Name) == name {
				return deref(s.ID), true, nil
			}
		}
		if page.Next == nil {
			return "", false, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// WaitBareMetalRunning waits until the server is running. A failed server is an error that gives VPC's reasons.
func (c *SDKClient) WaitBareMetalRunning(ctx context.Context, id string, timeout time.Duration) (BareMetalServer, error) {
	var last BareMetalServer
	err := WaitFor(ctx, timeout, c.PollInterval, "bare metal server "+id+" to be running", func() (bool, error) {
		s, err := c.GetBareMetal(ctx, id)
		if err != nil {
			return false, err
		}
		last = s
		if s.Status == "failed" {
			return false, fmt.Errorf("bare metal server %s went to the failed state (%s)", id, strings.Join(s.StatusReasons, "; "))
		}
		return s.Status == "running", nil
	})
	return last, err
}

func (c *SDKClient) stopRequest(ctx context.Context, id string) (*core.DetailedResponse, error) {
	resp, err := c.api.StopBareMetalServerWithContext(ctx, &vpcv1.StopBareMetalServerOptions{ID: &id, Type: str(vpcv1.StopBareMetalServerOptionsTypeHardConst)})
	if err != nil {
		return resp, apiErr("stop bare metal server "+id, err, resp)
	}
	return resp, nil
}

// StopBareMetal stops a server hard and waits until its status is stopped. A server that is already stopped or
// stopping is not asked to stop again: VPC refuses that with server_status_conflict (#413).
func (c *SDKClient) StopBareMetal(ctx context.Context, id string, timeout time.Duration) error {
	cur, err := c.GetBareMetal(ctx, id)
	if err != nil {
		return err
	}
	if cur.Status != "stopped" && cur.Status != "stopping" {
		if _, err := c.stopRequest(ctx, id); err != nil {
			return err
		}
	}
	return WaitFor(ctx, timeout, c.PollInterval, "bare metal server "+id+" to be stopped", func() (bool, error) {
		s, err := c.GetBareMetal(ctx, id)
		if err != nil {
			return false, err
		}
		return s.Status == "stopped", nil
	})
}

// RestartBareMetal asks VPC to restart a server.
func (c *SDKClient) RestartBareMetal(ctx context.Context, id string) error {
	resp, err := c.api.RestartBareMetalServerWithContext(ctx, &vpcv1.RestartBareMetalServerOptions{ID: &id})
	if err != nil {
		return apiErr("restart bare metal server "+id, err, resp)
	}
	return nil
}

// ReinitializeBareMetal writes an image onto the stopped server again, which wipes its boot drive and keeps its
// address.
func (c *SDKClient) ReinitializeBareMetal(ctx context.Context, id, imageID, keyID string) error {
	_, resp, err := c.api.ReplaceBareMetalServerInitializationWithContext(ctx, &vpcv1.ReplaceBareMetalServerInitializationOptions{
		ID:    &id,
		Image: &vpcv1.ImageIdentityByID{ID: &imageID},
		Keys:  []vpcv1.KeyIdentityIntf{&vpcv1.KeyIdentityByID{ID: &keyID}},
	})
	if err != nil {
		return apiErr("reinitialize bare metal server "+id, err, resp)
	}
	return nil
}

// DeleteBareMetal stops a server and deletes it, retrying for bmDeleteTimeout. VPC refuses to delete a server that
// is not stopped, so a running server is stopped first. A server that is already gone is not an error.
func (c *SDKClient) DeleteBareMetal(ctx context.Context, id string) error {
	deadline := time.Now().Add(bmDeleteTimeout)
	name := id
	var last error
	for {
		s, resp, err := c.getBareMetal(ctx, id)
		switch {
		case isNotFound(resp):
			return nil
		case err != nil:
			last = apiErr("read bare metal server "+id, err, resp)
		default:
			if n := deref(s.Name); n != "" {
				name = n
			}
			switch deref(s.Status) {
			case "deleting":
				return nil
			case "stopped", "failed":
				// VPC accepts a delete of a failed server at once; it never becomes stopped (#408).
				dresp, derr := c.api.DeleteBareMetalServerWithContext(ctx, &vpcv1.DeleteBareMetalServerOptions{ID: &id})
				if derr == nil || isNotFound(dresp) {
					return nil
				}
				last = apiErr("delete bare metal server "+id, derr, dresp)
			case "stopping":
			default:
				if _, serr := c.stopRequest(ctx, id); serr != nil {
					last = serr
				}
			}
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if time.Now().After(deadline) {
			return help.Errorf("bm-delete-failed", name, id, bmDeleteTimeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.PollInterval):
		}
	}
}

// WaitBareMetalGone waits until the server no longer exists.
func (c *SDKClient) WaitBareMetalGone(ctx context.Context, id string, timeout time.Duration) error {
	return WaitFor(ctx, timeout, c.PollInterval, "bare metal server "+id+" to be deleted", func() (bool, error) {
		_, resp, err := c.getBareMetal(ctx, id)
		if isNotFound(resp) {
			return true, nil
		}
		if err != nil {
			return false, apiErr("read bare metal server "+id, err, resp)
		}
		return false, nil
	})
}

// BareMetalConsoleSession is an open serial console of a bare metal server. It reads in the background and keeps
// the last ConsoleKeepBytes of the output. It typed `console 1` and Enter once, when the controller's prompt
// appeared, and types nothing else.
type BareMetalConsoleSession struct {
	conn *websocket.Conn
	mu   sync.Mutex
	out  tailBuffer
	done chan struct{}
	once sync.Once
}

const (
	controllerPrompt = "system>"
	controllerSwitch = "console 1\r"
)

// BareMetalConsole opens the serial console of a bare metal server and holds it until Close. The management
// controller answers with its system> prompt; the session types console 1 and Enter there once, which switches the
// console to the host's serial port, and from then on only reads.
func (c *SDKClient) BareMetalConsole(ctx context.Context, id string, force bool) (*BareMetalConsoleSession, error) {
	tok, resp, err := c.api.CreateBareMetalServerConsoleAccessTokenWithContext(ctx, &vpcv1.CreateBareMetalServerConsoleAccessTokenOptions{
		BareMetalServerID: &id, ConsoleType: str(vpcv1.CreateBareMetalServerConsoleAccessTokenOptionsConsoleTypeSerialConst), Force: boolp(force),
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return nil, fmt.Errorf("open the serial console: %w", ErrConsoleInUse)
		}
		return nil, apiErr("open the serial console", err, resp)
	}
	if tok.Href == nil {
		return nil, fmt.Errorf("open the serial console: VPC returned no address")
	}
	conn, wsResp, err := websocket.DefaultDialer.DialContext(ctx, *tok.Href, nil)
	if err != nil {
		if wsResp != nil && wsResp.StatusCode == http.StatusConflict {
			return nil, fmt.Errorf("connect to the serial console: %w", ErrConsoleInUse)
		}
		return nil, fmt.Errorf("connect to the serial console: %w", err)
	}
	conn.SetReadLimit(maxConsoleMessage)
	s := &BareMetalConsoleSession{conn: conn, out: tailBuffer{max: ConsoleKeepBytes}, done: make(chan struct{})}
	go s.read()
	return s, nil
}

func (s *BareMetalConsoleSession) read() {
	defer close(s.done)
	typed := false
	for {
		_, msg, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.out.Write(msg)
		// the prompt may arrive in two messages, so look at the end of what is kept, wide enough to span the join
		w := len(msg) + len(controllerPrompt) - 1
		if w > len(s.out.buf) {
			w = len(s.out.buf)
		}
		seen := bytes.Contains(s.out.buf[len(s.out.buf)-w:], []byte(controllerPrompt))
		s.mu.Unlock()
		if seen && !typed {
			typed = true
			_ = s.conn.WriteMessage(websocket.BinaryMessage, []byte(controllerSwitch))
		}
	}
}

// BareMetalConsoleTail is a read of a bare metal server's serial console for a person: it opens the console without
// taking it from another session (ErrConsoleInUse when one holds it), listens for the given time or until ctx ends,
// closes it and returns the last max bytes of the output (all of it when max is 0). It types console 1 once at the
// controller prompt and nothing else.
func (c *SDKClient) BareMetalConsoleTail(ctx context.Context, id string, listen time.Duration, max int) (string, error) {
	s, err := c.BareMetalConsole(ctx, id, false)
	if err != nil {
		return "", err
	}
	defer s.Close()
	select {
	case <-ctx.Done():
	case <-time.After(listen):
	}
	out := s.Output()
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out, nil
}

// Output is the last part of what the console printed, with terminal escape sequences left in.
func (s *BareMetalConsoleSession) Output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.String()
}

// Ended says that the connection is closed, by Close or by the controller, which drops a session when the host
// power-cycles.
func (s *BareMetalConsoleSession) Ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Close ends the session, which frees the console for another.
func (s *BareMetalConsoleSession) Close() {
	s.once.Do(func() {
		_ = s.conn.Close()
		<-s.done
	})
}

func (c *SDKClient) catalog() (*globalcatalogv1.GlobalCatalogV1, error) {
	return globalcatalogv1.NewGlobalCatalogV1(&globalcatalogv1.GlobalCatalogV1Options{URL: c.catalogURL, Authenticator: &core.NoAuthAuthenticator{}})
}

// catalogChildren lists every child of a catalog entry, paging.
func catalogChildren(ctx context.Context, cat *globalcatalogv1.GlobalCatalogV1, id string) ([]globalcatalogv1.CatalogEntry, error) {
	var out []globalcatalogv1.CatalogEntry
	const limit = 200
	for offset := int64(0); ; offset += limit {
		page, resp, err := cat.GetChildObjectsWithContext(ctx, &globalcatalogv1.GetChildObjectsOptions{ID: &id, Kind: str("*"), Offset: i64(int(offset)), Limit: i64(limit)})
		if err != nil {
			return nil, apiErr("read the Global Catalog entries under "+id, err, resp)
		}
		out = append(out, page.Resources...)
		if len(page.Resources) < limit {
			return out, nil
		}
	}
}

// usdPerHour reads the USA/USD price of a metric, divided by its charge unit quantity.
func usdPerHour(m globalcatalogv1.Metrics) (float64, bool) {
	for _, a := range m.Amounts {
		if deref(a.Country) == "USA" && deref(a.Currency) == "USD" && len(a.Prices) > 0 && a.Prices[0].Price != nil {
			qty := 1.0
			if m.ChargeUnitQuantity != nil && *m.ChargeUnitQuantity > 0 {
				qty = float64(*m.ChargeUnitQuantity)
			}
			return *a.Prices[0].Price / qty, true
		}
	}
	return 0, false
}

// bmCatalogPrice finds a metric of the profile's plan in the region's deployment of the Global Catalog service
// is.bare-metal-server. The profile's own price is the metric part-is.<profile>; licence lines are other metrics of
// the same pricing, such as part-is.image.rhelOS. Matching is exact, because a shorter profile name is a prefix of a
// longer one.
func (c *SDKClient) bmCatalogPrice(ctx context.Context, profile, metricID string) Price {
	noPrice := "the catalog lists no price for this profile in " + c.region
	if line, ok := strings.CutPrefix(metricID, "part-is.image."); ok {
		noPrice = "the catalog lists no price for the " + line + " licence in " + c.region
	}
	// unknown keeps the reason short: the raw catalog or HTTP text goes to the log, never into a price.
	unknown := func(why string, err error, resp *core.DetailedResponse) Price {
		if err != nil {
			log.Printf("Global Catalog price of %s (%s): %v", profile, metricID, apiErr("read the Global Catalog", err, resp))
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				why = noPrice
			}
		}
		return Price{Why: why}
	}
	const unreadable = "the catalog could not be read"
	cat, err := c.catalog()
	if err != nil {
		return unknown(unreadable, err, nil)
	}
	plans, err := catalogChildren(ctx, cat, "is.bare-metal-server")
	if err != nil {
		return unknown(unreadable, err, nil)
	}
	planID := ""
	for _, p := range plans {
		if deref(p.Name) == profile {
			planID = deref(p.ID)
			break
		}
	}
	if planID == "" {
		return Price{Why: noPrice}
	}
	deps, err := catalogChildren(ctx, cat, planID)
	if err != nil {
		return unknown(unreadable, err, nil)
	}
	region := strings.ToLower(c.region)
	for _, d := range deps {
		if !strings.Contains(strings.ToLower(deref(d.Name)), region) {
			continue
		}
		pr, resp, err := cat.GetPricingWithContext(ctx, &globalcatalogv1.GetPricingOptions{ID: d.ID})
		if err != nil {
			return unknown(unreadable, err, resp)
		}
		for _, m := range pr.Metrics {
			if deref(m.MetricID) == metricID || deref(m.PartRef) == metricID {
				if v, ok := usdPerHour(m); ok {
					return Price{USDPerHour: v, Known: true}
				}
			}
		}
	}
	return Price{Why: noPrice}
}

// BareMetalProfilePrice is the profile's price per server-hour in the client's region.
func (c *SDKClient) BareMetalProfilePrice(ctx context.Context, profile string) Price {
	return c.bmCatalogPrice(ctx, profile, "part-is."+profile)
}

// BareMetalLicencePrice is the price per hour of an operating system licence line, such as rhelOS.
func (c *SDKClient) BareMetalLicencePrice(ctx context.Context, profile, line string) Price {
	return c.bmCatalogPrice(ctx, profile, "part-is.image."+line)
}

// NotOurs says why a server is not one this tool made, or "" when it is: its name starts with v2v- and it is in
// the plan's resource group. The project tag is not asked for, because VPC refuses tags on bare metal servers (S-286,
// D135), so a server this tool made never carries it.
func NotOurs(s BareMetalServer, resourceGroup string) string {
	var why []string
	if !strings.HasPrefix(s.Name, "v2v-") {
		why = append(why, "does not have a name that starts with v2v-")
	}
	if s.ResourceGroup != resourceGroup {
		group := s.ResourceGroup
		if group == "" {
			group = "no resource group the tool can read"
		}
		why = append(why, "is in resource group "+group+", not the plan's "+resourceGroup)
	}
	if len(why) == 0 {
		return ""
	}
	return "was not made by this tool: it " + strings.Join(why, " and it ")
}
