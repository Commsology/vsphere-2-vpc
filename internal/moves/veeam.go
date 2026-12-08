package moves

import (
	"context"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// The size a Veeam plan with no --profile asks for, because VBR reports no CPU or memory: what the B-6 backups ran on.
const (
	defaultVeeamCPU, defaultVeeamMemoryGB               = 2, 8
	defaultVeeamWindowsCPU, defaultVeeamWindowsMemoryGB = 4, 16
)

// BackupLister is what proposing a Veeam plan and listing the backups need of VBR beyond what a move needs. The value
// NewBackup returns has these methods.
type BackupLister interface {
	VMs(ctx context.Context) ([]vbr.VM, error)
	RestorePoints(ctx context.Context, f vbr.RestorePointFilter) ([]vbr.RestorePoint, error)
	FinishedScans(ctx context.Context) (map[string]bool, error)
}

// RestorePointView is a restore point with whether VBR scanned it: its malwareStatus is Clean, Infected or Suspicious
// (VBR's inline scan), or an antivirus scan finished with a verdict.
type RestorePointView struct {
	vbr.RestorePoint
	Scanned bool `json:"scanned"`
}

// lister logs in to VBR and returns it as the lister, with what a move needs of it. subject is what the caller was
// doing, for source-not-configured.
func (d Deps) lister(subject string) (engine.Backup, BackupLister, error) {
	bk, err := d.backup(subject)
	if err != nil {
		return nil, nil, err
	}
	l, ok := bk.(BackupLister)
	if !ok {
		return nil, nil, help.Errorf("source-not-configured", subject, "VBR", vbrSettingNames)
	}
	return bk, l, nil
}

// Backups lists the machines VBR holds restore points of, by VBR's name for them. sourceName names the VBR server; empty
// means the default.
func (d Deps) Backups(ctx context.Context, sourceName string) (_ []vbr.VM, err error) {
	d, _, err = d.at(sources.VBR, sourceName, "")
	if err != nil {
		return nil, err
	}
	defer func() { err = d.unreachable(ctx, err) }()
	_, l, err := d.lister("listing Veeam backups")
	if err != nil {
		return nil, err
	}
	return l.VMs(ctx)
}

// RestorePoints lists the restore points of one machine, newest first, each with whether it was scanned. sourceName
// names the VBR server; empty means the default.
func (d Deps) RestorePoints(ctx context.Context, sourceName, machine string) (_ []RestorePointView, err error) {
	d, _, err = d.at(sources.VBR, sourceName, "")
	if err != nil {
		return nil, err
	}
	defer func() { err = d.unreachable(ctx, err) }()
	_, l, err := d.lister("listing Veeam backups")
	if err != nil {
		return nil, err
	}
	rps, err := machineRestorePoints(ctx, l, machine)
	if err != nil {
		return nil, err
	}
	scans, err := l.FinishedScans(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RestorePointView, 0, len(rps))
	for _, rp := range rps {
		out = append(out, RestorePointView{RestorePoint: rp, Scanned: scans[rp.ID] || rp.ScannedInline()})
	}
	return out, nil
}

// machineRestorePoints are the restore points VBR names for the machine, newest first.
func machineRestorePoints(ctx context.Context, l BackupLister, machine string) ([]vbr.RestorePoint, error) {
	all, err := l.RestorePoints(ctx, vbr.RestorePointFilter{})
	if err != nil {
		return nil, err
	}
	var rps []vbr.RestorePoint
	for _, rp := range all {
		if rp.Name == machine {
			rps = append(rps, rp)
		}
	}
	sort.SliceStable(rps, func(i, j int) bool { return rps[i].CreationTime.After(rps[j].CreationTime) })
	return rps, nil
}

// proposeVeeam proposes a Veeam plan: the restore point and its disks come from VBR, the subnet and images from IBM
// Cloud, and nothing from vCenter. VBR reports no CPU or memory, so the request must give the profile. An address is
// proposed never; one the request gives is carried and checked against the subnet.
func (d Deps) proposeVeeam(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	if req.Warm {
		return plan.Plan{}, nil, help.Errorf("move-warm-needs-vsphere")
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
	bk, l, err := d.lister("a Veeam plan")
	if err != nil {
		return plan.Plan{}, nil, err
	}
	cloud, err := d.vpcClient(region)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	rps, err := machineRestorePoints(ctx, l, req.VM)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	rp, notes, err := vbr.ChooseRestorePoint(req.RestorePoint, rps)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	profile := req.Profile
	if profile == "" {
		cpu, memGB := defaultVeeamCPU, defaultVeeamMemoryGB
		if strings.EqualFold(rp.GuestOSFamily, "windows") {
			cpu, memGB = defaultVeeamWindowsCPU, defaultVeeamWindowsMemoryGB
		}
		profiles, perr := cloud.Profiles(ctx)
		if perr != nil {
			return plan.Plan{}, nil, perr
		}
		propose := func() (string, error) { return plan.ProposeProfile(profiles, cpu, memGB*1024, req.Firmware) }
		if req.Firmware == "bios" {
			propose = func() (string, error) { return plan.ProposeBIOSProfile(profiles, cpu, memGB*1024) }
		}
		if profile, err = propose(); err != nil {
			return plan.Plan{}, nil, err
		}
		notes = append(notes, help.New("plan-veeam-profile-defaulted", profile, cpu, memGB))
	}
	vdisks, err := bk.RestorePointDisks(ctx, rp.ID)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	scans, err := l.FinishedScans(ctx)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	var disks []plan.SourceDisk
	for _, vd := range vdisks {
		disks = append(disks, plan.SourceDisk{Name: vd.Name, SizeBytes: vd.Capacity})
	}
	bootDisk := ""
	if req.BootDisk != "" {
		if bootDisk, err = plan.ResolveBootDisk(req.BootDisk, disks); err != nil {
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
	images, err := cloud.Images(ctx)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	stockImage := req.StockImage
	if stockImage == "" {
		if stockImage, err = pickVeeamStockImage(images, rp.GuestOSFamily); err != nil {
			return plan.Plan{}, nil, err
		}
		if !strings.EqualFold(rp.GuestOSFamily, "windows") {
			notes = append(notes, help.New("plan-veeam-stock-image-assumed", stockImage))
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
		name = serverName(rp.Name) + "-restored"
	}
	p := plan.ProposeVeeam(
		plan.RestorePointInfo{ID: rp.ID, Name: rp.Name, Type: rp.Type, GuestOSFamily: rp.GuestOSFamily, MalwareStatus: rp.MalwareStatus, Scanned: scans[rp.ID] || rp.ScannedInline()},
		disks,
		plan.Choices{Region: region, Zone: sn.Zone, ResourceGroup: sn.ResourceGroup, VPC: sn.VPC, Subnet: sn.Name, IP: req.IP,
			Name: name, BootDisk: bootDisk, Profile: profile, Firmware: req.Firmware, StockImage: stockImage, SSHKey: req.SSHKey, Licence: req.Licence, AcceptDoubleCharge: req.AcceptDoubleCharge,
			Worker: plan.Worker{Profile: workerProfile, Image: workerImage, BootGB: workerBootGB, Prebuilt: workerPrebuilt}})
	p.Backup.Malware.Reason = req.MalwareReason
	p.Target.Tags = req.Tags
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
	minGB, err := cloud.ImageMinimumGB(ctx, p.Target.StockImage)
	if err != nil {
		return plan.Plan{}, nil, help.Errorf("image-check-failed", "stock", p.Target.StockImage, err)
	}
	raiseBoot(p.Disks, minGB)
	raiseToProfileMinimum(p.Disks)
	if err := raisePrebuiltWorkerBoot(ctx, cloud, &p.Worker); err != nil {
		return plan.Plan{}, nil, err
	}
	var addrs vpc.SubnetAddresses
	if req.IP != "" {
		if addrs, err = cloud.SubnetAddresses(ctx, sn.VPC, sn.Name); err != nil {
			return plan.Plan{}, nil, help.Errorf("fixed-ip-check-failed", req.IP, sn.Name, err)
		}
	}
	addrs.CIDR = sn.CIDR
	if err := refuseIfInvalid(p, sn.CIDR, addrs); err != nil {
		return plan.Plan{}, nil, err
	}
	return p, append(notes, p.Warnings()...), nil
}

// pickVeeamStockImage chooses the stock image of a Veeam plan. A Windows backup gets the newest IBM Windows Server
// image. VBR does not say which Linux distribution a backup holds, so a Linux backup gets the newest Ubuntu image, the
// one that carries no licence charge; the move reads the guest's distribution from the presented disks before it
// writes anything and stops if a Red Hat or SUSE guest does not fit that image, so the plan says it assumed it.
func pickVeeamStockImage(images []vpc.Image, family string) (string, error) {
	if strings.EqualFold(family, "windows") {
		if n, ok := newestImage(images, "windows-server", "amd64"); ok {
			return n, nil
		}
		return "", help.Errorf("plan-no-image-found", "the region has no available stock image for Windows Server")
	}
	if n, ok := newestImage(images, "ubuntu", "amd64"); ok {
		return n, nil
	}
	return "", help.Errorf("plan-no-image-found", "VBR does not say which Linux distribution the backup holds and the region has no available Ubuntu stock image to assume; give the stock image")
}
