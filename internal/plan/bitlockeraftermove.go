package plan

import "github.com/neil1taylor/vsphere-2-vpc/internal/help"

// What happens to BitLocker on the new server after the move (issue #314, owner decision 28 Nov 2026). A VPC server
// has no TPM, so the volume's TPM protector can never unseal it. Either way the move types the recovery key at the VNC
// console for the first start, so the move can end without a person; the choice is about every later start.
const (
	// BitLockerKeep is the default: protection stays on, and the recovery key is typed at every start after the first.
	BitLockerKeep = "keep"
	// BitLockerSuspend has Windows remove the dead TPM protector and suspend protection with no restart limit, once, at
	// its first start: the disk stays encrypted and its key is stored unprotected on it, so later starts need nobody.
	BitLockerSuspend = "suspend"
)

// BitLockerAfterMoveMode is the guest's choice; an empty choice means keep.
func (g Guest) BitLockerAfterMoveMode() string {
	if g.BitLockerAfterMove == "" {
		return BitLockerKeep
	}
	return g.BitLockerAfterMove
}

// checkBitLockerAfterMove refuses a value other than keep or suspend, and suspend for a plan that gives the move no
// BitLocker key to type: the first start would stop at the recovery screen.
func (p Plan) checkBitLockerAfterMove() []error {
	switch p.Guest.BitLockerAfterMoveMode() {
	case BitLockerKeep:
		return nil
	case BitLockerSuspend:
		if p.Guest.IsWindows() {
			for _, k := range p.Guest.DiskKeys {
				if k.KindOrDefault() == KeyBitLocker {
					return nil
				}
			}
		}
		return []error{help.Errorf("bitlocker-after-move-needs-key")}
	}
	return []error{help.Errorf("bitlocker-after-move-invalid", p.Guest.BitLockerAfterMove)}
}
