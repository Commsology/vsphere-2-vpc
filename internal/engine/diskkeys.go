package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// KeyReader reads the disk keys a plan names, on the machine that runs the move. It returns the keys, and the move's
// secret filter: a function that takes the filter the engine already has (nil for none) and returns one that also hides
// the key values. The filter is returned even when a key could not be read, because the values read so far must still
// be hidden. moves.KeyRedaction.Func is that function.
type KeyReader func(p plan.Plan) (keys []worker.KeyFile, filter func(base func(string) string) func(string) string, err error)

// hiddenError is an error whose text has had the key values taken out. It still unwraps to the original, so the help
// code and errors.Is keep working.
type hiddenError struct {
	err error
	msg string
}

func (h hiddenError) Error() string { return h.msg }
func (h hiddenError) Unwrap() error { return h.err }

// redact is the filter for text that is kept: Deps.Redact, then the key values of this move.
func (r *run) redact(text string) string {
	r.keyMu.RLock()
	keyFilter := r.keyFilter
	r.keyMu.RUnlock()
	switch {
	case keyFilter != nil:
		text = keyFilter(text)
	case r.e.d.Redact != nil:
		text = r.e.d.Redact(text)
	}
	return r.hideURL(text)
}

// hide takes the key values of this move out of text, and does nothing else: it is for the log and the error texts the
// engine writes itself, which the caller's own filter already covers for the other secrets.
func (r *run) hide(text string) string {
	r.keyMu.RLock()
	keyOnly := r.keyOnly
	r.keyMu.RUnlock()
	if keyOnly != nil {
		text = keyOnly(text)
	}
	return r.hideURL(text)
}

// loadKeys reads the keys the plan names and puts their values into the move's filter, before anything else is logged.
// A plan with no keys reads nothing.
func (r *run) loadKeys(p plan.Plan) error {
	r.hideOVAURL(p)
	r.hideHyperV(p)
	r.hideOCPV(p)
	if len(p.Guest.DiskKeys) == 0 {
		return nil
	}
	if r.e.d.ReadKeys == nil {
		return help.Errorf("disk-key-unavailable", p.Guest.DiskKeys[0].Device)
	}
	keys, filter, err := r.e.d.ReadKeys(p)
	if filter != nil {
		r.keyMu.Lock()
		r.keyFilter = filter(r.e.d.Redact)
		r.keyOnly = filter(nil)
		r.keyMu.Unlock()
	}
	if err != nil {
		return err
	}
	r.keys = keys
	return nil
}

// clearWorkerKeys removes the key folder from the worker of a resumed move, whatever this process thinks it holds: the
// process that stopped may have left it there. It is safe to run on a worker that has none. A failure is a warning.
func (r *run) clearWorkerKeys() {
	if len(r.rec.Plan.Guest.DiskKeys) == 0 || r.wk == nil {
		return
	}
	if err := r.wk.RemoveKeys(r.ctx); err != nil {
		r.warn(help.New("disk-keys-not-removed", err))
	}
}

// uploadKeys puts the keys on the worker. It does nothing for a plan with no keys.
func (r *run) uploadKeys(wk Worker) error {
	if r.keyErr != nil {
		return r.keyErr
	}
	keys := append(append([]worker.KeyFile(nil), r.keys...), r.standIns...)
	if len(keys) == 0 {
		return nil
	}
	if err := wk.UploadKeys(r.ctx, keys); err != nil {
		return err
	}
	r.keysUp = wk
	return nil
}

// removeKeys takes the keys off the worker. It does not stop when the move is cancelled. A failure is a warning, and the
// tidy-up tries again.
func (r *run) removeKeys() {
	wk := r.keysUp
	if wk == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.d.Timeouts.Tidy)
	defer cancel()
	if err := wk.RemoveKeys(ctx); err != nil {
		r.warn(help.New("disk-keys-not-removed", err))
		return
	}
	r.keysUp = nil
}

// withKeys uploads the keys, runs f, and removes the keys when f ends, whatever the result.
func (r *run) withKeys(wk Worker, f func() error) error {
	if err := r.uploadKeys(wk); err != nil {
		r.removeKeys()
		return err
	}
	defer r.removeKeys()
	return f()
}

// guestDisk is the name libguestfs gives the i-th disk of the guest, boot disk first: the order of the libvirt XML.
func guestDisk(i int) string { return fmt.Sprintf("sd%c", 'a'+i) }

// keyCovers says whether the plan names a key for the volume suffix (such as "2") of the i-th disk.
func keyCovers(p plan.Plan, i int, suffix string) bool {
	for _, k := range p.Guest.DiskKeys {
		if k.Device == "all" || k.Device == "/dev/"+guestDisk(i)+suffix {
			return true
		}
	}
	return false
}

func volumeKind(t string) string {
	if t == "BitLocker" {
		return "BitLocker"
	}
	return "LUKS"
}

// clearKeyStandIn is the key given for a suspended BitLocker volume the plan names no key for. The libguestfs tools
// ask at a terminal for a volume with no key, and the worker has none; cryptsetup opens the clear key first and never
// reads this one. It is not a secret.
const clearKeyStandIn = "suspended-bitlocker-clear-key"

// checkEncrypted looks on devs (boot disk first, the plan's disks in the order bootFirst gives) for LUKS and BitLocker
// volumes that the plan names no key for. One on the boot disk fails the step: the conversion could not open it. One on a
// data disk is copied as it is, and is a note (spec 14.4). A BitLocker volume whose protection is suspended opens with
// its clear key, key or no key, when the worker's cryptsetup can do that (#299); on an older worker it fails the step.
func (r *run) checkEncrypted(wk Worker, p plan.Plan, devs []string) error {
	vols, err := wk.EncryptedVolumes(r.ctx, devs)
	if err != nil {
		return err
	}
	r.standIns = nil
	ordered := bootFirst(p)
	for _, v := range vols {
		i := -1
		for j, d := range devs {
			if d == v.Device {
				i = j
			}
		}
		if i < 0 || i >= len(ordered) {
			continue
		}
		suffix := strings.TrimPrefix(v.Partition, v.Device)
		guestVol := "/dev/" + guestDisk(i) + suffix
		covered := keyCovers(p, i, suffix)
		if v.Type == "BitLocker" {
			st, err := wk.BitLockerState(r.ctx, v.Partition)
			if err != nil {
				return err
			}
			if st.Suspended && st.OpensClearKey() {
				if !covered {
					r.standIns = append(r.standIns, worker.KeyFile{Device: guestVol, Value: clearKeyStandIn})
				}
				// only the boot disk's volume shows a recovery screen at start
				if i == 0 {
					r.mu.Lock()
					r.rec.BitLockerClearKey = true
					r.mu.Unlock()
				}
				r.note(help.New("note-bitlocker-clear-key", guestVol, ordered[i].Name, st.Cryptsetup))
				continue
			}
			if st.Suspended && (covered || i == 0) {
				version := st.Cryptsetup
				if version == "" {
					version = "unknown"
				}
				return help.Errorf("bitlocker-suspended", guestVol, ordered[i].Name, version, worker.ClearKeyCryptsetup)
			}
		}
		if covered {
			continue
		}
		if i == 0 {
			return help.Errorf("guest-disk-encrypted-no-key", volumeKind(v.Type), guestVol, ordered[i].Name)
		}
		r.note(help.New("note-data-disk-encrypted", ordered[i].Name, volumeKind(v.Type), guestVol))
	}
	return nil
}
