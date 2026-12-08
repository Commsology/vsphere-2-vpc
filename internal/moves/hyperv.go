package moves

import (
	"context"
	"net/netip"
	"path"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// HyperV is the Hyper-V host a plan is read from. *hyperv.Client is the real one.
type HyperV interface {
	// DescribeVM, Stop and Start are what the engine of a Hyper-V move needs of the host.
	engine.HyperVHost
	ListVMs(ctx context.Context) ([]hyperv.VMSummary, error)
	// ShareRoot is the folder on the host that an SMB share serves.
	ShareRoot(ctx context.Context, name string) (string, error)
}

// hypervSettingNames are the variables that make up the Hyper-V source, as the messages name them.
const hypervSettingNames = "HYPERV_URL, HYPERV_USERNAME, HYPERV_PASSWORD and HYPERV_SHARE"

// hypervConfig reads the Hyper-V login of the source d is for. A source that is not configured is source-not-configured, worded
// for what the caller was doing.
func (d Deps) hypervConfig(subject string) (hyperv.Config, error) {
	cfg, set, err := sources.HyperVConfig(d.Getenv, d.source)
	if err != nil {
		return hyperv.Config{}, err
	}
	if !set {
		return hyperv.Config{}, help.Errorf("source-not-configured", subject, "Hyper-V", hypervSettingNames)
	}
	return cfg, nil
}

// HyperVVMView is one VM of the Hyper-V host as the web interface lists it. It says what the host reports and does not
// judge whether the VM can move: a plan does that.
type HyperVVMView struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Generation int    `json:"generation"`
}

