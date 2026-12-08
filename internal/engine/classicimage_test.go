package engine

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classicimage"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/objectstore"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// fakeImageAPI is the image calls of a Classic account. A capture stops the server, as Classic does; the template is listed one
// call later, is not ready for one more call, and when it is ready the server starts again by itself (finding S-503).
type fakeImageAPI struct {
	w   *world
	api *fakeClassicAPI
	obj *fakeObjects

	mu         sync.Mutex
	devices    []classicimage.BlockDevice
	captured   []captureCall
	exports    []string
	deleted    []classicimage.ImageID
	finds      int
	readyAt    int // the FindImage call at which the template is ready
	imageID    classicimage.ImageID
	exists     bool
	errs       map[string]error
	serverBack bool
	stayOff    bool   // Classic does not start the server again (it was already off when the capture began)
	onReady    func() // called once, when the template is first reported ready
	deleteBusy int    // the next this many deletes of the template are refused because a transaction is outstanding
}

type captureCall struct {
	Server  classicimage.ServerID
	Name    string
	Devices []int
}

func (f *fakeImageAPI) call(name string) error {
	f.mu.Lock()
	err := f.errs[name]
	f.mu.Unlock()
	if lerr := f.w.log(name); lerr != nil {
		return lerr
	}
	return err
}

func (f *fakeImageAPI) BlockDevices(ctx context.Context, id classicimage.ServerID) ([]classicimage.BlockDevice, error) {
	if err := f.call("ClassicBlockDevices"); err != nil {
		return nil, err
	}
	return f.devices, nil
}

func (f *fakeImageAPI) Capture(ctx context.Context, id classicimage.ServerID, name, note string, devices []int) error {
	if err := f.call("ClassicCapture"); err != nil {
		return err
	}
	f.mu.Lock()
	f.captured = append(f.captured, captureCall{id, name, devices})
	f.exists = true
	f.finds = 0
	f.mu.Unlock()
	f.api.mu.Lock()
	f.api.server.PowerState = classic.PowerOff // Classic stops the server for the capture
	f.api.mu.Unlock()
	return nil
}

