package nfc_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc/nfctest"
)

// The vCenter side of the fake: an NfcService object at moref "nfcService"
// answering NfcGetVmFiles, written from nfc_auth.md ("Methods VDDK actually
// calls" and "Return value: vim.HostServiceTicket"). govmomi's simulator does
// not implement it, because the public WSDL does not include it.

type fakeGetVMFiles struct {
	This types.ManagedObjectReference `xml:"_this"`
	VM   types.ManagedObjectReference `xml:"vm"`
}

type fakeGetVMFilesResponse struct {
	Returnval types.HostServiceTicket `xml:"returnval"`
}

type fakeGetVMFilesBody struct {
	Res    *fakeGetVMFilesResponse `xml:"urn:vim25 NfcGetVmFilesResponse,omitempty"`
	Fault_ *soap.Fault             `xml:"http://schemas.xmlsoap.org/soap/envelope/ Fault,omitempty"`
}

func (b *fakeGetVMFilesBody) Fault() *soap.Fault { return b.Fault_ }

var registerFake sync.Once

type fakeNfcService struct {
	issue func() nfctest.Ticket

	mu    sync.Mutex
	calls []types.ManagedObjectReference // the vm of each call
}

func (f *fakeNfcService) Reference() types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: "NfcService", Value: "nfcService"}
}

func (f *fakeNfcService) NfcGetVmFiles(req *fakeGetVMFiles) soap.HasFault {
	f.mu.Lock()
	f.calls = append(f.calls, req.VM)
	f.mu.Unlock()
	if req.VM.Type != "VirtualMachine" || req.VM.Value == "" {
		return &fakeGetVMFilesBody{Fault_: simulator.Fault("vm is not a VirtualMachine", &types.InvalidArgument{InvalidProperty: "vm"})}
	}
	tk := f.issue()
	return &fakeGetVMFilesBody{Res: &fakeGetVMFilesResponse{Returnval: types.HostServiceTicket{
		Host:           tk.Host,
		Port:           int32(tk.Port),
		SessionId:      tk.SessionID,
		SslThumbprint:  tk.SSLThumbprint,
		Service:        tk.Service,
		ServiceVersion: "1.1",
	}}}
}

type vcsim struct {
	server  *simulator.Server
	client  *vim25.Client
	nfc     *fakeNfcService
	vm      *object.VirtualMachine
	cfg     nfc.VCenterConfig
	diskKey int32
}

func newVCSim(t *testing.T, esxi *nfctest.Server) *vcsim {
	t.Helper()
	registerFake.Do(func() {
		types.Add("NfcGetVmFiles", reflect.TypeOf((*fakeGetVMFiles)(nil)).Elem())
	})
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(model.Remove)
	fake := &fakeNfcService{issue: esxi.IssueTicket}
	model.Map().Put(fake)
	model.Service.TLS = new(tls.Config)
	model.Service.Listen = &url.URL{User: url.UserPassword("vvm-reader", "not-the-default")}
	server := model.Service.NewServer()
	t.Cleanup(server.Close)

	ctx := context.Background()
	c, err := vim25.NewClient(ctx, soap.NewClient(server.URL, true))
	if err != nil {
		t.Fatal(err)
	}
	if err := session.NewManager(c).Login(ctx, server.URL.User); err != nil {
		t.Fatal(err)
	}
	vm, err := find.NewFinder(c, true).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatal(err)
	}
	var m mo.VirtualMachine
	if err := vm.Properties(ctx, vm.Reference(), []string{"config.hardware.device"}, &m); err != nil {
		t.Fatal(err)
	}
	var key int32
	for _, d := range m.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok {
			key = disk.Key
			break
		}
	}
	pw, _ := server.URL.User.Password()
	return &vcsim{
		server: server, client: c, nfc: fake, vm: vm, diskKey: key,
		cfg: nfc.VCenterConfig{
			URL:        "https://" + server.URL.Host + "/sdk",
			User:       server.URL.User.Username(),
			Password:   pw,
			Thumbprint: soap.ThumbprintSHA1(server.Certificate()),
		},
	}
}

