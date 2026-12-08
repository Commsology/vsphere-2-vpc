// Copied from veeam-vpc-restore@14e0e58 internal/worker/winfix_test.go; changed: the identity tests are back, calling FixRestoredWindowsGuest; FixWindowsGuest (vSphere) keeps its own tests, where the fix script is the only script run, so its index is 0; added TestFixWindowsGuestRunsOnlyTheFixScript and TestVSphereWindowsFixNeverTouchesIdentity.

package worker

import (
	"context"
	"strings"
	"testing"
)

type errFake string

func (e errFake) Error() string { return string(e) }

func TestViostorRegistrationMatchesWhatVirtV2VWroteForVioscsi(t *testing.T) {
	// P-04b recorded the vioscsi key as virt-v2v wrote it; viostor gets the same shape.
	reg := viostorReg()
	for _, want := range []string{
		"Windows Registry Editor Version 5.00",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\viostor]`,
		`"Group"=hex(1):53,00,43,00,53,00,49,00,20,00,6d,00,69,00,6e,00,69,00,70,00,6f,00,72,00,74,00,00,00`,
		`"ImagePath"=hex(2):73,00,79,00,73,00,74,00,65,00,6d,00,33,00,32,00,5c,00,64,00,72,00,69,00,76,00,65,00,72,00,73,00,5c,00,76,00,69,00,6f,00,73,00,74,00,6f,00,72,00,2e,00,73,00,79,00,73,00,00,00`,
		`"Start"=dword:00000000`,
		`"Type"=dword:00000001`,
	} {
		if !strings.Contains(reg, want) {
			t.Errorf("registration lacks %q:\n%s", want, reg)
		}
	}
}

func TestWindowsFixScriptNamesTheDriverFolderByVersion(t *testing.T) {
	body, _ := scripts.ReadFile("scripts/windows-fix.sh")
	for _, want := range []string{"14393", "2k16", "Windows Server 2016", "2k19", "2k22", "2k25", "viostor/$dir/amd64/viostor.sys", "/Windows/System32/drivers/viostor.sys"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("windows-fix.sh lacks %q", want)
		}
	}
}

func TestActivationScriptRetriesUntilLicensedThenGivesUpAndRemovesItsService(t *testing.T) {
	for _, want := range []string{
		"Get-CimInstance SoftwareLicensingProduct",
		"PartialProductKey IS NOT NULL",
		"55c92734-d682-4d71-983e-d6ec3f16059f",
		"LicenseStatus -eq 1",
		`slmgr.vbs" /ato`,
		`activate.log`,
		`activate.first`,
		"TotalHours -ge 24",
		"sc.exe config vvr-activate start= disabled",
		"sc.exe delete vvr-activate",
		"exit 0",
	} {
		if !strings.Contains(windowsActivatePS1, want) {
			t.Errorf("the activation script lacks %q", want)
		}
	}
	if strings.Contains(windowsActivatePS1, "schtasks") {
		t.Error("the activation script must not use a scheduled task any more")
	}
	// licensed is checked before the first attempt is recorded or any attempt is made
	if strings.Index(windowsActivatePS1, "Test-Licensed) {") > strings.Index(windowsActivatePS1, "/ato") {
		t.Error("the script must check for a licence before it activates")
	}
}

// B-75 S2: the guest restarted 20 s into its first boot and the first-boot command that created the task
// never ran. The activation is a Windows service written into the guest's registry offline, the way
// virt-customize's own first-boot runner is (rhsrvany with a Parameters subkey), so it exists before the first
// boot and starts at every boot until the guest is Licensed.
func TestServiceRegistrationIsAnAutomaticRhsrvanyServiceThatRunsTheActivationScript(t *testing.T) {
	reg := windowsServiceReg()
	for _, want := range []string{
		"Windows Registry Editor Version 5.00",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\vvr-activate]`,
		`"Type"=dword:00000010`,
		`"Start"=dword:00000002`,
		`"ErrorControl"=dword:00000001`,
		// rhsrvany looks for its Parameters key under the service name it is given with -s; without it the
		// service runs and starts nothing (A1, #79). virt-v2v's own service is "rhsrvany.exe -s firstboot".
		`"ImagePath"=hex(2):` + regUTF16(`C:\ProgramData\vvr\rhsrvany.exe -s vvr-activate`),
		`"ObjectName"=hex(1):` + regUTF16("LocalSystem"),
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\vvr-activate\Parameters]`,
		`"CommandLine"=hex(1):` + regUTF16(`powershell -NoProfile -ExecutionPolicy Bypass -File C:\ProgramData\vvr\activate.ps1`),
		`"PWD"=hex(1):` + regUTF16(`C:\ProgramData\vvr`),
	} {
		if !strings.Contains(reg, want) {
			t.Errorf("service registration lacks %q:\n%s", want, reg)
		}
	}
	if strings.Index(reg, "Services\\vvr-activate]") > strings.Index(reg, "Services\\vvr-activate\\Parameters]") {
		t.Error("the service key must come before its Parameters key")
	}
}

