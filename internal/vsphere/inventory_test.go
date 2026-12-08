package vsphere_test

import (
	"strings"
	"testing"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

// moveFolder builds /DC0/vm/move-src holding two VMs, one of them in a
// subfolder, plus a template, and leaves the other VMs outside.
func (s *sim) moveFolder(t *testing.T) (in, nested, outside *object.VirtualMachine) {
	t.Helper()
	fnd := find.NewFinder(s.client)
	root, err := fnd.Folder(s.ctx, "/DC0/vm")
	if err != nil {
		t.Fatal(err)
	}
	src, err := root.CreateFolder(s.ctx, "move-src")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := src.CreateFolder(s.ctx, "sub")
	if err != nil {
		t.Fatal(err)
	}
	in = s.vm(t, "/DC0/vm/DC0_H0_VM0")
	nested = s.vm(t, "/DC0/vm/DC0_H0_VM1")
	outside = s.vm(t, "/DC0/vm/DC0_C0_RP0_VM0")
	tmpl := s.vm(t, "/DC0/vm/DC0_C0_RP0_VM1")
	s.run(t)(tmpl.PowerOff(s.ctx))
	if err := tmpl.MarkAsTemplate(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.run(t)(src.MoveInto(s.ctx, []types.ManagedObjectReference{in.Reference(), tmpl.Reference()}))
	s.run(t)(sub.MoveInto(s.ctx, []types.ManagedObjectReference{nested.Reference()}))
	return in, nested, outside
}

func TestListVMsReturnsEveryVMUnderTheFolderAndNothingElse(t *testing.T) {
	s := newSim(t)
	in, nested, outside := s.moveFolder(t)

	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm/move-src")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, v := range vms {
		got[v.Moref] = true
	}
	if len(vms) != 2 || !got[in.Reference().Value] || !got[nested.Reference().Value] {
		t.Fatalf("ListVMs = %v, want exactly %s and %s (templates and VMs outside the folder left out)", got, in.Reference().Value, nested.Reference().Value)
	}
	if got[outside.Reference().Value] {
		t.Fatal("a VM outside the folder was listed")
	}
	if vms[0].Name > vms[1].Name {
		t.Errorf("not sorted by name: %s, %s", vms[0].Name, vms[1].Name)
	}
}

func TestListVMsBlocksADiskFileTwoVMsUse(t *testing.T) {
	s := newSim(t)
	a := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	b := s.vm(t, "/DC0/vm/DC0_H0_VM1")
	devs, err := a.Device(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	shared := devs.SelectByType((*types.VirtualDisk)(nil))[0].(*types.VirtualDisk)
	file := shared.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
	bdevs, err := b.Device(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := bdevs.FindDiskController("")
	if err != nil {
		t.Fatal(err)
	}
	// No capacity: govmomi attaches the existing file rather than creating it.
	disk := bdevs.CreateDisk(ctrl, *file.Datastore, file.FileName)
	if err := b.AddDevice(s.ctx, disk); err != nil {
		t.Fatal(err)
	}

	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm")
	if err != nil {
		t.Fatal(err)
	}
	name := map[string]string{a.Reference().Value: "DC0_H0_VM0", b.Reference().Value: "DC0_H0_VM1"}
	found := 0
	for _, v := range vms {
		for _, d := range v.Disks {
			if d.File != file.FileName {
				if d.Blocker != "" {
					t.Errorf("%s disk %s blocked: %s", v.Name, d.File, d.Blocker)
				}
				continue
			}
			found++
			other := name[a.Reference().Value]
			if v.Moref == a.Reference().Value {
				other = name[b.Reference().Value]
			}
			if !strings.Contains(d.Blocker, "shared") || !strings.Contains(d.Blocker, other) {
				t.Errorf("%s disk %s: blocker %q, want one saying it is shared with %s", v.Name, d.File, d.Blocker, other)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found the shared file on %d disks, want 2", found)
	}
}

func TestListVMsRefusesAFolderThatIsNotThere(t *testing.T) {
	s := newSim(t)
	if _, err := s.src.ListVMs(s.ctx, "/DC0/vm/no-such-folder"); err == nil {
		t.Fatal("want an error for a missing folder")
	}
}

// The host name comes from VMware Tools, so it has to be asked for: a VM object
// built by hand in a test cannot show that the listing never fetched it.
func TestListVMsFetchesTheGuestHostName(t *testing.T) {
	s := newSim(t)
	in, _, _ := s.moveFolder(t)

	// The simulator's guest reports a host name once a customization has run, as
	// VMware Tools does on a real guest.
	var cfg mo.VirtualMachine
	if err := s.propsOf(in.Reference(), []string{"config.hardware.device"}, &cfg); err != nil {
		t.Fatal(err)
	}
	nics := len(object.VirtualDeviceList(cfg.Config.Hardware.Device).SelectByType((*types.VirtualEthernetCard)(nil)))
	spec := types.CustomizationSpec{
		Identity: &types.CustomizationLinuxPrep{
			HostName: &types.CustomizationFixedName{Name: "web-01"},
			Domain:   "example.test",
		},
		GlobalIPSettings: types.CustomizationGlobalIPSettings{},
	}
	for i := 0; i < nics; i++ {
		spec.NicSettingMap = append(spec.NicSettingMap, types.CustomizationAdapterMapping{
			Adapter: types.CustomizationIPSettings{Ip: &types.CustomizationDhcpIpGenerator{}},
		})
	}
	s.run(t)(in.PowerOff(s.ctx))
	s.run(t)(in.Customize(s.ctx, spec))
	s.run(t)(in.PowerOn(s.ctx))

	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm/move-src")
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, v := range vms {
		if v.Moref == in.Reference().Value {
			got = v.HostName
		}
	}
	if !strings.HasPrefix(got, "web-01") {
		t.Errorf("the listing gave host name %q for a guest that reports web-01", got)
	}
}

func TestListVMsReportsWhatAMovePlanNeeds(t *testing.T) {
	s := newSim(t)
	in, _, _ := s.moveFolder(t)
	s.setVMwareCBT(t, in, true)
	foreign := s.foreignSnapshot(t, in, "nightly", "someone else's")

	// vcsim's VM has one NIC on the distributed port group; add one on a
	// standard network so both kinds are read.
	stdNet := s.model.Map().Any("Network").(*mo.Network)
	nic, err := object.EthernetCardTypes().CreateEthernetCard("vmxnet3", &types.VirtualEthernetCardNetworkBackingInfo{
		VirtualDeviceDeviceBackingInfo: types.VirtualDeviceDeviceBackingInfo{DeviceName: stdNet.Name},
		Network:                        types.NewReference(stdNet.Self),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := in.AddDevice(s.ctx, nic); err != nil {
		t.Fatal(err)
	}

	vms, err := s.src.ListVMs(s.ctx, "/DC0/vm/move-src")
	if err != nil {
		t.Fatal(err)
	}
	var v vsphere.VM
	for _, x := range vms {
		if x.Moref == in.Reference().Value {
			v = x
		}
	}
	truth := s.model.Map().Get(in.Reference()).(*simulator.VirtualMachine)

	if v.Name != truth.Name || v.PowerState != string(truth.Runtime.PowerState) {
		t.Errorf("name/power = %q/%q, want %q/%q", v.Name, v.PowerState, truth.Name, truth.Runtime.PowerState)
	}
	if v.GuestID != truth.Config.GuestId || v.GuestOS != truth.Config.GuestFullName || v.GuestOS == "" {
		t.Errorf("guest = %q/%q, want %q/%q", v.GuestID, v.GuestOS, truth.Config.GuestId, truth.Config.GuestFullName)
	}
	if v.HardwareVersion != truth.Config.Version || v.HardwareVersion == "" {
		t.Errorf("hardware version = %q, want %q", v.HardwareVersion, truth.Config.Version)
	}
	if !v.ChangeTracking {
		t.Error("VMware CBT reported off; it is on")
	}
	if truth.Runtime.Host == nil || v.Host != truth.Runtime.Host.Value {
		t.Errorf("host = %q, want %v", v.Host, truth.Runtime.Host)
	}

	var disks []*types.VirtualDisk
	var nics []types.BaseVirtualEthernetCard
	for _, d := range truth.Config.Hardware.Device {
		switch x := d.(type) {
		case *types.VirtualDisk:
			disks = append(disks, x)
		case types.BaseVirtualEthernetCard:
			nics = append(nics, x)
		}
	}
	if len(v.Disks) != len(disks) || len(disks) == 0 {
		t.Fatalf("%d disks, want %d", len(v.Disks), len(disks))
	}
	for i, want := range disks {
		got := v.Disks[i]
		b := want.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
		ds := s.model.Map().Get(*b.Datastore).(*simulator.Datastore)
		if got.Key != want.Key || got.CapacityBytes != want.CapacityInBytes || got.File != b.FileName ||
			got.Datastore != ds.Name || got.DatastoreType != ds.Summary.Type || got.Mode != b.DiskMode {
			t.Errorf("disk %d = %+v, want key %d size %d file %s datastore %s/%s mode %s",
				i, got, want.Key, want.CapacityInBytes, b.FileName, ds.Name, ds.Summary.Type, b.DiskMode)
		}
		if got.Backing != "flat" || got.Blocker != "" {
			t.Errorf("disk %d backing/blocker = %q/%q, want flat and no blocker", i, got.Backing, got.Blocker)
		}
	}
	if len(v.NICs) != len(nics) || len(nics) < 2 {
		t.Fatalf("%d NICs, want %d (at least 2)", len(v.NICs), len(nics))
	}
	for i, want := range nics {
		card := want.GetVirtualEthernetCard()
		got := v.NICs[i]
		if got.Key != card.Key || got.MAC != card.MacAddress || got.MAC == "" {
			t.Errorf("nic %d = %+v, want key %d mac %s", i, got, card.Key, card.MacAddress)
		}
	}
	kinds := map[string]bool{}
	for i, want := range nics {
		got := v.NICs[i]
		switch b := want.GetVirtualEthernetCard().Backing.(type) {
		case *types.VirtualEthernetCardNetworkBackingInfo:
			kinds["standard"] = true
			if got.Network != stdNet.Name || got.NetworkMoref != stdNet.Self.Value {
				t.Errorf("nic %d network = %q (%q), want %q (%q)", i, got.Network, got.NetworkMoref, stdNet.Name, stdNet.Self.Value)
			}
		case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
			kinds["distributed"] = true
			var pg *simulator.DistributedVirtualPortgroup
			for _, e := range s.model.Map().All("DistributedVirtualPortgroup") {
				if p := e.(*simulator.DistributedVirtualPortgroup); p.Key == b.Port.PortgroupKey {
					pg = p
				}
			}
			if pg == nil {
				t.Fatalf("nic %d: no port group has key %s", i, b.Port.PortgroupKey)
			}
			if got.Network != pg.Name || got.NetworkMoref != pg.Self.Value {
				t.Errorf("nic %d network = %q (%q), want %q (%q)", i, got.Network, got.NetworkMoref, pg.Name, pg.Self.Value)
			}
		}
	}
	if !kinds["standard"] || !kinds["distributed"] {
		t.Errorf("the test VM should have both NIC kinds, has %v", kinds)
	}

	if len(v.Snapshots) != 1 || v.Snapshots[0].Moref != foreign.Value || v.Snapshots[0].Name != "nightly" ||
		v.Snapshots[0].Description != "someone else's" || v.Snapshots[0].MoveID != "" || v.Snapshots[0].Created.IsZero() {
		t.Errorf("snapshots = %+v, want only the foreign one, not VVM's", v.Snapshots)
	}
}
