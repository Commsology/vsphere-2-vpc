// Copied from veeam-vpc-restore@14e0e58 internal/worker/winfix.go; changed: the disk identity read and write are not in FixWindowsGuest (P-10.3); they run in FixRestoredWindowsGuest, which only a move that reads a backup calls; import path.

package worker

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	// windowsActivateDir and windowsActivateScript are where the activation script goes in the guest, as the
	// path virt-customize takes (the guest's C: is the root) and as Windows names it.
	windowsActivateDir     = "/ProgramData/vvr"
	windowsActivateScript  = windowsActivateDir + "/activate.ps1"
	windowsActivateWinPath = `C:\ProgramData\vvr\activate.ps1`

	// rhsrvanySrc is where the worker's rhsrvany package puts the file virt-v2v and virt-customize use to run
	// their own first-boot service; rhsrvanyDest is where it goes in the guest.
	rhsrvanySrc  = "/usr/share/virt-tools/rhsrvany.exe"
	rhsrvanyDest = windowsActivateDir + "/rhsrvany.exe"
)

// windowsServiceReg is the Windows service that installs the virtio drivers and keeps the guest trying to activate against IBM's KMS server
// (P-04). It is written into the guest's registry offline in step 6, so it exists before the first boot. That
// matters because the guest can restart itself in the first seconds of its first boot, and a first-boot command
// added with virt-customize was lost that way (B-75 S2: event 1074 at 20 s, the command never ran, the guest
// stayed unlicensed). A one-shot activation was not enough either (B-19: the first try failed with 0xC004F074
// because the network was not up), and a repeating scheduled task never ran because its start time came from
// the guest clock before the clock was corrected (B-74 R1). The service is shaped as virt-customize's own
// first-boot service is: "rhsrvany.exe -s <service name>" as the program (rhsrvany reads CommandLine and PWD
// from the Parameters key of the service named by -s, and without -s it starts nothing, A1), with CommandLine
// and PWD in that Parameters subkey. It starts
// at every boot, so a restart at any moment runs it again. The script it runs installs the virtio drivers virt-v2v
// left in the guest (B-81) and tries to activate every 5 minutes until the drivers are in and Windows is Licensed,
// or 24 hours have passed, and then disables and deletes the service. If the guest is not a
// KMS client the script gives up after 24 hours and Windows stays as the source had it.
func windowsServiceReg() string {
	const key = `[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\vvr-activate`
	return strings.Join([]string{
		"Windows Registry Editor Version 5.00",
		"",
		key + "]",
		`"DisplayName"=hex(1):` + regUTF16("Restore activation"),
		`"ErrorControl"=dword:00000001`,
		`"ImagePath"=hex(2):` + regUTF16(`C:\ProgramData\vvr\rhsrvany.exe -s vvr-activate`),
		`"ObjectName"=hex(1):` + regUTF16("LocalSystem"),
		`"Start"=dword:00000002`,
		`"Type"=dword:00000010`,
		"",
		key + `\Parameters]`,
		`"CommandLine"=hex(1):` + regUTF16(`powershell -NoProfile -ExecutionPolicy Bypass -File `+windowsActivateWinPath),
		`"PWD"=hex(1):` + regUTF16(`C:\ProgramData\vvr`),
		"",
	}, "\n")
}