func TestFixScriptNamesTheRhsrvanyFileTheWorkerHas(t *testing.T) {
	if rhsrvanySrc != "/usr/share/virt-tools/rhsrvany.exe" || rhsrvanyDest != "/ProgramData/vvr/rhsrvany.exe" {
		t.Errorf("rhsrvany paths %q -> %q", rhsrvanySrc, rhsrvanyDest)
	}
	body, _ := scripts.ReadFile("scripts/windows-fix.sh")
	if !strings.Contains(string(body), `[ ! -f "$RHSRVANY_SRC" ]`) {
		t.Error("windows-fix.sh must stop with a plain message when the worker has no rhsrvany.exe")
	}
}

// B-74 note: the log lines carried the guest's local time with a "Z". They carry real UTC.
func TestActivationScriptLogsRealUTC(t *testing.T) {
	if !strings.Contains(windowsActivatePS1, "(Get-Date).ToUniversalTime().ToString('o')") {
		t.Error("the log line must use the UTC time")
	}
	if strings.Contains(windowsActivatePS1, `{0:u}`) {
		t.Error("the log line must not format the local time with a Z")
	}
}

func TestActivationScriptKeepsTryingEveryFiveMinutesWithinOneRun(t *testing.T) {
	for _, want := range []string{"while (", "Start-Sleep -Seconds 300"} {
		if !strings.Contains(windowsActivatePS1, want) {
			t.Errorf("the activation script lacks %q", want)
		}
	}
	if !strings.Contains(windowsActivatePS1, "-gt (Get-Date).ToUniversalTime()") {
		t.Error("the script must reset a first-attempt time that is in the future (the clock is corrected after first boot)")
	}
}

func TestFixScriptUploadsTheActivationScriptAndSurvivesQuoting(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		return "", nil
	})
	if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "", ""); err != nil {
		t.Fatal(err)
	}
	fix := r.scripts[0]
	// the whole PowerShell text and the service registration, quote marks and all, reach the script as shell-quoted values
	if !strings.Contains(fix, quote(windowsActivatePS1)) || !strings.Contains(fix, "SERVICE_REG="+quote(windowsServiceReg())) {
		t.Error("the activation script or service registration was altered on the way to the worker")
	}
	if !strings.Contains(fix, `--mkdir "$ACTIVATE_DIR"`) {
		t.Error("the folder for the script must be made before the upload")
	}
}

// B-81: virt-v2v's own first-boot runner moves each command to scripts-done before it runs it, so a restart
// during its driver install loses the drivers for good. virt-v2v leaves the driver files in the guest, so the
// service installs them at every boot until one whole pass has put every one of them in the guest's driver
// store. It does not read the store back with "pnputil /enum-drivers": that command stops with "Failed to
// enumerate driver packages" on this guest family even when nothing is wrong (B-81 D0b, the reference restore
// with no restart). Adding a package that is already in the store succeeds, so the add itself is the check.
func TestServiceInstallsTheDriversVirtV2VLeftInTheGuest(t *testing.T) {
	for _, want := range []string{
		`C:\Windows\Drivers\VirtIO`,
		"/add-driver",
		"/install",
		"$LASTEXITCODE",
		"drivers.done",
		"drivers installed:",
	} {
		if !strings.Contains(windowsActivatePS1, want) {
			t.Errorf("the service script lacks %q", want)
		}
	}
	if strings.Contains(windowsActivatePS1, "/enum-drivers") {
		t.Error("the script must not rely on pnputil /enum-drivers")
	}
}