func (f *fakeImageAPI) FindImage(ctx context.Context, name string) (classicimage.Image, error) {
	if err := f.call("ClassicFindImage"); err != nil {
		return classicimage.Image{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists {
		return classicimage.Image{}, help.Errorf("classic-image-not-found", name)
	}
	f.finds++
	if f.finds == 1 {
		return classicimage.Image{}, help.Errorf("classic-image-not-found", name) // not listed yet
	}
	ready := f.finds >= f.readyAt
	if ready && f.onReady != nil {
		cb := f.onReady
		f.onReady = nil
		defer cb()
	}
	if ready && !f.serverBack && !f.stayOff {
		f.serverBack = true
		f.api.mu.Lock()
		f.api.server.PowerState = classic.PowerOn // Classic starts the server again by itself
		f.api.mu.Unlock()
	}
	return classicimage.Image{ID: f.imageID, Name: name, Ready: ready}, nil
}

func (f *fakeImageAPI) Export(ctx context.Context, id classicimage.ImageID, uri string) error {
	if err := f.call("ClassicExport"); err != nil {
		return err
	}
	f.mu.Lock()
	f.exports = append(f.exports, uri)
	f.mu.Unlock()
	f.obj.exported()
	return nil
}

func (f *fakeImageAPI) DeleteImage(ctx context.Context, id classicimage.ImageID) error {
	if err := f.call("ClassicDeleteImage"); err != nil {
		return err
	}
	f.mu.Lock()
	if f.deleteBusy > 0 {
		f.deleteBusy--
		f.mu.Unlock()
		return help.Errorf("classic-request-failed", "api", "HTTP 500 for SoftLayer_Virtual_Guest_Block_Device_Template_Group/77: ActiveTransactionExists: an active transaction exists on the template")
	}
	f.deleted = append(f.deleted, id)
	f.exists = false
	f.mu.Unlock()
	return nil
}

// fakeObjects is Object Storage: one bucket at a time, and the objects Classic's export would make once it has run.
type fakeObjects struct {
	w *world

	mu      sync.Mutex
	buckets map[string]bool
	objects map[string]int64 // key to size of the VHD's disk
	sizes   map[string]int64 // what the export will make: key to disk size
	polls   int
	visible bool
	tokens  int
	errs    map[string]error
}

func (f *fakeObjects) call(name string) error {
	f.mu.Lock()
	err := f.errs[name]
	f.mu.Unlock()
	if lerr := f.w.log(name); lerr != nil {
		return lerr
	}
	return err
}

func (f *fakeObjects) exported() {
	f.mu.Lock()
	f.visible = true
	f.mu.Unlock()
}

func (f *fakeObjects) Region() string { return "eu-de" }

func (f *fakeObjects) Token(ctx context.Context) (string, error) {
	if err := f.call("ObjectsToken"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens++
	return "iam-token-" + strconv.Itoa(f.tokens), nil
}

func (f *fakeObjects) CreateBucket(ctx context.Context, bucket string) error {
	if err := f.call("ObjectsCreateBucket"); err != nil {
		return err
	}
	f.mu.Lock()
	f.buckets[bucket] = true
	f.mu.Unlock()
	return nil
}

func (f *fakeObjects) List(ctx context.Context, bucket, prefix string) ([]objectstore.Object, error) {
	if err := f.call("ObjectsList"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.visible && len(f.objects) == 0 {
		f.polls++
		if f.polls >= 2 {
			for k, v := range f.sizes {
				f.objects[k] = v
			}
		}
	}
	var out []objectstore.Object
	for k, v := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, objectstore.Object{Key: k, Size: v / 4})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *fakeObjects) DiskSize(ctx context.Context, bucket, key string) (int64, error) {
	if err := f.call("ObjectsDiskSize"); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objects[key], nil
}

func (f *fakeObjects) DeleteObject(ctx context.Context, bucket, key string) error {
	if err := f.call("ObjectsDeleteObject"); err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.objects, key)
	f.mu.Unlock()
	return nil
}

func (f *fakeObjects) DeleteBucket(ctx context.Context, bucket string) error {
	if err := f.call("ObjectsDeleteBucket"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.objects) > 0 {
		return errors.New("the bucket is not empty")
	}
	delete(f.buckets, bucket)
	return nil
}

func (f *fakeObjects) leftovers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for b := range f.buckets {
		out = append(out, "bucket "+b)
	}
	for k := range f.objects {
		out = append(out, "object "+k)
	}
	return out
}

func (f *fakeClassicWorker) StartClassicImageFetch(ctx context.Context, fetch worker.ClassicImageFetch) error {
	if err := f.w.log("StartClassicImageFetch"); err != nil {
		return err
	}
	f.cmu.Lock()
	f.imageFetches = append(f.imageFetches, fetch)
	f.cmu.Unlock()
	return nil
}

// The disks of the image plan: the boot disk and one data disk. The swap disk of the server, device 1, is left out of a plan that
// reads by image, as the configuration disk is.
func clImagePlan() plan.Plan {
	p := clTestPlan()
	p.Disks = []plan.Disk{p.Disks[0], p.Disks[2]}
	p.Classic.ReadWay = plan.ReadWayImage
	// the image adds a little to a virtual server's boot disk, so its volume is one GB larger than Classic reports
	p.Disks[0].CapacityGB = 31
	return p
}

type classicImageWorld struct {
	*classicWorld
	img *fakeImageAPI
	obj *fakeObjects
}

// newClassicImageWorld is a Classic world whose engine reads by image: the account can capture and export, and Object Storage
// shows two objects after the export, whose disks are a little larger than the plan's (the VHD's current size). The rescue
// setting is off, because way I does not use rescue.
func newClassicImageWorld(t *testing.T) *classicImageWorld {
	t.Helper()
	c := newClassicWorld(t)
	obj := &fakeObjects{w: c.world, buckets: map[string]bool{}, objects: map[string]int64{}, errs: map[string]error{},
		sizes: map[string]int64{"disk-0.vhd": (30*gib + 155648), "disk-1.vhd": (5*gib + 8192)}}
	img := &fakeImageAPI{w: c.world, api: c.api, obj: obj, imageID: 77, readyAt: 3, errs: map[string]error{},
		devices: []classicimage.BlockDevice{{ID: 11, Device: "0", SizeBytes: 30 * gib}, {ID: 12, Device: "1", SizeBytes: 2 * gib, Swap: true},
			{ID: 13, Device: "2", SizeBytes: 5 * gib}, {ID: 14, Device: "3", SizeBytes: 64 << 20, Metadata: true}}}
	c.e.d.Classic.AllowRescue = false
	c.e.d.Classic.Image = img
	c.e.d.Classic.Objects = obj
	c.api.server.Disks[1].Swap = true
	c.e.d.Timeouts.Capture, c.e.d.Timeouts.ImageExport = 300*time.Millisecond, 300*time.Millisecond
	return &classicImageWorld{classicWorld: c, img: img, obj: obj}
}

var clImageSteps = []string{"1-plan-check", "2-worker", "3-volumes", "4-attach", "5-stop-source", "5-capture", "6-export", "6-fetch", "7-convert", "8-detach", "9-vsi", "10-confirm", "11-finish"}

func TestClassicImageMoveCapturesExportsFetchesRemovesTheImageThenConverts(t *testing.T) {
	c := newClassicImageWorld(t)
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, c.calls)
	}
	if got := strings.Join(stepNames(rec), " "); got != strings.Join(clImageSteps, " ") {
		t.Fatalf("steps %s", got)
	}
	// the target is made, the server is shut down cleanly, captured, powered off again, exported, read, and only then removed
	mustBefore(t, c.world, "AttachVolume", "ClassicPowerOffSoft")
	mustBefore(t, c.world, "ClassicPowerOffSoft", "ClassicCapture")
	mustBefore(t, c.world, "ClassicCapture", "ClassicPowerOff")
	mustBefore(t, c.world, "ClassicPowerOff", "ObjectsCreateBucket")
	mustBefore(t, c.world, "ObjectsCreateBucket", "ClassicExport")
	mustBefore(t, c.world, "ClassicExport", "StartClassicImageFetch")
	mustBefore(t, c.world, "StartClassicImageFetch", "ClassicDeleteImage")
	mustBefore(t, c.world, "ClassicDeleteImage", "StartInPlace")
	mustBefore(t, c.world, "ObjectsDeleteBucket", "StartInPlace")
	for _, call := range []string{"ClassicStartRescue", "ClassicEndRescue", "ClassicRootPassword", "RescueLogin", "ClassicAttach", "StartClassicFetch", "ClassicPowerOn"} {
		if c.count(call) != 0 {
			t.Errorf("%s was called", call)
		}
	}
	// only the data disks are captured: not the swap disk, not the configuration disk
	if len(c.img.captured) != 1 || c.img.captured[0].Server != 1001 || len(c.img.captured[0].Devices) != 2 || c.img.captured[0].Devices[0] != 11 || c.img.captured[0].Devices[1] != 13 {
		t.Fatalf("capture %+v", c.img.captured)
	}
	if len(c.img.exports) != 1 || !strings.HasPrefix(c.img.exports[0], "cos://eu-de/") || !strings.HasSuffix(c.img.exports[0], "/disk.vhd") {
		t.Fatalf("exports %v", c.img.exports)
	}
	// one fetch per disk, boot first, from the direct endpoint, with its own token, onto its own volume, with the footer's size
	f := c.cw.imageFetches
	if len(f) != 2 {
		t.Fatalf("fetches %+v", f)
	}
	if f[0].Key != "disk-0.vhd" || f[0].DiskBytes != 30*gib+155648 || f[1].Key != "disk-1.vhd" || f[1].DiskBytes != 5*gib+8192 {
		t.Fatalf("fetches %+v", f)
	}
	if f[0].Token == "" || f[0].Token == f[1].Token {
		t.Fatalf("tokens %q %q: each disk needs its own", f[0].Token, f[1].Token)
	}
	for i := range f {
		if f[i].Host != "s3.direct.eu-de.cloud-object-storage.appdomain.cloud" || f[i].Bucket != strings.TrimPrefix(strings.TrimSuffix(c.img.exports[0], "/disk.vhd"), "cos://eu-de/") {
			t.Fatalf("fetch %d %+v", i, f[i])
		}
	}
	if want := c.worker.inPlaceDevs; len(want) != 2 || want[0] != f[0].Target || want[1] != f[1].Target {
		t.Fatalf("the fetch wrote %+v but the conversion reads %v", f, want)
	}
	if len(rec.Passes) != 2 || rec.Passes[0].Disk != "device-0" {
		t.Fatalf("passes %+v", rec.Passes)
	}
	// nothing is left in Classic or Object Storage, and the record says so
	if len(c.img.deleted) != 1 || c.img.deleted[0] != 77 || len(c.obj.leftovers()) != 0 || rec.ClassicImage != nil {
		t.Fatalf("deleted %v left %v record %+v", c.img.deleted, c.obj.leftovers(), rec.ClassicImage)
	}
	// the server is off for good after the move: capture's restart was undone, and the move's success finds it off and asks no more
	if c.api.state() != classic.PowerOff || c.exact("ClassicPowerOff") != 1 || !hasNote(rec, "was already off when the move succeeded") || len(rec.Warnings) != 0 {
		t.Fatalf("state %v: %v", c.api.state(), c.calls)
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClassicImageNamesAreSavedBeforeTheCallsThatMakeThem(t *testing.T) {
	c := newClassicImageWorld(t)
	var atCapture store.ClassicImage
	c.img.errs["ClassicCapture"] = errors.New("capture refused")
	c.e.d.Store = recordingStore{Store: c.e.d.Store, onSave: func(r store.Record) {
		if r.ClassicImage != nil && atCapture.Name == "" {
			atCapture = *r.ClassicImage
		}
	}}
	if _, err := c.move(t, clImagePlan()); err == nil {
		t.Fatal("the capture was told to fail")
	}
	if atCapture.Name == "" || atCapture.Bucket == "" || atCapture.Region != "eu-de" {
		t.Fatalf("the names were not on record before the capture: %+v", atCapture)
	}
}

type recordingStore struct {
	Store
	onSave func(store.Record)
}

func (s recordingStore) SaveRecord(r store.Record) error {
	s.onSave(r)
	return s.Store.SaveRecord(r)
}

func TestClassicImageWayIsRefusedAtStepOneWithoutObjectStorageAndTouchesNothing(t *testing.T) {
	c := newClassicImageWorld(t)
	c.e.d.Classic.Objects = nil
	rec, err := c.move(t, clImagePlan())
	if help.CodeOf(err) != "classic-image-not-set-up" || rec.Outcome.FailedStep != "1-plan-check" || c.count("CreateWorker") != 0 {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	if c.count("ClassicPowerOffSoft")+c.count("ClassicCapture") != 0 || c.api.state() != classic.PowerOn {
		t.Fatalf("the server was touched: %v", c.calls)
	}
}

func TestClassicImageWayRefusesAServerWhoseDisksAreNotThePlans(t *testing.T) {
	c := newClassicImageWorld(t)
	c.api.server.Disks = c.api.server.Disks[:2]
	rec, err := c.move(t, clImagePlan())
	if help.CodeOf(err) != "plan-vm-changed" || rec.Outcome.FailedStep != "1-plan-check" || c.api.state() != classic.PowerOn {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
}

func TestClassicImageFailureAtTheExportPutsTheServerBackRemovesTheImageAndBucketAndLeavesNothing(t *testing.T) {
	c := newClassicImageWorld(t)
	c.obj.sizes = map[string]int64{} // the export never makes an object
	rec, err := c.move(t, clImagePlan())
	if help.CodeOf(err) != "classic-export-timeout" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "6-export" {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	// the server was powered off after the capture; the fall-back starts it on its own system
	if c.api.state() != classic.PowerOn || c.exact("ClassicPowerOn") != 1 || c.count("ClassicEndRescue") != 0 {
		t.Fatalf("state %v: %v", c.api.state(), c.calls)
	}
	if len(c.img.deleted) != 1 || len(c.obj.leftovers()) != 0 || rec.ClassicImage != nil {
		t.Fatalf("deleted %v left %v record %+v", c.img.deleted, c.obj.leftovers(), rec.ClassicImage)
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClassicImageFailureOfTheFetchFallsBackAndRemovesTheImageToo(t *testing.T) {
	c := newClassicImageWorld(t)
	c.cw.statuses = []worker.ClassicStatus{{OVAStatus: worker.OVAStatus{Done: true, ExitCode: 4, Tail: "curl exit 22"}}}
	rec, err := c.move(t, clImagePlan())
	if help.CodeOf(err) != "classic-image-download-failed" || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "6-fetch" {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	if c.api.state() != classic.PowerOn || len(c.img.deleted) != 1 || len(c.obj.leftovers()) != 0 {
		t.Fatalf("state %v deleted %v left %v", c.api.state(), c.img.deleted, c.obj.leftovers())
	}
	if c.cw.stops == 0 {
		t.Fatal("the fetch was not stopped on the worker")
	}
	if left := c.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClassicImageFailureAtTheCaptureLeavesTheServerRunningAgain(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.errs["ClassicCapture"] = help.Errorf("classic-request-failed", "api", "HTTP 500")
	rec, err := c.move(t, clImagePlan())
	if help.CodeOf(err) != "classic-request-failed" || rec.Outcome.FailedStep != "5-capture" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v %+v", err, rec.Outcome)
	}
	// the server was shut down for the capture and the capture never started, so the fall-back starts it
	if c.api.state() != classic.PowerOn || c.exact("ClassicPowerOn") != 1 {
		t.Fatalf("state %v: %v", c.api.state(), c.calls)
	}
	if c.count("ClassicDeleteImage") != 0 || len(c.obj.leftovers()) != 0 {
		t.Fatalf("calls %v left %v", c.calls, c.obj.leftovers())
	}
}

func TestClassicImageServerThatWasOffStaysOffAfterAFailure(t *testing.T) {
	c := newClassicImageWorld(t)
	c.api.server.PowerState = classic.PowerOff
	c.obj.sizes = map[string]int64{}
	if _, err := c.move(t, clImagePlan()); err == nil {
		t.Fatal("the export was told to fail")
	}
	if c.count("ClassicPowerOffSoft") != 0 || c.count("ClassicPowerOn") != 0 {
		t.Fatalf("a server that was off is not stopped or started: %v", c.calls)
	}
}

func TestClassicImageObjectsThatAreNotThePlansDisksStopTheMoveBeforeAnythingIsRead(t *testing.T) {
	for name, sizes := range map[string]map[string]int64{
		"missing":   {"disk-0.vhd": (30*gib + 155648)},
		"unplanned": {"disk-0.vhd": (30*gib + 155648), "disk-1.vhd": (5*gib + 8192), "disk-2.vhd": (50 * gib)},
		"wrong":     {"disk-0.vhd": (31 * gib), "disk-1.vhd": (5*gib + 8192)},
	} {
		c := newClassicImageWorld(t)
		c.obj.sizes = sizes
		rec, err := c.move(t, clImagePlan())
		want := "classic-export-objects-differ"
		if name == "missing" {
			want = "classic-export-timeout"
		}
		if help.CodeOf(err) != want || rec.Outcome.FailedStep != "6-export" {
			t.Fatalf("%s: %v", name, err)
		}
		if c.count("StartClassicImageFetch") != 0 || len(c.obj.leftovers()) != 0 || len(c.img.deleted) != 1 {
			t.Fatalf("%s: %v left %v", name, c.calls, c.obj.leftovers())
		}
	}
}

func TestClassicImageRemovalThatFailsIsAWarningAndStaysOnRecord(t *testing.T) {
	c := newClassicImageWorld(t)
	c.obj.errs["ObjectsDeleteBucket"] = help.Errorf("object-store-request-failed", "/bucket", "HTTP 500")
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("a move that has passed its confirm step does not fail for a tidy-up: %v %+v", err, rec.Outcome)
	}
	if rec.ClassicImage == nil || rec.ClassicImage.Bucket == "" {
		t.Fatal("the bucket that was not removed is not on record")
	}
	found := false
	for _, w := range rec.Warnings {
		found = found || strings.Contains(w, "bucket")
	}
	if !found {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestClassicImageSecretsAreInNoRecordLogOrWorkerCallExceptTheTokenOnTheFetch(t *testing.T) {
	c := newClassicImageWorld(t)
	rec, err := c.move(t, clImagePlan())
	if err != nil {
		t.Fatal(err)
	}
	all := string(mustJSON(rec)) + strings.Join(c.logs, "\n") + strings.Join(c.world.calls, "\n")
	for _, tok := range []string{"iam-token-1", "iam-token-2"} {
		if strings.Contains(all, tok) {
			t.Fatalf("the token %s is in an output", tok)
		}
	}
}

func TestClassicImageSwapDiskIsLeftOutAndAServerWithOneStillMatchesThePlan(t *testing.T) {
	srv := clServer()
	srv.Disks[1].Swap = true
	p := clImagePlan()
	if reason := classicDiffers(p, srv); reason != "" {
		t.Fatalf("%s", reason)
	}
	if reason := classicDiffers(clTestPlan(), srv); reason != "" {
		t.Fatalf("a rescue plan keeps its swap disk: %s", reason)
	}
}

// A Windows server read by image is converted like any Windows guest: the worker's Windows fix, which switches the Xen drivers
// off in the copy's SYSTEM hive (D274), runs after the conversion and before the volumes are flushed.
func TestClassicImageMoveOfAWindowsServerRunsTheWindowsFixThatSwitchesXenOff(t *testing.T) {
	c := newClassicImageWorld(t)
	p := clImagePlan()
	p.Guest = plan.Guest{Family: "windows", OS: "Microsoft Windows Server 2022 (64-bit)", OSSystem: "windows-server", Firmware: "bios"}
	p.Target.SSHKey, p.Target.StockImage = "winkey", imgWinName
	c.vpc.imageOS = imgWinStock
	rec, err := c.move(t, p)
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v\ncalls: %v", err, rec.Outcome, c.calls)
	}
	mustBefore(t, c.world, "StartInPlace", "FixWindowsGuest")
	mustBefore(t, c.world, "FixWindowsGuest", "Flush")
	if c.count("FixGuest") != 0 {
		t.Error("the Linux fix ran")
	}
}

func TestClassicImageServerThatStaysOffAfterTheCaptureIsNotPoweredOffAgain(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.stayOff = true
	c.api.refuseOffWhenOff = true
	c.e.d.Timeouts.SourceStop = 50 * time.Millisecond
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("a server left halted by the capture is already powered off: %v %+v\ncalls: %v", err, rec.Outcome, c.calls)
	}
	if c.exact("ClassicCapture") != 1 || c.exact("ClassicPowerOff") != 0 || hasNote(rec, "powered the server off again") || c.api.state() != classic.PowerOff {
		t.Fatalf("a server that is halted is not powered off, and no note says the tool powered it off again: %v", c.calls)
	}
	if len(rec.Warnings) != 0 || !hasNote(rec, "was already off when the move succeeded") {
		t.Fatalf("a halted server is no warning, and a note says it was already off: warnings %v notes %v", rec.Warnings, rec.Notes)
	}
}

func TestClassicImageDeleteRefusedForAnOutstandingTransactionIsRetriedUntilItEnds(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.deleteBusy = 3
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	if c.exact("ClassicDeleteImage") != 4 || len(c.img.deleted) != 1 {
		t.Fatalf("the delete is asked for again until Classic takes it: %v", c.calls)
	}
	if len(rec.Warnings) != 0 || rec.ClassicImage != nil {
		t.Fatalf("a template that was removed after a retry leaves no warning and no record: %v %+v", rec.Warnings, rec.ClassicImage)
	}
}

func TestClassicImageTemplateThatStaysBusyIsAWarningThatNamesItAndTheCommandThatRemovesIt(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.deleteBusy = 1 << 20
	c.e.d.Timeouts.Tidy = 100 * time.Millisecond
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("a move that has passed its confirm step does not fail for a tidy-up: %v %+v", err, rec.Outcome)
	}
	if c.exact("ClassicDeleteImage") < 2 {
		t.Fatalf("the delete was not retried: %v", c.calls)
	}
	if rec.ClassicImage == nil || rec.ClassicImage.Name == "" {
		t.Fatal("the template that was not removed is not on record")
	}
	found := false
	for _, w := range rec.Warnings {
		found = found || (strings.Contains(w, rec.ClassicImage.Name) && strings.Contains(w, "ibmcloud sl image delete 77"))
	}
	if !found {
		t.Fatalf("no warning names the template and the command that removes it: %v", rec.Warnings)
	}
}

func TestClassicImageCancelDuringTheWaitAfterTheCaptureEndsTheWaitAndPutsTheServerBack(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.stayOff = true // Classic does not start the server, so the wait for it would run to its end
	c.e.d.Timeouts.SourceStop = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	c.img.onReady = cancel
	start := time.Now()
	rec, err := c.e.Move(ctx, clImagePlan(), Options{ID: "c1"})
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the move took %v after the cancel", took)
	}
	if err == nil || rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != "5-capture" {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if c.api.state() != classic.PowerOn || c.exact("ClassicPowerOn") != 1 {
		t.Fatalf("the server was left %v: %v", c.api.state(), c.calls)
	}
	if len(c.img.deleted) != 1 || len(c.obj.leftovers()) != 0 {
		t.Fatalf("the clean-up did not run: %v", c.calls)
	}
}

// Classic starts no server again that was off when the capture began. The wait for it ends when the template is ready, the
// transaction on the server has ended and the server has stayed halted for two polls, not at the end of the stop wait (#615).
func TestClassicImageWaitAfterTheCaptureEndsWhenTheTransactionEndsAndTheServerStaysHalted(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.stayOff = true
	c.e.d.Timeouts.SourceStop = time.Minute
	c.img.onReady = func() {
		c.api.mu.Lock()
		c.api.busy = 3
		c.api.mu.Unlock()
	}
	start := time.Now()
	rec, err := c.move(t, clImagePlan())
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the move waited %v", took)
	}
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || len(rec.Warnings) != 0 {
		t.Fatalf("%v %+v warnings %v", err, rec.Outcome, rec.Warnings)
	}
	if hasNote(rec, "powered the server off again") {
		t.Fatalf("the tool did not power the server off after the capture: %v", rec.Notes)
	}
}

func TestClassicImageServerThatClassicStartsAMomentAfterTheTransactionEndsIsPoweredOff(t *testing.T) {
	c := newClassicImageWorld(t)
	c.img.stayOff = true
	c.e.d.Timeouts.SourceStop = time.Minute
	c.img.onReady = func() {
		c.api.mu.Lock()
		c.api.startOn = 2 // halted on the first poll, running on the second
		c.api.mu.Unlock()
	}
	rec, err := c.move(t, clImagePlan())
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v %+v", err, rec.Outcome)
	}
	if c.exact("ClassicPowerOff") != 1 || !hasNote(rec, "powered the server off again") || len(rec.Warnings) != 0 {
		t.Fatalf("a server that starts just after is powered off at once, and the confirm step finds it off: %v", c.calls)
	}
}

// Way I never starts rescue, so no note of a move that reads by image may say so (#606).
func TestClassicImageNotesSayShutDownAndPoweredOnAndNeverRescue(t *testing.T) {
	c := newClassicImageWorld(t)
	c.obj.sizes = map[string]int64{} // the export never makes an object, so the move falls back
	rec, _ := c.move(t, clImagePlan())
	for _, n := range rec.Notes {
		if strings.Contains(n, "rescue") {
			t.Errorf("a note of an image move names rescue: %s", n)
		}
	}
	if !hasNote(rec, "was shut down") || !hasNote(rec, "was powered on") {
		t.Fatalf("the notes say the server was shut down and, on the fall-back, powered on: %v", rec.Notes)
	}
}

func TestClassicImageNotesOfAServerThatWasOffNameNoRescueEither(t *testing.T) {
	c := newClassicImageWorld(t)
	c.api.server.PowerState = classic.PowerOff
	c.obj.sizes = map[string]int64{}
	rec, _ := c.move(t, clImagePlan())
	for _, n := range rec.Notes {
		if strings.Contains(n, "rescue") {
			t.Errorf("a note of an image move names rescue: %s", n)
		}
	}
	if !hasNote(rec, "was already off") || !hasNote(rec, "left off, as it was") {
		t.Fatalf("notes %v", rec.Notes)
	}
}

func TestClassicImageDiskNotesSayTheDisksWereReadFromTheExportedImageFilesNotARescueSystem(t *testing.T) {
	c := newClassicImageWorld(t)
	p := clImagePlan()
	p.Disks[1].SizeBytes, p.Disks[1].CapacityGB = 30*gib, 31 // same size, so the move notes that it matched the disks in name order
	c.api.server.Disks = []classic.Disk{{Device: "0", SizeBytes: 30 * gib}, {Device: "2", SizeBytes: 30 * gib}, {Device: "3", SizeBytes: 64 << 20, Metadata: true}}
	c.img.devices = []classicimage.BlockDevice{{ID: 11, Device: "0", SizeBytes: 30 * gib}, {ID: 13, Device: "2", SizeBytes: 30 * gib}, {ID: 14, Device: "3", SizeBytes: 64 << 20, Metadata: true}}
	c.obj.sizes = map[string]int64{"disk-0.vhd": 30*gib + 155648, "disk-1.vhd": 30*gib + 155648}
	rec, err := c.move(t, p)
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("move: %v %+v", err, rec.Outcome)
	}
	for _, n := range rec.Notes {
		if strings.Contains(n, "rescue") {
			t.Errorf("a note of an image move names rescue: %s", n)
		}
	}
	if !hasNote(rec, "was read from the exported image file in Object Storage and written") {
		t.Errorf("no disk written note names the exported image file: %v", rec.Notes)
	}
	if !hasNote(rec, "the exported image files' disks were matched") {
		t.Errorf("no same-size note names the exported image files: %v", rec.Notes)
	}
}

func TestClassicRescueDiskNotesStillSayRescueSystem(t *testing.T) {
	for _, code := range []string{"note-classic-disk-written", "note-classic-same-size-disks"} {
		if m := help.New(code, "x", 1).Message; !strings.Contains(m, "rescue system") {
			t.Errorf("%s lost its rescue wording: %s", code, m)
		}
	}
}
