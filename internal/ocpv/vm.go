package ocpv

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The kinds of volume a disk can be backed by.
const (
	KindPVC           = "persistentVolumeClaim"
	KindDataVolume    = "dataVolume"
	KindContainerDisk = "containerDisk"
	KindHostDisk      = "hostDisk"
	KindEmptyDisk     = "emptyDisk"
	KindEphemeral     = "ephemeral"
	// KindOther is a volume that holds no VM data, such as the cloud-init, config map, secret or service account volumes.
	KindOther = "other"
)

// Disk is a disk of the VM that is attached as a disk (not a cdrom).
type Disk struct {
	// Name is the volume's name.
	Name string
	Kind string
	// Claim is the PVC's name, or the DataVolume's name (the PVC has the same name); empty for other kinds.
	Claim string
	// SizeBytes is the claim's capacity; 0 when no PVC or DataVolume reports one.
	SizeBytes int64
	// BootOrder is the disk's bootOrder; 0 when it has none.
	BootOrder int
	// Hotplug is true for a volume added to the running VM, or marked hotpluggable.
	Hotplug bool
}

// NIC is one interface of the VM.
type NIC struct {
	Name string
	// MAC is lower case with colons; the VM's own setting, else the one the running instance reports; empty when neither.
	MAC string
	// IPs are the addresses the guest agent reports; empty when the VM is not running or has no agent.
	IPs []string
}

// VM is what the cluster reports about one VirtualMachine and its running instance.
type VM struct {
	Namespace, Name string
	// Status is KubeVirt's printable status: Stopped, Running, Paused, Starting and others.
	Status string
	// RunStrategy is spec.runStrategy; a VM with the older spec.running reads as Always or Halted.
	RunStrategy string
	// LegacyRunning is true when the VM sets the older spec.running instead of spec.runStrategy. The cluster refuses a VM that
	// sets both, so a change of the run state patches the field the VM uses.
	LegacyRunning bool
	// Firmware is "efi" when the bootloader is EFI, otherwise "bios".
	Firmware string
	CPUs     int
	MemoryMB int64
	Disks    []Disk
	NICs     []NIC
	// HasInstance says there is a running VirtualMachineInstance.
	HasInstance bool
	// GuestID, GuestVersionID, GuestName and GuestPrettyName are the guest agent's guestOSInfo (id, versionId, name,
	// prettyName); empty unless the VM runs with the agent.
	GuestID, GuestVersionID, GuestName, GuestPrettyName string
}

// VMSummary is one line of a namespace's VM list.
type VMSummary struct{ Name, Status, Firmware string }

type rawVolume struct {
	Name                  string
	PersistentVolumeClaim *struct {
		ClaimName    string
		Hotpluggable bool
	}
	DataVolume *struct {
		Name         string
		Hotpluggable bool
	}
	ContainerDisk *struct{}
	HostDisk      *struct{}
	EmptyDisk     *struct{}
	Ephemeral     *struct{}
}

type rawVM struct {
	Metadata struct{ Name, Namespace string }
	Spec     struct {
		Running     *bool
		RunStrategy string
		Template    struct {
			Spec struct {
				Domain struct {
					CPU struct{ Cores, Sockets, Threads int }
					// Memory.Guest is the memory the guest sees.
					Memory   struct{ Guest string }
					Firmware struct {
						Bootloader struct {
							EFI *struct{} `json:"efi"`
						}
					}
					Resources struct{ Requests, Limits map[string]string }
					Devices   struct {
						Disks []struct {
							Name      string
							BootOrder int
							Disk      *struct{}
							LUN       *struct{} `json:"lun"`
						}
						Interfaces []struct {
							Name       string
							MacAddress string `json:"macAddress"`
						}
					}
				}
				Volumes []rawVolume
			}
		}
	}
	Status struct{ PrintableStatus string }
}

type rawVMI struct {
	Status struct {
		GuestOSInfo struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			PrettyName string `json:"prettyName"`
			VersionID  string `json:"versionId"`
		} `json:"guestOSInfo"`
		Interfaces []struct {
			Name        string
			MAC         string   `json:"mac"`
			IPAddress   string   `json:"ipAddress"`
			IPAddresses []string `json:"ipAddresses"`
		}
		VolumeStatus []struct {
			Name          string
			HotplugVolume *struct{} `json:"hotplugVolume"`
		} `json:"volumeStatus"`
	}
}

