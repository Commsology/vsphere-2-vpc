package moves

import (
	"context"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
	"github.com/vmware/govmomi/vim25"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// VMView is a virtual machine as the web interface lists it. It says what vCenter reports and does not judge whether
// the machine can move: a plan does that.
type VMView struct {
	Moref          string     `json:"moref"`
	Name           string     `json:"name"`
	PowerState     string     `json:"powerState"`
	GuestOS        string     `json:"guestOS"`
	Firmware       string     `json:"firmware"`
	NumCPU         int32      `json:"numCPU"`
	MemoryMB       int32      `json:"memoryMB"`
	HostName       string     `json:"hostName"`
	ToolsRunning   bool       `json:"toolsRunning"`
	ChangeTracking bool       `json:"changeTracking"`
	Snapshots      int        `json:"snapshots"`
	Disks          []DiskView `json:"disks"`
	NICs           []NICView  `json:"nics"`
}

// DiskView is one virtual disk. Blocker is the reason a move cannot copy the disk, such as a physical-mode RDM or a disk
// shared for multi-writer use; it is empty when the disk can be copied.
type DiskView struct {
	Key           int32  `json:"key"`
	Label         string `json:"label"`
	CapacityBytes int64  `json:"capacityBytes"`
	Datastore     string `json:"datastore"`
	DatastoreType string `json:"datastoreType"`
	Blocker       string `json:"blocker"`
}

// NICView is one network card with the addresses VMware Tools reports for it.
type NICView struct {
	Label   string   `json:"label"`
	Network string   `json:"network"`
	MAC     string   `json:"mac"`
	IPs     []string `json:"ips"`
}

// vcSession is a logged-in vCenter session: the client to read with and the logout that ends it.
type vcSession interface {
	Client() *vim25.Client
	Logout(ctx context.Context) error
}

// logoutLimit bounds the vCenter logout that ends every list, so a vCenter that stops answering cannot hold a call.
const logoutLimit = 15 * time.Second

// listVMsVia logs in with login, lists the VMs under folder and logs out in a defer, also when the read fails or the
// call was cancelled: vCenter caps the sessions it holds, and a page that lists on every load would use them up. The
// login, and only the login, is bounded by limit, so a vCenter that takes the connection and never answers cannot hold
// the call, while a large inventory still has the time it needs.
func listVMsVia(ctx context.Context, cfg nfc.VCenterConfig, folder string, limit time.Duration, login func(context.Context, nfc.VCenterConfig) (vcSession, error)) ([]vsphere.VM, error) {
	vc, err := loginWithin(ctx, limit, func(lctx context.Context) (vcSession, error) { return login(lctx, cfg) })
	if err != nil {
		return nil, err
	}
	defer func() {
		out, cancel := context.WithTimeout(context.WithoutCancel(ctx), logoutLimit)
		defer cancel()
		_ = vc.Logout(out)
	}()
	return vsphere.New(vc.Client()).ListVMs(ctx, folder)
}

func loginNFC(ctx context.Context, cfg nfc.VCenterConfig) (vcSession, error) {
	return nfc.Login(ctx, cfg)
}

// listVMs is the real vCenter listing of Deps.ListVMs.
func listVMs(ctx context.Context, cfg nfc.VCenterConfig, folder string) ([]vsphere.VM, error) {
	return listVMsVia(ctx, cfg, folder, defaultVCenterLoginTimeout, loginNFC)
}

// VMs lists the virtual machines under a vCenter inventory folder and its subfolders, sorted by name, without templates.
// sourceName names the vCenter; empty means the default. An empty folder means the whole inventory. vCenter settings
// that are missing are source-not-configured.
func (d Deps) VMs(ctx context.Context, sourceName, folder string) ([]VMView, error) {
	d, _, err := d.at(sources.VCenter, sourceName, "")
	if err != nil {
		return nil, err
	}
	if !d.vcenterSet() {
		return nil, help.Errorf("source-not-configured", "listing vSphere VMs", "vCenter", vcenterSettingNames)
	}
	cfg, err := d.vcenterConfig()
	if err != nil {
		return nil, err
	}
	if folder == "" {
		folder = "/"
	}
	vms, err := d.ListVMs(ctx, cfg, folder)
	if err != nil {
		return nil, d.unreachable(ctx, err)
	}
	out := make([]VMView, 0, len(vms))
	for _, vm := range vms {
		out = append(out, viewOfVM(vm))
	}
	return out, nil
}

func viewOfVM(vm vsphere.VM) VMView {
	v := VMView{Moref: vm.Moref, Name: vm.Name, PowerState: vm.PowerState, GuestOS: vm.GuestOS, Firmware: vm.Firmware,
		NumCPU: vm.NumCPU, MemoryMB: vm.MemoryMB, HostName: vm.HostName, ChangeTracking: vm.ChangeTracking,
		Snapshots: len(vm.Snapshots), Disks: []DiskView{}, NICs: []NICView{}}
	for _, dk := range vm.Disks {
		v.Disks = append(v.Disks, DiskView{Key: dk.Key, Label: dk.Label, CapacityBytes: dk.CapacityBytes,
			Datastore: dk.Datastore, DatastoreType: dk.DatastoreType, Blocker: dk.Blocker})
	}
	for _, n := range vm.NICs {
		ips := n.IPs
		if ips == nil {
			ips = []string{}
		}
		v.NICs = append(v.NICs, NICView{Label: n.Label, Network: n.Network, MAC: n.MAC, IPs: ips})
		if len(n.IPs) > 0 {
			v.ToolsRunning = true
		}
	}
	if vm.HostName != "" {
		v.ToolsRunning = true
	}
	return v
}
