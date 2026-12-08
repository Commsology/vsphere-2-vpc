// Copied from veeam-vpc-restore@14e0e58 internal/vpc/sdk.go; changed: none.

package vpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/platform-services-go-sdk/globaltaggingv1"
	"github.com/IBM/vpc-go-sdk/vpcv1"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// SDKClient is the real Client, over the IBM VPC Go SDK.
type SDKClient struct {
	api    *vpcv1.VpcV1
	region string
	// PollInterval is the wait between status polls.
	PollInterval time.Duration

	// vnc is how TypeAtVNC types; the zero value takes the defaults.
	vnc VNCType

	// tagURL is the Global Tagging API address; empty means the public one.
	tagURL string
	// catalogURL is the Global Catalog address; empty means the public one.
	catalogURL string
	auth       core.Authenticator

	mu    sync.Mutex
	cache map[string]string // resolved names: "vpc:<name>", "subnet:<vpc>/<name>", ...
	rg    map[string]string // resource group name to id, learned from the VPC
}

// APIURL is the VPC API address of a region: the public one, or the private one that a VPC with no internet reaches.
func APIURL(region string, private bool) string {
	if private {
		return fmt.Sprintf("https://%s.private.iaas.cloud.ibm.com/v1", region)
	}
	return fmt.Sprintf("https://%s.iaas.cloud.ibm.com/v1", region)
}

// Endpoints say which IBM Cloud addresses a client calls. The zero value is the public ones.
type Endpoints struct {
	// Private selects the private VPC API address.
	Private bool
	// IAMURL is where the API key is exchanged for a token; empty means the public IAM address.
	IAMURL string
}

// NewSDKClient builds a client for one region from an IBM Cloud API key.
func NewSDKClient(apiKey, region string, ep Endpoints) (*SDKClient, error) {
	if apiKey == "" {
		return nil, errors.New("IBM Cloud API key is empty: set IBMCLOUD_API_KEY")
	}
	if region == "" {
		return nil, errors.New("region is empty")
	}
	c, err := newSDKClientAt(APIURL(region, ep.Private), region, &core.IamAuthenticator{ApiKey: apiKey, URL: ep.IAMURL})
	// The private Global Tagging name resolves in a VPC only through a virtual private endpoint gateway for it, which
	// the Terraform module makes with private_only (docs/guide/install-without-internet.md, Step 2, for a hand install).
	if err == nil && ep.Private {
		c.tagURL = "https://tags.private.global-search-tagging.cloud.ibm.com"
	}
	return c, err
}

func newSDKClientAt(url, region string, auth core.Authenticator) (*SDKClient, error) {
	api, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{URL: url, Authenticator: auth})
	if err != nil {
		return nil, err
	}
	return &SDKClient{api: api, auth: auth, region: region, PollInterval: 5 * time.Second, cache: map[string]string{}, rg: map[string]string{}}, nil
}

var _ Client = (*SDKClient)(nil)

func str(s string) *string { return &s }
func i64(n int) *int64     { v := int64(n); return &v }
func boolp(b bool) *bool   { return &b }

