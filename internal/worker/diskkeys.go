package worker

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// KeysDir is the folder on the worker that holds the disk keys for the length of a conversion. /run is a memory-backed
// file system on the worker image, and the upload script checks that it is, so a key never reaches a disk.
const KeysDir = "/run/v2v-keys"

// KeyFile is one key the control side puts on the worker: the guest device it opens (all, or a device path such as
// /dev/sda2) and its value.
type KeyFile struct {
	Device string
	Value  string
}

// keyDeviceRE is the only form of device the key options may name. It has no space, colon or shell character, so the
// option text the control side builds can never be split into something else.
var keyDeviceRE = regexp.MustCompile(`^(all|/dev/[A-Za-z0-9._+/-]+)$`)

// scriptsWithKeys are the scripts that run a libguestfs tool; each gets KEY_ARGS.
var scriptsWithKeys = map[string]bool{
	"inplace-start.sh": true, "v2v-start.sh": true, "inspect.sh": true, "fix-guest.sh": true, "guest-net-read.sh": true, "windows-fix.sh": true,
}

// keyOptions builds the --key options from fixed text and the worker's own file paths. A key value never goes in them.
func keyOptions(keys []KeyFile) (string, error) {
	opts := make([]string, len(keys))
	for i, k := range keys {
		if !keyDeviceRE.MatchString(k.Device) || strings.Contains(k.Device, "..") {
			return "", fmt.Errorf("the device %q cannot be given a key: use all or a device path such as /dev/sda2", k.Device)
		}
		opts[i] = fmt.Sprintf("--key %s:file:%s/%d", k.Device, KeysDir, i)
	}
	return strings.Join(opts, " "), nil
}

// UploadKeys writes each key to KeysDir/<n> on the worker (the directory mode 0700, each file 0600) over the SSH
// session's standard input, and from then on gives the libguestfs scripts the --key options that name those files. The
// values travel only on standard input, framed in base64: never in a command line or an environment variable, which
// other processes on the worker can read. With no keys it does nothing.
func (s *Session) UploadKeys(ctx context.Context, keys []KeyFile) error {
	if len(keys) == 0 {
		return nil
	}
	opts, err := keyOptions(keys)
	if err != nil {
		return err
	}
	body, err := scripts.ReadFile("scripts/keys-upload.sh")
	if err != nil {
		return err
	}
	var in strings.Builder
	for i, k := range keys {
		fmt.Fprintf(&in, "KEY %d %s\n", i, base64.StdEncoding.EncodeToString([]byte(k.Value)))
	}
	if _, err := s.R.RunInput(ctx, string(body), strings.NewReader(in.String())); err != nil {
		s.setKeyArgs("")
		return fmt.Errorf("could not put the disk keys on the worker: %w", err)
	}
	s.setKeyArgs(opts)
	return nil
}

// RemoveKeys deletes KeysDir on the worker and stops giving the scripts key options. It can be run again safely, and it
// runs even when no key was uploaded in this session, because an earlier control process may have left the folder.
func (s *Session) RemoveKeys(ctx context.Context) error {
	s.setKeyArgs("")
	if _, err := s.run(ctx, "keys-remove.sh", nil); err != nil {
		return fmt.Errorf("could not remove the disk keys from the worker: %w", err)
	}
	return nil
}

func (s *Session) setKeyArgs(a string) {
	s.mu.Lock()
	s.keyArgs = a
	s.mu.Unlock()
}

func (s *Session) keyOpts() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyArgs
}

// EncryptedVolume is a LUKS or BitLocker volume found on a presented or written device.
type EncryptedVolume struct {
	Device    string // the worker device, such as sdb
	Partition string // the volume, such as sdb2
	Type      string // crypto_LUKS or BitLocker
}

// EncryptedVolumes looks on the worker for LUKS and BitLocker volumes on devs. It only reads the headers that blkid
// reads; nothing is opened or written.
func (s *Session) EncryptedVolumes(ctx context.Context, devs []string) ([]EncryptedVolume, error) {
	out, err := s.run(ctx, "disk-encrypted.sh", map[string]string{"DEVS": devPaths(devs)})
	if err != nil {
		return nil, fmt.Errorf("could not look for encrypted volumes on the worker's disks: %w", err)
	}
	var vols []EncryptedVolume
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || (f[2] != "crypto_LUKS" && f[2] != "BitLocker") {
			continue
		}
		vols = append(vols, EncryptedVolume{Device: strings.TrimPrefix(f[0], "/dev/"), Partition: strings.TrimPrefix(f[1], "/dev/"), Type: f[2]})
	}
	return vols, nil
}

// clearKeyText is how cryptsetup's header dump names the key protector BitLocker adds when protection is suspended.
const clearKeyText = "VMK protected with clear key"

// ClearKeyCryptsetup is the first cryptsetup the tool trusts to open a suspended BitLocker volume: 2.8.2 added opening
// a clear key, and 2.8.4 fixed the recovery-key opening that 2.8.2 broke (release notes v2.8.2, v2.8.4). The prebuilt
// worker image builds a newer one (deploy/worker-image/build.yaml.tftpl); Ubuntu 24.04's own is 2.7.0.
const ClearKeyCryptsetup = "2.8.4"

// BitLockerState is what the worker reads of a BitLocker volume: whether its protection is suspended on the source (it
// has a clear-key protector), and the version of the worker's own cryptsetup, empty when it could not be read.
type BitLockerState struct {
	Suspended  bool
	Cryptsetup string
}

// OpensClearKey says whether the worker's cryptsetup opens a suspended volume with its clear key, with no recovery key.
// A version it cannot read counts as too old.
func (b BitLockerState) OpensClearKey() bool {
	have, ok := versionParts(b.Cryptsetup)
	need, _ := versionParts(ClearKeyCryptsetup)
	if !ok {
		return false
	}
	for i := range need {
		if have[i] != need[i] {
			return have[i] > need[i]
		}
	}
	return true
}

// versionParts reads a version of exactly three whole numbers, such as 2.8.9.
func versionParts(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// BitLockerState reads the header of the BitLocker volume part (such as sdb2) and the worker's cryptsetup version. A
// clear-key protector means protection is suspended on the source; cryptsetup before ClearKeyCryptsetup refuses to
// open such a volume. It only reads; nothing is opened or written.
func (s *Session) BitLockerState(ctx context.Context, part string) (BitLockerState, error) {
	if !deviceRE.MatchString(part) {
		return BitLockerState{}, fmt.Errorf("unsafe device name %q", part)
	}
	out, err := s.run(ctx, "bitlocker-state.sh", map[string]string{"DEV": "/dev/" + part})
	if err != nil {
		return BitLockerState{}, fmt.Errorf("could not read the BitLocker header of %s on the worker: %w", part, err)
	}
	st := BitLockerState{Suspended: strings.Contains(out, clearKeyText)}
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "cryptsetup-version "); ok {
			st.Cryptsetup = strings.TrimSpace(v)
		}
	}
	return st, nil
}