// pnputil exit codes (B-81 D0a/D0b): 0 added, 259 already in the store and up to date on the device, 3010
// added and a restart is wanted. smbus.inf in virtio-win fails with 0x800B0109 (-2146762487, "a certificate
// chain ... terminated in a root certificate which is not trusted") on every restore, also in the reference
// with no restart, so it is skipped and recorded and does not keep the service alive.
func TestServiceCountsOnlyTheRightPnputilExitCodesAsInstalled(t *testing.T) {
	for _, want := range []string{"-in 0, 259, 3010", "-eq -2146762487"} {
		if !strings.Contains(windowsActivatePS1, want) {
			t.Errorf("the service script lacks %q", want)
		}
	}
}

func TestServiceRemovesItselfOnlyWhenTheDriversAreInstalledAndWindowsIsLicensed(t *testing.T) {
	if strings.Contains(windowsActivatePS1, "if (Test-Licensed) {") {
		t.Error("a licence alone must not remove the service: the drivers have to be in as well")
	}
	if strings.Count(windowsActivatePS1, "if ((Test-Licensed) -and (Test-DriversInstalled)) {") != 2 {
		t.Error("the service must be removed, before and after the activation attempt, when the drivers are installed and Windows is Licensed")
	}
	// the 24 hour limit still ends it, whatever is missing
	if !strings.Contains(windowsActivatePS1, "gave up after 24 hours") {
		t.Error("the 24 hour limit is gone")
	}
}

func TestServiceInstallsDriversBeforeItActivates(t *testing.T) {
	inst := strings.Index(windowsActivatePS1, "    Install-Drivers\n")
	ato := strings.Index(windowsActivatePS1, "/ato")
	if inst < 0 || ato < 0 || inst > ato {
		t.Errorf("the driver install (%d) must run before the activation attempt (%d) in every cycle", inst, ato)
	}
}

// B-81 D1 and D2: rhsrvany is a 32-bit program, so the PowerShell it starts is the 32-bit one (SysWOW64), and
// there "pnputil" is not found: the first pnputil call stopped the whole script with "The term 'pnputil' is not
// recognized" before it logged anything (B-81 D2 transcript), and the guest stayed unlicensed. virt-v2v's own
// first-boot script names \Windows\Sysnative\PnPutil for the same reason. The script uses the 64-bit pnputil
// whichever PowerShell it runs in.
func TestServiceFindsThe64BitPnputilFromA32BitPowerShell(t *testing.T) {
	for _, want := range []string{`[Environment]::Is64BitProcess`, `\Sysnative\pnputil.exe`, `\System32\pnputil.exe`} {
		if !strings.Contains(windowsActivatePS1, want) {
			t.Errorf("the service script lacks %q", want)
		}
	}
	if strings.Contains(windowsActivatePS1, "\n    pnputil ") || strings.Contains(windowsActivatePS1, "\n  pnputil ") {
		t.Error("pnputil must be called by its full path, not by name")
	}
}

// B-76: the stock image's Cloudbase-Init has kms_host=IBM's server, and its licensing plugin runs again on the
// first boot of every new server. For licence keep it overwrote the guest's own KMS setting with IBM's before the
// activation service ran. Setting activate_windows=false did not stop that (the plugin still sets the KMS host,
// B-76 W-keep run 2), so keep removes the plugin from the plugin list offline.
func TestFixWindowsGuestKeepTurnsOffCloudbaseInitsActivation(t *testing.T) {
	for licence, want := range map[string]string{"keep": "TURN_OFF_CLOUDBASE_ACTIVATION='yes'", "ibm": "TURN_OFF_CLOUDBASE_ACTIVATION=''", "": "TURN_OFF_CLOUDBASE_ACTIVATION=''"} {
		s, r := newSession(func(script string) (string, error) {
			return "", nil
		})
		if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, licence, ""); err != nil {
			t.Fatal(err)
		}
		if fix := r.scripts[len(r.scripts)-1]; !strings.Contains(fix, want) {
			t.Errorf("licence %q: fix script lacks %q", licence, want)
		}
	}
	body, _ := scripts.ReadFile("scripts/windows-fix.sh")
	for _, want := range []string{"TURN_OFF_CLOUDBASE_ACTIVATION", "Cloudbase-Init/conf/cloudbase-init.conf", "WindowsLicensingPlugin"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("windows-fix.sh lacks %q", want)
		}
	}
}

