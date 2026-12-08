package vsphere

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// VM is one source VM as a move plan sees it.
type VM struct {
	Moref           string
	Name            string
	InstanceUUID    string // the VM's identity across vCenters; a move names it by this
	PowerState      string // poweredOn, poweredOff or suspended
	GuestID         string // vSphere's guest ID, for example ubuntu64Guest
	GuestOS         string // vSphere's full guest name
	HardwareVersion string // for example vmx-19
	NumCPU          int32
	MemoryMB        int32
	Firmware        string // "bios" or "efi", as vSphere says it
	HostName        string // the guest's host name as VMware Tools reports it; empty when Tools is not running
	ChangeTracking  bool   // the VMware CBT setting
	Host            string // moref of the ESXi host running it
	Disks           []Disk
	NICs            []NIC
	Snapshots       []Snapshot
}

// Disk is one virtual disk.
type Disk struct {
	Key           int32 // VirtualDisk.key; 2000 for the first disk
	Label         string
	CapacityBytes int64
	File          string // datastore path of the disk the VM writes to now
	Datastore     string
	DatastoreType string // NFS, NFS41, VMFS, vsan, ...
	Backing       string // flat, sparse, sesparse, rdm-physical, rdm-virtual, or the vSphere type name
	Mode          string // persistent, independent_persistent, ...
	// Blocker says why a move cannot copy this disk: physical-mode RDM,
	// independent, shared for multi-writer use, or a file another listed VM
	// also uses. Empty means it can be tracked and snapshotted. A file shared
	// with a VM outside the listed folder is not seen here.
	Blocker string
}

// NIC is one network card.
type NIC struct {
	Key          int32
	Label        string
	MAC          string
	IPs          []string // addresses VMware Tools reports for this card; empty when Tools is not running
	Network      string   // port group or network name
	NetworkMoref string   // empty for an NSX opaque network
}

// Snapshot is one snapshot in a VM's tree.
type Snapshot struct {
	Moref       string
	Name        string
	Description string
	Created     time.Time
	// MoveID is the move that took it. Empty means VVM did not take it, and
	// VVM never removes it.
	MoveID string
}

// ListVMs lists every VM under the folder at inventory path folder, and in
// its subfolders, sorted by name. Templates are left out.
func (c *Client) ListVMs(ctx context.Context, folder string) ([]VM, error) {
	f, err := find.NewFinder(c.c).Folder(ctx, folder)
	if err != nil {
		return nil, fmt.Errorf("vsphere: folder %s: %w", folder, err)
	}
	v, err := view.NewManager(c.c).CreateContainerView(ctx, f.Reference(), []string{"VirtualMachine"}, true)
	if err != nil {
		return nil, fmt.Errorf("vsphere: list VMs in %s: %w", folder, err)
	}
	defer func() { _ = v.Destroy(context.WithoutCancel(ctx)) }()
	var raw []mo.VirtualMachine
	if err := v.Retrieve(ctx, []string{"VirtualMachine"}, vmProps, &raw); err != nil {
		return nil, fmt.Errorf("vsphere: read VMs in %s: %w", folder, err)
	}
	names, err := c.names(ctx, raw)
	if err != nil {
		return nil, err
	}
	var out []VM
	for i := range raw {
		if raw[i].Config != nil && raw[i].Config.Template {
			continue
		}
		out = append(out, toVM(&raw[i], names))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	blockSharedFiles(out)
	return out, nil
}

var vmProps = []string{"name", "config", "runtime.powerState", "runtime.host", "snapshot", "guest.net", "guest.hostName"}

// refInfo is what ListVMs needs of a datastore or network it points at.
type refInfo struct{ name, kind string }

// names reads the name (and, for a datastore, the type) of every datastore
// and network the VMs' devices point at, in one round trip.
func (c *Client) names(ctx context.Context, vms []mo.VirtualMachine) (map[types.ManagedObjectReference]refInfo, error) {
	var ds, nets []types.ManagedObjectReference
	seen := map[types.ManagedObjectReference]bool{}
	add := func(l *[]types.ManagedObjectReference, r types.ManagedObjectReference) {
		if !seen[r] {
			seen[r] = true
			*l = append(*l, r)
		}
	}
	for _, vm := range vms {
		if vm.Config == nil {
			continue
		}
		for _, d := range vm.Config.Hardware.Device {
			if b, ok := d.GetVirtualDevice().Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
				if r := b.GetVirtualDeviceFileBackingInfo().Datastore; r != nil {
					add(&ds, *r)
				}
			}
			if r := nicNetworkRef(d); r != nil {
				add(&nets, *r)
			}
		}
	}
	out := map[types.ManagedObjectReference]refInfo{}
	pc := property.DefaultCollector(c.c)
	if len(ds) > 0 {
		var l []mo.Datastore
		if err := pc.Retrieve(ctx, ds, []string{"name", "summary.type"}, &l); err != nil {
			return nil, fmt.Errorf("vsphere: read datastores: %w", err)
		}
		for _, d := range l {
			out[d.Self] = refInfo{name: d.Name, kind: d.Summary.Type}
		}
	}
	if len(nets) > 0 {
		var l []mo.Network
		if err := pc.Retrieve(ctx, nets, []string{"name"}, &l); err != nil {
			return nil, fmt.Errorf("vsphere: read networks: %w", err)
		}
		for _, n := range l {
			out[n.Self] = refInfo{name: n.Name}
		}
	}
	return out, nil
}

