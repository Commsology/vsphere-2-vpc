package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/classicimage"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/objectstore"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A Classic virtual server that is read by image capture (way I, spec docs/specs/2026-12-03-classic-sources.md section 5.5) is
// shut down cleanly, captured into an image template of its data disks, and powered off again when Classic starts it. Classic
// exports the template to a bucket that the move made for itself, the worker downloads each exported VHD from the direct
// endpoint and converts it onto the disk's volume, and the template, the objects and the bucket are removed. The server is
// powered off after the move succeeds (D278) and, on any failure, is left running its own system. The move is never resumed.
// The root password is never read: it serves the rescue login only.

// classicImage is whether this run reads a Classic virtual server by image capture.
func (r *run) classicImage() bool {
	return r.classic() && r.rec.Plan.Classic != nil && r.rec.Plan.Classic.ReadsByImage()
}

func (r *run) classicImageStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanClassic}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepStopSource, r.stepStopClassicImage}, {stepCapture, r.stepCaptureClassic}, {stepExport, r.stepExportClassic},
		{stepFetch, r.stepFetchClassicImage}, {stepConvert, r.stepConvert}, {stepDetach, r.stepDetach}, {stepVSI, r.stepVSI},
		{stepConfirm, r.stepConfirmClassic},
	}
}

// classicImageStem is the start of the names of the exported objects: Classic adds an index and an extension, so the stem is
// also the prefix the move lists them by.
const classicImageStem = "disk"

func (r *run) classicImageRecord() *store.ClassicImage {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.ClassicImage == nil {
		return nil
	}
	ci := *r.rec.ClassicImage
	return &ci
}

func (r *run) setClassicImageRecord(ci *store.ClassicImage) {
	r.mu.Lock()
	if ci == nil {
		r.rec.ClassicImage = nil
	} else {
		c := *ci
		r.rec.ClassicImage = &c
	}
	r.mu.Unlock()
	r.save()
}

// classicImageDeps is the image calls and the Object Storage of the control process.
func (r *run) classicImageDeps() (ClassicImageAPI, ClassicObjects, error) {
	c := r.e.d.Classic
	if c == nil || c.Image == nil || c.Objects == nil {
		return nil, nil, help.Errorf("classic-image-not-set-up")
	}
	return c.Image, c.Objects, nil
}

// safeName makes a lower case name from a move's id for a template or a bucket: letters, digits and hyphens.
func safeName(s string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			b.WriteRune(c)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// newClassicImageNames names the template and the bucket of a move. A bucket name is unique across all of IBM Cloud, and a
// name that could be guessed from the move's id could be taken by someone else, so it ends in random characters.
func newClassicImageNames(base, region string) (store.ClassicImage, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return store.ClassicImage{}, err
	}
	stem := safeName(base)
	if len(stem) > 40 {
		stem = stem[:40]
	}
	return store.ClassicImage{Name: stem + "-img", Bucket: stem + "-" + hex.EncodeToString(b), Prefix: classicImageStem, Region: region}, nil
}

// Step 5 of a Classic move that reads by image: the beforeStop hook, then a clean shutdown of the server. Classic keeps reporting
// a guest that shut itself down as running until it is powered off (finding S-503), so a server still reported running after
// the shutdown's wait is powered off. A server that is off is not touched. The stop is saved as pending before the first call,
// so a control process that dies in the calls still has it on record that the tool may have stopped the server.
func (r *run) stepStopClassicImage(p plan.Plan) error {
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	kind, id := classicKind(p), p.Classic.ID
	srv, err := c.API.Describe(r.ctx, kind, id)
	if err != nil {
		return err
	}
	switch srv.PowerState {
	case classic.PowerOn, classic.PowerOff:
	default:
		return help.Errorf("classic-power-state", p.VM.Name, srv.PowerState)
	}
	if err := r.hookBefore(p, pointBeforeStop); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	wasOff := srv.PowerState == classic.PowerOff
	st := store.ClassicStop{Method: stopPending, Started: r.e.d.Now().UTC(), WasOff: wasOff}
	r.setClassicStop(st)
	wait := r.e.d.Timeouts.SourceStop
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*wait+time.Minute)
	defer cancel()
	if !wasOff {
		if err := c.API.PowerOffSoft(ctx, kind, id); err != nil {
			return err
		}
		if !r.waitClassicOff(ctx, c, kind, id, wait) {
			if err := r.stopClassicServer(ctx, c, kind, id, p.VM.Name, wait); err != nil {
				return err
			}
		}
	}
	st.Method = stopStopped
	r.setClassicStop(st)
	if wasOff {
		r.note(help.New("note-classic-image-already-off", p.VM.Name))
	} else {
		r.note(help.New("note-classic-image-source-shut-down", p.VM.Name))
	}
	return nil
}

