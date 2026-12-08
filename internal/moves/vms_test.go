package moves

import (
	"context"
	"crypto/tls"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

var vcenterEnv = map[string]string{"GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": "pw", "GOVC_THUMBPRINT": "AA:BB"}

func depsWith(env map[string]string, list func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error)) Deps {
	return Deps{Getenv: func(k string) string { return env[k] }, ListVMs: list}
}

// vcsim starts one in-process vCenter and returns a client logged in to it.
func vcsim(t *testing.T) (*govmomi.Client, context.Context) {
	t.Helper()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	model.Service.TLS = new(tls.Config)
	srv := model.Service.NewServer()
	t.Cleanup(func() { srv.Close(); model.Remove() })
	ctx := context.Background()
	c, err := govmomi.NewClient(ctx, srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	return c, ctx
}

func TestVMsListsWholeInventoryByDefault(t *testing.T) {
	c, ctx := vcsim(t)
	// one VM becomes a template: it must not be listed
	all, err := vsphere.New(c.Client).ListVMs(ctx, "/")
	if err != nil || len(all) < 2 {
		t.Fatalf("%d VMs: %v", len(all), err)
	}
	tmpl := object.NewVirtualMachine(c.Client, types.ManagedObjectReference{Type: "VirtualMachine", Value: all[0].Moref})
	if task, err := tmpl.PowerOff(ctx); err == nil {
		_ = task.Wait(ctx)
	}
	if err := tmpl.MarkAsTemplate(ctx); err != nil {
		t.Fatal(err)
	}
	var asked []string
	d := depsWith(vcenterEnv, func(ctx context.Context, _ nfc.VCenterConfig, folder string) ([]vsphere.VM, error) {
		asked = append(asked, folder)
		return vsphere.New(c.Client).ListVMs(ctx, folder)
	})
	views, err := d.VMs(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "/" {
		t.Fatalf("an empty folder must ask for /, asked %q", asked)
	}
	if len(views) != len(all)-1 {
		t.Fatalf("%d VMs listed, want %d (the template is left out)", len(views), len(all)-1)
	}
	if !sort.SliceIsSorted(views, func(i, j int) bool { return views[i].Name < views[j].Name }) {
		t.Fatalf("not sorted by name: %+v", views)
	}
	for _, v := range views {
		if v.Moref == all[0].Moref {
			t.Errorf("the template %s was listed", v.Name)
		}
		if v.Moref == "" || v.Name == "" || v.NumCPU == 0 || v.MemoryMB == 0 || len(v.Disks) == 0 || len(v.NICs) == 0 {
			t.Errorf("VM view is missing fields: %+v", v)
		}
	}
	if _, err := d.VMs(ctx, "", "/DC0/vm"); err != nil || asked[1] != "/DC0/vm" {
		t.Fatalf("a folder is passed on: %q %v", asked, err)
	}
}

func TestVMsWithoutVCenterIsNotConfigured(t *testing.T) {
	d := depsWith(nil, func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
		t.Fatal("vCenter must not be called with no settings")
		return nil, nil
	})
	_, err := d.VMs(context.Background(), "", "")
	if help.CodeOf(err) != "source-not-configured" || !strings.Contains(err.Error(), "GOVC_URL") {
		t.Fatalf("%v (%s)", err, help.CodeOf(err))
	}
}

func TestVMsNamesTheMissingVCenterSetting(t *testing.T) {
	d := depsWith(map[string]string{"GOVC_URL": "vc.example"}, nil)
	_, err := d.VMs(context.Background(), "", "")
	if help.CodeOf(err) != "cli-credential-missing" || !strings.Contains(err.Error(), "GOVC_USERNAME") {
		t.Fatalf("%v (%s)", err, help.CodeOf(err))
	}
}

func TestVMViewMarksSharedAndRDMDisks(t *testing.T) {
	d := depsWith(vcenterEnv, func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
		return []vsphere.VM{
			{Moref: "vm-1", Name: "db01", PowerState: "poweredOn", GuestOS: "Ubuntu", Firmware: "efi", NumCPU: 4, MemoryMB: 8192, ChangeTracking: true,
				Snapshots: []vsphere.Snapshot{{Name: "a"}, {Name: "b"}},
				Disks: []vsphere.Disk{
					{Key: 2000, Label: "Hard disk 1", CapacityBytes: 40, Datastore: "ds1", DatastoreType: "VMFS"},
					{Key: 2001, Label: "Hard disk 2", CapacityBytes: 80, Datastore: "ds1", DatastoreType: "VMFS", Blocker: "a physical-mode RDM cannot be snapshotted"},
					{Key: 2002, Label: "Hard disk 3", CapacityBytes: 90, Datastore: "ds2", DatastoreType: "NFS", Blocker: "a disk shared for multi-writer use cannot be snapshotted"},
				},
				NICs: []vsphere.NIC{{Label: "Network adapter 1", Network: "VM Network", MAC: "00:50:56:aa:bb:cc", IPs: []string{"10.0.0.5"}}}},
			{Moref: "vm-2", Name: "off01", PowerState: "poweredOff"},
			{Moref: "vm-3", Name: "named01", HostName: "named01.example"},
		}, nil
	})
	views, err := d.VMs(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	v := views[0]
	if v.Snapshots != 2 || !v.ChangeTracking || v.GuestOS != "Ubuntu" || v.Firmware != "efi" || v.PowerState != "poweredOn" {
		t.Fatalf("%+v", v)
	}
	if v.Disks[0].Blocker != "" || !strings.Contains(v.Disks[1].Blocker, "RDM") || !strings.Contains(v.Disks[2].Blocker, "multi-writer") {
		t.Fatalf("blockers: %+v", v.Disks)
	}
	if v.Disks[2].DatastoreType != "NFS" || v.Disks[2].Key != 2002 || v.Disks[2].CapacityBytes != 90 {
		t.Fatalf("%+v", v.Disks[2])
	}
	if n := v.NICs[0]; n.MAC != "00:50:56:aa:bb:cc" || n.Network != "VM Network" || len(n.IPs) != 1 {
		t.Fatalf("%+v", n)
	}
	if !v.ToolsRunning {
		t.Error("an address means VMware Tools is running")
	}
	if views[1].ToolsRunning || views[1].Disks == nil || views[1].NICs == nil {
		t.Errorf("no host name and no address: Tools is not running, and lists are never null: %+v", views[1])
	}
	if !views[2].ToolsRunning {
		t.Error("a host name means VMware Tools is running")
	}
}

// fakeSession is a vCenter login that records its logout.
type fakeSession struct {
	client    *vim25.Client
	loggedOut int
}

func (f *fakeSession) Client() *vim25.Client        { return f.client }
func (f *fakeSession) Logout(context.Context) error { f.loggedOut++; return nil }

func TestVMListLogsOutOfVCenter(t *testing.T) {
	c, ctx := vcsim(t)
	for _, tc := range []struct {
		name, folder string
		wantErr      bool
	}{{"a successful read", "/", false}, {"a failed read", "/no/such/folder", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{client: c.Client}
			var logins int
			login := func(context.Context, nfc.VCenterConfig) (vcSession, error) { logins++; return s, nil }
			vms, err := listVMsVia(ctx, nfc.VCenterConfig{}, tc.folder, time.Minute, login)
			if (err != nil) != tc.wantErr {
				t.Fatalf("%d VMs, err %v", len(vms), err)
			}
			if logins != 1 || s.loggedOut != 1 {
				t.Fatalf("%d logins, %d logouts: every list must log out once", logins, s.loggedOut)
			}
		})
	}
	t.Run("a login that fails has nothing to log out of", func(t *testing.T) {
		boom := errors.New("login refused")
		_, err := listVMsVia(ctx, nfc.VCenterConfig{}, "/", time.Minute, func(context.Context, nfc.VCenterConfig) (vcSession, error) { return nil, boom })
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
	})
	t.Run("a cancelled call still logs out", func(t *testing.T) {
		s := &fakeSession{client: c.Client}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := listVMsVia(cctx, nfc.VCenterConfig{}, "/", time.Minute, func(context.Context, nfc.VCenterConfig) (vcSession, error) { return s, nil })
		if err == nil || s.loggedOut != 1 {
			t.Fatalf("err %v, %d logouts", err, s.loggedOut)
		}
	})
}
