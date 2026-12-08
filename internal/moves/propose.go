package moves

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// The defaults of a proposal: the region, and the profile and boot volume size of the worker.
const (
	DefaultRegion        = "eu-de"
	DefaultWorkerProfile = "bx2-4x16"
	DefaultWorkerBootGB  = 50
)

// ProposeRequest is what a plan is proposed from. Empty fields are proposed from the VM and the region.
type ProposeRequest struct {
	VM          string `json:"vm"`
	Subnet      string `json:"subnet"`
	IP          string `json:"ip"`
	Region      string `json:"region"`
	Name        string `json:"name"`
	Profile     string `json:"profile"`
	StockImage  string `json:"stockImage"`
	WorkerImage string `json:"workerImage"`
	// WorkerPrebuilt says the worker image already holds every package, so the worker gets no package step.
	WorkerPrebuilt bool     `json:"workerPrebuilt"`
	WorkerProfile  string   `json:"workerProfile"`
	SSHKey         string   `json:"sshKey"`
	WorkerBootGB   int      `json:"workerBootGB"`
	Warm           bool     `json:"warm"`
	Tags           []string `json:"tags"`
	// SecurityGroups are names or ids of security groups of the subnet's VPC; the plan gives them to the new server and
	// to the worker.
	SecurityGroups []string `json:"securityGroups"`
	// WorkerSecurityGroups, when set, are the worker's own security groups instead of SecurityGroups.
	WorkerSecurityGroups []string `json:"workerSecurityGroups"`
	// Source is plan.SourceVSphere (also when empty), plan.SourceVeeam, plan.SourceOVA, plan.SourceHyperV or plan.SourceOCPV. With veeam, VM is VBR's name for
	// the machine; with ova, VM is unused and OVA is the file; with hyperv, VM is the VM's name on the Hyper-V host; with ocpv, VM is the VirtualMachine's name in Namespace.
	Source string `json:"source"`
	// OVA is the https address of the OVA file of an ova plan. Its query string is a secret: it goes into the plan file
	// and nowhere else.
	OVA string `json:"ova"`
	// SHA256 is the SHA-256 of the OVA file; the worker checks the download against it when it is set.
	SHA256 string `json:"sha256"`
	// Namespace, in an OpenShift Virtualization plan, is the namespace of the VM, which VM names.
	Namespace string `json:"namespace"`
	// StopSource, in a Hyper-V or OpenShift Virtualization plan, lets the tool stop the VM if it is running (hyperv.stopSource, ocpv.stopSource).
	StopSource bool `json:"stopSource"`
	// AllowTurnOff, in a Hyper-V plan, lets the tool turn the VM off when the guest does not shut down in time (hyperv.allowTurnOff).
	AllowTurnOff bool `json:"allowTurnOff"`
	// WorkerScratchGB is the scratch space of the worker for an OVA, in GB; 0 means plan.DefaultScratchGB.
	WorkerScratchGB int `json:"workerScratchGB"`
	// RestorePoint is a restore point id, latest, latest-full, or a date; empty means latest.
	RestorePoint string `json:"restorePoint"`
	// BootDisk is a disk name, largest, or a 1-based position in the list the refusals print; empty leaves the choice to the plan.
	BootDisk string `json:"bootDisk"`
	// MalwareReason is why a restore point VBR marks Suspicious or Infected may be moved.
	MalwareReason string `json:"malwareReason"`
	// Licence is ibm or keep; empty means ibm.
	Licence string `json:"licence"`
	// AcceptDoubleCharge allows licence keep on IBM's stock image of the guest's operating system (guest.acceptDoubleCharge).
	AcceptDoubleCharge bool `json:"acceptDoubleCharge"`
	// AcceptNetworkStorageLeft says a Classic server's attached Block and File Storage stays in Classic
	// (classic.acceptNetworkStorageLeft). Only a Classic plan takes it.
	AcceptNetworkStorageLeft bool `json:"acceptNetworkStorageLeft"`
	// Firmware is bios or efi: what a Veeam backup boots with, which VBR's REST API does not report. Empty means not known.
	Firmware string `json:"firmware"`
	// Mapping names a saved mapping; it fills the subnet, volume profiles, resource group and tags the request leaves empty.
	Mapping string `json:"mapping"`
	// DiskKeys says where the move reads the key of each encrypted disk; it goes into guest.diskKeys. They are
	// references, never key values.
	DiskKeys []plan.DiskKey `json:"diskKeys"`
	// BitLockerAfterMove is keep or suspend; empty means keep. It goes into guest.bitlockerAfterMove (issue #314).
	BitLockerAfterMove string `json:"bitlockerAfterMove"`
	// SourceName names the source the VM is read from, of the kind Source says; empty means the default of that kind. The
	// plan names it only when it is not the default. An OVA plan ignores it.
	SourceName string `json:"sourceName,omitempty"`
	// TargetKind is plan.TargetBareMetal for a bare metal server; empty or plan.TargetVSI is a virtual server.
	TargetKind string `json:"targetKind,omitempty"`
	// NICDriver is the bare metal network card driver choice, same-kernel, newer-kernel or refuse; empty leaves the
	// plan at its default (same-kernel). KeepFailedHours is how long a failed bare metal server is kept; nil leaves the
	// default (2). BareMetalDrives moves a disk to another server drive than the one proposed. All three need
	// TargetKind bare-metal.
	NICDriver       string               `json:"nicDriver,omitempty"`
	KeepFailedHours *int                 `json:"keepFailedHours,omitempty"`
	BareMetalDrives []plan.BareMetalDisk `json:"bareMetalDrives,omitempty"`
	// ReuseServer names an existing bare metal server the move reinitializes instead of ordering one, and ConfirmWipe
	// says the engineer accepts the wipe of a server this tool did not make. Both need TargetKind bare-metal.
	ReuseServer string `json:"reuseServer,omitempty"`
	ConfirmWipe bool   `json:"confirmWipe,omitempty"`

	// resolvedSource is the name of the source Propose resolved for the VM, the default's too; a mapping's per-source
	// block is looked up by it. Empty when no source was resolved.
	resolvedSource string
}