func TestFixWindowsGuestRunsOnlyTheFixScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	notes, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "", "")
	if err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", err, notes)
	}
	if len(r.scripts) != 1 {
		t.Fatalf("want the fix script alone, ran %d scripts", len(r.scripts))
	}
	fix := r.scripts[0]
	for _, want := range []string{
		"BOOT_DEV='/dev/vdc'", "VIRTIO_ISO='/usr/share/virtio-win/virtio-win.iso'",
		`RHSRVANY_SRC='/usr/share/virt-tools/rhsrvany.exe'`, `RHSRVANY_DEST='/ProgramData/vvr/rhsrvany.exe'`,
		`--upload "$RHSRVANY_SRC:$RHSRVANY_DEST"`, `"$work/vvr-activate.reg"`,
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\vvr-activate]`,
		"ACTIVATE_PS1='", `--upload "$work/activate.ps1:$ACTIVATE_DEST"`, `ACTIVATE_DEST='/ProgramData/vvr/activate.ps1'`,
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\viostor]`, `"Start"=dword:00000000`, "virt-customize", "hivexregedit --merge",
	} {
		if !strings.Contains(fix, want) {
			t.Errorf("fix script lacks %q", want)
		}
	}
	for _, bad := range []string{"--firstboot-command", "--firstboot ", "schtasks"} {
		if strings.Contains(fix, bad) {
			t.Errorf("the fix script still uses %q", bad)
		}
	}
}

