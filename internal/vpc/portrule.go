package vpc

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// OpenedPort is an inbound rule that OpenPort found or made. Created is false when an identical rule was there already: the
// caller did not make it and must not remove it.
type OpenedPort struct {
	GroupID string
	RuleID  string
	Created bool
}

// PortOpener is a VPC client that can admit one TCP port from one address into a security group, and take the rule away
// again. The engine uses it for the agent's port on the worker.
type PortOpener interface {
	OpenPort(ctx context.Context, vpcName string, groups []string, port int, from string) (OpenedPort, error)
	ClosePort(ctx context.Context, o OpenedPort) error
}

var _ PortOpener = (*SDKClient)(nil)

// OpenPort adds an inbound TCP rule for one port from one address to the first of the named security groups of the VPC (the
// VPC's default group when none is named). An identical rule that exists is returned as it is, not made again. from must be
// one address, never a range.
func (c *SDKClient) OpenPort(ctx context.Context, vpcName string, groups []string, port int, from string) (OpenedPort, error) {
	if a, err := netip.ParseAddr(from); err != nil || !a.Is4() {
		return OpenedPort{}, fmt.Errorf("a port is opened from one IPv4 address, and %q is not one", from)
	}
	vpcid, err := c.vpcID(ctx, vpcName)
	if err != nil {
		return OpenedPort{}, err
	}
	ids, err := c.groupIDs(ctx, vpcid, vpcName, groups[:min(len(groups), 1)])
	if err != nil {
		return OpenedPort{}, err
	}
	group := ids[0]
	res, resp, err := c.api.ListSecurityGroupRulesWithContext(ctx, &vpcv1.ListSecurityGroupRulesOptions{SecurityGroupID: &group})
	if err != nil {
		return OpenedPort{}, apiErr("list security group rules", err, resp)
	}
	for _, r := range res.Rules {
		if id := identicalPortRule(r, port, from); id != "" {
			return OpenedPort{GroupID: group, RuleID: id}, nil
		}
	}
	p := int64(port)
	proto, dir := "tcp", "inbound"
	made, resp, err := c.api.CreateSecurityGroupRuleWithContext(ctx, &vpcv1.CreateSecurityGroupRuleOptions{SecurityGroupID: &group,
		SecurityGroupRulePrototype: &vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolTcpudp{Direction: &dir, Protocol: &proto, PortMin: &p, PortMax: &p,
			Remote: &vpcv1.SecurityGroupRuleRemotePrototypeSecurityGroupRuleIPPrototype{Address: &from}}})
	if err != nil {
		return OpenedPort{}, apiErr("add a security group rule", err, resp)
	}
	tcp, ok := made.(*vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolTcpudp)
	if !ok || tcp.ID == nil {
		return OpenedPort{}, fmt.Errorf("VPC made the rule but did not answer with its id")
	}
	return OpenedPort{GroupID: group, RuleID: *tcp.ID, Created: true}, nil
}

// identicalPortRule is the id of the rule when it admits exactly this one port from exactly this one address, else "".
func identicalPortRule(r vpcv1.SecurityGroupRuleIntf, port int, from string) string {
	t, ok := r.(*vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolTcpudp)
	if !ok || t.ID == nil || deref(t.Direction) != "inbound" || deref(t.Protocol) != "tcp" {
		return ""
	}
	if t.PortMin == nil || t.PortMax == nil || *t.PortMin != int64(port) || *t.PortMax != int64(port) {
		return ""
	}
	rm, ok := t.Remote.(*vpcv1.SecurityGroupRuleRemote)
	if !ok || rm.Address == nil || *rm.Address != from {
		return ""
	}
	return *t.ID
}

// ClosePort deletes a rule that OpenPort made. A rule that is already gone is not an error.
func (c *SDKClient) ClosePort(ctx context.Context, o OpenedPort) error {
	resp, err := c.api.DeleteSecurityGroupRuleWithContext(ctx, &vpcv1.DeleteSecurityGroupRuleOptions{SecurityGroupID: &o.GroupID, ID: &o.RuleID})
	if err != nil && !isNotFound(resp) {
		return apiErr("delete security group rule "+o.RuleID, err, resp)
	}
	return nil
}
