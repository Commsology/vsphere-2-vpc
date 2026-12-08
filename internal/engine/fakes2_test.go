package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// ---- fake vSphere source ----

type fakeSource struct {
	w    *world
	mu   sync.Mutex
	info source.VMInfo
	// prepErr is what Prepare returns after it is logged; onPrepare runs first, for a test that cancels there
	prepErr   error
	onPrepare func()
	// changes is what InUse says by disk key; a disk with no entry has one 1 GiB area in use
	changes  map[int32]vsphere.Changes
	hosts    map[string]string
	prepared []source.Prepared
	finished []source.Prepared
	powerOns int
}

func (f *fakeSource) Describe(ctx context.Context, moref string) (source.VMInfo, error) {
	if err := f.w.log("Describe"); err != nil {
		return source.VMInfo{}, err
	}
	return f.info, nil
}

func (f *fakeSource) Prepare(ctx context.Context, moref, moveID string) (source.Prepared, error) {
	err := f.w.log("Prepare")
	if f.onPrepare != nil {
		f.onPrepare()
	}
	if err == nil {
		err = f.prepErr
	}
	if err != nil {
		return source.Prepared{}, err
	}
	p := source.Prepared{MoRef: moref, MoveID: moveID, EnabledTracking: !f.info.ChangeTracking,
		Snapshot: vsphere.MoveSnapshot{VM: moref, Moref: "snap-1", Name: "vvm-move " + moveID + " 20260101T000000.000Z", MoveID: moveID}}
	f.mu.Lock()
	f.prepared = append(f.prepared, p)
	f.mu.Unlock()
	return p, nil
}

func (f *fakeSource) InUse(ctx context.Context, p source.Prepared, key int32) (vsphere.Changes, error) {
	if err := f.w.log(fmt.Sprintf("InUse:%d", key)); err != nil {
		return vsphere.Changes{}, err
	}
	if c, ok := f.changes[key]; ok {
		return c, nil
	}
	return vsphere.Changes{Areas: []vsphere.Area{{Offset: 0, Length: gib}}}, nil
}

func (f *fakeSource) DiskFile(ctx context.Context, p source.Prepared, key int32) (nfc.DiskFile, error) {
	if err := f.w.log(fmt.Sprintf("DiskFile:%d", key)); err != nil {
		return nfc.DiskFile{}, err
	}
	for _, d := range f.info.Disks {
		if d.Key == key {
			return nfc.DiskFile{Path: fmt.Sprintf("[ds] vm/disk-%d.vmdk", key), Size: d.CapacityBytes}, nil
		}
	}
	return nfc.DiskFile{}, fmt.Errorf("no disk %d", key)
}

func (f *fakeSource) Tickets(moref string) nfc.TicketSource {
	return nfc.TicketFunc(func(ctx context.Context) (nfc.Ticket, error) { return nfc.Ticket{Host: "esx1"}, nil })
}

func (f *fakeSource) Finish(ctx context.Context, p source.Prepared) error {
	f.mu.Lock()
	f.finished = append(f.finished, p)
	f.mu.Unlock()
	return f.w.log("Finish")
}

func (f *fakeSource) HostAddresses(ctx context.Context) (map[string]string, error) {
	return f.hosts, f.w.log("HostAddresses")
}

func (f *fakeSource) PowerOn(ctx context.Context, moref string) error {
	f.mu.Lock()
	f.powerOns++
	f.mu.Unlock()
	return f.w.log("PowerOn")
}

// ---- fake worker ----