type rawClaim struct {
	Spec struct {
		Resources struct{ Requests map[string]string }
		Storage   struct {
			Resources struct{ Requests map[string]string }
		}
	}
	Status struct{ Capacity map[string]string }
}

func kubevirtPath(ns, kind, name string) string {
	return "/apis/kubevirt.io/v1/namespaces/" + url.PathEscape(ns) + "/" + kind + "/" + url.PathEscape(name)
}

// DescribeVM reads one VM by namespace and name, with its running instance when there is one. Both names are checked
// before any request is made.
func (c *Client) DescribeVM(ctx context.Context, namespace, name string) (VM, error) {
	if err := ValidName("namespace", namespace); err != nil {
		return VM{}, err
	}
	if err := ValidName("VM", name); err != nil {
		return VM{}, err
	}
	var raw rawVM
	if err := c.get(ctx, kubevirtPath(namespace, "virtualmachines", name), &raw); err != nil {
		if errors.Is(err, errNotFound) {
			return VM{}, help.Errorf("ocpv-vm-not-found", name, namespace)
		}
		return VM{}, err
	}
	var vmi rawVMI
	hasInstance := true
	if err := c.get(ctx, kubevirtPath(namespace, "virtualmachineinstances", name), &vmi); err != nil {
		if !errors.Is(err, errNotFound) {
			return VM{}, err
		}
		hasInstance = false
	}
	vm := VM{Namespace: namespace, Name: name, Status: raw.Status.PrintableStatus, RunStrategy: raw.Spec.RunStrategy, HasInstance: hasInstance, Firmware: "bios"}
	if vm.RunStrategy == "" && raw.Spec.Running != nil {
		vm.LegacyRunning = true
		vm.RunStrategy = "Halted"
		if *raw.Spec.Running {
			vm.RunStrategy = "Always"
		}
	}
	dom := raw.Spec.Template.Spec.Domain
	if dom.Firmware.Bootloader.EFI != nil {
		vm.Firmware = "efi"
	}
	vm.CPUs = max(dom.CPU.Cores, 1) * max(dom.CPU.Sockets, 1) * max(dom.CPU.Threads, 1)
	for _, q := range []string{dom.Memory.Guest, dom.Resources.Requests["memory"], dom.Resources.Limits["memory"]} {
		if b, ok := parseQuantity(q); ok && b > 0 {
			vm.MemoryMB = b >> 20
			break
		}
	}
	hot := map[string]bool{}
	for _, v := range vmi.Status.VolumeStatus {
		if v.HotplugVolume != nil {
			hot[v.Name] = true
		}
	}
	volumes := map[string]rawVolume{}
	for _, v := range raw.Spec.Template.Spec.Volumes {
		volumes[v.Name] = v
	}
	for _, d := range dom.Devices.Disks {
		if d.Disk == nil && d.LUN == nil {
			continue // a cdrom or another device that is not a disk
		}
		v := volumes[d.Name]
		dk := Disk{Name: d.Name, BootOrder: d.BootOrder, Kind: KindOther, Hotplug: hot[d.Name]}
		switch {
		case v.PersistentVolumeClaim != nil:
			dk.Kind, dk.Claim, dk.Hotplug = KindPVC, v.PersistentVolumeClaim.ClaimName, dk.Hotplug || v.PersistentVolumeClaim.Hotpluggable
		case v.DataVolume != nil:
			dk.Kind, dk.Claim, dk.Hotplug = KindDataVolume, v.DataVolume.Name, dk.Hotplug || v.DataVolume.Hotpluggable
		case v.ContainerDisk != nil:
			dk.Kind = KindContainerDisk
		case v.HostDisk != nil:
			dk.Kind = KindHostDisk
		case v.EmptyDisk != nil:
			dk.Kind = KindEmptyDisk
		case v.Ephemeral != nil:
			dk.Kind = KindEphemeral
		}
		if dk.Claim != "" {
			size, err := c.claimSize(ctx, namespace, dk.Claim, dk.Kind == KindDataVolume)
			if err != nil {
				return VM{}, err
			}
			dk.SizeBytes = size
		}
		vm.Disks = append(vm.Disks, dk)
	}
	for _, i := range dom.Devices.Interfaces {
		n := NIC{Name: i.Name, MAC: strings.ToLower(i.MacAddress)}
		for _, s := range vmi.Status.Interfaces {
			if s.Name != i.Name {
				continue
			}
			if n.MAC == "" {
				n.MAC = strings.ToLower(s.MAC)
			}
			n.IPs = s.IPAddresses
			if len(n.IPs) == 0 && s.IPAddress != "" {
				n.IPs = []string{s.IPAddress}
			}
		}
		vm.NICs = append(vm.NICs, n)
	}
	g := vmi.Status.GuestOSInfo
	vm.GuestID, vm.GuestVersionID, vm.GuestName, vm.GuestPrettyName = g.ID, g.VersionID, g.Name, g.PrettyName
	return vm, nil
}