// imageDiskNumber is the Classic device number a plan disk is named for: "device-2" is device 2.
func imageDiskNumber(name string) string { return strings.TrimPrefix(name, "device-") }

// captureDevices picks the block devices to capture: the plan's disks, each by its device number and size, and nothing else.
// A block device that is neither the plan's, nor swap, nor the configuration disk, nor a CD, or a plan disk with no block
// device, is a server that is not the plan's.
func captureDevices(p plan.Plan, devices []classicimage.BlockDevice) ([]int, error) {
	used := map[int]bool{}
	var ids []int
	for _, dk := range p.Disks {
		found := false
		for _, d := range devices {
			if d.Device == imageDiskNumber(dk.Name) && !d.CD && !d.Metadata && !d.Swap && d.SizeBytes == dk.SizeBytes {
				ids = append(ids, d.ID)
				used[d.ID] = true
				found = true
				break
			}
		}
		if !found {
			return nil, help.Errorf("classic-image-disks-differ", fmt.Sprintf("the plan's disk %s (%d bytes) is not a block device of the server", dk.Name, dk.SizeBytes))
		}
	}
	for _, d := range devices {
		if !used[d.ID] && !d.CD && !d.Metadata && !d.Swap {
			return nil, help.Errorf("classic-image-disks-differ", fmt.Sprintf("the server's device %s (%d bytes) is not a disk of the plan", d.Device, d.SizeBytes))
		}
	}
	return ids, nil
}

// Step 5, second part: the image template of every disk of the plan is captured. Classic stops the server for the capture and
// starts it again by itself when the capture ends (finding S-503, about 4 to 6 minutes). The names of the template and of the
// bucket are saved before the capture is asked for, so tidy-up removes them whatever happens. When the template is ready the tool
// waits for the server to be running again and powers it off at once, so two copies never run; anything the server wrote in
// between is lost, which the plan says.
func (r *run) stepCaptureClassic(p plan.Plan) error {
	img, objs, err := r.classicImageDeps()
	if err != nil {
		return err
	}
	c, err := r.classicSource()
	if err != nil {
		return err
	}
	id := classicimage.ServerID(p.Classic.ID)
	devices, err := img.BlockDevices(r.ctx, id)
	if err != nil {
		return err
	}
	ids, err := captureDevices(p, devices)
	if err != nil {
		return err
	}
	ci, err := newClassicImageNames(r.base, objs.Region())
	if err != nil {
		return err
	}
	r.setClassicImageRecord(&ci)
	if err := img.Capture(r.ctx, id, ci.Name, "made by move "+r.id+" and deleted when it ends", ids); err != nil {
		return err
	}
	wait := r.e.d.Timeouts.Capture
	if wait <= 0 {
		wait = time.Hour
	}
	image, err := r.waitImageReady(img, ci.Name, wait)
	if err != nil {
		return err
	}
	ci.ImageID = int(image.ID)
	r.setClassicImageRecord(&ci)
	return r.powerOffAfterCapture(c, p)
}

// waitImageReady polls until Classic lists the template and no transaction of its is working on it. A template that is not
// listed yet is not an error until the wait ends.
func (r *run) waitImageReady(img ClassicImageAPI, name string, wait time.Duration) (classicimage.Image, error) {
	deadline := time.Now().Add(wait)
	for {
		im, err := img.FindImage(r.ctx, name)
		switch {
		case err == nil && im.Ready:
			return im, nil
		case err != nil && help.CodeOf(err) != "classic-image-not-found":
			return classicimage.Image{}, err
		}
		if time.Now().After(deadline) {
			return classicimage.Image{}, help.Errorf("classic-capture-timeout", name, wait)
		}
		select {
		case <-r.ctx.Done():
			return classicimage.Image{}, r.ctx.Err()
		case <-time.After(r.e.d.Timeouts.Poll):
		}
	}
}

// captureSettledPolls is how many polls in a row a server must be halted, with no transaction of Classic's on it and the template
// ready, before the tool takes it that Classic will not start it again (#615).
const captureSettledPolls = 2