// diskState reads, straight from the simulator, the backing file and size the
// VM's disk has right now.
func (v *vcsim) diskState(t *testing.T) (string, int64) {
	t.Helper()
	var m mo.VirtualMachine
	if err := v.vm.Properties(context.Background(), v.vm.Reference(), []string{"config.hardware.device"}, &m); err != nil {
		t.Fatal(err)
	}
	for _, d := range m.Config.Hardware.Device {
		if disk, ok := d.(*types.VirtualDisk); ok && disk.Key == v.diskKey {
			return disk.Backing.(types.BaseVirtualDeviceFileBackingInfo).GetVirtualDeviceFileBackingInfo().FileName, disk.CapacityInBytes
		}
	}
	t.Fatalf("disk %d not found", v.diskKey)
	return "", 0
}

func (v *vcsim) snapshot(t *testing.T, name string) string {
	t.Helper()
	ctx := context.Background()
	task, err := v.vm.CreateSnapshot(ctx, name, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	info, err := task.WaitForResult(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info.Result.(types.ManagedObjectReference).Value
}

// setDiskSize changes the size of the VM's current disk.
func (v *vcsim) setDiskSize(t *testing.T, to int64) {
	t.Helper()
	ctx := context.Background()
	devices, err := v.vm.Device(ctx)
	if err != nil {
		t.Fatal(err)
	}
	disk := devices.FindByKey(v.diskKey).(*types.VirtualDisk)
	disk.CapacityInBytes = to
	disk.CapacityInKB = to / 1024
	if err := v.vm.EditDevice(ctx, disk); err != nil {
		t.Fatal(err)
	}
}

// addDisk gives the VM a new disk of size bytes and returns its key.
func (v *vcsim) addDisk(t *testing.T, size int64) int32 {
	t.Helper()
	ctx := context.Background()
	devices, err := v.vm.Device(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := devices.FindDiskController("")
	if err != nil {
		t.Fatal(err)
	}
	before := map[int32]bool{}
	for _, d := range devices.SelectByType((*types.VirtualDisk)(nil)) {
		before[d.GetVirtualDevice().Key] = true
	}
	disk := devices.CreateDisk(ctrl, types.ManagedObjectReference{}, "")
	disk.CapacityInKB = size / 1024
	disk.CapacityInBytes = size
	if err := v.vm.AddDevice(ctx, disk); err != nil {
		t.Fatal(err)
	}
	if devices, err = v.vm.Device(ctx); err != nil {
		t.Fatal(err)
	}
	for _, d := range devices.SelectByType((*types.VirtualDisk)(nil)) {
		if k := d.GetVirtualDevice().Key; !before[k] {
			return k
		}
	}
	t.Fatalf("the new disk did not appear")
	return 0
}

func TestDiskAtSnapshotComesFromTheSnapshotNotTheVM(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })

	pathBefore, sizeBefore := v.diskState(t)
	snap := v.snapshot(t, "copy-1")
	v.setDiskSize(t, sizeBefore*2) // the VM's device list and the snapshot's now disagree
	if _, now := v.diskState(t); now == sizeBefore {
		t.Fatalf("the simulator did not grow the disk; the test proves nothing")
	}

	f, err := vc.DiskAtSnapshot(ctx, v.vm.Reference().Value, snap, v.diskKey)
	if err != nil {
		t.Fatalf("DiskAtSnapshot: %v", err)
	}
	if f.Path != pathBefore || f.Size != sizeBefore {
		t.Fatalf("DiskAtSnapshot = %q, %d; want the disk as it was at the snapshot: %q, %d", f.Path, f.Size, pathBefore, sizeBefore)
	}

	if _, err := vc.DiskAtSnapshot(ctx, v.vm.Reference().Value, snap, 9999); err == nil {
		t.Fatalf("DiskAtSnapshot found a disk key the snapshot does not have")
	}
	if _, err := vc.DiskAtSnapshot(ctx, v.vm.Reference().Value, "snapshot-404", v.diskKey); err == nil {
		t.Fatalf("DiskAtSnapshot accepted a snapshot that does not exist")
	}
}

// A snapshot of another VM is refused: the ticket is for one VM, and reading
// another VM's disk with it would be reading the wrong machine.
func TestDiskAtSnapshotRefusesAnotherVMsSnapshot(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })
	snap := v.snapshot(t, "copy-1")
	other, err := find.NewFinder(v.client, true).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vc.DiskAtSnapshot(ctx, other.Reference().Value, snap, v.diskKey); err == nil {
		t.Fatalf("DiskAtSnapshot read VM0's snapshot as if it were VM1's")
	}
}

