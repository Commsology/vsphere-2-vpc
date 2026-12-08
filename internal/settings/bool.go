package settings

import (
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Bool reads an on/off setting: true, false, t, f, 1 or 0 in any case, with spaces around it ignored. An empty value is
// off. Anything else is refused with v2vd-setting-invalid, so a typo never leaves a setting in a state the operator did
// not choose. Every on/off setting is read through it (#129).
func Bool(name, value string) (bool, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(strings.ToLower(v))
	if err != nil {
		return false, help.Errorf("v2vd-setting-invalid", name, "true or false")
	}
	return b, nil
}