// HyperVVMs lists the VMs of a Hyper-V host, sorted by name. sourceName names the host; empty means the default. Hyper-V
// settings that are missing are source-not-configured.
func (d Deps) HyperVVMs(ctx context.Context, sourceName string) (_ []HyperVVMView, err error) {
	d, _, err = d.at(sources.HyperV, sourceName, "")
	if err != nil {
		return nil, err
	}
	defer func() { err = d.unreachable(ctx, err) }()
	cfg, err := d.hypervConfig("listing Hyper-V VMs")
	if err != nil {
		return nil, err
	}
	host, err := d.NewHyperV(cfg)
	if err != nil {
		return nil, err
	}
	vms, err := host.ListVMs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]HyperVVMView, 0, len(vms))
	for _, v := range vms {
		out = append(out, HyperVVMView{Name: v.Name, State: v.State, Generation: v.Generation})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// hypervSource connects to the host and gathers what the engine of a Hyper-V move needs: the host, and the login and share
// the worker reads the disks with.
func (d Deps) hypervSource(cfg hyperv.Config) (*engine.HyperVSource, error) {
	host, err := d.NewHyperV(cfg)
	if err != nil {
		return nil, err
	}
	src := &engine.HyperVSource{Host: host, Share: cfg.Share, Username: cfg.Username, Password: cfg.Password, NoEncryption: cfg.NoSMBEncryption}
	if cfg.Kerberos() {
		src.KrbRealm, src.KrbConf, src.HostAddr = cfg.KrbRealm, hyperv.Krb5Conf(cfg.KrbRealm, cfg.KrbKDC), cfg.HostAddr
	}
	return src, nil
}

// proposeHyperV proposes a plan for one VM of a Hyper-V host. The host is asked for the VM (its disks, firmware,
// network cards and guest) and the share that holds its disks; IBM Cloud is asked for the subnet and images. Every
// reason the VM cannot be moved is reported together. The host's password goes into no message and no plan.
func (d Deps) proposeHyperV(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	if req.Warm {
		return plan.Plan{}, nil, help.Errorf("move-warm-needs-vsphere")
	}
	if req.AllowTurnOff && !req.StopSource {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-hyperv-turnoff-needs-stop"))}
	}
	if strings.TrimSpace(req.VM) == "" {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("hyperv-vm-name-invalid", req.VM))}
	}
	cfg, err := d.hypervConfig("a Hyper-V plan")
	if err != nil {
		return plan.Plan{}, nil, err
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
	host, err := d.NewHyperV(cfg)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	vm, err := host.DescribeVM(ctx, req.VM)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	_, shareName, folder, err := cfg.ShareParts()
	if err != nil {
		return plan.Plan{}, nil, err
	}
	root, err := host.ShareRoot(ctx, shareName)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	if folder != "" {
		root = strings.TrimRight(root, `\`) + `\` + folder
	}
	disks, refusals := hypervDisks(vm, root, cfg.Share, req.StopSource)
	bareMetal := req.TargetKind == plan.TargetBareMetal
	if bareMetal && vm.Firmware() == "bios" {
		// a generation 1 VM boots by BIOS, which no bare metal server starts: refused now by the rule the check step applies
		// to the copied disk, before the VM is stopped for a copy that step would refuse
		refusals = append(refusals, help.Errorf("bm-no-efi-partition"))
	}
	if len(refusals) > 0 {
		var r help.Refusals
		for _, e := range refusals {
			r = append(r, help.FromError(e))
		}
		return plan.Plan{}, nil, r
	}
	ip := req.IP
	if ip == "" {
		if ip = reportedIPv4(vm); ip == "" {
			return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-hyperv-needs-ip"))}
		}
	}
	guest, err := hypervGuestOS(vm, req.StockImage)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	boot := bootDiskOf(vm, disks)
	if req.BootDisk != "" {
		var src []plan.SourceDisk
		for _, dk := range disks {
			src = append(src, plan.SourceDisk{Name: dk.Name, SizeBytes: dk.SizeBytes})
		}
		if boot, err = plan.ResolveBootDisk(req.BootDisk, src); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	cloud, err := d.vpcClient(region)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	subnetID, err := requestSubnetID(ctx, cloud, req.Subnet)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	sn, err := cloud.SubnetByID(ctx, subnetID)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	profile := req.Profile
	// a bare metal profile is the engineer's choice, or listed by the cloud check below: it is not sized from the VM
	if profile == "" && !bareMetal {
		profiles, perr := cloud.Profiles(ctx)
		if perr != nil {
			return plan.Plan{}, nil, perr
		}
		if profile, err = plan.ProposeProfile(profiles, vm.CPUs, int(vm.MemoryMB), vm.Firmware()); err != nil {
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
		name = serverName(vm.Name)
	}
	licence := req.Licence
	if licence == "" {
		licence = plan.LicenceIBM
	}
	family := "linux"
	if guest.System == "windows-server" {
		family = "windows"
	}
	p := plan.Plan{Version: 1, Kind: plan.SourceHyperV, Mode: plan.ModeCold,
		VM:     plan.Source{Name: vm.Name},
		HyperV: &plan.HyperV{VM: vm.Name, Host: cfg.Host(), StopSource: req.StopSource, AllowTurnOff: req.AllowTurnOff},
		Guest: plan.Guest{Family: family, OS: vm.GuestOSName, OSSystem: guest.System, OSVersion: guest.Version, Firmware: vm.Firmware(),
			Licence: licence, AcceptDoubleCharge: req.AcceptDoubleCharge},
		Target: plan.Target{Region: region, Zone: sn.Zone, ResourceGroup: sn.ResourceGroup, VPC: sn.VPC, Subnet: sn.Name, IP: ip,
			Name: name, Profile: profile, StockImage: stockImage, SSHKey: req.SSHKey, Tags: req.Tags, Kind: req.TargetKind},
		Worker: plan.Worker{Profile: workerProfile, Image: workerImage, BootGB: workerBootGB, Prebuilt: workerPrebuilt}}
	for _, dk := range disks {
		role := plan.RoleData
		if dk.Name == boot {
			role = plan.RoleBoot
		}
		gb := int((dk.SizeBytes + (1 << 30) - 1) >> 30)
		p.Disks = append(p.Disks, plan.Disk{Name: dk.Name, SourcePath: dk.SourcePath, SizeBytes: dk.SizeBytes, Role: role, CapacityGB: gb, VolumeProfile: plan.VolumeProfileFor(role, gb)})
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
		return plan.Plan{}, nil, help.Errorf("fixed-ip-check-failed", ip, sn.Name, err)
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

// hypervDisk is a disk of a VM that can be moved: the name it has in the plan, and its file under the share.
type hypervDisk struct {
	Name       string
	SourcePath string
	SizeBytes  int64
}

// hypervDisks checks the VM and its disks against everything the tool refuses, and lists the disks to move in the host's
// order. Every refusal is returned, not only the first. stopSource says the plan lets the tool shut a running VM down.
func hypervDisks(vm hyperv.VM, root, share string, stopSource bool) ([]hypervDisk, []error) {
	var errs []error
	switch vm.State {
	case "Off":
	case "Running":
		if !stopSource {
			errs = append(errs, help.Errorf("hyperv-vm-running", vm.Name))
		}
	default:
		errs = append(errs, help.Errorf("hyperv-vm-state", vm.Name, vm.State))
	}
	if vm.HasCheckpoints {
		errs = append(errs, help.Errorf("hyperv-checkpoints", vm.Name))
	}
	if vm.Firmware() == "" {
		errs = append(errs, help.Errorf("hyperv-generation-unsupported", vm.Name, vm.Generation))
	}
	if len(vm.Disks) == 0 {
		errs = append(errs, help.Errorf("hyperv-no-disks", vm.Name))
	}
	var out []hypervDisk
	used := map[string]bool{}
	for _, dk := range vm.Disks {
		switch {
		case dk.PassThrough:
			errs = append(errs, help.Errorf("hyperv-pass-through-disk", vm.Name))
			continue
		case dk.Shared:
			errs = append(errs, help.Errorf("hyperv-shared-disk", dk.Path, vm.Name))
			continue
		case dk.Parent != "" && !vm.HasCheckpoints:
			errs = append(errs, help.Errorf("hyperv-differencing-disk", dk.Path, vm.Name, dk.Parent))
			continue
		case dk.Parent != "":
			continue // the checkpoint's chain, already refused
		case dk.Format != "vhdx" && dk.Format != "vhd":
			errs = append(errs, help.Errorf("hyperv-disk-format-unknown", dk.Path, vm.Name))
			continue
		}
		rel, ok := underShare(root, dk.Path)
		if !ok {
			errs = append(errs, help.Errorf("hyperv-disk-outside-share", dk.Path, vm.Name, share))
			continue
		}
		name := path.Base(rel)
		if used[strings.ToLower(name)] {
			name = strings.ReplaceAll(rel, "/", "_")
		}
		used[strings.ToLower(name)] = true
		out = append(out, hypervDisk{Name: name, SourcePath: rel, SizeBytes: dk.SizeBytes})
	}
	return out, errs
}

// underShare says whether a Windows path is inside root, and gives its path below root with forward slashes. Windows
// paths do not distinguish case; a path that only starts with the same letters as root is not inside it.
func underShare(root, file string) (string, bool) {
	root = strings.TrimRight(strings.ReplaceAll(root, "/", `\`), `\`)
	file = strings.ReplaceAll(file, "/", `\`)
	if root == "" || len(file) <= len(root)+1 || !strings.EqualFold(file[:len(root)], root) || file[len(root)] != '\\' {
		return "", false
	}
	rest := file[len(root)+1:]
	for _, part := range strings.Split(rest, `\`) {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return strings.ReplaceAll(rest, `\`, "/"), true
}

// bootDiskOf is the name of the disk the VM's boot order starts with, or the first disk when the host did not say.
func bootDiskOf(vm hyperv.VM, disks []hypervDisk) string {
	i := 0
	for _, dk := range vm.Disks {
		if dk.PassThrough || dk.Parent != "" || (dk.Format != "vhdx" && dk.Format != "vhd") {
			continue
		}
		if dk.Boot {
			return disks[i].Name
		}
		i++
	}
	return disks[0].Name
}

// reportedIPv4 is the first IPv4 address of the VM that is not link-local, from the cards in order.
func reportedIPv4(vm hyperv.VM) string {
	for _, n := range vm.NICs {
		for _, s := range n.IPs {
			if a, err := netip.ParseAddr(s); err == nil && a.Is4() && !a.IsLinkLocalUnicast() && !a.IsLoopback() {
				return s
			}
		}
	}
	return ""
}

// hypervGuestOS is the guest's system and version. The host reports the guest's name through the KVP exchange only while
// the VM runs with integration services, and it is read as VMware Tools' name is. With no name, the stock image the
// request names says which system the guest is.
func hypervGuestOS(vm hyperv.VM, stockImage string) (guestos.OS, error) {
	if vm.GuestOSName != "" {
		return guestOSOf("", "", hypervGuestName(vm), stockImage)
	}
	if stockImage == "" {
		return guestos.OS{}, help.Errorf("hyperv-guest-os-unknown", vm.Name)
	}
	if held, ok := guestos.FromImage(stockImage); ok {
		return held, nil
	}
	return guestos.FromVSphere("", "", stockImage)
}

// hypervGuestName is the guest's name as VMware Tools would give it. A Windows guest's OSName is the product name with its
// version. A Linux guest's integration services give OSName with no version ("Ubuntu") and the version in OSMajorVersion
// ("24.04", or "9"); OSVersion is the kernel's release there, so it is not used. A name that already has a digit is kept.
func hypervGuestName(vm hyperv.VM) string {
	name := vm.GuestOSName
	if strings.HasPrefix(strings.ToLower(name), "windows") || vm.GuestOSMajor == "" || strings.ContainsAny(name, "0123456789") {
		return name
	}
	return name + " " + vm.GuestOSMajor
}
