package engine

import (
	"context"
	"encoding/base64"
	"path"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// A Hyper-V move (plan 2026-11-27-hyperv-source, Task 2) reads a machine that has a power state, like a vSphere move, and
// its disks are files, like an OVA's. Its steps are the OVA move's with a step that stops the VM when the plan says so,
// before the fetch: the worker mounts the host's SMB share read-only and writes each disk raw onto its target volume,
// where the conversion in place finds it as it finds a copied disk. The tool starts the VM again on a fall-back, but
// only a VM the tool stopped.

// hypervStopMargin is how long past the stop's own limit the engine waits for the stop call to return: the host waits up
// to two more minutes for a turn-off after the graceful wait ends, and each WinRM call takes time too.
const hypervStopMargin = 5 * time.Minute

// stopStopped is the method of the record's HyperVStop once the stop worked; until then it is stopPending.
const stopStopped = "stopped"

func (r *run) hypervStepList() []stepDef {
	return []stepDef{
		{stepPlan, r.stepPlanHyperV}, {stepWorker, r.stepWorker}, {stepVolumes, r.stepVolumes}, {stepAttach, r.stepAttach},
		{stepStopSource, r.stepStopSource}, {stepFetch, r.stepFetchHyperV}, {stepConvert, r.stepConvert}, {stepDetach, r.stepDetach},
		{stepVSI, r.stepVSI}, {stepConfirm, r.stepConfirmHook},
	}
}

// fallsBack is whether the failure of a step falls back. A failure of the stop or the fetch of a Hyper-V move falls back
// only once the tool has started to stop the VM; before that nothing was changed on the source and the move removes
// everything it made.
func (r *run) fallsBack(step string) bool {
	if !r.sd.fallback[step] {
		return false
	}
	if (r.hyperv() || r.ocpv()) && r.bareMetal() && !bmCouldRunGuest(step) {
		// onto a bare metal server, every step before the restart fails with the VM stopped by then, or not stopped at all
		return r.stopStarted()
	}
	if (r.hyperv() || r.ocpv()) && (step == stepStopSource || step == stepExport || step == stepFetch) {
		return r.stopStarted()
	}
	if r.classic() && (step == stepStopSource || step == stepClassicLogin || step == stepCapture || step == stepExport || step == stepFetch) {
		return r.stopStarted()
	}
	return true
}

func (r *run) hypervStop() *store.Stop {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec.HyperVStop == nil {
		return nil
	}
	st := *r.rec.HyperVStop
	return &st
}

func (r *run) setHyperVStop(st store.Stop) {
	r.mu.Lock()
	r.rec.HyperVStop = &st
	r.mu.Unlock()
	r.save()
}

// hyperVSource is the host and login of this engine, or the refusal that none is set.
func (r *run) hyperVSource() (*HyperVSource, error) {
	hv := r.e.d.HyperV
	if hv == nil || hv.Host == nil {
		return nil, help.Errorf("source-not-configured", "a Hyper-V plan", "Hyper-V", "HYPERV_URL, HYPERV_USERNAME, HYPERV_PASSWORD and HYPERV_SHARE")
	}
	return hv, nil
}

// Step 1 of a Hyper-V move: the VM as the host reports it now against the plan, then the plan against spec section 9, the
// images, the names, the fixed address and the licence. A running VM is refused unless the plan lets the tool stop it, a
// VM with checkpoints or in a state other than off or running is refused, and a VM whose disks are not the plan's is refused.
func (r *run) stepPlanHyperV(p plan.Plan) error {
	if err := r.checkHyperVVM(p); err != nil {
		return err
	}
	return r.checkPlanBody(p)
}

// checkHyperVVM is the part of step 1 that reads the VM: the plan is cold and names the VM and the disks' files, and the
// host reports the VM in a state the move can take with the disks the plan lists.
func (r *run) checkHyperVVM(p plan.Plan) error {
	if p.Mode != plan.ModeCold {
		return help.Errorf("move-needs-cold")
	}
	if p.HyperV == nil {
		return help.Errorf("plan-no-hyperv")
	}
	hv, err := r.hyperVSource()
	if err != nil {
		return err
	}
	for _, dk := range p.Disks {
		if dk.SourcePath == "" {
			return help.Errorf("plan-vm-changed", p.HyperV.VM, "disk "+dk.Name+" has no source path")
		}
	}
	vm, err := hv.Host.DescribeVM(r.ctx, p.HyperV.VM)
	if err != nil {
		return err
	}
	if err := checkHyperVState(p, vm); err != nil {
		return err
	}
	if len(vm.Disks) != len(p.Disks) {
		return help.Errorf("plan-vm-changed", p.HyperV.VM, "it has disks that the plan does not list or the plan lists disks it no longer has")
	}
	return nil
}

// checkHyperVState refuses a VM the move cannot take now: checkpoints, a state other than Off or Running, and a running VM
// when the plan does not let the tool stop it.
func checkHyperVState(p plan.Plan, vm hyperv.VM) error {
	switch {
	case vm.HasCheckpoints:
		return help.Errorf("hyperv-checkpoints", p.HyperV.VM)
	case vm.State == "Off":
		return nil
	case vm.State == "Running":
		if !p.HyperV.StopSource {
			return help.Errorf("hyperv-vm-running", p.HyperV.VM)
		}
		return nil
	}
	return help.Errorf("hyperv-vm-state", p.HyperV.VM, vm.State)
}

// Step 5 of a Hyper-V move: stop the VM when the plan says so and the VM runs. The beforeStop hook runs first, and its
// failure ends the move with the VM running and nothing recorded. The stop is saved as pending before the call and as
// stopped after it, so a control process that dies in the call still has it on record that the tool may have stopped the
// VM. The call does not use the move's context: a cancel while the guest shuts down would end it with no answer, though
// the guest still stops; the cancel is seen at the next step, which falls back. A VM that is off is left off, and a VM
// that is running when the plan does not let the tool stop it is refused again, since it may have been started since
// step 1. A resumed move that finds the VM off after a pending stop records it as stopped.
func (r *run) stepStopSource(p plan.Plan) error {
	hv, err := r.hyperVSource()
	if err != nil {
		return err
	}
	vm, err := hv.Host.DescribeVM(r.ctx, p.HyperV.VM)
	if err != nil {
		return err
	}
	if vm.HasCheckpoints {
		return help.Errorf("hyperv-checkpoints", p.HyperV.VM)
	}
	recorded := r.hypervStop()
	switch vm.State {
	case "Off":
		switch {
		case recorded != nil && recorded.Method != stopStopped:
			// the first control process stopped the VM and ended before it wrote the answer
			r.setHyperVStop(store.Stop{Started: recorded.Started, Method: stopStopped})
			r.note(help.New("note-hyperv-source-stopped", p.HyperV.VM))
		case recorded != nil:
		default:
			r.note(help.New("note-hyperv-already-off", p.HyperV.VM))
		}
		return nil
	case "Running":
	default:
		return help.Errorf("hyperv-vm-state", p.HyperV.VM, vm.State)
	}
	if !p.HyperV.StopSource {
		return help.Errorf("hyperv-vm-running", p.HyperV.VM)
	}
	if err := r.hookBefore(p, pointBeforeStop); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	started := r.e.d.Now().UTC()
	r.setHyperVStop(store.Stop{Started: started, Method: stopPending})
	wait := r.e.d.Timeouts.SourceStop
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	var turnOffAfter time.Duration
	if p.HyperV.AllowTurnOff {
		turnOffAfter = wait
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), wait+hypervStopMargin)
	defer cancel()
	if err := hv.Host.Stop(ctx, p.HyperV.VM, true, turnOffAfter); err != nil {
		// the stop stays pending: it may have worked on the guest, and the fall-back starts the VM again
		return err
	}
	r.setHyperVStop(store.Stop{Started: started, Method: stopStopped})
	r.note(help.New("note-hyperv-source-stopped", p.HyperV.VM))
	r.logf("move %s: the Hyper-V VM %s was stopped", r.id, p.HyperV.VM)
	return nil
}