func nicNetworkRef(d types.BaseVirtualDevice) *types.ManagedObjectReference {
	if _, ok := d.(types.BaseVirtualEthernetCard); !ok {
		return nil
	}
	switch b := d.GetVirtualDevice().Backing.(type) {
	case *types.VirtualEthernetCardNetworkBackingInfo:
		return b.Network
	case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
		return &types.ManagedObjectReference{Type: "DistributedVirtualPortgroup", Value: b.Port.PortgroupKey}
	}
	return nil
}

func toVM(m *mo.VirtualMachine, names map[types.ManagedObjectReference]refInfo) VM {
	v := VM{Moref: m.Self.Value, Name: m.Name, PowerState: string(m.Runtime.PowerState)}
	if m.Runtime.Host != nil {
		v.Host = m.Runtime.Host.Value
	}
	if m.Snapshot != nil {
		v.Snapshots = flatten(m.Snapshot.RootSnapshotList, nil)
	}
	if m.Config == nil {
		return v
	}
	cfg := m.Config
	v.InstanceUUID = cfg.InstanceUuid
	v.GuestID, v.GuestOS, v.HardwareVersion = cfg.GuestId, cfg.GuestFullName, cfg.Version
	v.NumCPU, v.MemoryMB, v.Firmware = cfg.Hardware.NumCPU, cfg.Hardware.MemoryMB, cfg.Firmware
	v.ChangeTracking = cfg.ChangeTrackingEnabled != nil && *cfg.ChangeTrackingEnabled
	if m.Guest != nil {
		v.HostName = m.Guest.HostName
	}
	for _, d := range cfg.Hardware.Device {
		switch x := d.(type) {
		case *types.VirtualDisk:
			v.Disks = append(v.Disks, toDisk(x, names))
		case types.BaseVirtualEthernetCard:
			nic := toNIC(x, names)
			if m.Guest != nil {
				nic.IPs = AddressesByMAC(m.Guest.Net, nic.MAC)
			}
			v.NICs = append(v.NICs, nic)
		}
	}
	return v
}

func label(d *types.VirtualDevice) string {
	if d.DeviceInfo == nil {
		return ""
	}
	return d.DeviceInfo.GetDescription().Label
}