// windowsActivatePS1 is the script the service runs. It does two jobs, drivers first. It never fails loudly: every
// outcome is a line in activate.log and the exit code is always 0. It keeps trying inside one run, every 5
// minutes. The first attempt's time is kept in activate.first, so the 24 hours are counted from the first boot
// even across reboots.
//
// Drivers (B-81): virt-v2v installs the virtio drivers with a first-boot command, and its runner moves each command
// to scripts-done before it runs it, so a restart during the install lost the rest for good (B-79 A3: 4 of 16
// imported). virt-v2v leaves the driver files in C:\Windows\Drivers\VirtIO, so every cycle adds each of them with
// pnputil until one whole pass has succeeded, and then writes drivers.done. Adding a package already in the store
// succeeds (exit 0, or 259 when the device already uses it), so a repeat is harmless and the exit code is the check;
// "pnputil /enum-drivers" cannot be the check, it fails with "Failed to enumerate driver packages" on this guest
// family even in a restore with no restart. smbus.inf fails every time with 0x800B0109 (-2146762487, the signing
// root is not trusted), also in that reference, so it is recorded and skipped and does not keep the service alive.
// rhsrvany is a 32-bit program, so the PowerShell it starts is the 32-bit one, where "pnputil" is not found (B-81 D1, D2:
// the first call stopped the script before it logged anything); the script names the 64-bit pnputil by path, as
// virt-v2v's own first-boot script does (Sysnative).
// The service is removed when the drivers are in and Windows is Licensed, or after 24 hours.
const windowsActivateTemplate = `$ErrorActionPreference = 'SilentlyContinue'
$dir = 'C:\ProgramData\vvr'
$log = "$dir\activate.log"
$first = "$dir\activate.first"
$drvDir = 'C:\Windows\Drivers\VirtIO'
$drvDone = "$dir\drivers.done"
$pnputil = if ([Environment]::Is64BitProcess) { "$env:windir\System32\pnputil.exe" } else { "$env:windir\Sysnative\pnputil.exe" }
function Write-Log($m) { Add-Content -Path $log -Value ("{0} {1}" -f (Get-Date).ToUniversalTime().ToString('o'), $m) }
function Remove-Service { sc.exe config vvr-activate start= disabled | Out-Null; sc.exe delete vvr-activate | Out-Null }
function Get-OsProduct { return (Get-CimInstance SoftwareLicensingProduct -Filter "PartialProductKey IS NOT NULL AND ApplicationId='55c92734-d682-4d71-983e-d6ec3f16059f'" | Select-Object -First 1) }
function Test-OsLicensed {
  $p = Get-CimInstance SoftwareLicensingProduct -Filter "PartialProductKey IS NOT NULL AND ApplicationId='55c92734-d682-4d71-983e-d6ec3f16059f'"
  return [bool]($p | Where-Object { $_.LicenseStatus -eq 1 })
}
__LICENCE_DEFS__
function Test-Licensed { return ((Test-OsLicensed) -and (Test-LicenceReady)) }
function Test-DriversInstalled { return (Test-Path $drvDone) }
function Install-Drivers {
  if (Test-DriversInstalled) { return }
  try {
    if (-not (Test-Path $drvDir)) { Write-Log "drivers: $drvDir not found, nothing to install"; Set-Content -Path $drvDone -Value 'none'; return }
    $ok = @(); $untrusted = @(); $failed = @()
    foreach ($inf in Get-ChildItem -Path $drvDir -Filter *.inf) {
      & $pnputil /add-driver $inf.FullName /install | Out-Null
      $code = $LASTEXITCODE
      if ($code -in 0, 259, 3010) { $ok += $inf.Name }
      elseif ($code -eq -2146762487) { $untrusted += $inf.Name }
      else { $failed += $inf.Name; Write-Log ("pnputil {0} exit code {1}" -f $inf.Name, $code) }
    }
    Write-Log ("drivers installed: {0} ok, {1} not trusted ({2}), {3} failed ({4})" -f $ok.Count, $untrusted.Count, ($untrusted -join ' '), $failed.Count, ($failed -join ' '))
    if ($failed.Count -eq 0) { Set-Content -Path $drvDone -Value ((Get-Date).ToUniversalTime().ToString('o')) }
  } catch {
    Write-Log ("drivers: " + $_.Exception.Message)
  }
}
$mutex = New-Object System.Threading.Mutex($false, 'Global\vvr-activate')
if (-not $mutex.WaitOne(0)) { exit 0 }
try {
  while ($true) {
    Install-Drivers
    if ((Test-Licensed) -and (Test-DriversInstalled)) { Write-Log 'drivers installed and licensed: removing the service'; Remove-Service; exit 0 }
    if (Test-Path $first) { $start = [datetime]::Parse((Get-Content -Path $first -Raw).Trim(), $null, 'RoundtripKind') } else { $start = [datetime]::MinValue }
    if (($start -gt (Get-Date).ToUniversalTime()) -or ($start -eq [datetime]::MinValue)) {
      $start = (Get-Date).ToUniversalTime()
      $start.ToString('o') | Set-Content -Path $first
    }
    if (((Get-Date).ToUniversalTime() - $start).TotalHours -ge 24) { Write-Log 'gave up after 24 hours: removing the service'; Remove-Service; exit 0 }
    if (-not (Test-Licensed)) {
      Switch-Licence
      cscript //B "$env:windir\system32\slmgr.vbs" /ato
      $code = $LASTEXITCODE
      Write-Log ("slmgr /ato exit code {0}" -f $code)
      Confirm-Licence $code
    }
    if ((Test-Licensed) -and (Test-DriversInstalled)) { Write-Log 'drivers installed and licensed: removing the service'; Remove-Service; exit 0 }
    Start-Sleep -Seconds 300
  }
} finally {
  $mutex.ReleaseMutex()
}
`