// hypervFetch is what the worker is asked to read for the plan: the share, the login, and each disk of the plan, boot
// disk first, on the device of its own target volume. A disk's path is the folder of HYPERV_SHARE below the share's
// root, then the plan's source path below that folder.
func (r *run) hypervFetch(p plan.Plan, hv *HyperVSource) (worker.HyperVFetch, []plan.Disk, error) {
	host, name, folder, err := hyperv.Config{Share: hv.Share}.ShareParts()
	if err != nil {
		return worker.HyperVFetch{}, nil, err
	}
	f := worker.HyperVFetch{ShareHost: host, ShareName: name, Username: hv.Username, Password: hv.Password, NoEncryption: hv.NoEncryption, KrbRealm: hv.KrbRealm, KrbConf: hv.KrbConf, HostAddr: hv.HostAddr, WholeDrive: r.bareMetal()}
	ordered := bootFirst(p)
	for _, dk := range ordered {
		rel := strings.Trim(dk.SourcePath, "/")
		if folder != "" {
			rel = path.Join(strings.ReplaceAll(folder, `\`, "/"), rel)
		}
		format := "vhdx"
		if strings.EqualFold(path.Ext(dk.SourcePath), ".vhd") {
			format = "vpc"
		}
		f.Disks = append(f.Disks, worker.HyperVDisk{Device: r.targets[dk.Name].Name, Format: format, Path: rel})
	}
	return f, ordered, nil
}

// Step 6 of a Hyper-V move: the worker mounts the share read-only and writes each disk onto its target volume. The fetch
// runs on the worker by itself and this step reads its status. A resumed move starts the fetch again: every disk is
// written again, and the stop recorded by the first process stays on the record. The share's mount and the credentials
// are removed from the worker when the step ends, whatever the result.
func (r *run) stepFetchHyperV(p plan.Plan) error {
	if err := r.hookBefore(p, pointBeforeFirstCopy); err != nil {
		return err
	}
	return r.fetchHyperV(p)
}

// fetchHyperV is the fetch of stepFetchHyperV without its hook. A fetch onto a bare metal server's drives writes every byte.
func (r *run) fetchHyperV(p plan.Plan) error {
	hw, ok := r.wk.(HyperVWorker)
	if !ok {
		return help.Errorf("worker-no-hyperv-support")
	}
	r.hw = hw
	hv, err := r.hyperVSource()
	if err != nil {
		return err
	}
	fetch, ordered, err := r.hypervFetch(p, hv)
	if err != nil {
		return err
	}
	// the passes of an earlier try describe disks that are written again
	r.mu.Lock()
	r.rec.Passes = nil
	r.mu.Unlock()
	r.save()
	r.hvFetchLive = true
	defer r.dropHyperVFetch()
	start := r.e.d.Now()
	if err := hw.StartHyperVFetch(r.ctx, fetch); err != nil {
		return err
	}
	status := func(ctx context.Context) (worker.OVAStatus, error) {
		st, err := hw.HyperVStatus(ctx)
		return st.OVAStatus, err
	}
	failure := func(st worker.OVAStatus) error { return worker.HyperVStatus{OVAStatus: st}.Err() }
	return r.waitFetch(status, failure, "hyperv", ordered, start)
}

// dropHyperVFetch removes the fetch's credentials file and mount from the worker. It does not stop when the move is
// cancelled, and it does nothing once the worker is gone or the fetch is removed. A failure is a warning, and the finish
// step tries again.
func (r *run) dropHyperVFetch() {
	if !r.hvFetchLive || r.wk == nil {
		return
	}
	hw, ok := r.wk.(HyperVWorker)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := hw.RemoveHyperVFetch(ctx); err != nil {
		r.warn(help.New("note-hyperv-fetch-not-removed", err))
		return
	}
	r.hvFetchLive = false
}

// startHyperVSource is the fall-back's last part: the VM is started again only if the tool stopped it, or started to
// (the stop is pending when the control process ended in the call). A VM that was already off stays off. Starting a VM
// that runs does nothing. A failure is a warning.
func (r *run) startHyperVSource(p plan.Plan) {
	st := r.hypervStop()
	if st == nil || p.HyperV == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	hv := r.e.d.HyperV
	if hv == nil || hv.Host == nil {
		r.warn(help.New("fallback-power-on-failed", p.HyperV.VM, "no Hyper-V host is set in this control process"))
		return
	}
	if err := hv.Host.Start(ctx, p.HyperV.VM); err != nil {
		r.warn(help.New("fallback-power-on-failed", p.HyperV.VM, err))
		return
	}
	r.note(help.New("note-fallback-source-powered-on", p.HyperV.VM, st.Method))
}

// hideHyperV makes the move's filter hide the host's password, and the base64 of it, wherever it is echoed: in a mount
// error, a log of the conversion, a step's error. It reads the password from the engine's Hyper-V settings.
func (r *run) hideHyperV(p plan.Plan) {
	hv := r.e.d.HyperV
	if p.HyperV == nil || hv == nil || hv.Password == "" {
		return
	}
	secrets := []string{hv.Password, base64.StdEncoding.EncodeToString([]byte(hv.Password))}
	r.urlFilter = func(text string) string {
		for _, s := range secrets {
			text = strings.ReplaceAll(text, s, "****")
		}
		return text
	}
}