// B-3c: the data disk came up Offline (policy "Offline Shared", Windows Server's default for a disk
// on a new bus). SanPolicy 1 (OnlineAll) brings every disk online at boot.
func TestSanPolicyRegBringsEveryDiskOnline(t *testing.T) {
	reg := sanPolicyReg()
	for _, want := range []string{
		"Windows Registry Editor Version 5.00",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\partmgr\Parameters]`,
		`"SanPolicy"=dword:00000001`,
	} {
		if !strings.Contains(reg, want) {
			t.Errorf("registration lacks %q:\n%s", want, reg)
		}
	}
}

func TestFixWindowsGuestSetsSanPolicy(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if fix := r.last(); !strings.Contains(fix, "SAN_POLICY_REG=") || !strings.Contains(fix, "SanPolicy") {
		t.Errorf("fix script does not carry the SAN policy change:\n%s", fix)
	}
	body, _ := scripts.ReadFile("scripts/windows-fix.sh")
	if !strings.Contains(string(body), `"$work/san-policy.reg"`) {
		t.Error("windows-fix.sh does not merge the SAN policy change")
	}
}

// A dump as the read script prints it: a written MBR boot volume carrying the signature VBR presented
// (P-04: 0xa6940758) while the BCD names 0x835F6F8E, and a data volume that must get 0x233A5118.
func mbrDumpText() string { return mbrDumpTextAt(2048 * 512) }

func mbrDumpTextAt(dataOffset int64) string {
	boot := `{"partitiontable":{"label":"dos","id":"0xa6940758","device":"/dev/vdc","sectorsize":512,"partitions":[{"node":"/dev/vdc1","start":2048,"size":204800,"type":"7"},{"node":"/dev/vdc2","start":206848,"size":100000,"type":"7"}]}}`
	data := `{"partitiontable":{"label":"dos","id":"0x11111111","device":"/dev/vdd","sectorsize":512,"partitions":[{"node":"/dev/vdd1","start":2048,"size":100,"type":"7"}]}}`
	return "@@ disk /dev/vdc\n" + boot + "\n@@ disk /dev/vdd\n" + data + "\n@@ parts bcd=1 os=2\n@@ bcd\n" +
		bcdExport(bcdObject{id: bootmgrID, app: mbrBlob(mbrBootSig, 2048*512)}) +
		"@@ system\n" + mountedExport(map[string][]byte{`\DosDevices\D:`: mbrMounted(mbrDataSig, dataOffset)}) + "@@ end\n"
}

func TestRestoredWindowsFixPutsIdentityBackFirst(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "@@ disk") {
			return mbrDumpText(), nil
		}
		return "", nil
	})
	notes, err := s.FixRestoredWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Fatalf("notes = %v", notes)
	}
	if len(r.scripts) != 3 {
		t.Fatalf("want read, write, fix; ran %d scripts", len(r.scripts))
	}
	read, write, fix := r.scripts[0], r.scripts[1], r.scripts[2]
	if !strings.Contains(read, "identity-read") || !strings.Contains(read, "hivexregedit") {
		t.Fatal("the first script must read the identity")
	}
	for _, want := range []string{"mbr|/dev/vdc|0x835F6F8E|", "mbr|/dev/vdd|0x233A5118|"} {
		if !strings.Contains(write, want) {
			t.Errorf("identity write lacks %q:\n%s", want, write)
		}
	}
	for _, want := range []string{
		"BOOT_DEV='/dev/vdc'", "VIRTIO_ISO='/usr/share/virtio-win/virtio-win.iso'",
		`RHSRVANY_SRC='/usr/share/virt-tools/rhsrvany.exe'`, `RHSRVANY_DEST='/ProgramData/vvr/rhsrvany.exe'`,
		`--upload "$RHSRVANY_SRC:$RHSRVANY_DEST"`, `"$work/vvr-activate.reg"`,
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\vvr-activate]`,
		"ACTIVATE_PS1='", `--upload "$work/activate.ps1:$ACTIVATE_DEST"`, `ACTIVATE_DEST='/ProgramData/vvr/activate.ps1'`,
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\viostor]`, `"Start"=dword:00000000`, "virt-customize", "hivexregedit --merge",
	} {
		if !strings.Contains(fix, want) {
			t.Errorf("fix script lacks %q", want)
		}
	}
	// #79: nothing the guest has to run on its first boot may carry the activation; a restart in the first
	// seconds of that boot lost the command (B-75 S2).
	for _, bad := range []string{"--firstboot-command", "--firstboot ", "schtasks"} {
		if strings.Contains(fix, bad) {
			t.Errorf("the fix script still uses %q", bad)
		}
	}
	// nothing before the identity write may open a file system read-write
	for _, early := range []string{read} {
		for _, rw := range []string{"virt-customize", "hivexregedit --merge", "mount -o rw", "mount -o loop,rw"} {
			if strings.Contains(early, rw) {
				t.Errorf("the identity read script uses %q", rw)
			}
		}
	}
}

func TestFixRestoredWindowsGuestStopsWhenTheBCDCannotBeRead(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		return `@@ disk /dev/vdc
{"partitiontable":{"label":"dos","id":"0xa6940758","device":"/dev/vdc","partitions":[]}}
@@ parts bcd=0 os=0
@@ end
`, nil
	})
	_, err := s.FixRestoredWindowsGuest(context.Background(), []string{"vdc"}, "")
	if err == nil || !strings.Contains(err.Error(), "boot configuration") {
		t.Fatalf("err = %v", err)
	}
	if len(r.scripts) != 1 {
		t.Fatalf("nothing may be written or fixed after a failed identity step; ran %d scripts", len(r.scripts))
	}
}

func TestFixRestoredWindowsGuestReturnsWhatItLeftAsWritten(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "@@ disk") {
			return mbrDumpTextAt(999 * mib), nil
		}
		return "", nil
	})
	notes, err := s.FixRestoredWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0].Message, "vdd") {
		t.Fatalf("notes = %v", notes)
	}
	if strings.Contains(r.scripts[1], "vdd") {
		t.Error("the unmatched data volume must not be written")
	}
}

func TestFixRestoredWindowsGuestIdentityFailureIsPlain(t *testing.T) {
	s, _ := newSession(func(script string) (string, error) {
		if strings.Contains(script, "@@ disk") {
			return mbrDumpText(), nil
		}
		if strings.Contains(script, "mbr|") {
			return "", errFake("exit 1: sfdisk: boom")
		}
		return "", nil
	})
	_, err := s.FixRestoredWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "")
	if err == nil || !strings.Contains(err.Error(), "original disk identity") {
		t.Fatalf("err = %v", err)
	}
}

// P-10.3: a raw copy keeps the right disk identity, so the vSphere path must never read or write one.
func TestVSphereWindowsFixNeverTouchesIdentity(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "@@ disk") {
			return mbrDumpText(), nil
		}
		return "", nil
	})
	if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 1 {
		t.Fatalf("want the fix script alone, ran %d scripts", len(r.scripts))
	}
	for _, bad := range []string{"@@ disk", "@@ bcd", "mbr|", "gpt|", "sfdisk"} {
		if strings.Contains(r.scripts[0], bad) {
			t.Errorf("the vSphere fix script mentions %q", bad)
		}
	}
}
