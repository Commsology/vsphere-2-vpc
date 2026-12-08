package hyperv

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/masterzen/winrm"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

var (
	krbRealmRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	krbHostRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
)

// authFromEnv reads the value of HYPERV_AUTH: basic (also when unset) or kerberos, in any case.
func authFromEnv(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "basic":
		return "basic", nil
	case "kerberos":
		return "kerberos", nil
	}
	return "", help.Errorf("hyperv-auth-invalid")
}

// checkKerberos refuses a Kerberos setting that cannot work, and Kerberos settings given with Basic. No error shows a
// password.
func (c Config) checkKerberos() error {
	if !c.Kerberos() {
		if c.KrbRealm != "" || c.KrbKDC != "" {
			return help.Errorf("hyperv-kerberos-settings-unused")
		}
		if c.HostAddr != "" {
			return help.Errorf("hyperv-host-addr-unused")
		}
		return nil
	}
	switch {
	case c.KrbRealm == "" && c.KrbKDC == "":
		return help.Errorf("hyperv-kerberos-settings-incomplete", "HYPERV_KRB_REALM and HYPERV_KRB_KDC")
	case c.KrbRealm == "":
		return help.Errorf("hyperv-kerberos-settings-incomplete", "HYPERV_KRB_REALM")
	case c.KrbKDC == "":
		return help.Errorf("hyperv-kerberos-settings-incomplete", "HYPERV_KRB_KDC")
	}
	if !krbRealmRE.MatchString(c.KrbRealm) {
		return help.Errorf("hyperv-kerberos-settings-invalid", "HYPERV_KRB_REALM", "it must be a domain name such as corp.example.com")
	}
	if _, _, ok := splitKDC(c.KrbKDC); !ok {
		return help.Errorf("hyperv-kerberos-settings-invalid", "HYPERV_KRB_KDC", "it must be a host name or address, with an optional :port")
	}
	if c.HostAddr != "" && !isAddress(c.HostAddr) {
		return help.Errorf("hyperv-kerberos-settings-invalid", "HYPERV_HOST_ADDR", "it must be an IP address, such as 10.250.108.70")
	}
	if strings.ContainsAny(c.Username, `@\`) {
		return help.Errorf("hyperv-kerberos-username-invalid")
	}
	if isAddress(c.Host()) {
		return help.Errorf("hyperv-kerberos-needs-name", "HYPERV_URL")
	}
	if h, _, _, err := c.ShareParts(); err == nil && isAddress(h) {
		return help.Errorf("hyperv-kerberos-needs-name", "HYPERV_SHARE")
	}
	return nil
}

// isAddress is whether host is an IP address, which has no Kerberos service name.
func isAddress(host string) bool {
	return net.ParseIP(strings.Trim(host, "[]")) != nil
}

// splitKDC splits host or host:port; the port is 88 when none is given. An IPv6 address needs brackets to carry a port.
func splitKDC(kdc string) (host string, port int, ok bool) {
	host, port = kdc, 88
	if h, p, e := net.SplitHostPort(kdc); e == nil {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return "", 0, false
		}
		host, port = h, n
	}
	if !krbHostRE.MatchString(host) && net.ParseIP(strings.Trim(host, "[]")) == nil {
		return "", 0, false
	}
	return host, port, true
}

// Krb5Conf is the Kerberos settings file for one realm and its domain controller. It names no password. It uses TCP only
// (udp_preference_limit = 1), so the domain controller needs TCP 88 open and nothing else, and it looks nothing up in DNS.
// The worker writes the same text.
func Krb5Conf(realm, kdc string) string {
	host, port, ok := splitKDC(kdc)
	if !ok {
		host, port = kdc, 88
	}
	if strings.Contains(host, ":") {
		host = "[" + strings.Trim(host, "[]") + "]"
	}
	return "[libdefaults]\n" +
		"  default_realm = " + realm + "\n" +
		"  dns_lookup_kdc = false\n" +
		"  dns_lookup_realm = false\n" +
		"  udp_preference_limit = 1\n" +
		"[realms]\n" +
		"  " + realm + " = {\n" +
		"    kdc = " + host + ":" + strconv.Itoa(port) + "\n" +
		"  }\n"
}

var (
	krbFilesMu sync.Mutex
	krbFiles   = map[string]string{}
)

// krb5ConfFile writes Krb5Conf into a new folder that only this process can use (mode 0700, made by os.MkdirTemp) and
// returns the file's path. An existing file is never read or trusted: the library loads its settings from a path, so the
// file is made here, once per realm and domain controller for the life of the process, and the same path is returned
// afterwards.
func krb5ConfFile(realm, kdc string) (string, error) {
	krbFilesMu.Lock()
	defer krbFilesMu.Unlock()
	key := realm + "\n" + kdc
	if p, ok := krbFiles[key]; ok {
		return p, nil
	}
	dir, err := os.MkdirTemp("", "v2v-krb5-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "krb5.conf")
	if err := os.WriteFile(path, []byte(Krb5Conf(realm, kdc)), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	krbFiles[key] = path
	return path, nil
}

// kerberosParameters makes the WinRM client sign in with Kerberos (SPNEGO) over the same HTTPS connection. The service
// name is HTTP/<host of the URL>; the library's own message encryption stays off because TLS carries the message.
func kerberosParameters(cfg Config, host string, port int) (*winrm.Parameters, error) {
	conf, err := krb5ConfFile(cfg.KrbRealm, cfg.KrbKDC)
	if err != nil {
		return nil, help.Errorf("hyperv-request-failed", host, "the Kerberos settings file could not be written: "+err.Error())
	}
	settings := &winrm.Settings{
		WinRMUsername: cfg.Username, WinRMPassword: cfg.Password, WinRMHost: host, WinRMPort: port, WinRMProto: "https",
		WinRMInsecure: cfg.InsecureTLS, KrbRealm: cfg.KrbRealm, KrbConfig: conf, KrbSpn: "HTTP/" + strings.ToLower(host),
	}
	p := *winrm.DefaultParameters
	p.TransportDecorator = func() winrm.Transporter { return winrm.NewClientKerberos(settings) }
	return &p, nil
}
