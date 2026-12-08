// Package ocpv reads a VM of OpenShift Virtualization (KubeVirt) through the Kubernetes API of its cluster. It speaks
// plain REST over HTTPS with a bearer token. client-go is not used: the tool needs five GET calls and a list, and the
// library would add a large dependency tree for them. The cluster's token is removed from every error before the caller
// sees it, and a namespace or VM name is checked as a DNS-1123 label before any address is built from it.
package ocpv

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
)

// Config is the OpenShift Virtualization settings: one cluster's API address and the token of a service account.
type Config struct {
	// URL is the https address of the cluster's API server, https://api.cluster.example:6443.
	URL string
	// Token is the bearer token of a service account. It is never shown, logged or put in a plan.
	Token string
	// CAFile is a PEM file with the certificate of the API server or the authority that signed it.
	CAFile string
	// CAPEM, when set, is the certificate to trust, given inline by a source of the sources file; it wins over CAFile.
	CAPEM string
	// InsecureTLS accepts any certificate. It is for a lab cluster.
	InsecureTLS bool
}

// Host is the host name or address in URL.
func (c Config) Host() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// checkURL refuses an address that is not the plain https address of an API server.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return help.Errorf("ocpv-url-invalid", "it is not an address")
	}
	switch {
	case u.Scheme != "https":
		return help.Errorf("ocpv-url-invalid", "the API is used over https only")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return help.Errorf("ocpv-url-invalid", "it carries a user name, password, query or fragment")
	case u.Hostname() == "":
		return help.Errorf("ocpv-url-invalid", "it names no host")
	case strings.Trim(u.Path, "/") != "":
		return help.Errorf("ocpv-url-invalid", "it must have no path")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return help.Errorf("ocpv-url-invalid", "the port is not valid")
		}
	}
	return nil
}

// ConfigFromEnv reads the OpenShift Virtualization settings through getenv. set is false when none of the variables has a
// value, which means the tool runs without this source. A partial group is an error that names each missing variable and
// never shows a value, as is an OCPV_INSECURE_TLS that is not a Go boolean, both certificate settings together, and an
// address that is not the https address of an API server.
func ConfigFromEnv(getenv func(string) string) (cfg Config, set bool, err error) {
	names := []string{"OCPV_API_URL", "OCPV_TOKEN", "OCPV_CA_FILE", "OCPV_INSECURE_TLS"}
	for _, n := range names {
		if strings.TrimSpace(getenv(n)) != "" {
			set = true
		}
	}
	if !set {
		return Config{}, false, nil
	}
	var missing []string
	for _, n := range names[:2] {
		if strings.TrimSpace(getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return Config{}, true, help.Errorf("ocpv-settings-incomplete", strings.Join(missing, ", "))
	}
	insecure, err := settings.Bool("OCPV_INSECURE_TLS", getenv("OCPV_INSECURE_TLS"))
	if err != nil {
		return Config{}, true, err
	}
	cfg = Config{
		URL:         strings.TrimRight(strings.TrimSpace(getenv("OCPV_API_URL")), "/"),
		Token:       strings.TrimSpace(getenv("OCPV_TOKEN")),
		CAFile:      strings.TrimSpace(getenv("OCPV_CA_FILE")),
		InsecureTLS: insecure,
	}
	if cfg.CAFile != "" && cfg.InsecureTLS {
		return Config{}, true, help.Errorf("ocpv-tls-both-settings")
	}
	if err := checkURL(cfg.URL); err != nil {
		return Config{}, true, err
	}
	return cfg, true, nil
}
