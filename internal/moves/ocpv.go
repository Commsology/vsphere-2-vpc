package moves

import (
	"context"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// OCPV is the OpenShift cluster a plan is read from. *ocpv.Client is the real one.
type OCPV interface {
	engine.OCPVCluster
	ListVMs(ctx context.Context, namespace string) ([]ocpv.VMSummary, error)
}

// ocpvSource connects to the cluster and gathers what the engine of an OpenShift Virtualization move needs.
func (d Deps) ocpvSource(cfg ocpv.Config) (*engine.OCPVSource, error) {
	cluster, err := d.NewOCPV(cfg)
	if err != nil {
		return nil, err
	}
	return &engine.OCPVSource{Cluster: cluster, Token: cfg.Token}, nil
}

// ocpvSettingNames are the variables that make up the OpenShift Virtualization source, as the messages name them.
const ocpvSettingNames = "OCPV_API_URL and OCPV_TOKEN"

// ocpvConfig reads the cluster login of the source d is for. A source that is not configured is source-not-configured, worded for
// what the caller was doing.
func (d Deps) ocpvConfig(subject string) (ocpv.Config, error) {
	cfg, set, err := sources.OCPVConfig(d.Getenv, d.source)
	if err != nil {
		return ocpv.Config{}, err
	}
	if !set {
		return ocpv.Config{}, help.Errorf("source-not-configured", subject, "OpenShift Virtualization", ocpvSettingNames)
	}
	return cfg, nil
}

// OCPVVMView is one VM of a namespace as the web interface lists it. It says what the cluster reports and does not judge
// whether the VM can move: a plan does that.
type OCPVVMView struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Firmware string `json:"firmware"`
}

