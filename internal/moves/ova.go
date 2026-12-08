package moves

import (
	"context"
	"net/url"
	"path"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// proposeOVA proposes an OVA plan: the disks, firmware, guest, CPUs and memory come from the OVA's descriptor (read by
// range requests, never the disks), the subnet and images from IBM Cloud, and nothing from vCenter. An OVA has no
// network to read an address from, so the request must give one. The URL's query is a secret: it goes into the plan
// and into no message.
func (d Deps) proposeOVA(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	if req.Warm {
		return plan.Plan{}, nil, help.Errorf("move-warm-needs-vsphere")
	}
	if errs := plan.CheckOVAURL(req.OVA, req.SHA256); len(errs) > 0 {
		var r help.Refusals
		for _, e := range errs {
			r = append(r, help.FromError(e))
		}
		return plan.Plan{}, nil, r
	}
	if req.IP == "" {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-ova-needs-ip"))}
	}
	region, workerProfile, workerBootGB := req.Region, req.WorkerProfile, req.WorkerBootGB
	if region == "" {
		region = DefaultRegion
	}
	if workerProfile == "" {
		workerProfile = DefaultWorkerProfile
	}
	if workerBootGB == 0 {
		workerBootGB = DefaultWorkerBootGB
	}
	// a scratch size in the request is a limit; with none, the plan is given the size the OVA needs
	var limit int64
	if req.WorkerScratchGB > 0 {
		limit = plan.Worker{ScratchGB: req.WorkerScratchGB}.ScratchLimitBytes()
	}
	desc, err := ova.Describe(ctx, d.HTTPClient, req.OVA, limit)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	cloud, err := d.vpcClient(region)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	var disks []plan.SourceDisk
	for _, dk := range desc.Disks {
		disks = append(disks, plan.SourceDisk{Name: dk.File, SizeBytes: dk.CapacityBytes})
	}
	boot := desc.Disks[0].File
	if req.BootDisk != "" {
		if boot, err = plan.ResolveBootDisk(req.BootDisk, disks); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	subnetID, err := requestSubnetID(ctx, cloud, req.Subnet)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	sn, err := cloud.SubnetByID(ctx, subnetID)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	guest, err := guestOSOf(desc.OSType, desc.OSDescription, "", req.StockImage)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	bareMetal := req.TargetKind == plan.TargetBareMetal
	profile := req.Profile
	// a bare metal profile is the engineer's choice, or listed by the cloud check below: it is not sized from the OVA
	if profile == "" && !bareMetal {
		if desc.CPUs == 0 || desc.MemoryMB == 0 {
			return plan.Plan{}, nil, help.Errorf("ova-no-size")
		}
		profiles, perr := cloud.Profiles(ctx)
		if perr != nil {
			return plan.Plan{}, nil, perr
		}
		if profile, err = plan.ProposeProfile(profiles, desc.CPUs, desc.MemoryMB, desc.Firmware); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	images, err := cloud.Images(ctx)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	stockImage := req.StockImage
	if stockImage == "" && !bareMetal {
		if stockImage, err = stockImageOf(images, guest); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	workerImage, workerPrebuilt := d.prebuiltWorkerChoice(req.WorkerImage, req.WorkerPrebuilt)
	if workerImage == "" {
		if workerImage, err = pickWorkerImage(images); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	name := req.Name
	if name == "" {
		name = serverName(ovaName(req.OVA))
	}
	licence := req.Licence
	if licence == "" {
		licence = plan.LicenceIBM
	}
	family := "linux"
	if strings.HasPrefix(strings.ToLower(desc.OSType), "windows") {
		family = "windows"
	}
	ovaURL := req.OVA
	if desc.FinalURL != "" {
		ovaURL = desc.FinalURL // the worker follows no redirect
	}
	scratchGB := req.WorkerScratchGB
	if scratchGB == 0 {
		needed := ova.ScratchNeededGB(desc.TotalFileBytes, desc.LargestDiskFileBytes())
		if needed > plan.MaxAutoScratchGB {
			return plan.Plan{}, nil, help.Errorf("ova-scratch-too-large", ova.SafeURL(req.OVA), needed, plan.MaxAutoScratchGB, needed)
		}
		scratchGB = max(plan.DefaultScratchGB, needed)
	}
	p := plan.Plan{Version: 1, Kind: plan.SourceOVA, Mode: plan.ModeCold,
		VM:  plan.Source{Name: name},
		OVA: &plan.OVA{URL: ovaURL, SHA256: strings.ToLower(req.SHA256), TotalFileBytes: desc.TotalFileBytes, LargestDiskBytes: desc.LargestDiskFileBytes()},
		Guest: plan.Guest{Family: family, OS: desc.OSDescription, OSSystem: guest.System, OSVersion: guest.Version, Firmware: desc.Firmware,
			Licence: licence, AcceptDoubleCharge: req.AcceptDoubleCharge},
		Target: plan.Target{Region: region, Zone: sn.Zone, ResourceGroup: sn.ResourceGroup, VPC: sn.VPC, Subnet: sn.Name, IP: req.IP,
			Name: name, Profile: profile, StockImage: stockImage, SSHKey: req.SSHKey, Tags: req.Tags, Kind: req.TargetKind},
		Worker: plan.Worker{Profile: workerProfile, Image: workerImage, BootGB: workerBootGB, Prebuilt: workerPrebuilt, ScratchGB: scratchGB}}
	for _, dk := range desc.Disks {
		role := plan.RoleData
		if dk.File == boot {
			role = plan.RoleBoot
		}
		gb := int((dk.CapacityBytes + (1 << 30) - 1) >> 30)
		p.Disks = append(p.Disks, plan.Disk{Name: dk.File, SizeBytes: dk.CapacityBytes, Role: role, CapacityGB: gb, VolumeProfile: plan.VolumeProfileFor(role, gb)})
	}
	p.Target.SecurityGroups, p.Worker.SecurityGroups = copyList(req.SecurityGroups), workerGroups(req)
	if req.Mapping != "" {
		mp, err := d.loadMapping(req.Mapping)
		if err != nil {
			return plan.Plan{}, nil, err
		}
		applyMappingTarget(&p, mp, req)
	}
	p.Guest.DiskKeys = append([]plan.DiskKey(nil), req.DiskKeys...)
	p.Guest.BitLockerAfterMove = req.BitLockerAfterMove
	var (
		bm    bareMetalCloud
		facts bareMetalFacts
	)
	if bareMetal {
		// the disks are written onto the server's drives, over its image, so the image and the drives are chosen as for a vSphere guest
		p.Target.BareMetal = &plan.BareMetalTarget{NICDriver: req.NICDriver, KeepFailedHours: req.KeepFailedHours, ReuseServer: req.ReuseServer, ConfirmWipe: req.ConfirmWipe}
		if bm, err = bareMetalOf(cloud); err != nil {
			return plan.Plan{}, nil, err
		}
		if facts, err = loadBareMetal(ctx, bm, p); err != nil {
			return plan.Plan{}, nil, err
		}
		if p.Target.StockImage == "" {
			if p.Target.StockImage, err = bareMetalImageOf(facts, p.Guest); err != nil {
				return plan.Plan{}, nil, err
			}
		}
		fillDrives(&p, facts.profile)
		if err := canonicalReuse(ctx, bm, &p); err != nil {
			return plan.Plan{}, nil, err
		}
		if err := chooseDrives(&p, facts.profile, req.BareMetalDrives); err != nil {
			return plan.Plan{}, nil, err
		}
	} else {
		minGB, err := cloud.ImageMinimumGB(ctx, p.Target.StockImage)
		if err != nil {
			return plan.Plan{}, nil, help.Errorf("image-check-failed", "stock", p.Target.StockImage, err)
		}
		raiseBoot(p.Disks, minGB)
		raiseToProfileMinimum(p.Disks)
	}
	if err := raisePrebuiltWorkerBoot(ctx, cloud, &p.Worker); err != nil {
		return plan.Plan{}, nil, err
	}
	addrs, err := cloud.SubnetAddresses(ctx, sn.VPC, sn.Name)
	if err != nil {
		return plan.Plan{}, nil, help.Errorf("fixed-ip-check-failed", req.IP, sn.Name, err)
	}
	addrs.CIDR = sn.CIDR
	if err := refuseIfInvalid(p, sn.CIDR, addrs); err != nil {
		return plan.Plan{}, nil, err
	}
	warns := p.Warnings()
	if bareMetal {
		bmWarns, err := d.checkBareMetalCloud(ctx, cloud, bm, p, facts)
		if err != nil {
			return plan.Plan{}, nil, err
		}
		warns = append(warns, bmWarns...)
	}
	return p, warns, nil
}

// ovaName is the OVA file's name without its extension, which names the new server when the request does not.
func ovaName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	return strings.TrimSuffix(base, path.Ext(base))
}
