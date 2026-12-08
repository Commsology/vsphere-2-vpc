package moves

import (
	"context"
	"log"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// loadMapping reads a saved mapping from the data directory. A per-source block of a source that is no longer
// configured is ignored, with a line in the log naming the mapping and the source.
func (d Deps) loadMapping(name string) (mapping.Mapping, error) {
	m, err := mapping.NewStore(d.Store.Dir()).Load(name)
	if err != nil {
		return mapping.Mapping{}, err
	}
	m, gone := m.WithoutSources(d.sourceNames())
	for _, g := range gone {
		d.logLine("mapping " + m.Name + " gives networks and datastores to the source " + g + ", which is not configured; the block is ignored")
	}
	return m, nil
}

// CheckMappingSources refuses a mapping that gives networks or datastores to a source that is not configured
// (mapping-source-unknown). Every path that saves a mapping calls it.
func (d Deps) CheckMappingSources(m mapping.Mapping) error {
	if len(m.Sources) > 0 && d.SourcesFault != nil {
		return d.SourcesFault
	}
	return m.CheckSources(d.sourceNames())
}

// sourceNames are the names of the sources in force now.
func (d Deps) sourceNames() []string {
	set := d.Sources.Current()
	if set == nil {
		return nil
	}
	var names []string
	for _, s := range set.All() {
		names = append(names, s.Name)
	}
	return names
}

func (d Deps) logLine(line string) {
	if d.Log != nil {
		d.Log(line)
		return
	}
	log.Print(line)
}

// mappedSubnet is the subnet the mapping gives for the network of the card the move carries (the card plan.MarkCarried
// picks).
func mappedSubnet(m mapping.Mapping, sourceName string, info source.VMInfo, ip string) (string, error) {
	carried := int32(-1)
	for _, n := range plan.MarkCarried(info.PlanNICs(), ip) {
		if n.Carried {
			carried = n.Key
		}
	}
	network := ""
	for _, n := range info.NICs {
		if n.Key == carried {
			network = n.Network
		}
	}
	subnet, ok := m.Network(sourceName, network)
	if !ok {
		return "", help.Refusals{help.FromError(help.Errorf("mapping-network-missing", network, m.Name))}
	}
	return subnet, nil
}

// applyMapping fills a vSphere plan from a mapping: resource group, tags and each disk's volume profile. Sizes are
// raised to the profile's minimum later, as for a plan with no mapping.
func applyMapping(p *plan.Plan, m mapping.Mapping, req ProposeRequest) []help.Message {
	applyMappingTarget(p, m, req)
	sourceName := req.resolvedSource
	var warns []help.Message
	for i := range p.Disks {
		dk := &p.Disks[i]
		profile, ok := m.Datastore(sourceName, dk.Datastore)
		switch {
		case !ok:
			warns = append(warns, help.New("mapping-datastore-missing", m.Name, dk.Datastore, dk.Name))
		case plan.BootVolumeFits(profile, dk.CapacityGB) || dk.Role != plan.RoleBoot:
			dk.VolumeProfile = profile
		}
	}
	return warns
}

// mappedProfileUnused warns when the boot disk, after the image minimum raised it, no longer fits the profile its
// datastore maps to and so keeps sdp.
func mappedProfileUnused(p plan.Plan, m mapping.Mapping, sourceName string) []help.Message {
	var warns []help.Message
	for _, dk := range p.Disks {
		if profile, ok := m.Datastore(sourceName, dk.Datastore); ok && dk.Role == plan.RoleBoot && dk.VolumeProfile != profile {
			warns = append(warns, help.New("mapping-profile-not-used", dk.Name, dk.CapacityGB, profile))
		}
	}
	return warns
}

// applyMappingTarget records the mapping and takes its resource group, tags, security groups and SSH key. Tags and
// groups are replaced, not merged, and what the request names wins: the request's tags, its security groups (which the
// worker then follows) or its SSH key. The worker has the mapping's groups unless the request names groups for it.
func applyMappingTarget(p *plan.Plan, m mapping.Mapping, req ProposeRequest) {
	p.Mapping = m.Name
	if m.ResourceGroup != "" {
		p.Target.ResourceGroup = m.ResourceGroup
	}
	if len(req.Tags) == 0 && len(m.Tags) > 0 {
		p.Target.Tags = append([]string(nil), m.Tags...)
	}
	if len(req.SecurityGroups) == 0 && len(m.SecurityGroups) > 0 {
		p.Target.SecurityGroups = copyList(m.SecurityGroups)
		if len(req.WorkerSecurityGroups) == 0 {
			p.Worker.SecurityGroups = copyList(m.SecurityGroups)
		}
	}
	if req.SSHKey == "" && m.SSHKey != "" {
		p.Target.SSHKey = m.SSHKey
	}
}

// subnetIDRE is the form of a VPC subnet id, such as 02c7-1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d.
var subnetIDRE = regexp.MustCompile(`^[0-9a-f]{4}-[0-9a-f]{8}-`)

// subnetIDOf returns the id of the subnet a mapping names: the value itself when it is an id, otherwise the one subnet
// of the region with that name.
func subnetIDOf(ctx context.Context, cloud VPC, value, mappingName string) (string, error) {
	return resolveSubnet(ctx, cloud, value, "mapping-subnet-not-found", "mapping-subnet-ambiguous", value, mappingName)
}

// requestSubnetID is the id of the subnet a request names, by id or by name, resolved as a mapping's subnet is.
func requestSubnetID(ctx context.Context, cloud VPC, value string) (string, error) {
	return resolveSubnet(ctx, cloud, value, "subnet-not-found", "subnet-ambiguous", value)
}

// resolveSubnet is the value when it has the form of a subnet id, otherwise the one subnet of the region with that name
// (or, failing a name, that id). The refusal codes take args, and the ambiguous one the VPCs after them.
func resolveSubnet(ctx context.Context, cloud VPC, value, notFound, ambiguous string, args ...any) (string, error) {
	if subnetIDRE.MatchString(value) {
		return value, nil
	}
	all, err := cloud.RegionSubnets(ctx)
	if err != nil {
		return "", err
	}
	var found []vpc.Subnet
	for _, s := range all {
		if s.Name == value {
			found = append(found, s)
		}
	}
	if len(found) == 0 {
		for _, s := range all {
			if s.ID == value {
				found = append(found, s)
			}
		}
	}
	switch len(found) {
	case 0:
		return "", help.Refusals{help.FromError(help.Errorf(notFound, args...))}
	case 1:
		return found[0].ID, nil
	}
	var vpcs []string
	for _, s := range found {
		vpcs = append(vpcs, s.VPC)
	}
	return "", help.Refusals{help.FromError(help.Errorf(ambiguous, append(args, strings.Join(vpcs, ", "))...))}
}
