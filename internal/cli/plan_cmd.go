package cli

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

func (s *session) planCmd() *cobra.Command {
	var vm, subnet, ip, out, region, name, profile, stockImage, workerImage, workerProfile, sshKey string
	var source, namespace, restorePoint, bootDisk, malwareReason, firmware, mappingName, ovaURL, sha256 string
	var workerBootGB, workerScratchGB int
	var workerPrebuilt bool
	var warm, stopSource, allowTurnOff bool
	var tags, securityGroups, diskKeyFlags []string
	var bitlockerAfterMove, sourceName, target, nicDriver string
	var keepFailedHours int
	var bmDriveFlags []string
	var bmReuseServer string
	var bmConfirmWipe bool
	var acceptNetworkStorageLeft bool
	cmd := &cobra.Command{
		Use:   "plan [--source veeam|ova|hyperv|ocpv|classic-vsi|classic-bm] --vm <moref|name> | --ova <https url> [--sha256 <hex>] --subnet <id> [--ip <addr>] -o plan.yaml",
		Short: "Write a move plan for a VM, for a machine backed up in VBR, for an OVA file, for a Hyper-V VM, for an OpenShift Virtualization VM, or for a Classic virtual server or bare metal server",
		Long: "Read the VM from vCenter and the subnet from IBM Cloud, and write a plan file. With V2V_URL set, v2vd reads them and " +
			"proposes the plan, and v2vd keeps a copy of it; with --local, this process reads them. The plan proposes the smallest " +
			"third-generation profile that covers the VM's CPU and memory (second generation for a BIOS source when none does), " +
			"an sdp boot volume when the boot disk is over 250 GB, and stock and worker images from the region's image list. " +
			"--security-group names security groups of the subnet's VPC (repeat it for more); the plan gives them to the new server and to the worker. " +
			"Edit the file before you start the move. When the plan would be refused, every reason goes to standard error, " +
			"no file is written and the exit code is 2.\n\n" +
			"With --source veeam the machine is one VBR holds restore points of (v2v backups list shows them): --vm is VBR's name for " +
			"it, --restore-point chooses the point (latest, latest-full, an id or a time; latest when empty), --boot-disk chooses " +
			"the boot disk (a name, largest, or its position; the plan takes the largest disk and says so when nothing else settles it), " +
			"and VBR holds no CPU or memory, so without --profile the plan takes the smallest third-generation profile of 2 vCPU and 8 GB (Linux) or 4 vCPU and 16 GB (Windows) and says so. VBR does not say the Linux distribution, so the plan takes the newest " +
			"Ubuntu stock image and says so unless --stock-image names one; VBR's REST API does not report firmware either, so --firmware bios|efi " +
			"lets the plan refuse an EFI backup on a second-generation profile before any resource is made. " +
			"Nothing is read from vCenter. A Veeam move is always cold. --malware-reason says why a point VBR marks Suspicious " +
			"or Infected may be moved. Without --source the plan is a vSphere plan, exactly as before.\n\n" +
			"With --source ova the machine is an OVA file: --ova is its https address (a pre-signed IBM Cloud Object Storage URL is the usual case; " +
			"its query string is a secret, so v2v keeps it in the plan file only and shows it nowhere else), --sha256 makes the worker check the download, " +
			"and --ip is required, because an OVA has no network to read an address from. The plan reads the OVA's descriptor by HTTP range requests " +
			"and never downloads its disks, so the server must support range requests. The first disk is the boot disk unless --boot-disk names another. " +
			"--worker-scratch-gb sets the scratch space the worker downloads the OVA onto (200 when empty); a larger OVA is refused. " +
			"If the descriptor does not say the version of the guest, give --stock-image. An OVA move is always cold. --vm is not used.\n\n" +
			"With --source hyperv the machine is a VM of the Hyper-V host in HYPERV_URL: --vm is its name on the host. The plan reads its disks, firmware " +
			"(generation 2 is EFI, 1 is BIOS), cards and guest over WinRM. Its disks must be under the SMB share in HYPERV_SHARE. A VM with checkpoints, a pass-through " +
			"disk, a shared or differencing disk is refused. A running VM is refused unless --stop-source lets the tool shut it down (--allow-turn-off also lets it " +
			"turn the VM off if the guest has not shut down in time); the host reports the guest's operating system and address only while the VM runs, so for a " +
			"stopped VM give --stock-image and, if the new server is to use another address, --ip. A Hyper-V move is always cold.\n\n" +
			"With --source ocpv the machine is a VirtualMachine of the OpenShift cluster in OCPV_API_URL: --namespace is its namespace and --vm its name. The plan " +
			"reads its volumes, firmware (an EFI bootloader is EFI, otherwise BIOS), CPUs, memory, interfaces and guest from the cluster. The boot disk is the one with " +
			"the lowest bootOrder, else the first. A VM with a containerDisk, hostDisk, emptyDisk or ephemeral volume, a hot-plugged volume, or more than 12 data disks is refused. " +
			"A running VM is refused unless --stop-source lets the tool stop it. The guest agent reports the guest's operating system and address only while the VM runs, so " +
			"for a stopped VM give --stock-image and --ip; with the agent, --ip defaults to the address on the card the move carries. An OpenShift Virtualization move is always cold.\n\n" +
			"With --source classic-vsi or classic-bm the machine is a Classic virtual server or a Classic bare metal server of the account in CLASSIC_API_KEY: --vm is its Classic id, " +
			"or its host name when only one server has it. The plan reads its datacenter, cores, memory, disks, operating system, addresses, VLANs, port redundancy, attached Block and File " +
			"Storage and power state from the Classic API, and never reads its root password. Every disk is listed except Classic's 64 MB metadata disk; device 0 is the boot disk. " +
			"A Windows virtual server is read by image capture (classic.readWay: image) and needs the Object Storage settings; the plan is refused for a Windows bare metal server (rescue is not proved for it), for a server with attached storage unless --accept-network-storage-left says that storage stays in Classic, and for an address in the blocks Classic keeps; " +
			"the new server gets a new address in the subnet, and the plan warns that the Classic server keeps billing and is off for the whole copy. " +
			"A Classic move is always cold. Start it with v2v move start <plan file> or in the web interface; the plan itself starts nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			local, err := s.useLocal()
			if err != nil {
				return err
			}
			required := []string{"vm", "subnet"}
			if mappingName != "" {
				required = []string{"vm"}
			}
			if source == plan.SourceOVA {
				required = []string{"ova", "subnet"}
			}
			if source == plan.SourceOCPV {
				required = []string{"namespace", "vm", "subnet"}
			}
			for _, f := range required {
				if err := requireFlag(cmd, f); err != nil {
					return err
				}
			}
			if err := checkSourceFlags(cmd, source); err != nil {
				return err
			}
			if target != "" && target != plan.TargetVSI && target != plan.TargetBareMetal {
				return refusedError{help.Errorf("plan-target-kind-unknown", target)}
			}
			var bmDrives []plan.BareMetalDisk
			for _, v := range bmDriveFlags {
				d, err := parseBMDrive(v)
				if err != nil {
					return refusedError{err}
				}
				bmDrives = append(bmDrives, d)
			}
			var keepHours *int
			if cmd.Flags().Changed("keep-failed-hours") {
				keepHours = &keepFailedHours
			}
			var diskKeys []plan.DiskKey
			for _, v := range diskKeyFlags {
				k, err := plan.ParseDiskKeyFlag(v)
				if err != nil {
					return refusedError{err}
				}
				diskKeys = append(diskKeys, k)
			}
			req := moves.ProposeRequest{DiskKeys: diskKeys, BitLockerAfterMove: bitlockerAfterMove, VM: vm, Subnet: subnet, IP: ip, Region: region,
				Name: name, Profile: profile, StockImage: stockImage, WorkerImage: workerImage, WorkerPrebuilt: workerPrebuilt, WorkerProfile: workerProfile,
				SSHKey: sshKey, WorkerBootGB: workerBootGB, Warm: warm, Tags: tags, SecurityGroups: securityGroups,
				Source: source, OVA: ovaURL, SHA256: sha256, WorkerScratchGB: workerScratchGB, RestorePoint: restorePoint, BootDisk: bootDisk, MalwareReason: malwareReason, Firmware: firmware, Mapping: mappingName, Namespace: namespace, StopSource: stopSource, AllowTurnOff: allowTurnOff, SourceName: sourceName,
				TargetKind: target, NICDriver: nicDriver, KeepFailedHours: keepHours, BareMetalDrives: bmDrives,
				ReuseServer: bmReuseServer, ConfirmWipe: bmConfirmWipe, AcceptNetworkStorageLeft: acceptNetworkStorageLeft}
			var p plan.Plan
			var warnings []help.Message
			if local {
				p, warnings, err = s.moveDeps().Propose(cmd.Context(), req)
			} else {
				p, warnings, err = s.proposeRemote(cmd, req)
				// v2vd shows the OVA's address without its query; the plan file keeps the one that was given
				p = p.WithOVAURL(req.OVA)
			}
			if err != nil {
				return asRefusal(err)
			}
			for _, m := range warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s (%s)\n", m.Message, m.Code)
			}
			toStdout := out == "" || out == "-"
			shown := p
			if toStdout {
				shown = p.Redacted()
				if shown.OVA != nil && shown.OVA.URL != p.OVA.URL {
					m := help.New("ova-url-shown-without-query")
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s (%s)\n", m.Message, m.Code)
				}
			}
			b, err := plan.Marshal(shown)
			if err != nil {
				return err
			}
			if toStdout {
				_, err = cmd.OutOrStdout().Write(b)
				return err
			}
			if err := os.WriteFile(out, b, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s: move %s to %s on %s, %d disks\n", out, p.VM.Name, p.Target.Name, p.Target.Profile, len(p.Disks))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&vm, "vm", "", "the VM, as a moref (vm-123) or a name")
	f.StringVar(&sourceName, "source-name", "", "the source the VM is read from, of the kind --source says, as v2v sources list names it; the default source of that kind when empty. The plan names it only when it is not the default. An OVA plan ignores it")
	f.StringVar(&subnet, "subnet", "", "the name or id of the subnet the new server goes in")
	f.StringVar(&ip, "ip", "", "a fixed private address for the new server")
	f.StringVarP(&out, "output", "o", "", "the plan file to write; standard output when empty")
	f.StringVar(&region, "region", moves.DefaultRegion, "IBM Cloud region")
	f.StringVar(&name, "name", "", "name of the new server; the VM's name made valid when empty")
	f.StringVar(&profile, "profile", "", "profile of the new server; proposed from the VM's CPU and memory when empty")
	f.StringVar(&stockImage, "stock-image", "", "IBM stock image of the guest's operating system; chosen from the image list when empty")
	f.StringVar(&workerImage, "worker-image", "", "image of the worker; V2V_WORKER_IMAGE when empty and set, otherwise the newest Ubuntu 24.04")
	f.BoolVar(&workerPrebuilt, "worker-prebuilt", false, "the worker image already holds every package (built by deploy/worker-image or the Terraform module), so the worker gets no package step and needs no internet")
	f.StringVar(&workerProfile, "worker-profile", moves.DefaultWorkerProfile, "profile of the worker")
	f.IntVar(&workerBootGB, "worker-boot-gb", moves.DefaultWorkerBootGB, "size of the worker's boot volume in GB")
	f.StringArrayVar(&tags, "tag", nil, "a user tag for every resource the move creates, a label or key:value; repeat for more")
	f.StringArrayVar(&securityGroups, "security-group", nil, "a security group of the subnet's VPC, by name or id, for the new server and the worker; repeat for more")
	f.BoolVar(&warm, "warm", false, "plan a warm move: the VM keeps running while its disks are copied; writes mode: warm and the default copy settings. With --source classic-vsi or classic-bm it writes a warm agent plan (sourceMode: agent), for an agent installed on the running server")
	f.StringArrayVar(&diskKeyFlags, "disk-key", nil, "where the move reads the key of an encrypted disk, as device=from[,kind]: device is all or a guest device such as /dev/sda2, from is env:NAME or file:NAME, a bare file name in the key folder <data dir>/disk-keys/ (never the key itself), kind is luks (the default) or bitlocker; repeat for more")
	f.StringVar(&bitlockerAfterMove, "bitlocker-after-move", "", "for a Windows guest with a BitLocker --disk-key: keep (the default) types the recovery key at the VNC console for the first start only, and the key is typed at every later start; suspend has Windows suspend BitLocker protection after the first start, so later starts need nobody, and leaves the disk encrypted with its key stored unprotected on it")
	f.StringVar(&sshKey, "ssh-key", "", "name of an SSH key in the region; a Windows guest needs an RSA key")
	f.StringVar(&mappingName, "mapping", "", "a saved mapping: it gives the subnet (from the network of the card the move carries), the volume profile of each disk (from its datastore), the resource group, the tags, the security groups and the SSH key, wherever you leave them out")
	f.StringVar(&source, "source", "", "where the machine comes from: vsphere, veeam for a machine restored from a VBR backup, ova for an OVA file, hyperv for a VM of a Hyper-V host, ocpv for a VM of OpenShift Virtualization, or classic-vsi or classic-bm for a Classic virtual server or bare metal server; vsphere when empty")
	f.BoolVar(&acceptNetworkStorageLeft, "accept-network-storage-left", false, "with --source classic-vsi or classic-bm: you accept that the Classic Block and File Storage the server is attached to stays in Classic and is not moved; a server with attached storage is refused without it")
	f.StringVar(&namespace, "namespace", "", "with --source ocpv: the namespace of the VM, which --vm names")
	f.BoolVar(&stopSource, "stop-source", false, "with --source hyperv or ocpv: let the tool shut the VM down if it is running")
	f.BoolVar(&allowTurnOff, "allow-turn-off", false, "with --source hyperv and --stop-source: let the tool turn the VM off if the guest has not shut down in time")
	f.StringVar(&ovaURL, "ova", "", "with --source ova: the https address of the OVA file; its query string is kept in the plan file only")
	f.StringVar(&sha256, "sha256", "", "with --source ova: the SHA-256 of the OVA file, 64 hexadecimal characters; the worker checks the download against it")
	f.IntVar(&workerScratchGB, "worker-scratch-gb", 0, "with --source ova: the scratch space of the worker for the OVA, in GB; 200 when empty")
	f.StringVar(&restorePoint, "restore-point", "", "with --source veeam: the restore point, latest, latest-full, an id or a time; latest when empty")
	f.StringVar(&bootDisk, "boot-disk", "", "with --source veeam: the boot disk, as a name, largest, or its position in the list of disks")
	f.StringVar(&malwareReason, "malware-reason", "", "with --source veeam: why a restore point VBR marks Suspicious or Infected may be moved")
	f.StringVar(&firmware, "firmware", "", "with --source veeam: what the backup boots with, bios or efi; VBR does not report it, so the plan checks the profile against it only when you give it")
	f.StringVar(&target, "target", "", "the kind of server the machine moves onto: vsi (a virtual server, the default) or bare-metal, which needs --profile (a vSphere VM, an OVA file, a Hyper-V VM or an OpenShift Virtualization VM only, and every one but a vSphere VM moves cold only; it bills by the hour from the order until the server is deleted)")
	f.StringVar(&nicDriver, "nic-driver", "", "with --target bare-metal: what the tool may do when the guest's kernel lacks the network card driver: same-kernel (the default) adds the driver for the same kernel, newer-kernel installs a newer kernel that has it, refuse stops the plan")
	f.IntVar(&keepFailedHours, "keep-failed-hours", 0, "with --target bare-metal: hours a server that failed its confirm step is kept stopped for diagnosis before v2vd deletes it (2 when not given, 0 deletes it at once, at most 24); it bills until deleted")
	f.StringArrayVar(&bmDriveFlags, "bm-drive", nil, "with --target bare-metal: the server drive a source disk goes to, as disk=drive, where disk is the source disk's name or its device key (drive 0 is the boot drive); by default the boot disk goes to drive 0 and each data disk to the next secondary drive; repeat for more")
	f.StringVar(&bmReuseServer, "bm-reuse-server", "", "with --target bare-metal: the name or id of an existing bare metal server that the move stops, reinitializes with its image and key and writes the guest onto, instead of ordering a new server; it must be on --profile, stopped or running, and at --ip, and the tool never deletes it")
	f.BoolVar(&bmConfirmWipe, "bm-confirm-wipe", false, "with --bm-reuse-server: you accept that the move wipes the drives of a server this tool did not make (a name that does not start with v2v-, or another resource group); it takes effect only when v2vd's administrator has set V2V_REUSE_ALLOW_UNOWNED to true")
	return cmd
}

// parseBMDrive reads --bm-drive disk=drive: disk is a device key or, when it is not a number, a disk name.
func parseBMDrive(v string) (plan.BareMetalDisk, error) {
	k, d, ok := strings.Cut(v, "=")
	drive, err := strconv.Atoi(d)
	if !ok || k == "" || err != nil || drive < 0 {
		return plan.BareMetalDisk{}, help.Errorf("plan-bm-drive-invalid", v)
	}
	key, err := strconv.ParseInt(k, 10, 32)
	if err != nil {
		return plan.BareMetalDisk{Disk: k, Drive: drive}, nil
	}
	return plan.BareMetalDisk{DiskKey: int32(key), Drive: drive}, nil
}

// checkSourceFlags refuses a source that is not one v2v has, and an option that belongs to a Veeam plan on a vSphere
// plan, before anything is read.
func checkSourceFlags(cmd *cobra.Command, source string) error {
	if source != plan.SourceClassicVSI && source != plan.SourceClassicBM && cmd.Flags().Changed("accept-network-storage-left") {
		return refusedError{help.Errorf("plan-classic-option-needs-classic", "--accept-network-storage-left")}
	}
	if source != plan.SourceOCPV && cmd.Flags().Changed("namespace") {
		return refusedError{help.Errorf("plan-ocpv-option-needs-ocpv", "--namespace")}
	}
	if source != plan.SourceHyperV && source != plan.SourceOCPV {
		for _, f := range []string{"stop-source", "allow-turn-off"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-hyperv-option-needs-hyperv", "--"+f)}
			}
		}
	}
	if source != plan.SourceOVA {
		for _, f := range []string{"ova", "sha256", "worker-scratch-gb"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-ova-option-needs-ova", "--"+f)}
			}
		}
	}
	switch source {
	case "", plan.SourceVSphere:
		for _, f := range []string{"restore-point", "boot-disk", "malware-reason"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-vsphere-names-backup")}
			}
		}
		if cmd.Flags().Changed("firmware") {
			return refusedError{help.Errorf("plan-firmware-veeam-only")}
		}
	case plan.SourceVeeam:
	case plan.SourceOVA:
		for _, f := range []string{"vm", "restore-point", "malware-reason", "firmware", "warm"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-ova-takes-no-option", "--"+f)}
			}
		}
	case plan.SourceHyperV:
		for _, f := range []string{"restore-point", "malware-reason", "firmware"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-hyperv-takes-no-option", "--"+f)}
			}
		}
	case plan.SourceOCPV:
		for _, f := range []string{"restore-point", "malware-reason", "firmware", "allow-turn-off"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-ocpv-takes-no-option", "--"+f)}
			}
		}
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		for _, f := range []string{"restore-point", "malware-reason", "firmware"} {
			if cmd.Flags().Changed(f) {
				return refusedError{help.Errorf("plan-classic-takes-no-option", "--"+f)}
			}
		}
	default:
		return refusedError{help.Errorf("plan-source-unknown", source)}
	}
	return nil
}

// proposeRemote asks v2vd for a plan. v2vd saves the plan it proposes; the file is the same plan.
func (s *session) proposeRemote(cmd *cobra.Command, req moves.ProposeRequest) (plan.Plan, []help.Message, error) {
	c, err := s.client()
	if err != nil {
		return plan.Plan{}, nil, err
	}
	sp, err := c.ProposePlan(cmd.Context(), req)
	if err != nil {
		return plan.Plan{}, nil, remoteError(err)
	}
	return sp.Plan, sp.Warnings, nil
}
