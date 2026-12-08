package guestpush

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/masterzen/winrm"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
)

// The names below are what the Windows agent uses: internal/guestwin installs the program at WindowsInstalledPath and
// cmd/v2v-guest builds it as WindowsAgentName.
const (
	// WindowsAgentName is the file name of the per-move file on Windows.
	WindowsAgentName = "v2v-guest.exe"
	// WindowsInstalledPath is where install puts the program, which uninstall is run from.
	WindowsInstalledPath = `C:\ProgramData\v2v-guest\` + WindowsAgentName
)

// pushScript is the whole push in one script, so nothing can be swapped between its steps. It makes a new folder with a
// name nobody can guess, together with its ACL (owner SYSTEM, only SYSTEM and Administrators, nothing inherited), and
// refuses a folder that exists or is a link. It writes standard input to a new file there (WinRM sends the input in chunks
// of its own, so the file, which holds the move's key, is on no command line and in no script), checks the file's SHA-256,
// runs install from that file and removes the folder, also when a step fails.
func pushScript(sha256Hex string) string {
	return `$ErrorActionPreference='Stop'; ` +
		`$d=Join-Path $env:ProgramData ('v2v-stage-'+[guid]::NewGuid().ToString('N')); ` +
		`if (Test-Path -LiteralPath $d) { throw 'the staging folder exists' }; ` +
		`$sec=New-Object System.Security.AccessControl.DirectorySecurity; $sec.SetAccessRuleProtection($true,$false); ` +
		`$sec.SetOwner((New-Object System.Security.Principal.SecurityIdentifier 'S-1-5-18')); ` +
		`foreach ($sid in 'S-1-5-18','S-1-5-32-544') { $sec.AddAccessRule((New-Object System.Security.AccessControl.FileSystemAccessRule((New-Object System.Security.Principal.SecurityIdentifier $sid),'FullControl','ContainerInherit,ObjectInherit','None','Allow'))) }; ` +
		`[IO.Directory]::CreateDirectory($d,$sec) | Out-Null; ` +
		`try { ` +
		`if ((Get-Item -Force -LiteralPath $d).Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'the staging folder is a link' }; ` +
		`$p=Join-Path $d '` + WindowsAgentName + `'; ` +
		`$f=[IO.File]::Open($p,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None); ` +
		`try { [Console]::OpenStandardInput().CopyTo($f) } finally { $f.Close() }; ` +
		`if ((Get-FileHash -Algorithm SHA256 -LiteralPath $p).Hash -ne '` + sha256Hex + `') { throw 'the file arrived damaged: its SHA-256 on the server is not the one sent' }; ` +
		`& $p install; $c=$LASTEXITCODE ` +
		`} finally { Remove-Item -LiteralPath $d -Recurse -Force -ErrorAction SilentlyContinue }; exit $c`
}

const uninstallScript = `& '` + WindowsInstalledPath + `' uninstall; exit $LASTEXITCODE`

// WinRMConfig is one login to a Windows server over WinRM HTTPS.
type WinRMConfig struct {
	// Addr is the server's private address and the WinRM HTTPS port, usually 5986.
	Addr string
	// Dial is how the connection is made; nil dials directly.
	Dial     func(network, addr string) (net.Conn, error)
	Username string
	// Password is the recorded Administrator password. The function clears it before it returns.
	Password []byte
	// CertSHA256 is the fingerprint the server's certificate must have. It is required: the certificate is never skipped.
	CertSHA256 string
}

// shell runs one PowerShell script on the server with input on its standard input.
type shell interface {
	Run(ctx context.Context, script string, stdin io.Reader) (stdout, stderr string, code int, err error)
}

type winrmShell struct{ c *winrm.Client }

func (s winrmShell) Run(ctx context.Context, script string, stdin io.Reader) (string, string, int, error) {
	var out, errOut bytes.Buffer
	code, err := s.c.RunWithContextWithInput(ctx, winrm.Powershell(script), &out, &errOut, stdin)
	return out.String(), errOut.String(), code, err
}

// PushWindows copies the per-move file to the server and runs its install. A refused password is not tried again.
func PushWindows(ctx context.Context, cfg WinRMConfig, file []byte) (Result, error) {
	defer clear(cfg.Password)
	secrets := []string{string(cfg.Password)}
	if s, _, err := guestlink.Extract(file); err == nil {
		secrets = append(secrets, s.ClientKeyPEM)
	}
	sh, err := openWinRM(cfg)
	if err != nil {
		return Result{}, err
	}
	return pushWindows(ctx, sh, cfg.Addr, file, secrets)
}

// UninstallWindows runs the agent's uninstall and returns what it removed.
func UninstallWindows(ctx context.Context, cfg WinRMConfig) (string, error) {
	defer clear(cfg.Password)
	secrets := []string{string(cfg.Password)}
	sh, err := openWinRM(cfg)
	if err != nil {
		return "", err
	}
	return uninstallWindows(ctx, sh, cfg.Addr, secrets)
}

func openWinRM(cfg WinRMConfig) (shell, error) {
	host, port, err := net.SplitHostPort(cfg.Addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !(ip.IsPrivate() || ip.IsLoopback()) {
		return nil, help.Errorf("agent-address-not-private", cfg.Addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return nil, help.Errorf("agent-push-failed", cfg.Addr, "the WinRM port is not a number")
	}
	params := *winrm.DefaultParameters
	params.Dial = cfg.Dial
	pinned, err := hyperv.PinnedParameters(&params, cfg.CertSHA256)
	if err != nil {
		return nil, help.Errorf("agent-push-failed", cfg.Addr, "the certificate fingerprint to pin is missing or not 64 hexadecimal characters")
	}
	// the certificate is checked by the pin, not by a CA: the Windows certificate is self-signed
	c, err := winrm.NewClientWithParameters(winrm.NewEndpoint(host, n, true, false, nil, nil, nil, 60*time.Second), cfg.Username, string(cfg.Password), pinned)
	if err != nil {
		return nil, help.Errorf("agent-push-failed", cfg.Addr, "the WinRM client could not be made")
	}
	return winrmShell{c}, nil
}

func pushWindows(ctx context.Context, sh shell, addr string, file []byte, secrets []string) (Result, error) {
	sum := sha256.Sum256(file)
	out, errOut, code, err := sh.Run(ctx, pushScript(strings.ToUpper(hex.EncodeToString(sum[:]))), bytes.NewReader(file))
	if err := winrmFailure(addr, err, errOut, code, secrets); err != nil {
		return Result{}, err
	}
	return Result{Output: redact(out, secrets)}, nil
}

func uninstallWindows(ctx context.Context, sh shell, addr string, secrets []string) (string, error) {
	out, errOut, code, err := sh.Run(ctx, uninstallScript, nil)
	if err != nil || code != 0 {
		var e error = errors.New("exit " + strconv.Itoa(code))
		if err != nil {
			e = err
		}
		return redact(out, secrets), help.Errorf("agent-uninstall-failed", addr, failure(e, errOut, secrets), CustomerUninstallWindows)
	}
	return redact(out, secrets), nil
}

// winrmFailure turns a failed script into an error the person can act on. A refused login is the one that points to the
// customer-run install; no text it makes holds a secret.
func winrmFailure(addr string, err error, errOut string, code int, secrets []string) error {
	switch {
	case err != nil && strings.Contains(err.Error(), "http response error: 401"):
		return help.Errorf("agent-login-refused", addr, "Administrator", CustomerInstallWindows)
	case err != nil && help.CodeOf(err) == "hyperv-cert-pin-mismatch":
		return help.Errorf("agent-certificate-mismatch", addr)
	case err != nil:
		return help.Errorf("agent-push-failed", addr, failure(err, errOut, secrets))
	case code != 0:
		return help.Errorf("agent-push-failed", addr, failure(errors.New("exit "+strconv.Itoa(code)), errOut, secrets))
	}
	return nil
}
