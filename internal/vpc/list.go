// Copied from veeam-vpc-restore@14e0e58 internal/vpc/list.go; changed: Subnet carries its VPC and resource group, and Subnets builds each one with toSubnet.

package vpc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// Zone is an availability zone of the region.
type Zone struct {
	Name string `json:"name"`
}

// Subnet is a subnet of a VPC.
type Subnet struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Zone         string `json:"zone"`
	CIDR         string `json:"cidr"`
	AvailableIPs int    `json:"availableIps"`
	// VPC is the name of the VPC the subnet is in and ResourceGroup the resource group VPC gives it, so a list across
	// VPCs says where each subnet belongs.
	VPC           string `json:"vpc,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
}

// Profile is a server profile.
type Profile struct {
	Name   string `json:"name"`
	Family string `json:"family"`
}

// SecurityGroup is a security group of a VPC.
type SecurityGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Key is an SSH key in the account's region. Type is rsa or ed25519; Windows servers accept only rsa.
type Key struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// Image is an available image. OS is the family and name VPC reports, for example
// "Ubuntu Linux ubuntu-24-04-amd64", the same text ImageOS returns.
type Image struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
}

// Lister is what the API's read-only VPC calls need, for one region.
type Lister interface {
	Zones(ctx context.Context) ([]Zone, error)
	Subnets(ctx context.Context, vpcName string) ([]Subnet, error)
	Profiles(ctx context.Context) ([]Profile, error)
	SecurityGroups(ctx context.Context, vpcName string) ([]SecurityGroup, error)
	ImageOS(ctx context.Context, image string) (string, error)
	Keys(ctx context.Context) ([]Key, error)
	Images(ctx context.Context) ([]Image, error)
	// FindImage says whether an image exists in the region and its status, for the image check.
	FindImage(ctx context.Context, image string) (status string, found bool, err error)
	// SubnetAddresses reads a subnet's range and the reserved IPs in it, for the fixed-address check.
	SubnetAddresses(ctx context.Context, vpcName, subnet string) (SubnetAddresses, error)
}

var _ Lister = (*SDKClient)(nil)

// Zones lists the zones of the client's region.
func (c *SDKClient) Zones(ctx context.Context) ([]Zone, error) {
	res, resp, err := c.api.ListRegionZonesWithContext(ctx, &vpcv1.ListRegionZonesOptions{RegionName: &c.region})
	if err != nil {
		return nil, apiErr("list zones", err, resp)
	}
	out := make([]Zone, 0, len(res.Zones))
	for _, z := range res.Zones {
		out = append(out, Zone{Name: deref(z.Name)})
	}
	return out, nil
}

// Subnets lists the subnets of a VPC, named by name or id.
func (c *SDKClient) Subnets(ctx context.Context, vpcName string) ([]Subnet, error) {
	vpcid, err := c.vpcID(ctx, vpcName)
	if err != nil {
		return nil, err
	}
	var out []Subnet
	var start *string
	for {
		res, resp, err := c.api.ListSubnetsWithContext(ctx, &vpcv1.ListSubnetsOptions{VPCID: &vpcid, Start: start})
		if err != nil {
			return nil, apiErr("list subnets", err, resp)
		}
		for _, s := range res.Subnets {
			out = append(out, toSubnet(s))
		}
		if res.Next == nil {
			return out, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// toSubnet is the listing's view of a VPC subnet.
func toSubnet(s vpcv1.Subnet) Subnet {
	sn := Subnet{ID: deref(s.ID), Name: deref(s.Name), CIDR: deref(s.Ipv4CIDRBlock)}
	if s.Zone != nil {
		sn.Zone = deref(s.Zone.Name)
	}
	if s.AvailableIpv4AddressCount != nil {
		sn.AvailableIPs = int(*s.AvailableIpv4AddressCount)
	}
	if s.VPC != nil {
		sn.VPC = deref(s.VPC.Name)
	}
	if s.ResourceGroup != nil {
		sn.ResourceGroup = deref(s.ResourceGroup.Name)
	}
	return sn
}

// Profiles lists the server profiles of the region.
func (c *SDKClient) Profiles(ctx context.Context) ([]Profile, error) {
	var out []Profile
	var start *string
	for {
		res, resp, err := c.api.ListInstanceProfilesWithContext(ctx, &vpcv1.ListInstanceProfilesOptions{Start: start})
		if err != nil {
			return nil, apiErr("list profiles", err, resp)
		}
		for _, p := range res.Profiles {
			out = append(out, Profile{Name: deref(p.Name), Family: deref(p.Family)})
		}
		if res.Next == nil {
			return out, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// SecurityGroups lists the security groups of a VPC, named by name or id.
func (c *SDKClient) SecurityGroups(ctx context.Context, vpcName string) ([]SecurityGroup, error) {
	vpcid, err := c.vpcID(ctx, vpcName)
	if err != nil {
		return nil, err
	}
	var out []SecurityGroup
	var start *string
	for {
		res, resp, err := c.api.ListSecurityGroupsWithContext(ctx, &vpcv1.ListSecurityGroupsOptions{VPCID: &vpcid, Start: start})
		if err != nil {
			return nil, apiErr("list security groups", err, resp)
		}
		for _, g := range res.SecurityGroups {
			out = append(out, SecurityGroup{ID: deref(g.ID), Name: deref(g.Name)})
		}
		if res.Next == nil {
			return out, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// Keys lists the SSH keys of the client's region.
func (c *SDKClient) Keys(ctx context.Context) ([]Key, error) {
	var out []Key
	var start *string
	for {
		res, resp, err := c.api.ListKeysWithContext(ctx, &vpcv1.ListKeysOptions{Start: start})
		if err != nil {
			return nil, apiErr("list SSH keys", err, resp)
		}
		for _, k := range res.Keys {
			out = append(out, Key{ID: deref(k.ID), Name: deref(k.Name), Type: deref(k.Type)})
		}
		if res.Next == nil {
			return out, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// FindSecurityGroup says whether the VPC has a security group with this name or id.
func (c *SDKClient) FindSecurityGroup(ctx context.Context, vpcName, group string) (bool, error) {
	groups, err := c.SecurityGroups(ctx, vpcName)
	if err != nil {
		return false, err
	}
	for _, g := range groups {
		if g.Name == group || g.ID == group {
			return true, nil
		}
	}
	return false, nil
}

// Images lists the available public and private images of the client's region.
func (c *SDKClient) Images(ctx context.Context) ([]Image, error) {
	var out []Image
	var start *string
	for {
		res, resp, err := c.api.ListImagesWithContext(ctx, &vpcv1.ListImagesOptions{Start: start, Status: []string{"available"}})
		if err != nil {
			return nil, apiErr("list images", err, resp)
		}
		for _, im := range res.Images {
			if deref(im.Status) != "available" {
				continue
			}
			img := Image{ID: deref(im.ID), Name: deref(im.Name)}
			if im.OperatingSystem != nil {
				img.OS = deref(im.OperatingSystem.Family) + " " + deref(im.OperatingSystem.Name)
			}
			out = append(out, img)
		}
		if res.Next == nil {
			return out, nil
		}
		start = nextStart(res.Next.Href)
	}
}

// SubnetAddresses reads the range of a subnet, named by name or id, and every reserved IP in it. The holder of a
// reserved IP is the kind and name of what VPC says it is bound to; it is empty when it is bound to nothing.
func (c *SDKClient) SubnetAddresses(ctx context.Context, vpcName, subnet string) (SubnetAddresses, error) {
	vpcid, err := c.vpcID(ctx, vpcName)
	if err != nil {
		return SubnetAddresses{}, err
	}
	res, resp, err := c.api.ListSubnetsWithContext(ctx, &vpcv1.ListSubnetsOptions{VPCID: &vpcid})
	if err != nil {
		return SubnetAddresses{}, apiErr("list subnets", err, resp)
	}
	var out SubnetAddresses
	id := ""
	for _, s := range res.Subnets {
		if deref(s.Name) == subnet || deref(s.ID) == subnet {
			id, out = deref(s.ID), SubnetAddresses{Name: deref(s.Name), CIDR: deref(s.Ipv4CIDRBlock)}
			break
		}
	}
	if id == "" {
		return SubnetAddresses{}, fmt.Errorf("no subnet named %q in VPC %s", subnet, vpcName)
	}
	var start *string
	for {
		page, resp, err := c.api.ListSubnetReservedIpsWithContext(ctx, &vpcv1.ListSubnetReservedIpsOptions{SubnetID: &id, Start: start})
		if err != nil {
			return SubnetAddresses{}, apiErr("list reserved IPs", err, resp)
		}
		for _, r := range page.ReservedIps {
			out.Reserved = append(out.Reserved, ReservedIP{Address: deref(r.Address), Name: deref(r.Name), Holder: holderOf(r.Target)})
		}
		if page.Next == nil {
			return out, nil
		}
		start = nextStart(page.Next.Href)
	}
}

// holderOf describes what a reserved IP is bound to, such as "network interface primary". The target is one of
// several types, so it is read through its JSON for the two properties they all carry.
func holderOf(target vpcv1.ReservedIPTargetIntf) string {
	if target == nil {
		return ""
	}
	b, err := json.Marshal(target)
	if err != nil {
		return ""
	}
	var t struct {
		Name         string `json:"name"`
		ResourceType string `json:"resource_type"`
	}
	if json.Unmarshal(b, &t) != nil {
		return ""
	}
	kind := strings.ReplaceAll(t.ResourceType, "_", " ")
	switch {
	case kind != "" && t.Name != "":
		return kind + " " + t.Name
	case t.Name != "":
		return t.Name
	}
	return kind
}

// SubnetDetail is one subnet with the VPC, zone and resource group it belongs to, so a plan can be filled from a subnet id.
type SubnetDetail struct {
	ID, Name, Zone, CIDR, VPC, ResourceGroup string
}

// SubnetByID reads one subnet by id.
func (c *SDKClient) SubnetByID(ctx context.Context, id string) (SubnetDetail, error) {
	s, resp, err := c.api.GetSubnetWithContext(ctx, &vpcv1.GetSubnetOptions{ID: &id})
	if err != nil {
		return SubnetDetail{}, apiErr("get subnet "+id, err, resp)
	}
	d := SubnetDetail{ID: deref(s.ID), Name: deref(s.Name), CIDR: deref(s.Ipv4CIDRBlock)}
	if s.Zone != nil {
		d.Zone = deref(s.Zone.Name)
	}
	if s.VPC != nil {
		d.VPC = deref(s.VPC.Name)
	}
	if s.ResourceGroup != nil {
		d.ResourceGroup = deref(s.ResourceGroup.Name)
	}
	return d, nil
}