// OCPVVMs lists the VMs of one namespace of a cluster, sorted by name. sourceName names the cluster; empty means the
// default. Settings that are missing are source-not-configured.
func (d Deps) OCPVVMs(ctx context.Context, sourceName, namespace string) (_ []OCPVVMView, err error) {
	if err := ocpv.ValidName("namespace", namespace); err != nil {
		return nil, err
	}
	d, _, err = d.at(sources.OCPV, sourceName, "")
	if err != nil {
		return nil, err
	}
	defer func() { err = d.unreachable(ctx, err) }()
	cfg, err := d.ocpvConfig("listing OpenShift Virtualization VMs")
	if err != nil {
		return nil, err
	}
	cluster, err := d.NewOCPV(cfg)
	if err != nil {
		return nil, err
	}
	vms, err := cluster.ListVMs(ctx, namespace)
	if err != nil {
		return nil, err
	}
	out := make([]OCPVVMView, 0, len(vms))
	for _, v := range vms {
		out = append(out, OCPVVMView{Name: v.Name, State: v.Status, Firmware: v.Firmware})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// proposeOCPV proposes a plan for one VM of an OpenShift cluster. The cluster is asked for the VM (its volumes, firmware,
// interfaces and guest); IBM Cloud is asked for the subnet and images. Every reason the VM cannot be moved is reported
// together. The cluster's token goes into no message and no plan.
func (d Deps) proposeOCPV(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	if req.Warm {
		return plan.Plan{}, nil, help.Errorf("move-warm-needs-vsphere")
	}
	if req.AllowTurnOff {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-ocpv-takes-no-option", "the allow-turn-off option"))}
	}
	if err := ocpv.ValidName("namespace", req.Namespace); err != nil {
		return plan.Plan{}, nil, help.Refusals{help.FromError(err)}
	}
	if err := ocpv.ValidName("VM", req.VM); err != nil {
		return plan.Plan{}, nil, help.Refusals{help.FromError(err)}
	}
	cfg, err := d.ocpvConfig("an OpenShift Virtualization plan")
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
	cluster, err := d.NewOCPV(cfg)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	vm, err := cluster.DescribeVM(ctx, req.Namespace, req.VM)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	disks, refusals := ocpvDisks(vm, req.StopSource)
	bareMetal := req.TargetKind == plan.TargetBareMetal
	if bareMetal && vm.Firmware == "bios" {
		// a VM that boots by BIOS boots on no bare metal server: refused now by the rule the check step applies to the copied
		// disk, before the VM is stopped for a copy that step would refuse
		refusals = append(refusals, help.Errorf("bm-no-efi-partition"))
	}
	if len(refusals) > 0 {
		var r help.Refusals
		for _, e := range refusals {
			r = append(r, help.FromError(e))
		}
		return plan.Plan{}, nil, r
	}
	var nics []plan.NIC
	for i, n := range vm.NICs {
		nics = append(nics, plan.NIC{Key: int32(i), Label: n.Name, MAC: n.MAC, IPs: n.IPs})
	}
	nics = plan.MarkCarried(nics, req.IP)
	ip := req.IP
	if ip == "" {
		for _, n := range nics {
			if n.Carried {
				ip = ocpvReportedIPv4(n.IPs)
			}
		}
		if ip == "" {
			return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-ocpv-needs-ip"))}
		}
	}
	guest, err := ocpvGuestOS(vm, req.StockImage)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	boot := ocpvBootDisk(disks)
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
		if profile, err = plan.ProposeProfile(profiles, vm.CPUs, int(vm.MemoryMB), vm.Firmware); err != nil {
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
	p := plan.Plan{Version: 1, Kind: plan.SourceOCPV, Mode: plan.ModeCold,
		VM:   plan.Source{Name: vm.Name, NICs: nics},
		OCPV: &plan.OCPV{Namespace: vm.Namespace, VM: vm.Name, StopSource: req.StopSource},
		Guest: plan.Guest{Family: family, OS: vm.GuestPrettyName, OSSystem: guest.System, OSVersion: guest.Version, Firmware: vm.Firmware,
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
		p.Disks = append(p.Disks, plan.Disk{Name: dk.Name, SizeBytes: dk.SizeBytes, Role: role, CapacityGB: gb, VolumeProfile: plan.VolumeProfileFor(role, gb)})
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

// ocpvDisks checks the VM and its disks against everything the tool refuses, and lists the disks to move in the VM's
// order. Every refusal is returned, not only the first. stopSource says the plan lets the tool stop a running VM.
func ocpvDisks(vm ocpv.VM, stopSource bool) ([]ocpv.Disk, []error) {
	var errs []error
	switch vm.Status {
	case "Stopped":
	case "Running":
		if !stopSource {
			errs = append(errs, help.Errorf("ocpv-vm-running", vm.Name))
		}
	default:
		status := vm.Status
		if status == "" {
			status = "in a state the cluster does not report"
		}
		errs = append(errs, help.Errorf("ocpv-vm-state", vm.Name, status))
	}
	var out []ocpv.Disk
	refused := false
	for _, dk := range vm.Disks {
		switch {
		case dk.Kind == ocpv.KindOther:
			continue // cloud-init, config map, secret and similar volumes hold no data to carry
		case dk.Kind != ocpv.KindPVC && dk.Kind != ocpv.KindDataVolume:
			errs = append(errs, help.Errorf("ocpv-volume-not-carried", dk.Name, vm.Name, dk.Kind))
			refused = true
		case dk.Hotplug:
			errs = append(errs, help.Errorf("ocpv-hotplug-volume", dk.Name, vm.Name))
			refused = true
		case dk.SizeBytes <= 0:
			errs = append(errs, help.Errorf("ocpv-disk-size-unknown", dk.Name, vm.Name))
			refused = true
		default:
			out = append(out, dk)
		}
	}
	if len(out) == 0 && !refused {
		errs = append(errs, help.Errorf("ocpv-no-disks", vm.Name))
	}
	if len(out) > 13 {
		errs = append(errs, help.Errorf("plan-data-disks-over-12", len(out)-1))
	}
	return out, errs
}

// ocpvBootDisk is the name of the disk with the lowest bootOrder, or the first disk when none has one.
func ocpvBootDisk(disks []ocpv.Disk) string {
	boot := disks[0]
	for _, dk := range disks {
		if dk.BootOrder > 0 && (boot.BootOrder == 0 || dk.BootOrder < boot.BootOrder) {
			boot = dk
		}
	}
	return boot.Name
}

// ocpvReportedIPv4 is the first IPv4 address of the list that is not link-local.
func ocpvReportedIPv4(ips []string) string {
	for _, s := range ips {
		if a, err := netip.ParseAddr(s); err == nil && a.Is4() && !a.IsLinkLocalUnicast() && !a.IsLoopback() {
			return s
		}
	}
	return ""
}

// ocpvGuestOS is the guest's system and version. The cluster has the guest agent's report only while the VM runs with the
// agent. The report is read as VMware Tools' name is: the agent's id and version id are made into a name guestos reads.
// With no report, the stock image the request names says which system the guest is.
func ocpvGuestOS(vm ocpv.VM, stockImage string) (guestos.OS, error) {
	if vm.GuestID != "" {
		return guestOSOf("", "", ocpvGuestText(vm), stockImage)
	}
	if stockImage == "" {
		return guestos.OS{}, help.Errorf("ocpv-guest-os-unknown", vm.Name)
	}
	if held, ok := guestos.FromImage(stockImage); ok {
		return held, nil
	}
	return guestos.FromVSphere("", "", stockImage)
}

// ocpvGuestText turns the agent's guestOSInfo into a name such as "ubuntu 24.04", "rhel 9" or "Windows Server 2022
// Standard". A Linux id is joined to its version id, whole for Ubuntu (22.04 and 24.04 are different releases) and the
// major number for the rest (RHEL 9.4 is RHEL 9). With no version id the text names no version, so guestos refuses it.
func ocpvGuestText(vm ocpv.VM) string {
	id := strings.ToLower(vm.GuestID)
	if id == "mswindows" {
		return vm.GuestPrettyName + " " + vm.GuestVersionID
	}
	v := vm.GuestVersionID
	if id != "ubuntu" {
		if i := strings.IndexAny(v, ". "); i >= 0 {
			v = v[:i]
		}
		if _, err := strconv.Atoi(v); err != nil {
			v = ""
		}
	}
	return strings.TrimSpace(id + " " + v)
}
