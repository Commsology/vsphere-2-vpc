package plan

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Disk key kinds.
const (
	KeyLUKS      = "luks"
	KeyBitLocker = "bitlocker"
)

// DiskKey says where the move reads the key of an encrypted disk. It never holds the key: From is a reference, and
// there is no field for a value.
type DiskKey struct {
	// Device is all (try the key on every encrypted volume) or a device path in the guest such as /dev/sda2.
	Device string `yaml:"device" json:"device"`
	// From is env:V2V_DISK_KEY_NAME (an environment variable of the process that runs the move) or file:NAME (a file
	// in the key folder, <data dir>/disk-keys, of that machine). Anything else is refused, so whoever sends a plan
	// cannot make the tool read its own secrets or other files.
	From string `yaml:"from" json:"from"`
	// Kind is luks or bitlocker; empty means luks. For BitLocker the key is the 48-digit recovery key.
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
}

// KindOrDefault is the key's kind, luks when the plan leaves it out.
func (k DiskKey) KindOrDefault() string {
	if k.Kind == "" {
		return KeyLUKS
	}
	return k.Kind
}

var (
	envNameRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	devicePathRE = regexp.MustCompile(`^/dev/[A-Za-z0-9._+@:/-]+$`)
)

// KeyEnvPrefix starts the name of every environment variable a plan may name as a key. A plan reaches v2vd from any
// signed-in user, so a plan must not be able to name a variable such as IC_API_KEY.
const KeyEnvPrefix = "V2V_DISK_KEY_"

// SplitFrom splits a From reference into its scheme (env or file) and its name, or ok false when it is neither
// env:V2V_DISK_KEY_NAME nor file:NAME, where NAME is a bare file name in the key folder: no slash, no "..", not
// absolute.
func SplitFrom(from string) (scheme, ref string, ok bool) {
	scheme, ref, found := strings.Cut(from, ":")
	if !found {
		return "", "", false
	}
	switch scheme {
	case "env":
		return scheme, ref, envNameRE.MatchString(ref) && strings.HasPrefix(ref, KeyEnvPrefix) && len(ref) > len(KeyEnvPrefix)
	case "file":
		return scheme, ref, ref != "" && ref != "." && !strings.ContainsAny(ref, "/\\\x00") && !strings.Contains(ref, "..")
	}
	return "", "", false
}

func validDevice(d string) bool {
	if d == "all" {
		return true
	}
	if !devicePathRE.MatchString(d) {
		return false
	}
	for _, part := range strings.Split(d, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// checkDiskKeys refuses a key entry that is malformed. The text of a refusal never repeats a from value, because a
// mistaken entry may hold the key itself.
func (p Plan) checkDiskKeys() []error {
	var errs []error
	for i, k := range p.Guest.DiskKeys {
		label := fmt.Sprintf("guest.diskKeys entry %d", i+1)
		if !validDevice(k.Device) {
			errs = append(errs, help.Errorf("disk-key-invalid", label, "device must be all or an absolute guest device path such as /dev/sda2"))
		}
		if _, _, ok := SplitFrom(k.From); !ok {
			errs = append(errs, help.Errorf("disk-key-invalid", label, "from must be env:V2V_DISK_KEY_NAME or file:NAME (a file in the key folder)"))
		}
		switch k.KindOrDefault() {
		case KeyLUKS, KeyBitLocker:
		default:
			errs = append(errs, help.Errorf("disk-key-invalid", label, "kind must be luks or bitlocker"))
		}
	}
	return errs
}

// diskKeyWarnings is what spec section 14.4 says a person must know when the plan names disk keys: the key given for
// the conversion has no effect at boot.
func (p Plan) diskKeyWarnings() []help.Message {
	var luks, bitlocker bool
	for _, k := range p.Guest.DiskKeys {
		if k.KindOrDefault() == KeyBitLocker {
			bitlocker = true
		} else {
			luks = true
		}
	}
	var warns []help.Message
	if luks {
		warns = append(warns, help.New("disk-key-boot-warning"))
	}
	if bitlocker {
		code := "disk-key-bitlocker-warning"
		if p.Guest.BitLockerAfterMoveMode() == BitLockerSuspend {
			code = "disk-key-bitlocker-suspend-warning"
		}
		warns = append(warns, help.New(code))
	}
	return warns
}

// ParseDiskKeyFlag reads device=from[,kind], the form of v2v plan --disk-key. A trailing ",luks" or ",bitlocker" is the
// kind; any other comma belongs to the from reference. The refusal never repeats the text, which may hold a key.
func ParseDiskKeyFlag(s string) (DiskKey, error) {
	device, rest, ok := strings.Cut(s, "=")
	if !ok || device == "" || rest == "" {
		return DiskKey{}, help.Errorf("disk-key-invalid", "--disk-key", "--disk-key is device=from[,kind], such as all=env:V2V_DISK_KEY_ROOT")
	}
	k := DiskKey{Device: device, From: rest}
	if i := strings.LastIndex(rest, ","); i >= 0 {
		k.From, k.Kind = rest[:i], rest[i+1:]
	}
	one := Plan{Guest: Guest{DiskKeys: []DiskKey{k}}}
	if errs := one.checkDiskKeys(); len(errs) > 0 {
		return DiskKey{}, errs[0]
	}
	return k, nil
}