// ibmKMSServer is IBM Cloud's KMS server for Windows servers on VPC (P-04).
const ibmKMSServer = "kms.adn.networklayer.com"

// windowsGVLKs are Microsoft's published KMS client keys (GVLKs) for the Windows Server versions the helper
// supports, keyed "<version> <edition>" as the script builds the key from the guest's caption. They are public;
// the table is https://learn.microsoft.com/windows-server/get-started/kms-client-activation-keys (read on
// 2026-11-19). An edition not listed has no published key and cannot be switched.
var windowsGVLKs = map[string]string{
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

// keepLicenceDefs is the licence part of the script for licence keep (spec 5.7): the key and the KMS setting
// stay as the source had them, and the script only retries the activation, as it always has.
const keepLicenceDefs = `$licence = 'keep'
function Test-LicenceReady { return $true }
function Switch-Licence { }
function Confirm-Licence($code) { }`

// ibmLicenceDefs is the licence part for licence ibm (spec 5.7). Before the first activation the script reads the
// guest's licence channel. A guest that is not a KMS client (a MAK or retail key) gets Microsoft's public KMS client
// key for its version and edition. Then, whatever the guest had, the KMS server is set to IBM's. The service may only
// finish once an activation made after that has succeeded (exit code 0) and Windows is Licensed, written as
// licence.done: a guest still Licensed from its old KMS server must not pass for switched. slmgr.vbs runs through
// cscript as it does for the activation; the key is never written to the log, only the edition it was chosen for.
const ibmLicenceDefs = `$licence = 'ibm'
$ibmKms = '__KMS__'
$ibmDone = "$dir\licence.done"
$gvlk = @{
__GVLKS__
}
function Test-LicenceReady { return (Test-Path $ibmDone) }
function Test-KmsClient { $p = Get-OsProduct; return [bool]($p -and $p.Description -match 'KMSCLIENT') }
function Test-KmsIsIbm { $s = Get-CimInstance SoftwareLicensingService; return ($s.KeyManagementServiceMachine -eq $ibmKms -and $s.KeyManagementServicePort -eq 1688) }
function Get-GvlkEdition {
  $caption = (Get-CimInstance Win32_OperatingSystem).Caption
  $ver = [regex]::Match($caption, '20(19|22|25)').Value
  $ed = if ($caption -match 'Azure Edition') { 'AzureDatacenter' } elseif ($caption -match 'Datacenter') { 'Datacenter' } elseif ($caption -match 'Standard') { 'Standard' } elseif ($caption -match 'Essentials') { 'Essentials' } else { '' }
  return "$ver $ed"
}
function Switch-Licence {
  if (Test-Path $ibmDone) { return }
  if (-not (Test-KmsClient)) {
    $edition = Get-GvlkEdition
    $key = $gvlk[$edition]
    if ($key) {
      cscript //B "$env:windir\system32\slmgr.vbs" /ipk $key
      Write-Log ("licence: not a KMS client, installed the KMS client key for {0}, exit code {1}" -f $edition, $LASTEXITCODE)
    } else {
      Write-Log ("licence: not a KMS client and no KMS client key is published for '{0}': cannot switch to IBM's KMS server" -f $edition)
      Set-Content -Path $ibmDone -Value 'no-gvlk'
      return
    }
  }
  if (-not (Test-KmsIsIbm)) {
    cscript //B "$env:windir\system32\slmgr.vbs" /skms ($ibmKms + ':1688')
    Write-Log ("licence: KMS server set to {0}:1688, exit code {1}" -f $ibmKms, $LASTEXITCODE)
  }
}
function Confirm-Licence($code) {
  if ($code -eq 0 -and (Test-OsLicensed) -and (Test-KmsIsIbm)) {
    Write-Log 'licence: activated against IBM KMS server'
    Set-Content -Path $ibmDone -Value ((Get-Date).ToUniversalTime().ToString('o'))
  }
}`

// bitlockerSuspendDefs is added for bitlockerAfterMove suspend (#314). The new server has no TPM, so the volume's TPM
// protector can never unseal it. The move has typed the recovery key at the VNC console for this first start; this part
// then deletes the TPM protector and suspends protection with no restart limit, so later starts need nobody. The disk
// stays encrypted and its key stays on it unprotected. It never decrypts, never reads or writes a recovery key, and
// never writes a status listing to the log (that listing names protector IDs). manage-bde is named by its 64-bit path for
// the reason pnputil is: the service's PowerShell is the 32-bit one. The service does not remove itself until
// bitlocker.done is written, which is only after manage-bde -status shows protection off.
const bitlockerSuspendDefs = `$bitlockerDone = "$dir\bitlocker.done"
$manageBde = if ([Environment]::Is64BitProcess) { "$env:windir\System32\manage-bde.exe" } else { "$env:windir\Sysnative\manage-bde.exe" }
function Test-BitLockerReady { return (Test-Path $bitlockerDone) }
function Invoke-BitLocker {
  if (Test-Path $bitlockerDone) { return }
  try {
    $status = (& $manageBde -status C: | Out-String)
    if ($status -match 'Fully Decrypted') { Write-Log 'bitlocker: C: is not encrypted, nothing to suspend'; Set-Content -Path $bitlockerDone -Value 'not-encrypted'; return }
    & $manageBde -protectors -delete C: -type tpm | Out-Null
    Write-Log ("bitlocker: removed the TPM protector, exit code {0}" -f $LASTEXITCODE)
    & $manageBde -protectors -disable C: -RebootCount 0 | Out-Null
    $code = $LASTEXITCODE
    Write-Log ("bitlocker: suspended protection with no restart limit, exit code {0}" -f $code)
    $after = (& $manageBde -status C: | Out-String)
    if ($code -eq 0 -and $after -match 'Protection Off') {
      Write-Log 'bitlocker: protection is off (suspended); the disk is still encrypted'
      Set-Content -Path $bitlockerDone -Value ((Get-Date).ToUniversalTime().ToString('o'))
    } else {
      Write-Log 'bitlocker: protection is not off yet, trying again'
    }
  } catch {
    Write-Log ("bitlocker: " + $_.Exception.Message)
  }
}
`

// activationScript is the activation script for a licence choice (ibm, also when empty, or keep) and a BitLocker choice
// (suspend, or anything else for keep, which adds nothing).
func activationScript(licence, bitlocker string) string {
	defs := keepLicenceDefs
	if licence != "keep" {
		keys := make([]string, 0, len(windowsGVLKs))
		for k := range windowsGVLKs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines := make([]string, len(keys))
		for i, k := range keys {
			lines[i] = fmt.Sprintf("  '%s' = '%s'", k, windowsGVLKs[k])
		}
		defs = strings.NewReplacer("__KMS__", ibmKMSServer, "__GVLKS__", strings.Join(lines, "\n")).Replace(ibmLicenceDefs)
	}
	script := strings.Replace(windowsActivateTemplate, "__LICENCE_DEFS__", defs, 1)
	if bitlocker != "suspend" {
		return script
	}
	script = strings.Replace(script, "function Test-Licensed {", bitlockerSuspendDefs+"function Test-Licensed {", 1)
	script = strings.Replace(script, "    Install-Drivers\n", "    Install-Drivers\n    Invoke-BitLocker\n", 1)
	return strings.ReplaceAll(script, "(Test-Licensed) -and (Test-DriversInstalled)) {", "(Test-Licensed) -and (Test-DriversInstalled) -and (Test-BitLockerReady)) {")
}

// windowsActivatePS1 is the script for licence ibm, the default.
var windowsActivatePS1 = activationScript("ibm", "")

// regUTF16 writes s as the comma-separated UTF-16 little-endian bytes of a .reg hex value, ending in a null.
func regUTF16(s string) string {
	var parts []string
	for _, u := range utf16.Encode([]rune(s + "\x00")) {
		parts = append(parts, fmt.Sprintf("%02x,%02x", u&0xff, u>>8))
	}
	return strings.Join(parts, ",")
}

// viostorReg makes the virtio-block driver start at boot, in the shape virt-v2v wrote for vioscsi (P-04b).
// --block-driver virtio-scsi installs only vioscsi, and an sdp boot volume, or Secure Boot on Windows Server
// 2022 or newer, presents the boot disk as virtio-block (P-05).
func viostorReg() string {
	return strings.Join([]string{
		"Windows Registry Editor Version 5.00",
		"",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\viostor]`,
		`"ErrorControl"=dword:00000001`,
		`"Group"=hex(1):` + regUTF16("SCSI miniport"),
		`"ImagePath"=hex(2):` + regUTF16(`system32\drivers\viostor.sys`),
		`"Start"=dword:00000000`,
		`"Type"=dword:00000001`,
		"",
	}, "\n")
}

// sanPolicyReg sets the SAN policy to OnlineAll. Windows Server's default, Offline Shared, leaves a data disk
// that appears on a new bus offline with no drive letter, which is what a moved data disk is (B-3c).
func sanPolicyReg() string {
	return strings.Join([]string{
		"Windows Registry Editor Version 5.00",
		"",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\partmgr\Parameters]`,
		`"SanPolicy"=dword:00000001`,
		"",
	}, "\n")
}