// optI64 is nil for 0, so a field left unset is not sent.
func optI64(n int) *int64 {
	if n == 0 {
		return nil
	}
	return i64(n)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ReserveIP reserves an address in the subnet. A reserved IP that already has this name and address is returned
// as it is, so a move that crashed between the call and saving the id can ask again.
func (c *SDKClient) ReserveIP(ctx context.Context, p Placement, name, address string) (string, error) {
	sn, err := c.subnetID(ctx, p)
	if err != nil {
		return "", err
	}
	var start *string
	for {
		page, resp, err := c.api.ListSubnetReservedIpsWithContext(ctx, &vpcv1.ListSubnetReservedIpsOptions{SubnetID: &sn, Start: start})
		if err != nil {
			return "", apiErr("list reserved IPs", err, resp)
		}
		for _, r := range page.ReservedIps {
			switch {
			case deref(r.Name) == name && deref(r.Address) == address:
				return deref(r.ID), nil
			case deref(r.Name) == name || deref(r.Address) == address:
				return "", help.Errorf("reserve-ip-held", address, name, deref(r.Name), deref(r.Address), p.Subnet)
			}
		}
		if page.Next == nil {
			break
		}
		start = nextStart(page.Next.Href)
	}
	r, resp, err := c.api.CreateSubnetReservedIPWithContext(ctx, &vpcv1.CreateSubnetReservedIPOptions{
		SubnetID: &sn, Address: &address, Name: &name, AutoDelete: boolp(false)})
	if err != nil {
		return "", apiErr("reserve address "+address+" as "+name, err, resp)
	}
	return deref(r.ID), nil
}

// FindReservedIP finds a reserved IP in the subnet by name.
func (c *SDKClient) FindReservedIP(ctx context.Context, p Placement, name string) (string, bool, error) {
	sn, err := c.subnetID(ctx, p)
	if err != nil {
		return "", false, err
	}
	var start *string
	for {
		page, resp, err := c.api.ListSubnetReservedIpsWithContext(ctx, &vpcv1.ListSubnetReservedIpsOptions{SubnetID: &sn, Start: start})
		if err != nil {
			return "", false, apiErr("list reserved IPs", err, resp)
		}
		for _, r := range page.ReservedIps {
			if deref(r.Name) == name {
				return deref(r.ID), true, nil
			}
		}
		if page.Next == nil {
			return "", false, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// SetReservedIPAutoDelete changes whether VPC deletes the reserved IP with the server it is bound to.
func (c *SDKClient) SetReservedIPAutoDelete(ctx context.Context, p Placement, id string, autoDelete bool) error {
	sn, err := c.subnetID(ctx, p)
	if err != nil {
		return err
	}
	_, resp, err := c.api.UpdateSubnetReservedIPWithContext(ctx, &vpcv1.UpdateSubnetReservedIPOptions{
		SubnetID: &sn, ID: &id, ReservedIPPatch: map[string]interface{}{"auto_delete": autoDelete}})
	if err != nil {
		return apiErr("change auto delete of reserved IP "+id, err, resp)
	}
	return nil
}

// DeleteReservedIP deletes a reserved IP; one that is already gone is not an error. VPC refuses to delete a reserved
// IP that is still bound to a server, so the server goes first.
func (c *SDKClient) DeleteReservedIP(ctx context.Context, p Placement, id string) error {
	sn, err := c.subnetID(ctx, p)
	if err != nil {
		return err
	}
	resp, err := c.api.DeleteSubnetReservedIPWithContext(ctx, &vpcv1.DeleteSubnetReservedIPOptions{SubnetID: &sn, ID: &id})
	if err != nil && !isNotFound(resp) {
		return apiErr("delete reserved IP "+id, err, resp)
	}
	return nil
}

func isNotFound(resp *core.DetailedResponse) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

func apiErr(what string, err error, resp *core.DetailedResponse) error {
	if resp != nil && resp.Result != nil {
		return fmt.Errorf("%s: %w (%v)", what, err, resp.Result)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (c *SDKClient) cached(key string, find func() (string, error)) (string, error) {
	c.mu.Lock()
	v, ok := c.cache[key]
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	v, err := find()
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.cache[key] = v
	c.mu.Unlock()
	return v, nil
}

func (c *SDKClient) vpcID(ctx context.Context, name string) (string, error) {
	return c.cached("vpc:"+name, func() (string, error) {
		var start *string
		for {
			res, resp, err := c.api.ListVpcsWithContext(ctx, &vpcv1.ListVpcsOptions{Start: start})
			if err != nil {
				return "", apiErr("list VPCs", err, resp)
			}
			for _, v := range res.Vpcs {
				if deref(v.Name) == name || deref(v.ID) == name {
					if v.ResourceGroup != nil {
						c.mu.Lock()
						c.rg[deref(v.ResourceGroup.Name)] = deref(v.ResourceGroup.ID)
						c.mu.Unlock()
					}
					return deref(v.ID), nil
				}
			}
			if res.Next == nil {
				return "", fmt.Errorf("no VPC named %q", name)
			}
			start = nextStart(res.Next.Href)
		}
	})
}

func nextStart(href *string) *string {
	if href == nil {
		return nil
	}
	if _, after, ok := strings.Cut(*href, "start="); ok {
		s, _, _ := strings.Cut(after, "&")
		return &s
	}
	return nil
}

func (c *SDKClient) resourceGroupID(ctx context.Context, p Placement) (string, error) {
	if _, err := c.vpcID(ctx, p.VPC); err != nil {
		return "", err
	}
	c.mu.Lock()
	id, ok := c.rg[p.ResourceGroup]
	c.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("the VPC %s is not in resource group %q", p.VPC, p.ResourceGroup)
	}
	return id, nil
}

func (c *SDKClient) subnetID(ctx context.Context, p Placement) (string, error) {
	vpcid, err := c.vpcID(ctx, p.VPC)
	if err != nil {
		return "", err
	}
	return c.cached("subnet:"+vpcid+"/"+p.Subnet, func() (string, error) {
		res, resp, err := c.api.ListSubnetsWithContext(ctx, &vpcv1.ListSubnetsOptions{VPCID: &vpcid})
		if err != nil {
			return "", apiErr("list subnets", err, resp)
		}
		for _, s := range res.Subnets {
			if deref(s.Name) == p.Subnet || deref(s.ID) == p.Subnet {
				return deref(s.ID), nil
			}
		}
		return "", fmt.Errorf("no subnet named %q in VPC %s", p.Subnet, p.VPC)
	})
}

func (c *SDKClient) securityGroupIDs(ctx context.Context, p Placement) ([]vpcv1.SecurityGroupIdentityIntf, error) {
	if len(p.SecurityGroups) == 0 {
		return nil, nil
	}
	vpcid, err := c.vpcID(ctx, p.VPC)
	if err != nil {
		return nil, err
	}
	res, resp, err := c.api.ListSecurityGroupsWithContext(ctx, &vpcv1.ListSecurityGroupsOptions{VPCID: &vpcid})
	if err != nil {
		return nil, apiErr("list security groups", err, resp)
	}
	var out []vpcv1.SecurityGroupIdentityIntf
	for _, want := range p.SecurityGroups {
		found := false
		for _, g := range res.SecurityGroups {
			if deref(g.Name) == want || deref(g.ID) == want {
				out = append(out, &vpcv1.SecurityGroupIdentityByID{ID: g.ID})
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no security group named %q in VPC %s", want, p.VPC)
		}
	}
	return out, nil
}

// looksLikeID says whether an image is given by id, such as r010-0b0f6e1a-..., rather than by name.
func looksLikeID(image string) bool {
	return strings.HasPrefix(image, "r0") && strings.Count(image, "-") >= 4
}

func (c *SDKClient) imageID(ctx context.Context, name string) (string, error) {
	return c.cached("image:"+name, func() (string, error) {
		if looksLikeID(name) {
			return name, nil
		}
		for _, vis := range []string{"public", "private"} {
			res, resp, err := c.api.ListImagesWithContext(ctx, &vpcv1.ListImagesOptions{Name: &name, Visibility: str(vis)})
			if err != nil {
				return "", apiErr("list images", err, resp)
			}
			for _, im := range res.Images {
				if deref(im.Name) == name && deref(im.Status) == "available" {
					return deref(im.ID), nil
				}
			}
		}
		return "", fmt.Errorf("no available image named %q", name)
	})
}

// FindImage looks an image up by name or id in the client's region and says its status, such as "available" or
// "pending". found is false when no public or private image has that name or id. Unlike imageID it does not
// skip an image that is not available, so the plan can say what state the image is in.
func (c *SDKClient) FindImage(ctx context.Context, image string) (status string, found bool, err error) {
	if looksLikeID(image) {
		im, resp, err := c.api.GetImageWithContext(ctx, &vpcv1.GetImageOptions{ID: &image})
		if err != nil {
			if resp != nil && resp.StatusCode == 404 {
				return "", false, nil
			}
			return "", false, apiErr("get image "+image, err, resp)
		}
		return deref(im.Status), true, nil
	}
	for _, vis := range []string{"public", "private"} {
		var start *string
		for {
			res, resp, err := c.api.ListImagesWithContext(ctx, &vpcv1.ListImagesOptions{Name: &image, Visibility: str(vis), Start: start})
			if err != nil {
				return "", false, apiErr("list images", err, resp)
			}
			for _, im := range res.Images {
				if deref(im.Name) == image {
					if st := deref(im.Status); st == "available" || !found {
						status, found = st, true
					}
				}
			}
			if res.Next == nil {
				break
			}
			start = nextStart(res.Next.Href)
		}
		if status == "available" {
			return status, true, nil
		}
	}
	return status, found, nil
}

// ImageOS says the operating system VPC reports for an image given by name or id: its family and name.
func (c *SDKClient) ImageOS(ctx context.Context, image string) (string, error) {
	id, err := c.imageID(ctx, image)
	if err != nil {
		return "", err
	}
	im, resp, err := c.api.GetImageWithContext(ctx, &vpcv1.GetImageOptions{ID: &id})
	if err != nil {
		return "", apiErr("get image "+image, err, resp)
	}
	if im.OperatingSystem == nil {
		return "", nil
	}
	return deref(im.OperatingSystem.Family) + " " + deref(im.OperatingSystem.Name), nil
}

// ImageMinimumGB says the smallest boot volume, in GB, VPC accepts for an image given by name or id. 0 means VPC names none.
func (c *SDKClient) ImageMinimumGB(ctx context.Context, image string) (int, error) {
	id, err := c.imageID(ctx, image)
	if err != nil {
		return 0, err
	}
	im, resp, err := c.api.GetImageWithContext(ctx, &vpcv1.GetImageOptions{ID: &id})
	if err != nil {
		return 0, apiErr("get image "+image, err, resp)
	}
	if im.MinimumProvisionedSize == nil {
		return 0, nil
	}
	return int(*im.MinimumProvisionedSize), nil
}

func (c *SDKClient) keyIDByName(ctx context.Context, name string) (string, error) {
	id, found, err := c.FindKey(ctx, name)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("no SSH key named %q", name)
	}
	return id, nil
}

// keyTypeOf names the VPC key type of an authorized-keys line. Windows images accept only RSA keys.
func keyTypeOf(publicKey string) string {
	if strings.HasPrefix(publicKey, "ssh-rsa ") {
		return "rsa"
	}
	return "ed25519"
}

// FindKeyType looks a key up by name and says its type, rsa or ed25519.
func (c *SDKClient) FindKeyType(ctx context.Context, name string) (string, bool, error) {
	var start *string
	for {
		res, resp, err := c.api.ListKeysWithContext(ctx, &vpcv1.ListKeysOptions{Start: start})
		if err != nil {
			return "", false, apiErr("list SSH keys", err, resp)
		}
		for _, k := range res.Keys {
			if deref(k.Name) == name {
				return deref(k.Type), true, nil
			}
		}
		if res.Next == nil {
			return "", false, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// CreateKey imports a public key.
func (c *SDKClient) CreateKey(ctx context.Context, p Placement, name, publicKey string) (string, error) {
	rg, err := c.resourceGroupID(ctx, p)
	if err != nil {
		return "", err
	}
	k, resp, err := c.api.CreateKeyWithContext(ctx, &vpcv1.CreateKeyOptions{
		Name: &name, PublicKey: &publicKey, Type: str(keyTypeOf(publicKey)), ResourceGroup: &vpcv1.ResourceGroupIdentityByID{ID: &rg},
	})
	if err != nil {
		return "", apiErr("create SSH key "+name, err, resp)
	}
	return deref(k.ID), nil
}

// DeleteKey deletes a key; a key that is already gone is not an error.
func (c *SDKClient) DeleteKey(ctx context.Context, id string) error {
	resp, err := c.api.DeleteKeyWithContext(ctx, &vpcv1.DeleteKeyOptions{ID: &id})
	if err != nil && !isNotFound(resp) {
		return apiErr("delete SSH key", err, resp)
	}
	return nil
}

// FindKey looks a key up by name.
func (c *SDKClient) FindKey(ctx context.Context, name string) (string, bool, error) {
	var start *string
	for {
		res, resp, err := c.api.ListKeysWithContext(ctx, &vpcv1.ListKeysOptions{Start: start})
		if err != nil {
			return "", false, apiErr("list SSH keys", err, resp)
		}
		for _, k := range res.Keys {
			if deref(k.Name) == name {
				return deref(k.ID), true, nil
			}
		}
		if res.Next == nil {
			return "", false, nil
		}
		start = nextStart(res.Next.Href)
	}
}

func (c *SDKClient) nic(ctx context.Context, p Placement) (*vpcv1.NetworkInterfacePrototype, error) {
	sn, err := c.subnetID(ctx, p)
	if err != nil {
		return nil, err
	}
	sgs, err := c.securityGroupIDs(ctx, p)
	if err != nil {
		return nil, err
	}
	n := &vpcv1.NetworkInterfacePrototype{Subnet: &vpcv1.SubnetIdentityByID{ID: &sn}, SecurityGroups: sgs}
	if p.ReservedIPID != "" {
		n.PrimaryIP = &vpcv1.NetworkInterfaceIPPrototypeReservedIPIdentityByID{ID: &p.ReservedIPID}
	}
	return n, nil
}

func volumeProto(v VolumeSpec) *vpcv1.VolumePrototypeInstanceByImageContext {
	p := &vpcv1.VolumePrototypeInstanceByImageContext{Name: &v.Name, Capacity: i64(v.CapacityGB), Profile: &vpcv1.VolumeProfileIdentityByName{Name: &v.Profile}}
	if v.IOPS > 0 {
		p.Iops = i64(v.IOPS)
	}
	if v.BandwidthMbps > 0 {
		p.Bandwidth = i64(v.BandwidthMbps)
	}
	return p
}

// CreateStockInstance creates the short-lived server whose volumes are kept.
func (c *SDKClient) CreateStockInstance(ctx context.Context, s StockSpec) (Instance, error) {
	vpcid, err := c.vpcID(ctx, s.Placement.VPC)
	if err != nil {
		return Instance{}, err
	}
	rg, err := c.resourceGroupID(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	img, err := c.imageID(ctx, s.Image)
	if err != nil {
		return Instance{}, err
	}
	nic, err := c.nic(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	proto := &vpcv1.InstancePrototypeInstanceByImage{
		Name:                    &s.Name,
		Image:                   &vpcv1.ImageIdentityByID{ID: &img},
		Zone:                    &vpcv1.ZoneIdentityByName{Name: &s.Placement.Zone},
		Profile:                 &vpcv1.InstanceProfileIdentityByName{Name: &s.Profile},
		VPC:                     &vpcv1.VPCIdentityByID{ID: &vpcid},
		ResourceGroup:           &vpcv1.ResourceGroupIdentityByID{ID: &rg},
		PrimaryNetworkInterface: nic,
		Keys:                    []vpcv1.KeyIdentityIntf{&vpcv1.KeyIdentityByID{ID: &s.KeyID}},
		BootVolumeAttachment: &vpcv1.VolumeAttachmentPrototypeInstanceByImageContext{
			Name: str(s.Boot.Name + "-att"), DeleteVolumeOnInstanceDelete: boolp(false), Volume: volumeProto(s.Boot),
		},
	}
	for _, d := range s.Data {
		proto.VolumeAttachments = append(proto.VolumeAttachments, vpcv1.VolumeAttachmentPrototype{
			Name: str(d.Name + "-att"), DeleteVolumeOnInstanceDelete: boolp(false),
			Volume: &vpcv1.VolumeAttachmentPrototypeVolumeVolumePrototypeInstanceContext{
				Name: &d.Name, Capacity: i64(d.CapacityGB), Profile: &vpcv1.VolumeProfileIdentityByName{Name: &d.Profile},
				Iops: optI64(d.IOPS), Bandwidth: optI64(d.BandwidthMbps),
			},
		})
	}
	inst, resp, err := c.api.CreateInstanceWithContext(ctx, &vpcv1.CreateInstanceOptions{InstancePrototype: proto})
	if err != nil {
		return Instance{}, apiErr("create stock-image server "+s.Name, err, resp)
	}
	return toInstance(inst), nil
}

// CreateWorker creates the worker server.
func (c *SDKClient) CreateWorker(ctx context.Context, s WorkerSpec) (Instance, error) {
	vpcid, err := c.vpcID(ctx, s.Placement.VPC)
	if err != nil {
		return Instance{}, err
	}
	rg, err := c.resourceGroupID(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	img, err := c.imageID(ctx, s.Image)
	if err != nil {
		return Instance{}, err
	}
	nic, err := c.nic(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	proto := &vpcv1.InstancePrototypeInstanceByImage{
		Name:                    &s.Name,
		Image:                   &vpcv1.ImageIdentityByID{ID: &img},
		Zone:                    &vpcv1.ZoneIdentityByName{Name: &s.Placement.Zone},
		Profile:                 &vpcv1.InstanceProfileIdentityByName{Name: &s.Profile},
		VPC:                     &vpcv1.VPCIdentityByID{ID: &vpcid},
		ResourceGroup:           &vpcv1.ResourceGroupIdentityByID{ID: &rg},
		PrimaryNetworkInterface: nic,
		Keys:                    []vpcv1.KeyIdentityIntf{&vpcv1.KeyIdentityByID{ID: &s.KeyID}},
		UserData:                &s.UserData,
		BootVolumeAttachment: &vpcv1.VolumeAttachmentPrototypeInstanceByImageContext{
			DeleteVolumeOnInstanceDelete: boolp(true),
			Volume: &vpcv1.VolumePrototypeInstanceByImageContext{
				Name: str(s.Name + "-boot"), Capacity: i64(s.BootGB), Profile: &vpcv1.VolumeProfileIdentityByName{Name: str("general-purpose")},
			},
		},
		TotalVolumeBandwidth: optI64(s.TotalVolumeBandwidthMbps),
	}
	if s.ScratchGB > 0 {
		proto.VolumeAttachments = append(proto.VolumeAttachments, vpcv1.VolumeAttachmentPrototype{
			Name: str(s.Name + "-scratch-att"), DeleteVolumeOnInstanceDelete: boolp(true),
			Volume: &vpcv1.VolumeAttachmentPrototypeVolumeVolumePrototypeInstanceContext{
				Name: str(s.Name + "-scratch"), Capacity: i64(s.ScratchGB), Profile: &vpcv1.VolumeProfileIdentityByName{Name: str("general-purpose")},
			},
		})
	}
	inst, resp, err := c.api.CreateInstanceWithContext(ctx, &vpcv1.CreateInstanceOptions{InstancePrototype: proto})
	if err != nil {
		return Instance{}, apiErr("create worker "+s.Name, err, resp)
	}
	return toInstance(inst), nil
}

// CreateTarget creates the restored server from existing volumes, with Secure Boot as asked (off by default).
func (c *SDKClient) CreateTarget(ctx context.Context, s TargetSpec) (Instance, error) {
	vpcid, err := c.vpcID(ctx, s.Placement.VPC)
	if err != nil {
		return Instance{}, err
	}
	rg, err := c.resourceGroupID(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	nic, err := c.nic(ctx, s.Placement)
	if err != nil {
		return Instance{}, err
	}
	proto := &vpcv1.InstancePrototypeInstanceByVolume{
		Name:                    &s.Name,
		Zone:                    &vpcv1.ZoneIdentityByName{Name: &s.Placement.Zone},
		Profile:                 &vpcv1.InstanceProfileIdentityByName{Name: &s.Profile},
		VPC:                     &vpcv1.VPCIdentityByID{ID: &vpcid},
		ResourceGroup:           &vpcv1.ResourceGroupIdentityByID{ID: &rg},
		PrimaryNetworkInterface: nic,
		EnableSecureBoot:        boolp(s.SecureBoot),
		BootVolumeAttachment: &vpcv1.VolumeAttachmentPrototypeInstanceByVolumeContext{
			DeleteVolumeOnInstanceDelete: boolp(true), Volume: &vpcv1.VolumeIdentityByID{ID: &s.BootVolumeID},
		},
	}
	if s.KeyName != "" {
		kid, err := c.keyIDByName(ctx, s.KeyName)
		if err != nil {
			return Instance{}, err
		}
		proto.Keys = []vpcv1.KeyIdentityIntf{&vpcv1.KeyIdentityByID{ID: &kid}}
	}
	for i, id := range s.DataVolumeIDs {
		id := id
		proto.VolumeAttachments = append(proto.VolumeAttachments, vpcv1.VolumeAttachmentPrototype{
			Name: str(fmt.Sprintf("%s-data%d-att", s.Name, i)), DeleteVolumeOnInstanceDelete: boolp(true),
			Volume: &vpcv1.VolumeAttachmentPrototypeVolumeVolumeIdentityVolumeIdentityByID{ID: &id},
		})
	}
	inst, resp, err := c.api.CreateInstanceWithContext(ctx, &vpcv1.CreateInstanceOptions{InstancePrototype: proto})
	if err != nil {
		return Instance{}, apiErr("create the restored server "+s.Name, err, resp)
	}
	return toInstance(inst), nil
}

func toInstance(i *vpcv1.Instance) Instance {
	out := Instance{ID: deref(i.ID), Name: deref(i.Name), Status: deref(i.Status), CRN: deref(i.CRN)}
	if i.PrimaryNetworkInterface != nil && i.PrimaryNetworkInterface.PrimaryIP != nil {
		out.PrimaryIP = deref(i.PrimaryNetworkInterface.PrimaryIP.Address)
	}
	if i.BootVolumeAttachment != nil && i.BootVolumeAttachment.Volume != nil {
		out.BootVolume = Volume{ID: deref(i.BootVolumeAttachment.Volume.ID), Name: deref(i.BootVolumeAttachment.Volume.Name), CRN: deref(i.BootVolumeAttachment.Volume.CRN)}
	}
	for _, a := range i.VolumeAttachments {
		if a.Volume == nil || deref(a.ID) == deref(bootAttachmentID(i)) {
			continue
		}
		out.DataVolumes = append(out.DataVolumes, Volume{ID: deref(a.Volume.ID), Name: deref(a.Volume.Name), CRN: deref(a.Volume.CRN)})
	}
	return out
}

func bootAttachmentID(i *vpcv1.Instance) *string {
	if i.BootVolumeAttachment == nil {
		return nil
	}
	return i.BootVolumeAttachment.ID
}

// GetInstance reads a server.
func (c *SDKClient) GetInstance(ctx context.Context, id string) (Instance, error) {
	i, resp, err := c.api.GetInstanceWithContext(ctx, &vpcv1.GetInstanceOptions{ID: &id})
	if err != nil {
		return Instance{}, apiErr("read server "+id, err, resp)
	}
	return toInstance(i), nil
}

// FindInstance looks a server up by name.
func (c *SDKClient) FindInstance(ctx context.Context, name string) (string, bool, error) {
	res, resp, err := c.api.ListInstancesWithContext(ctx, &vpcv1.ListInstancesOptions{Name: &name})
	if err != nil {
		return "", false, apiErr("list servers", err, resp)
	}
	for _, i := range res.Instances {
		if deref(i.Name) == name {
			return deref(i.ID), true, nil
		}
	}
	return "", false, nil
}

// WaitRunning waits until the server is running.
func (c *SDKClient) WaitRunning(ctx context.Context, id string, timeout time.Duration) (Instance, error) {
	var last Instance
	err := WaitFor(ctx, timeout, c.PollInterval, "server "+id+" to be running", func() (bool, error) {
		i, err := c.GetInstance(ctx, id)
		if err != nil {
			return false, err
		}
		last = i
		if i.Status == "failed" {
			return false, fmt.Errorf("server %s went to the failed state", id)
		}
		return i.Status == "running", nil
	})
	return last, err
}

// DeleteInstance deletes a server; one that is already gone is not an error.
func (c *SDKClient) DeleteInstance(ctx context.Context, id string) error {
	resp, err := c.api.DeleteInstanceWithContext(ctx, &vpcv1.DeleteInstanceOptions{ID: &id})
	if err != nil && !isNotFound(resp) {
		return apiErr("delete server "+id, err, resp)
	}
	return nil
}

// WaitInstanceGone waits until the server no longer exists.
func (c *SDKClient) WaitInstanceGone(ctx context.Context, id string, timeout time.Duration) error {
	return WaitFor(ctx, timeout, c.PollInterval, "server "+id+" to be deleted", func() (bool, error) {
		_, resp, err := c.api.GetInstanceWithContext(ctx, &vpcv1.GetInstanceOptions{ID: &id})
		if isNotFound(resp) {
			return true, nil
		}
		return false, err
	})
}

// AttachVolume attaches a volume to a server and returns the attachment id.
func (c *SDKClient) AttachVolume(ctx context.Context, instanceID, volumeID, name string) (string, error) {
	a, resp, err := c.api.CreateInstanceVolumeAttachmentWithContext(ctx, &vpcv1.CreateInstanceVolumeAttachmentOptions{
		InstanceID: &instanceID, Name: &name, DeleteVolumeOnInstanceDelete: boolp(false),
		Volume: &vpcv1.VolumeAttachmentPrototypeVolumeVolumeIdentityVolumeIdentityByID{ID: &volumeID},
	})
	if err != nil {
		return "", apiErr("attach volume "+volumeID, err, resp)
	}
	return deref(a.ID), nil
}

// DetachVolume detaches by attachment id; an attachment that is already gone is not an error.
func (c *SDKClient) DetachVolume(ctx context.Context, instanceID, attachmentID string) error {
	resp, err := c.api.DeleteInstanceVolumeAttachmentWithContext(ctx, &vpcv1.DeleteInstanceVolumeAttachmentOptions{InstanceID: &instanceID, ID: &attachmentID})
	if err != nil && !isNotFound(resp) {
		return apiErr("detach volume", err, resp)
	}
	return nil
}

// WaitVolumeFree waits until a volume has no attachments. Creating a server from a
// volume that is still detaching fails with "volume in use" (P-06).
func (c *SDKClient) WaitVolumeFree(ctx context.Context, volumeID string, timeout time.Duration) error {
	return WaitFor(ctx, timeout, c.PollInterval, "volume "+volumeID+" to be free", func() (bool, error) {
		v, resp, err := c.api.GetVolumeWithContext(ctx, &vpcv1.GetVolumeOptions{ID: &volumeID})
		if isNotFound(resp) {
			return true, nil // a volume that is gone is free (the worker's boot volume is deleted with the worker)
		}
		if err != nil {
			return false, apiErr("read volume", err, resp)
		}
		return len(v.VolumeAttachments) == 0 && deref(v.Status) == "available", nil
	})
}

// FindVolume looks a volume up by name.
func (c *SDKClient) FindVolume(ctx context.Context, name string) (string, bool, error) {
	res, resp, err := c.api.ListVolumesWithContext(ctx, &vpcv1.ListVolumesOptions{Name: &name})
	if err != nil {
		return "", false, apiErr("list volumes", err, resp)
	}
	for _, v := range res.Volumes {
		if deref(v.Name) == name {
			return deref(v.ID), true, nil
		}
	}
	return "", false, nil
}

// DeleteVolume deletes a volume; one that is already gone is not an error.
func (c *SDKClient) DeleteVolume(ctx context.Context, id string) error {
	resp, err := c.api.DeleteVolumeWithContext(ctx, &vpcv1.DeleteVolumeOptions{ID: &id})
	if err != nil && !isNotFound(resp) {
		return apiErr("delete volume "+id, err, resp)
	}
	return nil
}

// GetVolume reads a volume's profile, IOPS, bandwidth and status.
func (c *SDKClient) GetVolume(ctx context.Context, id string) (VolumeState, error) {
	v, resp, err := c.api.GetVolumeWithContext(ctx, &vpcv1.GetVolumeOptions{ID: &id})
	if err != nil {
		return VolumeState{}, apiErr("read volume "+id, err, resp)
	}
	st := VolumeState{Status: deref(v.Status)}
	if v.Capacity != nil {
		st.CapacityGB = int(*v.Capacity)
	}
	if v.Profile != nil {
		st.Profile = deref(v.Profile.Name)
	}
	if v.Iops != nil {
		st.IOPS = int(*v.Iops)
	}
	if v.Bandwidth != nil {
		st.BandwidthMbps = int(*v.Bandwidth)
	}
	return st, nil
}

func (c *SDKClient) patchVolume(ctx context.Context, id string, p *vpcv1.VolumePatch) error {
	patch, err := p.AsPatch()
	if err != nil {
		return err
	}
	_, resp, err := c.api.UpdateVolumeWithContext(ctx, &vpcv1.UpdateVolumeOptions{ID: &id, VolumePatch: patch})
	if err != nil {
		return apiErr("change volume "+id, err, resp)
	}
	return nil
}

// SetVolumeProfile changes a tiered volume to another tiered profile.
func (c *SDKClient) SetVolumeProfile(ctx context.Context, id, profile string) error {
	return c.patchVolume(ctx, id, &vpcv1.VolumePatch{Profile: &vpcv1.VolumeProfileIdentityByName{Name: &profile}})
}

// SetVolumeIOPS changes the IOPS of an sdp volume.
func (c *SDKClient) SetVolumeIOPS(ctx context.Context, id string, iops int) error {
	return c.patchVolume(ctx, id, &vpcv1.VolumePatch{Iops: i64(iops)})
}

// SetVolumeBandwidth changes the bandwidth limit of an sdp volume.
func (c *SDKClient) SetVolumeBandwidth(ctx context.Context, id string, mbps int) error {
	return c.patchVolume(ctx, id, &vpcv1.VolumePatch{Bandwidth: i64(mbps)})
}

// ExpandVolume asks VPC to make a volume gb GB.
func (c *SDKClient) ExpandVolume(ctx context.Context, id string, gb int) error {
	return c.patchVolume(ctx, id, &vpcv1.VolumePatch{Capacity: i64(gb)})
}

// WaitVolumeAvailable waits until the volume's status is available again after a change.
func (c *SDKClient) WaitVolumeAvailable(ctx context.Context, id string, timeout time.Duration) error {
	return WaitFor(ctx, timeout, c.PollInterval, "volume "+id+" to be available", func() (bool, error) {
		st, err := c.GetVolume(ctx, id)
		if err != nil {
			return false, err
		}
		return st.Status == "available", nil
	})
}

// InstanceProfileBandwidth is the total bandwidth in Mbps of an instance profile.
func (c *SDKClient) InstanceProfileBandwidth(ctx context.Context, profile string) (int, error) {
	p, resp, err := c.api.GetInstanceProfileWithContext(ctx, &vpcv1.GetInstanceProfileOptions{Name: &profile})
	if err != nil {
		return 0, apiErr("read instance profile "+profile, err, resp)
	}
	switch b := p.Bandwidth.(type) {
	case *vpcv1.InstanceProfileBandwidthFixed:
		if b.Value != nil {
			return int(*b.Value), nil
		}
	case *vpcv1.InstanceProfileBandwidth:
		if b.Value != nil {
			return int(*b.Value), nil
		}
	}
	return 0, fmt.Errorf("instance profile %s does not state a fixed bandwidth", profile)
}

// KeyCRN reads the Cloud Resource Name of an SSH key.
func (c *SDKClient) KeyCRN(ctx context.Context, id string) (string, error) {
	k, resp, err := c.api.GetKeyWithContext(ctx, &vpcv1.GetKeyOptions{ID: &id})
	if err != nil {
		return "", apiErr("read SSH key "+id, err, resp)
	}
	return deref(k.CRN), nil
}

// Tag attaches user tags to resources by CRN through the Global Tagging API. The API answers 200 even when it
// refused a resource, so each result is read; a newly created resource that the index has not seen yet is refused.
func (c *SDKClient) Tag(ctx context.Context, crns []string, tags []string) error {
	api, err := globaltaggingv1.NewGlobalTaggingV1(&globaltaggingv1.GlobalTaggingV1Options{URL: c.tagURL, Authenticator: c.auth})
	if err != nil {
		return err
	}
	res := make([]globaltaggingv1.Resource, len(crns))
	for i := range crns {
		res[i] = globaltaggingv1.Resource{ResourceID: &crns[i]}
	}
	out, resp, err := api.AttachTagWithContext(ctx, &globaltaggingv1.AttachTagOptions{
		Resources: res, TagNames: tags, TagType: str(globaltaggingv1.AttachTagOptionsTagTypeUserConst),
	})
	if err != nil {
		return apiErr("attach tags", err, resp)
	}
	var failed []string
	for _, r := range out.Results {
		if r.IsError != nil && *r.IsError {
			msg := deref(r.Message)
			if msg == "" {
				msg = "refused"
			}
			failed = append(failed, deref(r.ResourceID)+": "+msg)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the tagging service refused %s", strings.Join(failed, "; "))
	}
	return nil
}

// StopInstance asks VPC to stop a server and waits until its status is stopped. The server and its volumes stay.
func (c *SDKClient) StopInstance(ctx context.Context, id string, timeout time.Duration) error {
	t := vpcv1.CreateInstanceActionOptionsTypeStopConst
	_, resp, err := c.api.CreateInstanceActionWithContext(ctx, &vpcv1.CreateInstanceActionOptions{InstanceID: &id, Type: &t})
	if err != nil {
		return apiErr("stop server "+id, err, resp)
	}
	return WaitFor(ctx, timeout, c.PollInterval, "server "+id+" to be stopped", func() (bool, error) {
		i, err := c.GetInstance(ctx, id)
		if err != nil {
			return false, err
		}
		return i.Status == "stopped", nil
	})
}
