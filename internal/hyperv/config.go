// Package hyperv reads and controls a Hyper-V VM over WinRM. It runs fixed PowerShell scripts on the host and reads the
// JSON they print. The VM name reaches a script only as base64 inside one quoted literal, so no name can change what a
// script does, and the host's password is removed from every error before the caller sees it.
package hyperv

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
)

// Config is the Hyper-V settings: one host reached over WinRM with TLS, and the SMB share that holds its VM folders.
type Config struct {
	// URL is the https address of the WinRM service, https://host:5986/wsman.
	URL      string
	Username string
	Password string
	// CAFile is a PEM file with the certificate of the host or the authority that signed it.
	CAFile string
	// CAPEM, when set, is the certificate to trust, given inline by a source of the sources file; it wins over CAFile.
	CAPEM string
	// InsecureTLS accepts any certificate. It is for a lab network.
	InsecureTLS bool
	// CertSHA256 pins the host's own certificate: 64 lower-case hex digits of the SHA-256 of its DER form. Only that
	// certificate is accepted, whatever names it has, and only within its dates. Not with CAFile, CAPEM or InsecureTLS.
	CertSHA256 string
	// Share is the SMB path that holds the VM folders, such as \\host\VMShare. A disk must be under it.
	Share string
	// NoSMBEncryption lets the worker mount Share without SMB 3 encryption, which sends the disks unencrypted. The
	// default is an encrypted mount; this is for a lab host that refuses encryption.
	NoSMBEncryption bool
	// Auth is how the tool signs in: "basic" (the default) or "kerberos".
	Auth string
	// KrbRealm (in capitals) and KrbKDC (host or host:port) are set with Auth "kerberos".
	KrbRealm, KrbKDC string
	// HostAddr is the IP address of the share's host, with Auth "kerberos": the worker pins the host name of Share to it, as
	// the VPC's resolver may not know the name. Empty means the worker must resolve the name itself.
	HostAddr string
}

// Kerberos is whether the tool signs in to the host, over WinRM and to the share, with Kerberos.
func (c Config) Kerberos() bool { return c.Auth == "kerberos" }

// Host is the host name or address in URL.
func (c Config) Host() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// endpoint is the host and port of the WinRM service; the port is 5986 when URL gives none.
func (c Config) endpoint() (host string, port int, err error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return "", 0, help.Errorf("hyperv-url-invalid", "it is not an address")
	}
	if u.Scheme != "https" {
		return "", 0, help.Errorf("hyperv-url-invalid", "WinRM is used over https only")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", 0, help.Errorf("hyperv-url-invalid", "it carries a user name, password, query or fragment")
	}
	if u.Hostname() == "" {
		return "", 0, help.Errorf("hyperv-url-invalid", "it names no host")
	}
	if p := strings.TrimRight(u.Path, "/"); p != "" && p != "/wsman" {
		return "", 0, help.Errorf("hyperv-url-invalid", "the path must be /wsman")
	}
	port = 5986
	if s := u.Port(); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, help.Errorf("hyperv-url-invalid", "the port is not valid")
		}
		port = n
	}
	return u.Hostname(), port, nil
}

// ConfigFromEnv reads the Hyper-V settings through getenv. set is false when none of the variables has a value, which
// means the tool runs without Hyper-V. A partial group is an error that names each missing variable and never shows a
// value, as is a HYPERV_INSECURE_TLS that is not a Go boolean, both certificate settings together, and a URL that is not
// the https address of a WinRM service.
func ConfigFromEnv(getenv func(string) string) (cfg Config, set bool, err error) {
	names := []string{"HYPERV_URL", "HYPERV_USERNAME", "HYPERV_PASSWORD", "HYPERV_SHARE", "HYPERV_CA_FILE", "HYPERV_INSECURE_TLS", "HYPERV_CERT_SHA256", "HYPERV_SMB_NO_ENCRYPTION", "HYPERV_KRB_REALM", "HYPERV_KRB_KDC", "HYPERV_HOST_ADDR"}
	for _, n := range names {
		if strings.TrimSpace(getenv(n)) != "" {
			set = true
		}
	}
	if !set {
		return Config{}, false, nil
	}
	var missing []string
	for _, n := range names[:4] {
		if strings.TrimSpace(getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return Config{}, true, help.Errorf("hyperv-settings-incomplete", strings.Join(missing, ", "))
	}
	insecure, err := settings.Bool("HYPERV_INSECURE_TLS", getenv("HYPERV_INSECURE_TLS"))
	if err != nil {
		return Config{}, true, err
	}
	noEnc, err := settings.Bool("HYPERV_SMB_NO_ENCRYPTION", getenv("HYPERV_SMB_NO_ENCRYPTION"))
	if err != nil {
		return Config{}, true, err
	}
	pin := strings.TrimSpace(getenv("HYPERV_CERT_SHA256"))
	if pin != "" {
		if pin, err = ParsePin(pin); err != nil {
			return Config{}, true, err
		}
	}
	auth, err := authFromEnv(getenv("HYPERV_AUTH"))
	if err != nil {
		return Config{}, true, err
	}
	cfg = Config{
		Auth:            auth,
		KrbRealm:        strings.ToUpper(strings.TrimSpace(getenv("HYPERV_KRB_REALM"))),
		KrbKDC:          strings.TrimSpace(getenv("HYPERV_KRB_KDC")),
		HostAddr:        strings.TrimSpace(getenv("HYPERV_HOST_ADDR")),
		NoSMBEncryption: noEnc,
		URL:             strings.TrimSpace(getenv("HYPERV_URL")),
		Username:        getenv("HYPERV_USERNAME"),
		Password:        getenv("HYPERV_PASSWORD"),
		CAFile:          strings.TrimSpace(getenv("HYPERV_CA_FILE")),
		InsecureTLS:     insecure,
		CertSHA256:      pin,
		Share:           strings.TrimSpace(getenv("HYPERV_SHARE")),
	}
	if err := cfg.checkTLS(); err != nil {
		return Config{}, true, err
	}
	if _, _, err := cfg.endpoint(); err != nil {
		return Config{}, true, err
	}
	if _, _, _, err := cfg.ShareParts(); err != nil {
		return Config{}, true, err
	}
	if err := cfg.checkKerberos(); err != nil {
		return Config{}, true, err
	}
	return cfg, true, nil
}

// checkTLS refuses two ways of trusting the host at once: the certificate settings are the CA file (or the source's inline
// certificate), the pin and the insecure switch, and at most one may be set.
func (c Config) checkTLS() error {
	ca := c.CAFile != "" || c.CAPEM != ""
	switch {
	case c.CertSHA256 != "" && (ca || c.InsecureTLS):
		return help.Errorf("hyperv-cert-pin-conflict")
	case ca && c.InsecureTLS:
		return help.Errorf("hyperv-tls-both-settings")
	}
	return nil
}

// ShareParts splits Share, \\host\name or \\host\name\folder, into the host, the share's name and the folder under it,
// which is empty when the share itself holds the VM folders. Forward slashes are read as backslashes.
func (c Config) ShareParts() (host, name, folder string, err error) {
	parts := strings.Split(strings.Trim(strings.ReplaceAll(c.Share, "/", `\`), `\`), `\`)
	if !strings.HasPrefix(strings.ReplaceAll(c.Share, "/", `\`), `\\`) || len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", help.Errorf("hyperv-share-invalid")
	}
	for _, p := range parts {
		if p == ".." || p == "." || p == "" {
			return "", "", "", help.Errorf("hyperv-share-invalid")
		}
	}
	return parts[0], parts[1], strings.Join(parts[2:], `\`), nil
}
