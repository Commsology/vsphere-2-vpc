// Copied from veeam-vpc-restore@14e0e58 internal/worker/winlicence_test.go; changed: removed the identity fixture; the fix script is the only script run, so its index is 0.

package worker

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// Microsoft's published KMS client keys (GVLKs) for the Windows Server versions the helper supports:
// https://learn.microsoft.com/windows-server/get-started/kms-client-activation-keys
func TestGVLKTableIsMicrosoftsPublishedKeys(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"2025 Standard":        "TVRH6-WHNXV-R9WG3-9XRFY-MY832",
		"2025 Datacenter":      "D764K-2NDRG-47T6Q-P8T8W-YP6DF",
		"2025 AzureDatacenter": "XGN3F-F394H-FD2MY-PP6FD-8MCRC",
		"2022 Standard":        "VDYBN-27WPP-V4HQT-9VMD4-VMK7H",
		"2022 Datacenter":      "WX4NM-KYWYW-QJJR4-XV3QB-6VM33",
		"2022 AzureDatacenter": "NTBV8-9K7Q8-V27C6-M2BTV-KHMXV",
		"2019 Standard":        "N69G4-B89J2-4G8F4-WWYCC-J464C",
		"2019 Datacenter":      "WMDGN-G9PQG-XVVXX-R3X43-63DFG",
		"2019 Essentials":      "WVDHN-86M7X-466P6-VHXV7-YY726",
	}
	if len(windowsGVLKs) != len(want) {
		t.Errorf("table has %d keys, want %d", len(windowsGVLKs), len(want))
	}
	for k, v := range want {
		if windowsGVLKs[k] != v {
			t.Errorf("%s: %q, want %q", k, windowsGVLKs[k], v)
		}
	}
}

func TestIBMModeSetsIBMsKMSServerAndInstallsAClientKeyOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	s := activationScript("ibm", "")
	for _, want := range []string{
		"kms.adn.networklayer.com", "1688", "/skms", "/ipk",
		"KMSCLIENT", // the licence channel decides whether a key is installed
		"KeyManagementServiceMachine", "Win32_OperatingSystem",
		"licence.done", "$LASTEXITCODE",
		`WX4NM-KYWYW-QJJR4-XV3QB-6VM33`, `VDYBN-27WPP-V4HQT-9VMD4-VMK7H`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the ibm script lacks %q", want)
		}
	}
	if !strings.Contains(s, "$licence = 'ibm'") {
		t.Error("the script must carry its mode")
	}
	// the key is installed only after the channel is read, and the server is set after the key
	if strings.Index(s, "/ipk") > strings.Index(s, "/skms") {
		t.Error("the client key goes in before the KMS server is set")
	}
}

func TestKeepModeChangesNothingAndOnlyRetriesActivation(t *testing.T) {
	t.Parallel()
	s := activationScript("keep", "")
	for _, bad := range []string{"/ipk", "/skms", "networklayer", "WX4NM-", "VDYBN-", "licence.done"} {
		if strings.Contains(s, bad) {
			t.Errorf("the keep script must not contain %q", bad)
		}
	}
	for _, want := range []string{`slmgr.vbs" /ato`, "Install-Drivers", "$licence = 'keep'", "gave up after 24 hours"} {
		if !strings.Contains(s, want) {
			t.Errorf("the keep script lacks %q", want)
		}
	}
}

func TestEmptyLicenceMeansIBM(t *testing.T) {
	t.Parallel()
	if activationScript("", "") != activationScript("ibm", "") {
		t.Error("an empty licence is ibm")
	}
}

func TestIBMScriptNeverLogsAKey(t *testing.T) {
	t.Parallel()
	s := activationScript("ibm", "")
	i := strings.Index(s, "function Switch-Licence")
	if i < 0 {
		t.Fatal("no Switch-Licence")
	}
	body := s[i:]
	body = body[:strings.Index(body, "\n}\n")]
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "Write-Log") && strings.Contains(line, "$key") {
			t.Errorf("log the edition, not the key: %s", line)
		}
	}
}

func TestActivationScriptsParseInPowerShell(t *testing.T) {
	t.Parallel()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed")
	}
	for _, mode := range []string{"ibm", "keep"} {
		cmd := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command",
			`$e=$null;$t=$null;[void][System.Management.Automation.Language.Parser]::ParseInput($env:SCRIPT,[ref]$t,[ref]$e);if($e.Count){$e|%{$_.Message};exit 1}`)
		cmd.Env = append(cmd.Environ(), "SCRIPT="+activationScript(mode, ""))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script does not parse: %v\n%s", mode, err, out)
		}
	}
}

func TestFixWindowsGuestUploadsTheScriptOfTheChosenMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ibm", "keep"} {
		s, r := newSession(func(script string) (string, error) {
			return "", nil
		})
		if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, mode, ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(r.scripts[0], quote(activationScript(mode, ""))) {
			t.Errorf("%s: the fix script lacks the %s activation script", mode, mode)
		}
	}
}
