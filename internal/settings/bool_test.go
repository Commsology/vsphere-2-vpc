package settings

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Every on/off setting is read by one parser: Go's boolean words in any case, an empty value as off, anything else
// refused with the setting-invalid code (#129).
func TestBoolAcceptsTheUsualWordsAndRefusesTheRest(t *testing.T) {
	for v, want := range map[string]bool{"": false, " ": false, "true": true, "TRUE": true, "1": true, "t": true, " true ": true, "false": false, "0": false, "False": false} {
		got, err := Bool("V2V_PRIVATE_ENDPOINTS", v)
		if err != nil || got != want {
			t.Errorf("%q: got %v, err %v", v, got, err)
		}
	}
	for _, v := range []string{"yes", "on", "ture", "2"} {
		_, err := Bool("V2V_PRIVATE_ENDPOINTS", v)
		if help.CodeOf(err) != "v2vd-setting-invalid" || err.Error() != "V2V_PRIVATE_ENDPOINTS must be true or false" {
			t.Errorf("%q: %v", v, err)
		}
	}
}

// The settings table, and so the guide's v2vd and v2v pages, say which values an on/off setting accepts.
func TestOnOffSettingsSayWhichValuesTheyAccept(t *testing.T) {
	for _, g := range Groups {
		for _, v := range g.Vars {
			if v.Name != "V2V_PRIVATE_ENDPOINTS" && v.Name != "VBR_INSECURE_TLS" {
				continue
			}
			if !strings.Contains(v.Description, "must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work") {
				t.Errorf("%s does not say which values it accepts: %s", v.Name, v.Description)
			}
		}
	}
}