func toDisk(d *types.VirtualDisk, names map[types.ManagedObjectReference]refInfo) Disk {
	out := Disk{Key: d.Key, Label: label(&d.VirtualDevice), CapacityBytes: d.CapacityInBytes}
	if out.CapacityBytes == 0 {
		out.CapacityBytes = d.CapacityInKB * 1024
	}
	if fb, ok := d.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
		f := fb.GetVirtualDeviceFileBackingInfo()
		out.File = f.FileName
		if f.Datastore != nil {
			n := names[*f.Datastore]
			out.Datastore, out.DatastoreType = n.name, n.kind
		}
	}
	switch b := d.Backing.(type) {
	case *types.VirtualDiskFlatVer2BackingInfo:
		out.Backing, out.Mode = "flat", b.DiskMode
	case *types.VirtualDiskSparseVer2BackingInfo:
		out.Backing, out.Mode = "sparse", b.DiskMode
	case *types.VirtualDiskSeSparseBackingInfo:
		out.Backing, out.Mode = "sesparse", b.DiskMode
	case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
		out.Mode = b.DiskMode
		if b.CompatibilityMode == string(types.VirtualDiskCompatibilityModePhysicalMode) {
			out.Backing = "rdm-physical"
			out.Blocker = "a physical-mode RDM disk cannot be snapshotted or tracked"
		} else {
			out.Backing = "rdm-virtual"
		}
	default:
		out.Backing = typeName(d.Backing)
		out.Blocker = "VVM cannot copy a disk backed by " + out.Backing
	}
	if out.Blocker == "" && (out.Mode == string(types.VirtualDiskModeIndependent_persistent) ||
		out.Mode == string(types.VirtualDiskModeIndependent_nonpersistent)) {
		out.Blocker = "an independent disk is left out of snapshots"
	}
	if b, ok := d.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok && out.Blocker == "" &&
		b.Sharing == string(types.VirtualDiskSharingSharingMultiWriter) {
		out.Blocker = "a disk shared for multi-writer use cannot be snapshotted"
	}
	return out
}

// blockSharedFiles blocks every disk whose file more than one of the listed
// VMs uses, and names the others.
func blockSharedFiles(vms []VM) {
	users := map[string][]string{}
	for _, v := range vms {
		for _, d := range v.Disks {
			if d.File != "" {
				users[d.File] = append(users[d.File], v.Name)
			}
		}
	}
	for i := range vms {
		for j := range vms[i].Disks {
			d := &vms[i].Disks[j]
			if len(users[d.File]) < 2 || d.Blocker != "" {
				continue
			}
			var others []string
			for _, n := range users[d.File] {
				if n != vms[i].Name {
					others = append(others, n)
				}
			}
			d.Blocker = "the disk file is shared with " + strings.Join(others, ", ")
		}
	}
}

func typeName(v any) string {
	if v == nil {
		return "nothing"
	}
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Name()
}

func toNIC(n types.BaseVirtualEthernetCard, names map[types.ManagedObjectReference]refInfo) NIC {
	card := n.GetVirtualEthernetCard()
	out := NIC{Key: card.Key, Label: label(&card.VirtualDevice), MAC: card.MacAddress}
	if r := nicNetworkRef(n.(types.BaseVirtualDevice)); r != nil {
		out.NetworkMoref, out.Network = r.Value, names[*r].name
	}
	switch b := card.Backing.(type) {
	case *types.VirtualEthernetCardNetworkBackingInfo:
		if out.Network == "" {
			out.Network = b.DeviceName
		}
	case *types.VirtualEthernetCardOpaqueNetworkBackingInfo:
		out.Network = b.OpaqueNetworkId
	}
	return out
}

func flatten(l []types.VirtualMachineSnapshotTree, out []Snapshot) []Snapshot {
	for _, n := range l {
		out = append(out, Snapshot{
			Moref:       n.Snapshot.Value,
			Name:        n.Name,
			Description: n.Description,
			Created:     n.CreateTime,
			MoveID:      moveIDOf(n.Name, n.Description),
		})
		out = flatten(n.ChildSnapshotList, out)
	}
	return out
}
