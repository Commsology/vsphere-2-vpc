package plan

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func blPlan(mode string) Plan {
	p := validPlan()
	p.Guest.Family = "windows"
	p.Guest.BitLockerAfterMove = mode
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "file:bitlocker-key", Kind: "bitlocker"}}
	return p
}

// #314: the plan choice is keep (the default) or suspend. There is no decrypt.
func TestBitLockerAfterMoveModeDefaultsToKeep(t *testing.T) {
	if (Guest{}).BitLockerAfterMoveMode() != "keep" || (Guest{BitLockerAfterMove: "suspend"}).BitLockerAfterMoveMode() != "suspend" {
		t.Fatal("keep is the default, suspend is itself")
	}
}

func TestBitLockerAfterMoveIsValidated(t *testing.T) {
	for _, ok := range []string{"", "keep", "suspend"} {
		if got := codesOf(blPlan(ok).checkBitLockerAfterMove()); got != "" {
			t.Errorf("%q refused: %s", ok, got)
		}
	}
	for _, bad := range []string{"decrypt", "off", "Suspend", "none"} {
		if got := codesOf(blPlan(bad).checkBitLockerAfterMove()); got != "bitlocker-after-move-invalid" {
			t.Errorf("%q: %q", bad, got)
		}
	}
}

func TestSuspendNeedsABitLockerKey(t *testing.T) {
	p := blPlan("suspend")
	p.Guest.DiskKeys = nil
	if got := codesOf(p.checkBitLockerAfterMove()); got != "bitlocker-after-move-needs-key" {
		t.Fatalf("no key: %q", got)
	}
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "file:k"}}
	if got := codesOf(p.checkBitLockerAfterMove()); got != "bitlocker-after-move-needs-key" {
		t.Fatalf("luks key only: %q", got)
	}
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "file:k", Kind: "bitlocker"}}
	p.Guest.Family = "linux"
	if got := codesOf(p.checkBitLockerAfterMove()); got != "bitlocker-after-move-needs-key" {
		t.Fatalf("linux guest: %q", got)
	}
}

func TestCheckRunsTheBitLockerAfterMoveCheck(t *testing.T) {
	p := blPlan("decrypt")
	if !strings.Contains(codesOf(p.Check("10.0.0.0/24")), "bitlocker-after-move-invalid") {
		t.Fatal("Check does not refuse decrypt")
	}
}

func TestSuspendWarningSaysWhatSuspendMeans(t *testing.T) {
	var text string
	for _, e := range help.Entries() {
		if e.Code == "disk-key-bitlocker-suspend-warning" {
			if e.Kind != help.Warning {
				t.Fatalf("kind %v", e.Kind)
			}
			text = e.Template
		}
	}
	for _, want := range []string{"suspended", "encrypted", "unprotected", "anyone who can read", "compliance", "bare metal", "TPM", "VNC console", "no person"} {
		if !strings.Contains(text, want) {
			t.Errorf("suspend warning lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "decrypt") && !strings.Contains(text, "does not decrypt") {
		t.Errorf("must not offer decrypt: %s", text)
	}
}

func TestOnlyTheChosenBitLockerWarningShows(t *testing.T) {
	keep := strings.Join(warnCodes(blPlan("")), ",")
	if !strings.Contains(keep, "disk-key-bitlocker-warning") || strings.Contains(keep, "suspend-warning") {
		t.Fatalf("keep: %s", keep)
	}
	sus := strings.Join(warnCodes(blPlan("suspend")), ",")
	if !strings.Contains(sus, "disk-key-bitlocker-suspend-warning") || strings.Contains(sus, "disk-key-bitlocker-warning") {
		t.Fatalf("suspend: %s", sus)
	}
}

func TestBitLockerAfterMoveIsWrittenOnlyWhenSet(t *testing.T) {
	b, _ := Marshal(blPlan(""))
	if strings.Contains(string(b), "bitlockerAfterMove") {
		t.Fatal("empty value written out")
	}
	b, _ = Marshal(blPlan("suspend"))
	if !strings.Contains(string(b), "bitlockerAfterMove: suspend") {
		t.Fatalf("not written: %s", b)
	}
}
