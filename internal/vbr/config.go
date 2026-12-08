package vbr

import (
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
)

// ConfigFromEnv reads the VBR settings through getenv. set is false when none of the five variables has a
// value, which means the tool runs without Veeam. A partial set is an error that names each missing variable
// and never shows a value; a VBR_INSECURE_TLS that is not a Go boolean (true, false, 1, 0, t, f, in any case) is an error; VBR_CA_FILE together with VBR_INSECURE_TLS=true is an error too.
func ConfigFromEnv(getenv func(string) string) (cfg Config, set bool, err error) {
	names := []string{"VBR_URL", "VBR_USERNAME", "VBR_PASSWORD", "VBR_CA_FILE", "VBR_INSECURE_TLS"}
	for _, n := range names {
		if strings.TrimSpace(getenv(n)) != "" {
			set = true
		}
	}
	if !set {
		return Config{}, false, nil
	}
	var missing []string
	for _, n := range names[:3] {
		if strings.TrimSpace(getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return Config{}, true, help.Errorf("vbr-settings-incomplete", strings.Join(missing, ", "))
	}
	insecure, err := settings.Bool("VBR_INSECURE_TLS", getenv("VBR_INSECURE_TLS"))
	if err != nil {
		return Config{}, true, err
	}
	cfg = Config{
		BaseURL:     strings.TrimSpace(getenv("VBR_URL")),
		Username:    getenv("VBR_USERNAME"),
		Password:    getenv("VBR_PASSWORD"),
		CAFile:      strings.TrimSpace(getenv("VBR_CA_FILE")),
		InsecureTLS: insecure,
	}
	if cfg.CAFile != "" && cfg.InsecureTLS {
		return Config{}, true, help.Errorf("vbr-tls-both-settings")
	}
	return cfg, true, nil
}