// powerOffAfterCapture waits for Classic to start the server again after the capture, then powers it off. The template is ready
// when this runs. Classic starts no server again that was off when the capture began, and refuses a power off of a halted one, so
// the wait ends, with nothing to power off, when the server has had no transaction working on it and has been halted for
// captureSettledPolls polls in a row; the polls after the transaction ends cover a start that comes a moment later. When that
// signal never comes, the wait ends at the stop wait, with the same rule: a server still halted then is left alone. A cancel ends
// the wait.
func (r *run) powerOffAfterCapture(c *ClassicSource, p plan.Plan) error {
	kind, id := classicKind(p), p.Classic.ID
	wait := r.e.d.Timeouts.SourceStop
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*wait+time.Minute)
	defer cancel()
	deadline := time.Now().Add(wait)
	off, settled := false, 0
	for {
		if err := r.ctx.Err(); err != nil {
			return err // a cancel ends the wait; the fall-back puts the server back
		}
		srv, err := c.API.Describe(ctx, kind, id)
		if err == nil && srv.PowerState == classic.PowerOn {
			break
		}
		if err == nil && srv.PowerState == classic.PowerOff && !srv.TransactionActive {
			settled++
		} else {
			settled = 0
		}
		if settled >= captureSettledPolls {
			off = true
			break
		}
		if time.Now().After(deadline) {
			// Classic does not start a server again that was off when the capture began, and refuses to power off a halted one.
			off = err == nil && srv.PowerState == classic.PowerOff
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(r.e.d.Timeouts.Poll):
		}
	}
	if off {
		return nil
	}
	if err := r.stopClassicServer(ctx, c, kind, id, p.VM.Name, wait); err != nil {
		return err
	}
	r.note(help.New("note-classic-image-captured", p.VM.Name))
	return nil
}

// imageObject is one exported disk: the object, its size, and the plan disk it holds.
type imageObject struct {
	Key         string
	ObjectBytes int64
	DiskBytes   int64
	Disk        plan.Disk
}

// matchImageObjects matches each plan disk, in plan order, to the first unused object, in key order, whose disk size fits it
// (classicFits: equal or up to 16 MiB larger, never smaller). The names of the objects are not relied on, because the way Classic
// adds an index to them was seen once. More objects than disks, or an object no disk fits, is refused before anything is read.
func matchImageObjects(p plan.Plan, objects []objectstore.Object, diskBytes map[string]int64) ([]imageObject, bool, error) {
	if len(objects) > len(p.Disks) {
		var keys []string
		for _, o := range objects {
			keys = append(keys, o.Key)
		}
		return nil, false, help.Errorf("classic-export-objects-differ", fmt.Sprintf("Classic exported %d objects (%s) and the plan has %d disks", len(objects), strings.Join(keys, ", "), len(p.Disks)))
	}
	used := make([]bool, len(objects))
	sizes := map[int64]int{}
	for _, dk := range p.Disks {
		sizes[dk.SizeBytes]++
	}
	same := false
	for _, n := range sizes {
		same = same || n > 1
	}
	var out []imageObject
	for _, dk := range p.Disks {
		match := -1
		for j, o := range objects {
			if !used[j] && classicFits(classic.VirtualServer, diskBytes[o.Key], dk.SizeBytes) {
				match = j
				break
			}
		}
		if match < 0 {
			return nil, false, help.Errorf("classic-export-objects-differ", fmt.Sprintf("no exported disk is the size of the plan's disk %s (%d bytes)", dk.Name, dk.SizeBytes))
		}
		used[match] = true
		o := objects[match]
		if volume := int64(dk.CapacityGB) * bytesPerGiB; diskBytes[o.Key] > volume {
			return nil, false, help.Errorf("classic-export-objects-differ", fmt.Sprintf("the exported disk %s (%d bytes) is larger than the volume made for the plan's disk %s (%d GB)", o.Key, diskBytes[o.Key], dk.Name, dk.CapacityGB))
		}
		out = append(out, imageObject{Key: o.Key, ObjectBytes: o.Size, DiskBytes: diskBytes[o.Key], Disk: dk})
	}
	return out, same, nil
}

