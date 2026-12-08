package worker

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// #314: with bitlockerAfterMove suspend, the first-boot service in Windows removes the TPM protector that can no longer
// work and suspends protection with no restart limit, and does not remove itself until that has been seen to work.
func TestActivationScriptSuspendsBitLockerOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	sus := activationScript("ibm", "suspend")
	for _, want := range []string{
		"-protectors -delete C: -type tpm",
		"-protectors -disable C: -RebootCount 0",
		`$bitlockerDone = "$dir\bitlocker.done"`,
		"Sysnative", // the service's PowerShell is 32-bit, so manage-bde is named by its 64-bit path
	} {
		if !strings.Contains(sus, want) {
			t.Errorf("suspend script lacks %q", want)
		}
	}
	if strings.Count(sus, "if ((Test-Licensed) -and (Test-DriversInstalled) -and (Test-BitLockerReady))") != 2 {
		t.Errorf("the service may finish before BitLocker is suspended")
	}
	for _, bad := range []string{"manage-bde -off", "-off C:", "Disable-BitLocker", "-RecoveryPassword", "Clear-BitLockerAutoUnlock"} {
		if strings.Contains(sus, bad) {
			t.Errorf("suspend script must not decrypt or touch the keys: %q", bad)
		}
	}
	for _, mode := range []string{"", "keep"} {
		keep := activationScript("ibm", mode)
		if strings.Contains(keep, "manage-bde") || strings.Contains(keep, "bitlocker.done") {
			t.Errorf("mode %q: the script touches BitLocker", mode)
		}
	}
}

func TestSuspendedBitLockerDoesNotLogKeyMaterial(t *testing.T) {
	t.Parallel()
	sus := activationScript("keep", "suspend")
	logged := regexp.MustCompile(`Write-Log[^;}]*\$(status|after)\b`)
	for _, line := range strings.Split(sus, "\n") {
		if logged.MatchString(line) {
			t.Errorf("a status listing goes to the log: %s", line)
		}
	}
}

func TestFixWindowsGuestUploadsTheSuspendScript(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(script string) (string, error) { return "", nil })
	if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "ibm", "suspend"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], quote(activationScript("ibm", "suspend"))) {
		t.Fatal("the fix script lacks the suspend activation script")
	}
}

func TestSuspendScriptParses(t *testing.T) {
	t.Parallel()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed")
	}
	cmd := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command",
		`$e=$null;$t=$null;[void][System.Management.Automation.Language.Parser]::ParseInput($env:SCRIPT,[ref]$t,[ref]$e);if($e.Count){$e|%{$_.Message};exit 1}`)
	cmd.Env = append(cmd.Environ(), "SCRIPT="+activationScript("ibm", "suspend"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("does not parse: %v\n%s", err, out)
	}
}
