package vpc

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// Admit is what a set of security group rules says about SSH from one address.
type Admit int

const (
	// AdmitNo means no rule lets SSH in from the address.
	AdmitNo Admit = iota
	// AdmitYes means a rule does.
	AdmitYes
	// AdmitUnknown means no rule clearly does, but a rule names another security group as its source (the members
	// of that group are not read here) or the address is not known.
	AdmitUnknown
)

// SSHRule is the part of a security group rule that decides whether SSH gets in. The remote is one of RemoteCIDR,
// RemoteAddress or RemoteGroup; with none, the rule is open to any address.
type SSHRule struct {
	Inbound       bool
	Protocol      string // tcp, udp, icmp or all
	PortMin       *int64
	PortMax       *int64
	RemoteCIDR    string
	RemoteAddress string
	RemoteGroup   string
}

// AdmitsSSH says whether the rules let tcp port 22 in from ip. An empty ip is an address that is not known: a rule
// that names a range then cannot be judged.
func AdmitsSSH(rules []SSHRule, ip string) Admit {
	from, _ := netip.ParseAddr(ip)
	result := AdmitNo
	for _, r := range rules {
		if !admitsPort22(r) {
			continue
		}
		switch {
		case r.RemoteGroup != "":
			result = AdmitUnknown
		case r.RemoteAddress != "":
			if from.IsValid() && r.RemoteAddress == from.String() {
				return AdmitYes
			}
			if !from.IsValid() {
				result = AdmitUnknown
			}
		case r.RemoteCIDR == "" || r.RemoteCIDR == "0.0.0.0/0":
			return AdmitYes
		default:
			pfx, err := netip.ParsePrefix(r.RemoteCIDR)
			switch {
			case err != nil:
			case !from.IsValid():
				result = AdmitUnknown
			case pfx.Contains(from):
				return AdmitYes
			}
		}
	}
	return result
}

// AdmitsSSHFromRange says whether the rules let tcp port 22 in from every address of a range, such as the subnet a
// worker will be given an address in: yes when one rule holds the whole range, unknown when a rule holds only part of
// it, names one address in it or names another security group, otherwise no. A range that cannot be read is unknown.
func AdmitsSSHFromRange(rules []SSHRule, cidr string) Admit {
	from, err := netip.ParsePrefix(cidr)
	if err != nil {
		return AdmitUnknown
	}
	from = from.Masked()
	result := AdmitNo
	for _, r := range rules {
		if !admitsPort22(r) {
			continue
		}
		switch {
		case r.RemoteGroup != "":
			result = AdmitUnknown
		case r.RemoteAddress != "":
			if a, err := netip.ParseAddr(r.RemoteAddress); err == nil && from.Contains(a) {
				result = AdmitUnknown
			}
		case r.RemoteCIDR == "" || r.RemoteCIDR == "0.0.0.0/0":
			return AdmitYes
		default:
			pfx, err := netip.ParsePrefix(r.RemoteCIDR)
			switch {
			case err != nil:
			case pfx.Bits() <= from.Bits() && pfx.Contains(from.Addr()):
				return AdmitYes
			case pfx.Overlaps(from):
				result = AdmitUnknown
			}
		}
	}
	return result
}

// admitsPort22 says whether an inbound rule's protocol and ports take SSH, whatever its remote.
func admitsPort22(r SSHRule) bool {
	if !r.Inbound || !(r.Protocol == "all" || r.Protocol == "tcp") {
		return false
	}
	return !(r.Protocol == "tcp" && r.PortMin != nil && r.PortMax != nil && (*r.PortMin > 22 || *r.PortMax < 22))
}

// SSHChecker is a VPC client that can read security group rules.
type SSHChecker interface {
	SSHAdmitted(ctx context.Context, vpcName string, groups []string, ip string) (Admit, error)
}

var _ SSHChecker = (*SDKClient)(nil)

// SSHRangeChecker is a VPC client that can judge security group rules against a whole range.
type SSHRangeChecker interface {
	SSHAdmittedFromRange(ctx context.Context, vpcName string, groups []string, cidr string) (Admit, error)
}

var _ SSHRangeChecker = (*SDKClient)(nil)