// Propose reads the VM from vCenter and the subnet from IBM Cloud and proposes a plan. A plan that would be refused
// comes back as help.Refusals. The warnings are for the person who reads the plan.
func (d Deps) Propose(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	sd, src := d, (*sources.Source)(nil)
	if k, ok := sources.KindOfPlan(req.Source); ok {
		var err error
		if sd, src, err = d.at(k, req.SourceName, ""); err != nil {
			if err == d.SourcesFault {
				return plan.Plan{}, nil, err
			}
			return plan.Plan{}, nil, help.Refusals{help.FromError(err)}
		}
	}
	if src != nil {
		req.resolvedSource = src.Name
	}
	p, warnings, err := sd.propose(ctx, req)
	if err != nil {
		return plan.Plan{}, nil, sd.unreachable(ctx, err)
	}
	if src != nil && !src.Default {
		p.SourceName = src.Name
	}
	more, err := d.checkWorkerSSH(ctx, p)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	return p, append(warnings, more...), nil
}

func (d Deps) propose(ctx context.Context, req ProposeRequest) (plan.Plan, []help.Message, error) {
	vm, subnet, ip, region, name, profile, stockImage, workerImage, workerProfile, sshKey := req.VM, req.Subnet, req.IP, req.Region, req.Name, req.Profile, req.StockImage, req.WorkerImage, req.WorkerProfile, req.SSHKey
	workerBootGB, warm, tags := req.WorkerBootGB, req.Warm, req.Tags
	workerImage, workerPrebuilt := d.prebuiltWorkerChoice(workerImage, req.WorkerPrebuilt)
	if req.TargetKind != plan.TargetBareMetal && (req.NICDriver != "" || req.KeepFailedHours != nil || len(req.BareMetalDrives) > 0 || req.ReuseServer != "" || req.ConfirmWipe) {
		return plan.Plan{}, nil, help.Refusals{help.New("bm-block-on-vsi-target")}
	}
	if kind := (plan.Plan{Kind: req.Source}).SourceKind(); req.TargetKind == plan.TargetBareMetal && !plan.BareMetalSource(kind) {
		return plan.Plan{}, nil, help.Refusals{help.New("bm-source-not-vsphere", kind, plan.BareMetalSourceList())}
	}
	if workerPrebuilt && workerImage == "" {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-worker-prebuilt-no-image"))}
	}
	if req.Source != plan.SourceOVA && (req.OVA != "" || req.SHA256 != "" || req.WorkerScratchGB != 0) {
		option := "the OVA address"
		if req.OVA == "" {
			option = "the OVA checksum"
			if req.SHA256 == "" {
				option = "the worker scratch size"
			}
		}
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-ova-option-needs-ova", option))}
	}
	if req.Source != plan.SourceOCPV && req.Namespace != "" {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-ocpv-option-needs-ocpv", "the namespace option"))}
	}
	if req.Source != plan.SourceHyperV && req.Source != plan.SourceOCPV && (req.StopSource || req.AllowTurnOff) {
		option := "the stop-source option"
		if !req.StopSource {
			option = "the allow-turn-off option"
		}
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-hyperv-option-needs-hyperv", option))}
	}
	switch req.Source {
	case "", plan.SourceVSphere:
	case plan.SourceVeeam:
		return d.proposeVeeam(ctx, req)
	case plan.SourceOVA:
		return d.proposeOVA(ctx, req)
	case plan.SourceHyperV:
		return d.proposeHyperV(ctx, req)
	case plan.SourceOCPV:
		return d.proposeOCPV(ctx, req)
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		return d.proposeClassic(ctx, req)
	default:
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-source-unknown", req.Source))}
	}
	if req.Firmware != "" {
		return plan.Plan{}, nil, help.Refusals{help.FromError(help.Errorf("plan-firmware-veeam-only"))}
	}
	if region == "" {
		region = DefaultRegion
	}
	if workerProfile == "" {
		workerProfile = DefaultWorkerProfile
	}
	if workerBootGB == 0 {
		workerBootGB = DefaultWorkerBootGB
	}
	cfg, err := d.vcenterConfig()
	if err != nil {
		return plan.Plan{}, nil, err
	}
	src, err := d.connectVCenter(ctx, cfg)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	defer logout(src, func(string) {})
	cloud, err := d.vpcClient(region)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	moref, err := src.FindVM(ctx, vm)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	info, err := src.Describe(ctx, moref)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	var mp mapping.Mapping
	if req.Mapping != "" {
		if mp, err = d.loadMapping(req.Mapping); err != nil {
			return plan.Plan{}, nil, err
		}
		if subnet == "" {
			if subnet, err = mappedSubnet(mp, req.resolvedSource, info, ip); err != nil {
				return plan.Plan{}, nil, err
			}
			if subnet, err = subnetIDOf(ctx, cloud, subnet, mp.Name); err != nil {
				return plan.Plan{}, nil, err
			}
		}
	}
	subnetID, err := requestSubnetID(ctx, cloud, subnet)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	sn, err := cloud.SubnetByID(ctx, subnetID)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	p := plan.Plan{Version: 1, Mode: plan.ModeCold,
		VM:    plan.Source{VCenter: cfg.URL, MoRef: moref, Name: info.Name, NICs: plan.MarkCarried(info.PlanNICs(), ip)},
		Guest: plan.Guest{Family: guestFamily(info.VM), OS: info.GuestOS, Firmware: strings.ToLower(info.Firmware), ToolsRunning: info.ToolsRunning, Licence: req.Licence, AcceptDoubleCharge: req.AcceptDoubleCharge},
		Target: plan.Target{Region: region, Zone: sn.Zone, ResourceGroup: sn.ResourceGroup, VPC: sn.VPC, Subnet: sn.Name, IP: ip,
			Name: name, Profile: profile, StockImage: stockImage, SSHKey: sshKey, Tags: tags, Kind: req.TargetKind},
		Worker: plan.Worker{Profile: workerProfile, Image: workerImage, BootGB: workerBootGB, Prebuilt: workerPrebuilt}}
	p.Guest.DiskKeys = append([]plan.DiskKey(nil), req.DiskKeys...)
	p.Guest.BitLockerAfterMove = req.BitLockerAfterMove
	p.Target.SecurityGroups, p.Worker.SecurityGroups = copyList(req.SecurityGroups), workerGroups(req)
	if warm {
		w := plan.WarmSettings{}.WithDefaults()
		p.Mode, p.Warm = plan.ModeWarm, &w
	}
	if p.Target.Name == "" {
		p.Target.Name = serverName(info.Name)
	}
	if p.Guest.Firmware == "" {
		p.Guest.Firmware = "bios"
	}
	if p.Disks, err = disksOf(info); err != nil {
		return plan.Plan{}, nil, err
	}
	var mapWarns []help.Message
	if req.Mapping != "" {
		mapWarns = applyMapping(&p, mp, req)
	}
	images, profiles := []vpc.Image(nil), []vpc.Profile(nil)
	bareMetal := p.Target.IsBareMetal()
	var (
		bm    bareMetalCloud
		facts bareMetalFacts
	)
	if bareMetal {
		p.Target.BareMetal = &plan.BareMetalTarget{NICDriver: req.NICDriver, KeepFailedHours: req.KeepFailedHours, ReuseServer: req.ReuseServer, ConfirmWipe: req.ConfirmWipe}
		if bm, err = bareMetalOf(cloud); err != nil {
			return plan.Plan{}, nil, err
		}
		if facts, err = loadBareMetal(ctx, bm, p); err != nil {
			return plan.Plan{}, nil, err
		}
	} else if p.Target.Profile == "" {
		if profiles, err = cloud.Profiles(ctx); err != nil {
			return plan.Plan{}, nil, err
		}
		if p.Target.Profile, err = plan.ProposeProfile(profiles, int(info.NumCPU), int(info.MemoryMB), p.Guest.Firmware); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	if (!bareMetal && p.Target.StockImage == "") || p.Worker.Image == "" {
		if images, err = cloud.Images(ctx); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	// the guest is written over a bare metal server's image, so the image need not be the guest's own system (spec 3.3)
	guestImage := p.Target.StockImage
	if bareMetal {
		guestImage = ""
	}
	guest, err := guestOS(info, guestImage)
	if err != nil {
		return plan.Plan{}, nil, err
	}
	p.Guest.OSSystem, p.Guest.OSVersion = guest.System, guest.Version
	switch {
	case bareMetal:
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
	default:
		if p.Target.StockImage == "" {
			if p.Target.StockImage, err = stockImageOf(images, guest); err != nil {
				return plan.Plan{}, nil, err
			}
		}
		minGB, err := cloud.ImageMinimumGB(ctx, p.Target.StockImage)
		if err != nil {
			return plan.Plan{}, nil, help.Errorf("image-check-failed", "stock", p.Target.StockImage, err)
		}
		raiseBoot(p.Disks, minGB)
		raiseToProfileMinimum(p.Disks)
	}
	if req.Mapping != "" {
		mapWarns = append(mapWarns, mappedProfileUnused(p, mp, req.resolvedSource)...)
	}
	if p.Worker.Image == "" {
		if p.Worker.Image, err = pickWorkerImage(images); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	if err := raisePrebuiltWorkerBoot(ctx, cloud, &p.Worker); err != nil {
		return plan.Plan{}, nil, err
	}
	var addrs vpc.SubnetAddresses
	if ip != "" {
		if addrs, err = cloud.SubnetAddresses(ctx, sn.VPC, sn.Name); err != nil {
			return plan.Plan{}, nil, help.Errorf("fixed-ip-check-failed", ip, sn.Name, err)
		}
	}
	addrs.CIDR = sn.CIDR
	if err := refuseIfInvalid(p, sn.CIDR, addrs); err != nil {
		return plan.Plan{}, nil, err
	}
	var bmWarns []help.Message
	if bareMetal {
		if bmWarns, err = d.checkBareMetalCloud(ctx, cloud, bm, p, facts); err != nil {
			return plan.Plan{}, nil, err
		}
	}
	return p, append(append(mapWarns, p.Warnings()...), bmWarns...), nil
}

// workerGroups is the worker's security groups: its own when the request names them, otherwise the new server's. Each
// list is a separate copy.
func workerGroups(req ProposeRequest) []string {
	if len(req.WorkerSecurityGroups) > 0 {
		return copyList(req.WorkerSecurityGroups)
	}
	return copyList(req.SecurityGroups)
}

// WorkerImageSetting names the prebuilt worker image of this control server.
const WorkerImageSetting = "V2V_WORKER_IMAGE"

// WorkerSubnetSetting names the subnet that every worker goes to. Empty puts a worker in its move's target subnet.
const WorkerSubnetSetting = "V2V_WORKER_SUBNET"

// workerSubnet is the worker subnet of this control server, read from the environment as the real engines run.
func workerSubnet() string { return strings.TrimSpace(os.Getenv(WorkerSubnetSetting)) }

// prebuiltWorkerChoice decides the worker image and whether it is prebuilt. With no image requested, the server's
// V2V_WORKER_IMAGE is the image and is prebuilt. A request for that same image is prebuilt too. The request's own flag
// makes any image prebuilt. Otherwise the request stands and the image, if empty, is picked from the region's list.
func (d Deps) prebuiltWorkerChoice(requested string, flag bool) (image string, prebuilt bool) {
	server := strings.TrimSpace(d.Getenv(WorkerImageSetting))
	if requested == "" && server != "" {
		return server, true
	}
	return requested, flag || (server != "" && requested == server)
}

// raisePrebuiltWorkerBoot makes the boot volume of a prebuilt worker at least its image's minimum, which VPC enforces
// when it creates the worker. A stock worker keeps the size it was given.
func raisePrebuiltWorkerBoot(ctx context.Context, cloud VPC, w *plan.Worker) error {
	if !w.Prebuilt {
		return nil
	}
	minGB, err := cloud.ImageMinimumGB(ctx, w.Image)
	if err != nil {
		return help.Errorf("image-check-failed", "worker", w.Image, err)
	}
	if w.BootGB < minGB {
		w.BootGB = minGB
	}
	return nil
}

// refuseIfInvalid checks a plan against its subnet's range and reserved addresses. Every reason comes back in one
// help.Refusals.
func refuseIfInvalid(p plan.Plan, cidr string, addrs vpc.SubnetAddresses) error {
	if p.Target.ReusesServer() {
		// the address is the reused server's own, so the reservation it holds is not in the plan's way; the cloud check
		// compares it with the server's address
		addrs = addrs.Without(p.Target.IP)
	}
	if errs := p.Check(cidr); len(errs) > 0 {
		var r help.Refusals
		for _, e := range errs {
			r = append(r, help.FromError(e))
		}
		return r
	}
	if p.Target.IP != "" {
		if err := vpc.CheckFixedIP(p.Target.IP, addrs); err != nil {
			return help.Refusals{help.FromError(err)}
		}
	}
	return nil
}

// CheckPlan checks a plan, for instance one that was edited after it was proposed, against the subnet's range and
// reserved addresses in IBM Cloud. It returns the plan's warnings, or help.Refusals.
//
// The plan's source is checked first: a name that is not known, of another kind or at an address other than the
// plan's vm.vcenter is refused before IBM Cloud is asked.
func (d Deps) CheckPlan(ctx context.Context, p plan.Plan) ([]help.Message, error) {
	if _, _, err := d.atPlan(p); err != nil {
		if err == d.SourcesFault {
			return nil, err
		}
		return nil, help.Refusals{help.FromError(err)}
	}
	cloud, err := d.vpcClient(p.Target.Region)
	if err != nil {
		return nil, err
	}
	addrs, err := cloud.SubnetAddresses(ctx, p.Target.VPC, p.Target.Subnet)
	if err != nil {
		return nil, help.Errorf("fixed-ip-check-failed", p.Target.IP, p.Target.Subnet, err)
	}
	if err := refuseIfInvalid(p, addrs.CIDR, addrs); err != nil {
		return nil, err
	}
	if errs := p.CheckHooks(hook.Dir(d.Store.Dir())); len(errs) > 0 {
		var r help.Refusals
		for _, e := range errs {
			r = append(r, help.FromError(e))
		}
		return nil, r
	}
	if r := CheckKeys(p, KeySource{Dir: KeyDir(d.Store.Dir()), Getenv: d.Getenv, Log: d.Log}); len(r) > 0 {
		return nil, r
	}
	for _, set := range []struct {
		role   string
		groups []string
	}{{"target", p.Target.SecurityGroups}, {"worker", p.Worker.SecurityGroups}} {
		for _, g := range set.groups {
			found, err := cloud.FindSecurityGroup(ctx, p.Target.VPC, g)
			if err != nil {
				return nil, help.Errorf("security-group-check-failed", g, p.Target.VPC, err)
			}
			if !found {
				return nil, help.Refusals{help.FromError(help.Errorf("security-group-not-found", g, set.role, p.Target.VPC))}
			}
		}
	}
	var bmWarns []help.Message
	if p.Target.IsBareMetal() {
		if bmWarns, err = d.checkBareMetalPlan(ctx, cloud, p); err != nil {
			return nil, err
		}
	}
	more, err := d.checkWorkerSSH(ctx, p)
	if err != nil {
		return nil, err
	}
	return append(append(p.Warnings(), bmWarns...), more...), nil
}

// checkBareMetalPlan is the cloud check of a bare metal plan that was proposed before, or written by hand.
func (d Deps) checkBareMetalPlan(ctx context.Context, cloud VPC, p plan.Plan) ([]help.Message, error) {
	bm, err := bareMetalOf(cloud)
	if err != nil {
		return nil, err
	}
	facts, err := loadBareMetal(ctx, bm, p)
	if err != nil {
		return nil, err
	}
	return d.checkBareMetalCloud(ctx, cloud, bm, p, facts)
}

// copyList returns a separate copy, so the target's list and the worker's can be edited apart. An empty list stays nil.
func copyList(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	return append([]string(nil), l...)
}

func guestFamily(vm vsphere.VM) string {
	if strings.HasPrefix(strings.ToLower(vm.GuestID), "windows") {
		return "windows"
	}
	return "linux"
}

var badNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// serverName makes a VPC resource name of a VM name: lower case, digits and hyphens, starting with a letter.
func serverName(vmName string) string {
	n := strings.Trim(badNameChars.ReplaceAllString(strings.ToLower(vmName), "-"), "-")
	if n == "" || n[0] < 'a' || n[0] > 'z' {
		n = "vm-" + n
	}
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// disksOf lists the VM's disks in vCenter's order. The first is the boot disk. A disk the tool cannot copy is refused.
func disksOf(info source.VMInfo) ([]plan.Disk, error) {
	disks := append([]vsphere.Disk(nil), info.Disks...)
	sort.SliceStable(disks, func(i, j int) bool { return disks[i].Key < disks[j].Key })
	var out []plan.Disk
	for i, d := range disks {
		if d.Blocker != "" {
			reason := ""
			if info.SharedDisks[d.Key] {
				// the disk's own sharing setting is multi-writer; a VPC volume attaches to one virtual server (spec 14.9)
				reason = "; a VPC volume attaches to one virtual server, so a shared disk cannot be carried"
			}
			return nil, help.Errorf("plan-disk-blocked", d.Label, d.Blocker, reason)
		}
		role := plan.RoleData
		if i == 0 {
			role = plan.RoleBoot
		}
		gb := int((d.CapacityBytes + (1 << 30) - 1) >> 30)
		out = append(out, plan.Disk{Key: d.Key, Name: d.Label, SizeBytes: d.CapacityBytes, Role: role, CapacityGB: gb,
			VolumeProfile: plan.VolumeProfileFor(role, gb), Datastore: d.Datastore, DatastoreType: datastoreType(d.DatastoreType)})
	}
	return out, nil
}

// raiseBoot makes the boot volume at least the stock image's minimum, which VPC enforces. A volume larger than the
// source disk is fine: the copy writes the source's bytes and leaves the rest. The volume profile is chosen again.
func raiseBoot(disks []plan.Disk, minGB int) {
	for i := range disks {
		if disks[i].Role == plan.RoleBoot && disks[i].CapacityGB < minGB {
			disks[i].CapacityGB = minGB
			disks[i].VolumeProfile = keepProfile(disks[i].VolumeProfile, plan.RoleBoot, minGB)
		}
	}
}

// raiseToProfileMinimum makes every volume at least its profile's minimum, which VPC enforces (boot and data
// alike), then chooses the profile again for the new size.
func raiseToProfileMinimum(disks []plan.Disk) {
	for i := range disks {
		if min := plan.MinVolumeGB(disks[i].VolumeProfile); disks[i].CapacityGB < min {
			disks[i].CapacityGB = min
			disks[i].VolumeProfile = keepProfile(disks[i].VolumeProfile, disks[i].Role, min)
		}
	}
}

// keepProfile is the volume profile after a volume grew to gb GB: the profile it had if a volume of that size and role
// is allowed on it (a profile from a mapping stays), otherwise the plan's default for that size.
func keepProfile(profile, role string, gb int) string {
	if role == plan.RoleBoot && !plan.BootVolumeFits(profile, gb) {
		return plan.VolumeProfileFor(role, gb)
	}
	return profile
}

func datastoreType(t string) string {
	switch l := strings.ToLower(t); {
	case strings.HasPrefix(l, "nfs"):
		return plan.DatastoreNFS
	default:
		return l
	}
}

var skipImage = regexp.MustCompile(`byol|sap|hana|deep-learning|nvidia|-arm64|s390x`)

// newestImage returns the name that sorts last among the images whose lower-case name holds every word. Names carry
// their version and build, so the last is the newest.
func newestImage(images []vpc.Image, words ...string) (string, bool) {
	var names []string
	for _, im := range images {
		l := strings.ToLower(im.Name)
		ok := !skipImage.MatchString(l)
		for _, w := range words {
			ok = ok && strings.Contains(l, w)
		}
		if ok {
			names = append(names, im.Name)
		}
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	return names[len(names)-1], true
}

// guestOS reads the guest's operating system from vCenter and VMware Tools. When the request names a stock image, the
// image must hold that same system and version. If vCenter names the system but not its version, the image names the
// version (the operator's way to say it, spec decision P1), and that version is checked as if Tools had reported it.
func guestOS(info source.VMInfo, stockImage string) (guestos.OS, error) {
	return guestOSOf(info.GuestID, info.GuestOS, info.ToolsGuestName, stockImage)
}

// guestOSOf is guestOS for a guest known by a vCenter guest id, the name of that guest type and the name VMware Tools
// reports (empty when there is none, as for an OVA, whose osType is a guest id).
func guestOSOf(guestID, configName, toolsName, stockImage string) (guestos.OS, error) {
	got, err := guestos.FromVSphere(guestID, configName, toolsName)
	if stockImage == "" {
		return got, err
	}
	held, ok := guestos.FromImage(stockImage)
	switch {
	case err == nil:
		if !ok || !guestos.Same(held, got) {
			return guestos.OS{}, help.Errorf("guest-os-image-mismatch", stockImage, held, got)
		}
		return got, nil
	case help.CodeOf(err) != "guest-os-version-unknown":
		return guestos.OS{}, err
	case !ok:
		return guestos.OS{}, err
	case guestos.SystemOf(guestID, configName, toolsName) != held.System:
		return guestos.OS{}, help.Errorf("guest-os-image-mismatch", stockImage, held, guestos.OS{System: guestos.SystemOf(guestID, configName, toolsName)})
	}
	return guestos.FromVSphere(guestID, configName, held.String())
}

// stockImageOf chooses the newest IBM stock image of the guest's operating system and version from the region's list.
func stockImageOf(images []vpc.Image, guest guestos.OS) (string, error) {
	names := make([]string, len(images))
	for i, im := range images {
		names[i] = im.Name
	}
	if n, ok := guestos.PickImage(names, guest); ok {
		return n, nil
	}
	return "", help.Errorf("plan-no-image-found", "the region has no available stock image for "+guest.String())
}

// pickWorkerImage chooses the newest Ubuntu 24.04 image, the one the worker's conversion tools were proved on.
func pickWorkerImage(images []vpc.Image) (string, error) {
	if n, ok := newestImage(images, "ubuntu-24-04", "amd64"); ok {
		return n, nil
	}
	return "", help.Errorf("plan-no-image-found", "the region has no Ubuntu 24.04 image for the worker")
}