// claimSize is the capacity of the PVC called claim, or when there is none yet (a DataVolume still importing) the size the
// DataVolume asks for. 0 means nothing reports a size.
func (c *Client) claimSize(ctx context.Context, namespace, claim string, dataVolume bool) (int64, error) {
	if err := validClaim(claim); err != nil {
		return 0, err
	}
	var pvc rawClaim
	err := c.get(ctx, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/persistentvolumeclaims/"+url.PathEscape(claim), &pvc)
	if err == nil {
		for _, q := range []string{pvc.Status.Capacity["storage"], pvc.Spec.Resources.Requests["storage"]} {
			if b, ok := parseQuantity(q); ok {
				return b, nil
			}
		}
		return 0, nil
	}
	if !errors.Is(err, errNotFound) || !dataVolume {
		if errors.Is(err, errNotFound) {
			return 0, nil
		}
		return 0, err
	}
	var dv rawClaim
	err = c.get(ctx, "/apis/cdi.kubevirt.io/v1beta1/namespaces/"+url.PathEscape(namespace)+"/datavolumes/"+url.PathEscape(claim), &dv)
	if errors.Is(err, errNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	for _, q := range []string{dv.Spec.Storage.Resources.Requests["storage"], dv.Spec.Resources.Requests["storage"]} {
		if b, ok := parseQuantity(q); ok {
			return b, nil
		}
	}
	return 0, nil
}

// ListVMs lists the VMs of a namespace, in the cluster's order.
func (c *Client) ListVMs(ctx context.Context, namespace string) ([]VMSummary, error) {
	if err := ValidName("namespace", namespace); err != nil {
		return nil, err
	}
	var raw struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct {
				Template struct {
					Spec struct {
						Domain struct {
							Firmware struct {
								Bootloader struct {
									EFI *struct{} `json:"efi"`
								}
							}
						}
					}
				}
			}
			Status struct{ PrintableStatus string }
		}
	}
	if err := c.get(ctx, "/apis/kubevirt.io/v1/namespaces/"+url.PathEscape(namespace)+"/virtualmachines", &raw); err != nil {
		if errors.Is(err, errNotFound) {
			return nil, help.Errorf("ocpv-namespace-not-found", namespace)
		}
		return nil, err
	}
	var out []VMSummary
	for _, i := range raw.Items {
		firmware := "bios"
		if i.Spec.Template.Spec.Domain.Firmware.Bootloader.EFI != nil {
			firmware = "efi"
		}
		out = append(out, VMSummary{Name: i.Metadata.Name, Status: i.Status.PrintableStatus, Firmware: firmware})
	}
	return out, nil
}

// parseQuantity reads a Kubernetes quantity of whole numbers: a plain number of bytes, or a number with a binary suffix
// (Ki, Mi, Gi, Ti) or a decimal one (k, M, G, T). Anything else, such as a fraction or an exponent, is not read.
func parseQuantity(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	units := []struct {
		suffix string
		mult   int64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}}
	mult := int64(1)
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSuffix(s, u.suffix), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n * mult, true
}
