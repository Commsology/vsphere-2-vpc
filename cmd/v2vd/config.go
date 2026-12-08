// Copied from veeam-vpc-restore@14e0e58 cmd/vvrd/config.go; changed: V2V_ names and the vCenter variables (GOVC_*) beside the VBR ones, of which at least one complete group is needed; the required variables come from the settings table; every missing one is listed in one error by name; V2V_MAX_MOVES and V2V_DATA_DIR; no restore-page defaults, resource prefix or settings page; the sources are read and checked by internal/sources.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// config is v2vd's settings, read from the environment. It holds the API key, so it is never printed or logged.
type config struct {
	Listen        string
	DataDir       string
	AccessGroupID string
	IAMURL        string
	// PrivateEndpoints sends IAM and VPC API calls to their private addresses, for a control VSI in a subnet with no internet.
	PrivateEndpoints bool
	MaxMoves         int
	// DefaultTags are offered on the web page's plan form when its Tags field is blank (V2V_DEFAULT_TAGS).
	DefaultTags []string

	APIKey          string
	TLSCert, TLSKey string

	// Sources are every source v2vd moves from, legacy and from the sources file. The fields below are filled from it:
	// each URL is the address of the default source of its kind, empty when the kind has none or no default; each Set
	// says whether the kind has any source.
	Sources *sources.Set
	// VCenterURL is the default vCenter's address (GOVC_URL for the legacy one). VBRSet says whether a VBR source is set.
	VCenterURL string
	VBRSet     bool
	VBRURL     string
	HyperVSet  bool
	HyperVURL  string
	OCPVSet    bool
	OCPVURL    string
	ClassicURL string
}

func loadConfig(getenv func(string) string) (config, error) {
	c := config{
		Listen:        getenv("V2V_LISTEN"),
		DataDir:       getenv("V2V_DATA_DIR"),
		AccessGroupID: getenv("V2V_ACCESS_GROUP_ID"),
		IAMURL:        strings.TrimRight(getenv("V2V_IAM_URL"), "/"),
		MaxMoves:      settings.DefaultMaxMoves,
		APIKey:        getenv("IC_API_KEY"),
		TLSCert:       getenv("V2V_TLS_CERT"),
		TLSKey:        getenv("V2V_TLS_KEY"),
	}
	var problems []error
	private, err := settings.Bool("V2V_PRIVATE_ENDPOINTS", getenv("V2V_PRIVATE_ENDPOINTS"))
	if err != nil {
		problems = append(problems, err)
	}
	c.PrivateEndpoints = private
	if c.Listen == "" {
		c.Listen = settings.DefaultListen
	}
	if c.IAMURL == "" {
		c.IAMURL = settings.DefaultIAMURL
		if c.PrivateEndpoints {
			c.IAMURL = settings.DefaultPrivateIAMURL
		}
	}
	if c.DataDir == "" {
		home, _ := os.UserHomeDir()
		c.DataDir = filepath.Join(home, settings.DefaultDataDirName)
	}
	// The required variables are the ones the settings table marks required, so the table and the check cannot differ.
	// The source variables are checked as groups below.
	for _, g := range settings.Groups {
		if g.Program != "v2vd" {
			continue
		}
		for _, v := range g.Vars {
			if v.Required && getenv(v.Name) == "" {
				problems = append(problems, help.Errorf("v2vd-setting-missing", v.Name))
			}
		}
	}
	// The sources, legacy and from the sources file, are read and checked by one function; with only the legacy variables
	// it gives the errors v2vd always gave, in the same place in the list.
	set, err := sources.Load(getenv, os.ReadFile)
	if err != nil {
		problems = append(problems, err)
	} else {
		c.Sources = set
		c.VCenterURL = defaultURL(set, sources.VCenter)
		c.VBRSet, c.VBRURL = len(set.OfKind(sources.VBR)) > 0, defaultURL(set, sources.VBR)
		c.HyperVSet, c.HyperVURL = len(set.OfKind(sources.HyperV)) > 0, defaultURL(set, sources.HyperV)
		c.OCPVSet, c.OCPVURL = len(set.OfKind(sources.OCPV)) > 0, defaultURL(set, sources.OCPV)
		c.ClassicURL = defaultURL(set, sources.Classic)
	}
	for _, t := range strings.Split(getenv("V2V_DEFAULT_TAGS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			c.DefaultTags = append(c.DefaultTags, t)
		}
	}
	if v := getenv("V2V_MAX_MOVES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			problems = append(problems, help.Errorf("v2vd-setting-invalid", "V2V_MAX_MOVES", "a whole number of 1 or more"))
		} else {
			c.MaxMoves = n
		}
	}
	if len(problems) > 0 {
		return config{}, errors.Join(problems...)
	}
	return c, nil
}

// defaultURL is the address of the default source of a kind, or empty when the kind has none.
func defaultURL(set *sources.Set, k sources.Kind) string {
	if src, ok := set.Default(k); ok {
		return src.URL
	}
	return ""
}