type fakeWorker struct {
	w  *world
	ip string // when set, the worker at this address; otherwise the only worker
	mu sync.Mutex

	// chooseRootHangs makes ChooseRoot wait for its context to end once the first MiB has been written (the conversion
	// step)
	chooseRootHangs bool

	uploadPath string
	uploaded   []byte
	forwarded  int
	handler    http.Handler
	stopped    bool

	jobs []reader.Job
	// readerErr is the Err a reader reports by device name; polls counts ReaderStatus calls by device
	readerErr  map[string]string
	polls      map[string]int
	statusErr  error
	convStatus []worker.ConvertStatus // consumed one per poll; the last repeats
	convErr    error
	// the conversion log ConversionLog reads, and the error it gives
	convLog    string
	convLogErr error

	inPlaceDomain  string
	inPlaceDevs    []string
	inPlaceWindows bool
	inPlaceRoot    string
	chooseDevs     []string
	root           string // what ChooseRoot returns, and the Root the guest check finds
	rootErr        error
	fixRoot        string
	netReadRoots   []string
	fixDev         string
	fixReset       string
	fixNet         guestnet.Result
	fixMsgs        []help.Message
	// guest is what InspectGuest reads; empty means the operating system the plan's stock image names
	guest           worker.GuestOS
	inspectErr      error
	inspectDevs     []string
	netGuest        guestnet.Guest
	netErr          error
	netReadDevs     []string
	fixWinDevs      []string
	fixWinLicence   string
	fixWinBitLocker string
	winNotes        []help.Message
	flushed         []string

	// keysOnWorker is what is in the worker's key folder now; keyUploads is every upload, in order
	keysOnWorker []worker.KeyFile
	keyUploads   [][]worker.KeyFile
	// bootEnc and dataEnc are the volume type EncryptedVolumes finds on the boot disk and on each data disk (partition 2)
	bootEnc, dataEnc string
	// suspended and cryptsetup are what BitLockerState answers for every BitLocker volume, except that bootProtected
	// answers not suspended for the boot disk's volume (bootPart, set by EncryptedVolumes)
	suspended     bool
	bootProtected bool
	bootPart      string
	cryptsetup    string
}

func (f *fakeWorker) BitLockerState(ctx context.Context, part string) (worker.BitLockerState, error) {
	if err := f.w.log("BitLockerState"); err != nil {
		return worker.BitLockerState{}, err
	}
	f.mu.Lock()
	suspended := f.suspended && !(f.bootProtected && part == f.bootPart)
	f.mu.Unlock()
	return worker.BitLockerState{Suspended: suspended, Cryptsetup: f.cryptsetup}, nil
}

func (f *fakeWorker) UploadKeys(ctx context.Context, keys []worker.KeyFile) error {
	if err := f.w.log("UploadKeys"); err != nil {
		return err
	}
	f.mu.Lock()
	f.keysOnWorker = append([]worker.KeyFile(nil), keys...)
	f.keyUploads = append(f.keyUploads, append([]worker.KeyFile(nil), keys...))
	f.mu.Unlock()
	return nil
}

func (f *fakeWorker) RemoveKeys(ctx context.Context) error {
	if err := f.w.log("RemoveKeys"); err != nil {
		return err
	}
	f.mu.Lock()
	f.keysOnWorker = nil
	f.mu.Unlock()
	return nil
}

func (f *fakeWorker) EncryptedVolumes(ctx context.Context, devs []string) ([]worker.EncryptedVolume, error) {
	if err := f.w.log("EncryptedVolumes"); err != nil {
		return nil, err
	}
	var out []worker.EncryptedVolume
	for i, d := range devs {
		t := f.dataEnc
		if i == 0 {
			t = f.bootEnc
			f.mu.Lock()
			f.bootPart = d + "2"
			f.mu.Unlock()
		}
		if t != "" {
			out = append(out, worker.EncryptedVolume{Device: d, Partition: d + "2", Type: t})
		}
	}
	return out, nil
}

func (f *fakeWorker) WaitReady(ctx context.Context, t time.Duration) error {
	return f.w.log("WaitReady")
}

func (f *fakeWorker) Upload(ctx context.Context, path string, r io.Reader, mode os.FileMode) error {
	if err := f.w.log("Upload"); err != nil {
		return err
	}
	b, _ := io.ReadAll(r)
	f.mu.Lock()
	f.uploadPath, f.uploaded = path, b
	f.mu.Unlock()
	if mode != 0o755 {
		return fmt.Errorf("mode %o", mode)
	}
	return nil
}