// SSHAdmitted says whether the named security groups of a VPC (the VPC's default group when none is named) let SSH
// in from ip: yes when any group does, otherwise unknown when any group might, otherwise no. A group the VPC does not
// have is an error.
func (c *SDKClient) SSHAdmitted(ctx context.Context, vpcName string, groups []string, ip string) (Admit, error) {
	all, err := c.groupRules(ctx, vpcName, groups)
	if err != nil {
		return AdmitNo, err
	}
	return AdmitsSSH(all, ip), nil
}

// SSHAdmittedFromRange is SSHAdmitted for every address of a range, as AdmitsSSHFromRange judges it.
func (c *SDKClient) SSHAdmittedFromRange(ctx context.Context, vpcName string, groups []string, cidr string) (Admit, error) {
	all, err := c.groupRules(ctx, vpcName, groups)
	if err != nil {
		return AdmitNo, err
	}
	return AdmitsSSHFromRange(all, cidr), nil
}

// groupRules reads the rules of the named security groups of a VPC, or of its default group when none is named.
func (c *SDKClient) groupRules(ctx context.Context, vpcName string, groups []string) ([]SSHRule, error) {
	vpcid, err := c.vpcID(ctx, vpcName)
	if err != nil {
		return nil, err
	}
	ids, err := c.groupIDs(ctx, vpcid, vpcName, groups)
	if err != nil {
		return nil, err
	}
	var all []SSHRule
	for _, id := range ids {
		res, resp, err := c.api.ListSecurityGroupRulesWithContext(ctx, &vpcv1.ListSecurityGroupRulesOptions{SecurityGroupID: &id})
		if err != nil {
			return nil, apiErr("list security group rules", err, resp)
		}
		for _, r := range res.Rules {
			all = append(all, sshRuleOf(r))
		}
	}
	return all, nil
}

// groupIDs resolves group names or ids to ids; no names means the VPC's default group.
func (c *SDKClient) groupIDs(ctx context.Context, vpcid, vpcName string, groups []string) ([]string, error) {
	if len(groups) == 0 {
		v, resp, err := c.api.GetVPCWithContext(ctx, &vpcv1.GetVPCOptions{ID: &vpcid})
		if err != nil {
			return nil, apiErr("get VPC", err, resp)
		}
		if v.DefaultSecurityGroup == nil || v.DefaultSecurityGroup.ID == nil {
			return nil, fmt.Errorf("VPC %q reports no default security group", vpcName)
		}
		return []string{*v.DefaultSecurityGroup.ID}, nil
	}
	have, err := c.SecurityGroups(ctx, vpcName)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, want := range groups {
		found := false
		for _, g := range have {
			if g.Name == want || g.ID == want {
				ids, found = append(ids, g.ID), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("VPC %q has no security group %q", vpcName, want)
		}
	}
	return ids, nil
}

func sshRuleOf(r vpcv1.SecurityGroupRuleIntf) SSHRule {
	var out SSHRule
	var remote vpcv1.SecurityGroupRuleRemoteIntf
	switch v := r.(type) {
	case *vpcv1.SecurityGroupRuleProtocolAny:
		out = SSHRule{Inbound: deref(v.Direction) == "inbound", Protocol: "all"}
		remote = v.Remote
	case *vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolTcpudp:
		out = SSHRule{Inbound: deref(v.Direction) == "inbound", Protocol: deref(v.Protocol), PortMin: v.PortMin, PortMax: v.PortMax}
		remote = v.Remote
	case *vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolIcmp:
		return SSHRule{Protocol: "icmp"}
	default:
		return SSHRule{Protocol: "other"}
	}
	switch rm := remote.(type) {
	case nil:
	case *vpcv1.SecurityGroupRuleRemote:
		// the SDK reads every remote into this one shape: an address, a range or a security group (id)
		switch {
		case rm.CIDRBlock != nil:
			out.RemoteCIDR = *rm.CIDRBlock
		case rm.Address != nil:
			out.RemoteAddress = *rm.Address
		default:
			out.RemoteGroup = deref(rm.ID)
		}
	default:
		out.RemoteGroup = "unrecognised"
	}
	if out.RemoteCIDR == "" && out.RemoteAddress == "" && out.RemoteGroup == "" && remote != nil {
		out.RemoteGroup = "unrecognised"
	}
	return out
}
