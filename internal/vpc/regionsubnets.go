package vpc

import (
	"context"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// RegionSubnets lists every subnet in the client's region, across all VPCs. Each names its VPC and resource group.
func (c *SDKClient) RegionSubnets(ctx context.Context) ([]Subnet, error) {
	var out []Subnet
	var start *string
	for {
		res, resp, err := c.api.ListSubnetsWithContext(ctx, &vpcv1.ListSubnetsOptions{Start: start})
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