// Step 6 of a Classic move that reads by image: the move's own bucket is made, Classic is asked to export the template to it,
// and the tool waits until every disk is an object. Each object's disk size is read from its VHD footer, and the objects are
// matched to the plan's disks by size before anything is written.
func (r *run) stepExportClassic(p plan.Plan) error {
	img, objs, err := r.classicImageDeps()
	if err != nil {
		return err
	}
	ci := r.classicImageRecord()
	if ci == nil {
		return help.Errorf("classic-image-not-set-up")
	}
	if err := objs.CreateBucket(r.ctx, ci.Bucket); err != nil {
		return err
	}
	if err := img.Export(r.ctx, classicimage.ImageID(ci.ImageID), objectstore.ExportURI(ci.Region, ci.Bucket, ci.Prefix+".vhd")); err != nil {
		return err
	}
	wait := r.e.d.Timeouts.ImageExport
	if wait <= 0 {
		wait = 8 * time.Hour
	}
	deadline := time.Now().Add(wait)
	var listed []objectstore.Object
	for {
		listed, err = objs.List(r.ctx, ci.Bucket, ci.Prefix)
		if err != nil {
			return err
		}
		if len(listed) >= len(p.Disks) {
			break
		}
		if time.Now().After(deadline) {
			return help.Errorf("classic-export-timeout", len(listed), len(p.Disks), wait)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(r.e.d.Timeouts.Poll):
		}
	}
	sizes := map[string]int64{}
	for _, o := range listed {
		n, err := objs.DiskSize(r.ctx, ci.Bucket, o.Key)
		if err != nil {
			return err
		}
		sizes[o.Key] = n
	}
	matched, same, err := matchImageObjects(p, listed, sizes)
	if err != nil {
		return err
	}
	if same {
		r.note(help.New("note-classic-image-same-size-disks", classicSameSizes(p)))
	}
	r.mu.Lock()
	r.imageObjects = matched
	r.mu.Unlock()
	return nil
}

// Step 6, second part, of a Classic move that reads by image: the worker downloads and converts one exported disk at a time,
// each with a token made just before it. The fetch's files and the token are removed from the worker when the step ends,
// whatever the result. When every disk is written, the template, the objects and the bucket are removed, before the conversion.
// The beforeFirstCopy hook runs first.
func (r *run) stepFetchClassicImage(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	cw, ok := r.wk.(ClassicImageWorker)
	if !ok {
		return help.Errorf("worker-no-classic-support")
	}
	_, objs, err := r.classicImageDeps()
	if err != nil {
		return err
	}
	ci := r.classicImageRecord()
	if ci == nil {
		return help.Errorf("classic-image-not-set-up")
	}
	r.mu.Lock()
	r.cliw = cw
	r.clImgFetchLive = true
	byDisk := map[string]imageObject{}
	for _, o := range r.imageObjects {
		byDisk[o.Disk.Name] = o
	}
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	defer r.dropClassicImageFetch()
	for _, dk := range bootFirst(p) {
		o, ok := byDisk[dk.Name]
		if !ok {
			return help.Errorf("classic-export-objects-differ", "the plan's disk "+dk.Name+" has no exported object")
		}
		token, err := objs.Token(r.ctx)
		if err != nil {
			return err
		}
		r.hideSecrets(token)
		start := r.e.d.Now()
		if err := cw.StartClassicImageFetch(r.ctx, worker.ClassicImageFetch{Host: objectstore.DirectHost(ci.Region), Bucket: ci.Bucket, Key: o.Key,
			Target: r.targets[dk.Name].Name, ObjectBytes: o.ObjectBytes, DiskBytes: o.DiskBytes, Token: token}); err != nil {
			return err
		}
		status := func(ctx context.Context) (worker.OVAStatus, error) {
			st, err := cw.ClassicStatus(ctx)
			return st.OVAStatus, err
		}
		failure := func(st worker.OVAStatus) error { return worker.ClassicStatus{OVAStatus: st}.Err() }
		if err := r.waitFetch(status, failure, "classic-image", []plan.Disk{dk}, start); err != nil {
			return err
		}
	}
	r.dropClassicImage()
	return nil
}

// dropClassicImageFetch stops the image fetch on the worker, which removes the token file and the downloaded disk. It does
// nothing once it has run. A failure is a warning, and the finish step tries again.
func (r *run) dropClassicImageFetch() {
	r.mu.Lock()
	live, cw := r.clImgFetchLive, r.cliw
	r.mu.Unlock()
	if !live || cw == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := cw.StopClassicFetch(ctx); err != nil {
		r.warn(help.New("note-classic-fetch-not-removed", err))
		return
	}
	r.mu.Lock()
	r.clImgFetchLive = false
	r.mu.Unlock()
}