func TestTicketComesFromNfcGetVmFiles(t *testing.T) {
	esxi := nfctest.NewServer(t)
	v := newVCSim(t, esxi)
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })

	tk, err := vc.Tickets(v.vm.Reference().Value).Ticket(ctx)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	if tk.SessionID == "" || tk.Port == 0 || tk.Host == "" || tk.Service != "vpxa-nfc" || tk.SSLThumbprint == "" {
		t.Fatalf("ticket not filled in: %+v", tk)
	}
	if len(v.nfc.calls) != 1 || v.nfc.calls[0] != v.vm.Reference() {
		t.Fatalf("NfcGetVmFiles called for %v, want once for %v", v.nfc.calls, v.vm.Reference())
	}
}

// A long copy can outlive the vCenter session. When vCenter has ended it, the
// next ticket logs in again rather than failing the copy.
func TestTicketLogsInAgainWhenVCenterEndedTheSession(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })

	sm := session.NewManager(v.client)
	mine, err := sm.UserSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m mo.SessionManager
	if err := property.DefaultCollector(v.client).RetrieveOne(ctx, *v.client.ServiceContent.SessionManager, []string{"sessionList"}, &m); err != nil {
		t.Fatal(err)
	}
	var others []string
	for _, s := range m.SessionList {
		if s.Key != mine.Key {
			others = append(others, s.Key)
		}
	}
	if len(others) != 1 {
		t.Fatalf("found %d other sessions, want exactly the reader's", len(others))
	}
	if err := sm.TerminateSession(ctx, others); err != nil {
		t.Fatal(err)
	}

	if _, err := vc.Tickets(v.vm.Reference().Value).Ticket(ctx); err != nil {
		t.Fatalf("Ticket after vCenter ended the session: %v", err)
	}
}

// The simulator's certificate chains to no trusted root, so only the pin can
// let Login in. The test checks both halves: the right thumbprint, however it
// is written, is accepted, and a wrong one is refused. Without the pin the
// first half fails; with a client that trusts anything the second does.
func TestLoginTrustsVCenterOnlyThroughTheThumbprintItWasGiven(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	right := v.cfg.Thumbprint
	for _, tp := range []string{right, strings.ToLower(strings.ReplaceAll(right, ":", ""))} {
		cfg := v.cfg
		cfg.Thumbprint = tp
		vc, err := nfc.Login(ctx, cfg)
		if err != nil {
			t.Fatalf("Login with the right thumbprint written as %q: %v", tp, err)
		}
		_ = vc.Logout(ctx)
	}
	cfg := v.cfg
	cfg.Thumbprint = strings.Repeat("AB:", 19) + "AB"
	if _, err := nfc.Login(ctx, cfg); err == nil {
		t.Fatalf("Login trusted a vCenter certificate that does not match the thumbprint")
	}
	cfg.Thumbprint = ""
	if _, err := nfc.Login(ctx, cfg); err == nil {
		t.Fatalf("Login trusted a self-signed vCenter certificate with no thumbprint")
	}
}

