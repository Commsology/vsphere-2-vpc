// Package classic reads a Classic virtual server or Classic bare metal server through the Classic (SoftLayer) REST API.
// It is read-only: every call is a GET that describes a server or lists servers, and the package holds no call that
// writes to the account (a test searches this folder's source for the words of the calls that must never be made). The key is sent as the HTTP Basic password of the user name apikey and is removed from every error before the
// caller sees it. The server's root password is never requested.
package classic

import (
	"net/url"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
)

// DefaultURL is the public address of the Classic REST API.
const DefaultURL = "https://api.softlayer.com/rest/v3.1"

// Config is the Classic settings: one account's API key, and whether the tool may start a server's rescue system.
type Config struct {
	// URL is the https address of the REST API; DefaultURL unless a source of the sources file names another.
	URL string
	// APIKey is an IBM Cloud API key of a user. It is never shown, logged or put in a plan.
	APIKey string
	// AllowRescue says whether the tool may start a Classic server's rescue system (CLASSIC_ALLOW_RESCUE, default true).
	AllowRescue bool
	// COSInstance and COSAPIKey are the Object Storage instance (its GUID) and an IBM Cloud API key with the Writer role on it,
	// which a plan that reads a virtual server by image capture exports the image to. Both are empty when no such plan runs here.
	// The key is never shown or logged.
	COSInstance string
	COSAPIKey   string
	// CAPEM, when set, is the certificate to trust, given inline by a source of the sources file.
	CAPEM string
}

// ConfigFromEnv reads the Classic settings through getenv. set is false when neither variable has a value, which means
// the tool runs without this source. CLASSIC_ALLOW_RESCUE without CLASSIC_API_KEY is an error that names the missing
// variable and never shows a value, as is a CLASSIC_ALLOW_RESCUE that is not a Go boolean.
func ConfigFromEnv(getenv func(string) string) (cfg Config, set bool, err error) {
	key := strings.TrimSpace(getenv("CLASSIC_API_KEY"))
	rescue := strings.TrimSpace(getenv("CLASSIC_ALLOW_RESCUE"))
	cosInstance := strings.TrimSpace(getenv("CLASSIC_COS_INSTANCE"))
	cosKey := strings.TrimSpace(getenv("CLASSIC_COS_API_KEY"))
	if key == "" && rescue == "" && cosInstance == "" && cosKey == "" {
		return Config{}, false, nil
	}
	if key == "" {
		return Config{}, true, help.Errorf("classic-settings-incomplete", "CLASSIC_API_KEY")
	}
	switch {
	case cosInstance != "" && cosKey == "":
		return Config{}, true, help.Errorf("classic-settings-incomplete", "CLASSIC_COS_API_KEY with CLASSIC_COS_INSTANCE")
	case cosKey != "" && cosInstance == "":
		return Config{}, true, help.Errorf("classic-settings-incomplete", "CLASSIC_COS_INSTANCE with CLASSIC_COS_API_KEY")
	}
	allow := true
	if rescue != "" {
		if allow, err = settings.Bool("CLASSIC_ALLOW_RESCUE", rescue); err != nil {
			return Config{}, true, err
		}
	}
	return Config{URL: DefaultURL, APIKey: key, AllowRescue: allow, COSInstance: cosInstance, COSAPIKey: cosKey}, true, nil
}

// HasObjectStorage says whether the settings name an Object Storage instance and a key for it.
func (c Config) HasObjectStorage() bool { return c.COSInstance != "" && c.COSAPIKey != "" }

// checkURL refuses an address that is not the plain https address of the REST API.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return help.Errorf("classic-url-invalid", "it is not an address")
	case u.Scheme != "https":
		return help.Errorf("classic-url-invalid", "the API is used over https only")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return help.Errorf("classic-url-invalid", "it carries a user name, password, query or fragment")
	case u.Hostname() == "":
		return help.Errorf("classic-url-invalid", "it names no host")
	}
	return nil
}
