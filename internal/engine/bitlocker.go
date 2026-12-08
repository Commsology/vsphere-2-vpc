package engine

import (
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// bitLockerKeyIndex is the index in p.Guest.DiskKeys of the first BitLocker key, or -1. The keys a KeyReader returns are
// in the same order as the plan's entries.
func bitLockerKeyIndex(p plan.Plan) int {
	for i, k := range p.Guest.DiskKeys {
		if k.KindOrDefault() == plan.KeyBitLocker {
			return i
		}
	}
	return -1
}

// keyTyper is the state of the confirm step's typing of a BitLocker recovery key: how many times it typed, how many of
// those the VNC console took, why the last one did not, and when to type again.
type keyTyper struct {
	tries, typed int
	lastErr      string
	retypeAt     time.Time
}

// wanted says whether the next poll that finds the server silent should type: the first time always, the second after
// the retype wait, never a third time.
func (k *keyTyper) wanted(now time.Time) bool {
	switch k.tries {
	case 0:
		return true
	case 1:
		return now.After(k.retypeAt)
	}
	return false
}

// failure is the step error for a server that never answered: the key never reached the console, or it was typed and
// Windows still did not answer. Both name the VNC console, where the recovery screen is.
func (k *keyTyper) failure(addrs string, probeErr error, saved string) error {
	if k.typed == 0 {
		return help.Errorf("bitlocker-key-not-typed", addrs, probeErr, k.lastErr, saved)
	}
	return help.Errorf("bitlocker-key-typed-no-answer", addrs, probeErr, k.typed, saved)
}

// typeRecoveryKey reads the recovery key from the key source now, adds it to the move's redaction before anything else
// can use it, and has the VNC console type it. The key is held in memory only for this call. A key that cannot be read
// or typed is not an error of the step, which goes on waiting; only a cancelled move is.
func (r *run) typeRecoveryKey(p plan.Plan, k *keyTyper) error {
	k.tries++
	k.retypeAt = r.e.d.ConfirmNow().Add(r.retypeWait())
	digits, err := r.readRecoveryKey(p)
	if err == nil {
		r.logf("typing the BitLocker recovery key at the VNC console of the new server")
		err = r.e.d.VPC.TypeAtVNC(r.ctx, r.target.ID, digits)
	}
	if cerr := r.ctx.Err(); cerr != nil {
		return cerr
	}
	if err != nil {
		k.lastErr = r.hide(err.Error())
		r.logf("the BitLocker recovery key was not typed: %s", k.lastErr)
		return nil
	}
	k.typed++
	return nil
}

func (r *run) retypeWait() time.Duration {
	if w := r.e.d.Timeouts.Retype; w > 0 {
		return w
	}
	return r.e.d.Timeouts.Boot / 3
}

// readRecoveryKey reads the plan's keys again, takes the BitLocker one, and returns its 48 digits. The values go into the
// move's secret filter, with the digits on their own (the key is stored with hyphens and typed without), whatever the
// result.
func (r *run) readRecoveryKey(p plan.Plan) (string, error) {
	i := bitLockerKeyIndex(p)
	if i < 0 {
		return "", help.Errorf("disk-key-unavailable", "all")
	}
	if r.e.d.ReadKeys == nil {
		return "", help.Errorf("disk-key-unavailable", p.Guest.DiskKeys[i].Device)
	}
	keys, filter, err := r.e.d.ReadKeys(p)
	var digits string
	if err == nil && len(keys) == len(p.Guest.DiskKeys) {
		digits = onlyDigits(keys[i].Value)
	}
	r.keyMu.Lock()
	if filter != nil {
		r.keyFilter = filter(orFilter(r.keyFilter, r.e.d.Redact))
		r.keyOnly = filter(r.keyOnly)
	}
	if digits != "" {
		strip := digits
		prevFilter, prevOnly := r.keyFilter, r.keyOnly
		r.keyFilter = func(text string) string { return hideText(prevFilter, text, strip) }
		r.keyOnly = func(text string) string { return hideText(prevOnly, text, strip) }
	}
	r.keyMu.Unlock()
	if err != nil {
		return "", err
	}
	if len(keys) != len(p.Guest.DiskKeys) {
		return "", help.Errorf("disk-key-unavailable", p.Guest.DiskKeys[i].Device)
	}
	if len(digits) != 48 {
		return "", help.Errorf("disk-key-invalid", "the BitLocker recovery key", "it is not 48 digits")
	}
	return digits, nil
}

func orFilter(f, base func(string) string) func(string) string {
	if f != nil {
		return f
	}
	return base
}

func hideText(prev func(string) string, text, secret string) string {
	if prev != nil {
		text = prev(text)
	}
	return strings.ReplaceAll(text, secret, "****")
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// noteBitLocker records what the plan's choice means for the server that now answers.
func (r *run) noteBitLocker(p plan.Plan, k *keyTyper) {
	if k.typed > 0 {
		r.note(help.New("note-bitlocker-key-typed"))
	}
	if p.Guest.BitLockerAfterMoveMode() == plan.BitLockerSuspend {
		r.note(help.New("note-bitlocker-suspend-pending"))
		return
	}
	r.note(help.New("note-bitlocker-keep"))
}

// noteBitLockerArrivedSuspended records what the plan's choice means for a server whose BitLocker volume was suspended
// on the source and opened with its clear key: it started with no recovery screen.
func (r *run) noteBitLockerArrivedSuspended(p plan.Plan) {
	if p.Guest.BitLockerAfterMoveMode() == plan.BitLockerSuspend {
		r.note(help.New("note-bitlocker-suspend-pending"))
		return
	}
	r.note(help.New("note-bitlocker-arrived-suspended"))
}