// A password must never reach an error message or a log line, including one
// written into the vCenter address by mistake.
func TestNoErrorOrPrintedConfigCarriesAPassword(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	const secret = "s3cret-Pa55"
	good := v.cfg
	cases := map[string]nfc.VCenterConfig{
		"password in an address that does not parse":    {URL: "https://admin:" + secret + "@vc.example:notaport/sdk", User: "admin", Password: secret},
		"password in an address that cannot be reached": {URL: "https://admin:" + secret + "@127.0.0.1:1/sdk", User: "admin", Password: secret},
		"wrong password": {URL: good.URL, User: good.User, Password: secret, Thumbprint: good.Thumbprint},
		"wrong password, also in the address": {
			URL: strings.Replace(good.URL, "https://", "https://"+good.User+":"+secret+"@", 1), User: good.User, Password: secret, Thumbprint: good.Thumbprint,
		},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := nfc.Login(context.Background(), cfg)
			if err == nil {
				t.Fatalf("Login succeeded")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the error carries the password: %v", err)
			}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
				if out := fmt.Sprintf(verb, cfg); strings.Contains(out, secret) {
					t.Fatalf("%s of the config prints the password: %s", verb, out)
				}
			}
		})
	}
}

func TestLoginWithAWrongPasswordFails(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	cfg := v.cfg
	cfg.Password = "wrong"
	if _, err := nfc.Login(context.Background(), cfg); err == nil {
		t.Fatalf("Login succeeded with a wrong password")
	}
}

// End to end, offline: vCenter login, the disk as at a snapshot, a ticket per
// connection, and range reads through NFC.
func TestOpenAtSnapshotReadsThroughVCenterAndNFC(t *testing.T) {
	esxi := nfctest.NewServer(t)
	v := newVCSim(t, esxi)
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })

	v.diskKey = v.addDisk(t, 16*mib) // small, so the test can hold the whole disk
	path, size := v.diskState(t)
	if size != 16*mib {
		t.Fatalf("disk is %d bytes, want %d", size, 16*mib)
	}
	snap := v.snapshot(t, "copy-1")
	disk := patterned(int(size), 0xbbbb)
	esxi.AddDisk(path, disk)

	d, err := vc.OpenAtSnapshot(ctx, v.vm.Reference().Value, snap, v.diskKey, nfc.Config{})
	if err != nil {
		t.Fatalf("OpenAtSnapshot: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if d.Size() != size {
		t.Fatalf("Size %d, want %d", d.Size(), size)
	}
	got := make([]byte, 100000)
	off := size - 123456
	if _, err := d.ReadAt(got, off); err != nil || !bytes.Equal(got, disk[off:off+100000]) {
		t.Fatalf("ReadAt: err=%v", err)
	}

	// A dropped connection takes a second ticket from vCenter.
	esxi.DropIO(2, 10)
	if _, err := d.ReadAt(got, 0); err != nil || !bytes.Equal(got, disk[:100000]) {
		t.Fatalf("ReadAt after a drop: err=%v", err)
	}
	if n := len(v.nfc.calls); n != 2 {
		t.Fatalf("NfcGetVmFiles called %d times, want 2", n)
	}
}

func TestTicketFaultIsReturned(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })
	_, err = vc.Tickets("").Ticket(ctx)
	if err == nil {
		t.Fatalf("a SOAP fault from NfcGetVmFiles was not returned")
	}
}

// A copy reads a disk for hours without one SOAP call, and vCenter ends a session
// that has been idle for its timeout. The session must keep itself alive.
func TestSessionStaysActiveWhileNothingElseUsesIt(t *testing.T) {
	v := newVCSim(t, nfctest.NewServer(t))
	ctx := context.Background()
	v.cfg.KeepAliveEvery = 50 * time.Millisecond
	vc, err := nfc.Login(ctx, v.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vc.Logout(context.Background()) })

	sm := session.NewManager(v.client)
	mine, err := sm.UserSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lastActive := func() time.Time {
		var m mo.SessionManager
		if err := property.DefaultCollector(v.client).RetrieveOne(ctx, *v.client.ServiceContent.SessionManager, []string{"sessionList"}, &m); err != nil {
			t.Fatal(err)
		}
		for _, s := range m.SessionList {
			if s.Key != mine.Key {
				return s.LastActiveTime
			}
		}
		t.Fatal("the reader's session is not in the session list")
		return time.Time{}
	}
	before := lastActive()
	time.Sleep(600 * time.Millisecond)
	after := lastActive()
	if !after.After(before.Add(300 * time.Millisecond)) {
		t.Fatalf("the reader's session was last active at %v, then at %v after 600ms of no use: it did not keep itself alive", before, after)
	}
}