func (f *fakeWorker) Forward(ctx context.Context, port int, h http.Handler) (func(), error) {
	if err := f.w.log("Forward"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.forwarded, f.handler = port, h
	f.mu.Unlock()
	return func() { f.mu.Lock(); f.stopped = true; f.mu.Unlock(); f.w.log("ForwardStop") }, nil
}

func (f *fakeWorker) Devices(ctx context.Context) ([]worker.Device, error) {
	if err := f.w.log("Devices"); err != nil {
		return nil, err
	}
	f.w.vpc.mu.Lock()
	defer f.w.vpc.mu.Unlock()
	var wid string
	for id, in := range f.w.vpc.insts {
		if in.kind == "worker" && (f.ip == "" || in.ip == f.ip) {
			wid = id
		}
	}
	type tv struct {
		serial string
		size   int64
	}
	var tvs []tv
	for _, v := range f.w.vpc.vols {
		if att, ok := v.attached[wid]; ok {
			tvs = append(tvs, tv{vpc.SerialOf(att), int64(v.capGB) * gib})
		}
	}
	sort.Slice(tvs, func(i, j int) bool { return tvs[i].serial > tvs[j].serial })
	var devs []worker.Device
	for i, t := range tvs {
		devs = append(devs, worker.Device{Name: fmt.Sprintf("vd%c", 'b'+i), SizeBytes: t.size, Serial: t.serial})
	}
	return devs, nil
}

func (f *fakeWorker) StartReader(ctx context.Context, j reader.Job) error {
	if err := f.w.log("StartReader"); err != nil {
		return err
	}
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	f.mu.Unlock()
	return nil
}

func (f *fakeWorker) job(device string) (reader.Job, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, j := range f.jobs {
		if j.Device == "/dev/"+device {
			return j, true
		}
	}
	return reader.Job{}, false
}

// ReaderStatus says a reader is running at the first poll and done at the next.
func (f *fakeWorker) ReaderStatus(ctx context.Context, device string) (reader.Status, error) {
	f.w.log("ReaderStatus:" + device)
	if f.statusErr != nil {
		return reader.Status{}, f.statusErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.polls == nil {
		f.polls = map[string]int{}
	}
	f.polls[device]++
	j, _ := f.jobFor(device)
	now := time.Now()
	st := reader.Status{Total: j.Size, Started: now.Add(-time.Second), Updated: now}
	if msg := f.readerErr[device]; msg != "" {
		st.Err = msg
		return st, nil
	}
	if f.polls[device] >= 2 {
		st.Done, st.BytesRead = true, j.Size
		if j.ClearTail {
			st.Cleared = 4096 + j.Size%7 // what the real reader says it zeroed after the disk
		}
	}
	return st, nil
}

func (f *fakeWorker) jobFor(device string) (reader.Job, bool) {
	for _, j := range f.jobs {
		if j.Device == "/dev/"+device {
			return j, true
		}
	}
	return reader.Job{}, false
}

// ChooseRoot is the pre-conversion inspection; it returns the root a test set, empty by default.
func (f *fakeWorker) ChooseRoot(ctx context.Context, devs []string) (string, error) {
	if err := f.w.log("ChooseRoot"); err != nil {
		return "", err
	}
	f.mu.Lock()
	hangs := f.chooseRootHangs
	f.mu.Unlock()
	if hangs && f.w.count("WriteHead") > 0 {
		// a read of a drive whose server is gone does not return until the caller gives up
		<-ctx.Done()
		return "", ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chooseDevs = devs
	return f.root, f.rootErr
}

func (f *fakeWorker) StartInPlace(ctx context.Context, domain string, devs []string, windows bool, root string) error {
	if err := f.w.log("StartInPlace"); err != nil {
		return err
	}
	f.mu.Lock()
	f.inPlaceDomain, f.inPlaceDevs, f.inPlaceWindows, f.inPlaceRoot = domain, devs, windows, root
	f.mu.Unlock()
	return nil
}

func (f *fakeWorker) InPlaceStatus(ctx context.Context) (worker.ConvertStatus, error) {
	f.w.log("InPlaceStatus")
	if f.convErr != nil {
		return worker.ConvertStatus{}, f.convErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.convStatus) == 0 {
		return worker.ConvertStatus{Done: true}, nil
	}
	s := f.convStatus[0]
	if len(f.convStatus) > 1 {
		f.convStatus = f.convStatus[1:]
	}
	return s, nil
}

func (f *fakeWorker) ConversionLog(ctx context.Context) (string, error) {
	if err := f.w.log("ConversionLog"); err != nil {
		return "", err
	}
	return f.convLog, f.convLogErr
}

func (f *fakeWorker) InspectGuest(ctx context.Context, devs []string) (worker.GuestOS, error) {
	f.mu.Lock()
	f.inspectDevs = devs
	g, lerr := f.guest, f.inspectErr
	windows, root := f.inPlaceWindows, f.root
	f.mu.Unlock()
	if g == (worker.GuestOS{}) {
		g = defaultGuest(windows)
	}
	if g.Root == "" {
		g.Root = root
	}
	if err := f.w.log("InspectGuest"); err != nil {
		return worker.GuestOS{}, err
	}
	return g, lerr
}

// defaultGuest is what the fakes find on a disk: the operating system testPlan and windowsPlan name by their stock images.
func defaultGuest(windows bool) worker.GuestOS {
	if windows {
		return worker.GuestOS{Distro: "windows", Product: "Windows Server 2022 Standard", Major: 10}
	}
	return worker.GuestOS{Distro: "ubuntu", Product: "Ubuntu 24.04.3 LTS", Major: 24}
}

func (f *fakeWorker) FixGuest(ctx context.Context, dev string, fix worker.GuestFix) ([]help.Message, error) {
	f.mu.Lock()
	f.fixDev, f.fixReset, f.fixNet, f.fixRoot = dev, fix.ResetRegistration, fix.Net, fix.Root
	msgs := f.fixMsgs
	f.mu.Unlock()
	return msgs, f.w.log("FixGuest")
}

func (f *fakeWorker) ReadGuestNet(ctx context.Context, dev, root string) (guestnet.Guest, error) {
	f.mu.Lock()
	f.netReadRoots = append(f.netReadRoots, root)
	f.netReadDevs = append(f.netReadDevs, dev)
	g, err := f.netGuest, f.netErr
	f.mu.Unlock()
	if lerr := f.w.log("ReadGuestNet"); lerr != nil {
		return guestnet.Guest{}, lerr
	}
	return g, err
}

func (f *fakeWorker) FixWindowsGuest(ctx context.Context, devs []string, licence, bitlocker string) ([]help.Message, error) {
	f.mu.Lock()
	f.fixWinDevs, f.fixWinLicence, f.fixWinBitLocker = devs, licence, bitlocker
	f.mu.Unlock()
	return f.winNotes, f.w.log("FixWindowsGuest")
}

func (f *fakeWorker) Flush(ctx context.Context, devs []string) error {
	f.mu.Lock()
	f.flushed = devs
	f.mu.Unlock()
	return f.w.log("Flush")
}

// The warm-move methods are not used by the cold engine; they give the smallest behaviour that satisfies the interface.

func (f *fakeSource) PrepareWarm(ctx context.Context, moref, moveID string) (source.Prepared, error) {
	return f.Prepare(ctx, moref, moveID)
}

func (f *fakeSource) Snapshot(ctx context.Context, p source.Prepared) (vsphere.MoveSnapshot, error) {
	return p.Snapshot, f.w.log("Snapshot")
}

func (f *fakeSource) Changes(ctx context.Context, cur vsphere.MoveSnapshot, prev *vsphere.MoveSnapshot, key int32) (vsphere.Changes, error) {
	return f.InUse(ctx, source.Prepared{}, key)
}

func (f *fakeSource) DiskFileAt(ctx context.Context, moref string, snap vsphere.MoveSnapshot, key int32) (nfc.DiskFile, error) {
	return f.DiskFile(ctx, source.Prepared{MoRef: moref}, key)
}

func (f *fakeSource) RemoveSnapshot(ctx context.Context, snap vsphere.MoveSnapshot) error {
	return f.w.log("RemoveSnapshot")
}

func (f *fakeSource) Stop(ctx context.Context, moref string, wait time.Duration) (vsphere.StopMethod, error) {
	return vsphere.StoppedByShutdown, f.w.log("Stop")
}

func (f *fakeSource) ToolsRunning(ctx context.Context, moref string) (bool, error) {
	return f.info.ToolsRunning, nil
}