// dropClassicImage removes what the move made in Classic and in Object Storage: the exported objects, the move's bucket and the
// image template. It is safe to run again: an object, a bucket or a template that is gone is fine. What cannot be removed is a
// warning that names it, and stays on the record, so the finish step and the customer can find it.
func (r *run) dropClassicImage() {
	ci := r.classicImageRecord()
	if ci == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	c := r.e.d.Classic
	if c == nil || c.Image == nil || c.Objects == nil {
		r.warn(help.New("note-classic-image-not-removed", ci.Name, ci.Bucket, "no Object Storage or image settings are set in this control process"))
		return
	}
	var left []string
	if ci.Bucket != "" {
		listed, err := c.Objects.List(ctx, ci.Bucket, ci.Prefix)
		if err != nil {
			left = append(left, "the objects of the bucket could not be listed: "+err.Error())
		}
		for _, o := range listed {
			if err := c.Objects.DeleteObject(ctx, ci.Bucket, o.Key); err != nil {
				left = append(left, "the object "+o.Key+" could not be deleted: "+err.Error())
			}
		}
		if len(left) == 0 {
			if err := c.Objects.DeleteBucket(ctx, ci.Bucket); err != nil {
				left = append(left, "the bucket could not be deleted: "+err.Error())
			}
		}
	}
	if ci.Name != "" {
		id := ci.ImageID
		if id == 0 {
			im, err := c.Image.FindImage(ctx, ci.Name)
			switch {
			case err == nil:
				id = int(im.ID)
			case help.CodeOf(err) != "classic-image-not-found":
				left = append(left, "the image template could not be looked up: "+err.Error())
			}
		}
		if id != 0 {
			if err := r.deleteImageTemplate(ctx, c.Image, classicimage.ImageID(id)); err != nil {
				left = append(left, fmt.Sprintf("the image template could not be deleted: %s; delete it with: ibmcloud sl image delete %d", err.Error(), id))
			}
		}
	}
	if len(left) > 0 {
		r.warn(help.New("note-classic-image-not-removed", ci.Name, ci.Bucket, strings.Join(left, "; ")))
		return
	}
	r.setClassicImageRecord(nil)
	r.logf("move %s: the image template %s and the bucket %s were removed", r.id, ci.Name, ci.Bucket)
}

// deleteImageTemplate deletes the template. While a transaction of Classic's is outstanding on the template (a capture that is still
// running, as after a cancel) Classic refuses the delete, so the delete is asked for again, with a wait that doubles up to eight
// polls, until it is taken or the context ends. Any other refusal is returned at once.
func (r *run) deleteImageTemplate(ctx context.Context, img ClassicImageAPI, id classicimage.ImageID) error {
	poll := r.e.d.Timeouts.Poll
	if poll <= 0 {
		poll = 15 * time.Second
	}
	wait := poll
	for {
		err := img.DeleteImage(ctx, id)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "activetransaction") {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		if wait < 8*poll {
			wait *= 2
		}
	}
}

// putClassicBackImage is the fall-back's last part for a move that reads by image. Rescue was never started, so nothing is
// ended: a server that is running runs its own system, and a server that was running before the move and is off now is powered
// on. A server that was off before the move stays off. A failure is a warning.
func (r *run) putClassicBackImage(p plan.Plan) {
	st := r.classicStop()
	c := r.e.d.Classic
	if st == nil || p.Classic == nil {
		return
	}
	if c == nil || c.API == nil {
		r.warn(help.New("fallback-power-on-failed", p.VM.Name, "no Classic account is set in this control process"))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	kind, id := classicKind(p), p.Classic.ID
	how := "runs its own system again"
	srv, err := c.API.Describe(ctx, kind, id)
	switch {
	case err == nil && srv.PowerState == classic.PowerOn:
	case st.WasOff:
		how = "was left off, as it was"
	default:
		if err := c.API.PowerOn(ctx, kind, id); err != nil {
			r.warn(help.New("fallback-power-on-failed", p.VM.Name, err))
			return
		}
		how = "was powered on"
	}
	r.note(help.New("note-classic-image-source-put-back", p.VM.Name, how))
}