// FixWindowsGuest applies the Windows guest fixes to the written volumes, boot volume first: it makes
// viostor a boot driver, brings every disk online at boot, and installs the activation service. The guest's disk identity is not touched: the tool's
// reader copies the disk's bytes, so the identity is already the source's (P-10.3). The messages returned are none.
func (s *Session) FixWindowsGuest(ctx context.Context, devs []string, licence, bitlocker string) ([]help.Message, error) {
	turnOff := ""
	if licence == "keep" {
		turnOff = "yes"
	}
	_, err := s.run(ctx, "windows-fix.sh", map[string]string{
		"TURN_OFF_CLOUDBASE_ACTIVATION": turnOff,
		"BOOT_DEV":                      "/dev/" + devs[0],
		"VIRTIO_ISO":                    virtioWinISO,
		"VIOSTOR_REG":                   viostorReg(),
		"SAN_POLICY_REG":                sanPolicyReg(),
		"ACTIVATE_PS1":                  activationScript(licence, bitlocker),
		"ACTIVATE_DIR":                  windowsActivateDir,
		"ACTIVATE_DEST":                 windowsActivateScript,
		"RHSRVANY_SRC":                  rhsrvanySrc,
		"RHSRVANY_DEST":                 rhsrvanyDest,
		"SERVICE_REG":                   windowsServiceReg(),
		"XEN_SERVICES":                  strings.Join(xenServices, " "),
		"XEN_SERVICE_REG":               xenServiceRegTemplate(),
		"XEN_CLASS_REG":                 xenClassReg(),
	})
	if err != nil {
		return nil, fmt.Errorf("the Windows guest fixes failed: %w", err)
	}
	return nil, nil
}

// FixRestoredWindowsGuest is for a guest copied from a backup that VBR presented. It writes the guest's original disk identity
// first, while nothing has opened the guest's file systems read-write, then applies the fixes of FixWindowsGuest. A backup
// is presented with a new disk identity, so the copy needs it put back (P-04); a raw copy of a vSphere disk does not
// (P-10.3), so FixWindowsGuest never does this. It returns what it left as written.
func (s *Session) FixRestoredWindowsGuest(ctx context.Context, devs []string, licence string) ([]help.Message, error) {
	dump, err := s.ReadWindowsIdentity(ctx, devs)
	if err != nil {
		return nil, err
	}
	res, err := ResolveIdentity(dump)
	if err != nil {
		return nil, err
	}
	if err := s.WriteWindowsIdentity(ctx, res); err != nil {
		return nil, err
	}
	if _, err := s.FixWindowsGuest(ctx, devs, licence, ""); err != nil {
		return nil, err
	}
	return res.Notes, nil
}
