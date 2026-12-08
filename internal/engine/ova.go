package engine

import (
	"context"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// An OVA move (plan 2026-11-27-ova-source, Task 2) reads a file instead of a machine: it has no power state, snapshot or
// vCenter, and nothing to put back. Its steps are the vSphere cold move's from the new volumes on; the worker fetches the
// OVA itself in the place of the snapshot and the copy, and writes each disk raw onto its target volume, where the
// conversion in place finds it as it finds a copied disk.

// ovaStepList is an OVA move's steps 1 to 10. Step 11 runs on every exit and is not in the list.
func (r *run) ovaStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanOVA}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepFetch, r.stepFetch}, {stepConvert, r.stepConvert}, {stepDetach, r.stepDetach}, {stepVSI, r.stepVSI},
		{stepConfirm, r.stepConfirmHook},
	}
}

// ovaScratchGB is the size of the worker's scratch volume: the plan's, or the default.
func ovaScratchGB(p plan.Plan) int {
	if p.Worker.ScratchGB > 0 {
		return p.Worker.ScratchGB
	}
	return plan.DefaultScratchGB
}

// Step 1 of an OVA move: the plan against spec section 9, the images, the names, the fixed address and the licence. No
// vCenter call is made: there is no VM. The disk file names are checked here, before anything is made, because the worker
// accepts only plain names.
func (r *run) stepPlanOVA(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if p.OVA == nil {
		return help.Errorf("plan-no-ova")
	}
	for _, dk := range p.Disks {
		if !worker.CheckOVAFileName(dk.Name) {
			return help.Errorf("ova-disk-name-unsafe", dk.Name)
		}
	}
	if _, err := r.e.d.ResolveOVA(r.ctx, p.OVA.URL); err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

// Step 6 of an OVA move: the worker downloads the OVA onto its scratch volume, checks its SHA-256 when the plan gives one,
// and writes each disk onto its target volume. The fetch runs on the worker by itself and this step reads its status. A
// resumed move starts the fetch again: the download continues from the file the worker holds, and every disk is written
// again. The worker's scratch files are removed when the step ends, whatever the result.
func (r *run) stepFetch(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	return r.fetchOVA(p)
}

// fetchOVA is the fetch of stepFetch without its hook. A fetch onto a bare metal server's drives writes every byte.
func (r *run) fetchOVA(p plan.Plan) error {
	ow, ok := r.wk.(OVAWorker)
	if !ok {
		return help.Errorf("worker-no-ova-support")
	}
	r.ow = ow
	// the destination is checked again now, hours after the plan: the worker is pinned to the address checked here
	ip, err := r.e.d.ResolveOVA(r.ctx, p.OVA.URL)
	if err != nil {
		return err
	}
	ordered := bootFirst(p)
	fetch := worker.OVAFetch{URL: p.OVA.URL, IP: ip, SHA256: p.OVA.SHA256, TotalBytes: p.OVA.TotalFileBytes, ScratchBytes: int64(ovaScratchGB(p)) << 30, WholeDrive: r.bareMetal()}
	for _, dk := range ordered {
		fetch.Disks = append(fetch.Disks, worker.OVADisk{Device: r.targets[dk.Name].Name, File: dk.Name})
	}
	// the passes of an earlier try describe disks that are written again
	r.mu.Lock()
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	r.ovaScratchLive = true
	defer r.dropOVAScratch()
	start := r.e.d.Now()
	if err := ow.StartOVAFetch(r.ctx, fetch); err != nil {
		return err
	}
	return r.waitFetch(ow.OVAStatus, worker.OVAStatus.Err, "ova", ordered, start)
}

// waitFetch polls the fetch until it is done, fails, or the worker stays silent too long. Each disk written is recorded
// as a pass, as a copied disk is. status reads the fetch, failure says why a finished one failed, and source is "ova" or
// "hyperv", which picks the words of the notes.
func (r *run) waitFetch(status func(context.Context) (worker.OVAStatus, error), failure func(worker.OVAStatus) error, source string, ordered []plan.Disk, start time.Time) error {
	d := r.e.d
	deadline := time.Now().Add(d.Timeouts.Copy)
	var silentSince time.Time
	seen, cleared := map[string]bool{}, map[string]bool{}
	var last string
	lastLogged := time.Now()
	for {
		st, err := status(r.ctx)
		if err != nil {
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) > d.Timeouts.Unreachable {
				return help.Errorf("worker-silent", err)
			}
		} else {
			silentSince = time.Time{}
			r.recordFetched(st, ordered, seen, start, source)
			r.noteCleared(st, ordered, cleared)
			st = r.ofSourceDisks(st, ordered)
			if line := help.New("note-"+source+"-fetch-progress", st.Phase, st.Bytes, st.Total).Message; line != last && st.Phase != "" {
				last, lastLogged = line, time.Now()
				r.logf("%s", line)
			} else if quiet := time.Since(lastLogged); st.Phase != "" && !st.Done && quiet >= 4*d.Timeouts.Poll {
				// a figure that stands still (qemu-img reports whole per cents, and flushes at the end) is not silence
				lastLogged = time.Now()
				r.logf("%s", help.New("note-fetch-still-working", source, st.Phase, st.Bytes, st.Total, quiet.Round(time.Second)).Message)
			}
			if st.Done {
				return failure(st)
			}
		}
		if time.Now().After(deadline) {
			return help.Errorf("copy-timeout", d.Timeouts.Copy)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(d.Timeouts.Poll):
		}
	}
}

// ofSourceDisks puts the writing progress of a fetch onto a bare metal server in the bytes of the source disks. The
// worker counts the bytes of the drives it writes, which are whole drives (WholeDrive), far more than the disks; the
// figures shown are the same share of the disks' total (#478). Any other fetch, and the download and verify phases, are
// as the worker reported them.
func (r *run) ofSourceDisks(st worker.OVAStatus, ordered []plan.Disk) worker.OVAStatus {
	if !r.bareMetal() || st.Total <= 0 || (st.Phase != "write" && st.Phase != "done") {
		return st
	}
	var total int64
	for _, dk := range ordered {
		total += dk.SizeBytes
	}
	st.Bytes = int64(float64(st.Bytes) / float64(st.Total) * float64(total))
	st.Total = total
	return st
}

// recordFetched records each disk the worker reports written that is not yet recorded: a pass with its bytes and rate.
func (r *run) recordFetched(st worker.OVAStatus, ordered []plan.Disk, seen map[string]bool, start time.Time, source string) {
	for _, done := range st.Disks {
		if seen[done.Device] {
			continue
		}
		for _, dk := range ordered {
			if r.targets[dk.Name].Name != done.Device {
				continue
			}
			seen[done.Device] = true
			end := r.e.d.Now().UTC()
			bytes := done.Bytes
			if r.bareMetal() {
				// the worker counts the whole drive; the disk is what was moved
				bytes = dk.SizeBytes
			}
			pass := store.Pass{Disk: dk.Name, Bytes: bytes, Start: start.UTC(), End: end}
			if secs := end.Sub(start.UTC()).Seconds(); secs > 0 {
				pass.Rate = float64(bytes) / secs
			}
			r.mu.Lock()
			r.rec.Passes = append(r.rec.Passes, pass)
			r.mu.Unlock()
			r.save()
			r.note(help.New("note-"+source+"-disk-written", dk.Name, bytes))
		}
	}
}

// noteCleared says, once for each disk, that the worker zeroed what lay after the disk's bytes on its volume.
func (r *run) noteCleared(st worker.OVAStatus, ordered []plan.Disk, said map[string]bool) {
	for _, c := range st.Cleared {
		if said[c.Device] {
			continue
		}
		for _, dk := range ordered {
			if r.targets[dk.Name].Name == c.Device {
				said[c.Device] = true
				r.note(help.New("note-fetch-tail-cleared", dk.Name, c.Bytes))
			}
		}
	}
}

// dropOVAScratch removes the fetch's files from the worker: the downloaded OVA, the extracted disks and the address. It
// does not stop when the move is cancelled, and it does nothing once the worker is gone or the files are removed. A
// failure is a warning, and the finish step tries again; the scratch volume itself is deleted with the worker.
func (r *run) dropOVAScratch() {
	if !r.ovaScratchLive || r.wk == nil {
		return
	}
	ow, ok := r.wk.(OVAWorker)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := ow.RemoveOVAScratch(ctx); err != nil {
		r.warn(help.New("note-ova-scratch-not-removed", err))
		return
	}
	r.ovaScratchLive = false
}

// hideOVAURL makes the move's filter hide the query of the OVA's address (a pre-signed signature) wherever it is
// echoed: in a curl error, a log of the conversion, a step's error. The address without its query stays readable.
func (r *run) hideOVAURL(p plan.Plan) {
	if p.OVA == nil {
		return
	}
	secrets := ova.Secrets(p.OVA.URL)
	if len(secrets) == 0 {
		return
	}
	r.urlFilter = func(text string) string { return ova.Redact(text, secrets) }
}

func (r *run) hideURL(text string) string {
	r.filterMu.RLock()
	f := r.urlFilter
	r.filterMu.RUnlock()
	if f != nil {
		return f(text)
	}
	return text
}
