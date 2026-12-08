package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testLUKS      = "correct horse battery staple"
	testBitLocker = "123456-234567-345678-456789-567891-678912-789123-891234"
)

func testKeys() []KeyFile {
	return []KeyFile{{Device: "all", Value: testLUKS}, {Device: "/dev/sda2", Value: testBitLocker}}
}

func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, v := range []string{testLUKS, testBitLocker} {
		if strings.Contains(text, v) {
			t.Errorf("%s holds a key value:\n%s", what, text)
		}
	}
}

func TestUploadKeysSendsTheValuesOnStandardInputOnly(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.UploadKeys(context.Background(), testKeys()); err != nil {
		t.Fatal(err)
	}
	if len(r.inputs) != 1 || len(r.scripts) != 1 {
		t.Fatalf("one call with input expected: %d inputs, %d scripts", len(r.inputs), len(r.scripts))
	}
	noSecrets(t, "the script", r.scripts[0])
	if strings.Contains(r.scripts[0], "KEY_ARGS") && strings.Contains(r.scripts[0], "file:") {
		t.Errorf("the upload script needs no key options:\n%s", r.scripts[0])
	}
	if got := r.inputs[0]; strings.Contains(got, testLUKS) || strings.Contains(got, testBitLocker) {
		t.Errorf("stdin should frame the values (base64), not carry raw text a line reader could mangle: %q", got)
	}
	for _, want := range []string{"/run/v2v-keys", "findmnt -n -o FSTYPE /run", "tmpfs", "umask 077", "0700"} {
		if !strings.Contains(r.scripts[0], want) {
			t.Errorf("script lacks %q:\n%s", want, r.scripts[0])
		}
	}
}

func TestUploadKeysScriptWritesFilesWithTightModes(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.UploadKeys(context.Background(), testKeys()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "v2v-keys")
	bin := t.TempDir()
	if err := writeStub(filepath.Join(bin, "findmnt"), []byte("#!/bin/sh\necho tmpfs\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", r.scripts[0])
	cmd.Stdin = strings.NewReader(r.inputs[0])
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_KEY_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for i, want := range []string{testLUKS, testBitLocker} {
		p := filepath.Join(dir, string(rune('0'+i)))
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Fatalf("key %d: %q %v", i, b, err)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Errorf("key %d mode %v", i, st.Mode().Perm())
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", st.Mode().Perm())
	}
}

func TestUploadKeysScriptRefusesAWorkerWhoseRunIsNotTmpfs(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.UploadKeys(context.Background(), testKeys()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "v2v-keys")
	bin := t.TempDir()
	if err := writeStub(filepath.Join(bin, "findmnt"), []byte("#!/bin/sh\necho ext4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", r.scripts[0])
	cmd.Stdin = strings.NewReader(r.inputs[0])
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_KEY_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("a worker whose /run is not tmpfs must fail: %s", out)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("nothing may be written when /run is not tmpfs")
	}
}

func TestUploadKeysWithNoKeysDoesNothing(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.UploadKeys(context.Background(), nil); err != nil || len(r.scripts) != 0 {
		t.Fatalf("err %v, %d scripts", err, len(r.scripts))
	}
}

func TestUploadKeysRefusesAnUnsafeDeviceName(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"", "sda2", "/dev/sda2 --key x", "/dev/sda2:file:/etc/passwd", "all;id", "/dev/../etc"} {
		s, r := newSession(func(string) (string, error) { return "", nil })
		if err := s.UploadKeys(context.Background(), []KeyFile{{Device: d, Value: "v"}}); err == nil {
			t.Errorf("device %q should be refused", d)
		}
		if len(r.scripts) != 0 {
			t.Errorf("device %q: nothing may be sent", d)
		}
	}
}

func TestUploadKeysFailureLeavesNoKeyOptions(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", os.ErrPermission })
	if err := s.UploadKeys(context.Background(), testKeys()); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := s.InspectGuest(context.Background(), []string{"sdb"}); err == nil {
		// the reply fails every call; only the script text matters
		t.Log("inspect failed as expected")
	}
	if strings.Contains(r.last(), ":file:/run/v2v-keys") {
		t.Errorf("a failed upload must not leave key options on later calls:\n%s", r.last())
	}
}

func TestRemoveKeysRemovesTheDirectoryAndTheOptions(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.UploadKeys(context.Background(), testKeys()); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveKeys(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "rm -rf /run/v2v-keys") {
		t.Errorf("script:\n%s", r.last())
	}
	if _, err := s.InspectGuest(context.Background(), []string{"sdb"}); err == nil {
		t.Log("no inspector output in this fake")
	}
	if strings.Contains(r.last(), ":file:/run/v2v-keys") || !strings.Contains(r.last(), "KEY_ARGS=''") {
		t.Errorf("key options remain after removal:\n%s", r.last())
	}
}

func TestRemoveKeysIsSafeWhenNothingWasUploaded(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.RemoveKeys(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "rm -rf /run/v2v-keys") {
		t.Errorf("removal must still run, in case an earlier session left keys: %v", r.scripts)
	}
}

const wantKeyArgs = "KEY_ARGS='--key all:file:/run/v2v-keys/0 --key /dev/sda2:file:/run/v2v-keys/1'"

func TestEveryLibguestfsScriptGetsTheKeyOptionsAndNoValue(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	ctx := context.Background()
	if err := s.UploadKeys(ctx, testKeys()); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func(){
		"inplace-start.sh": func() { _ = s.StartInPlace(ctx, "v2v-abc", []string{"sdb"}, false, "") },
		"v2v-start.sh": func() {
			_ = s.StartConvert(ctx, ConvertSpec{Name: "vvrabc", SourceDevs: []string{"sdb"}, TargetDevs: []string{"sdc"}})
		},
		"inspect.sh":        func() { _, _ = s.InspectGuest(ctx, []string{"sdb"}) },
		"fix-guest.sh":      func() { _, _ = s.FixGuest(ctx, "sdb", GuestFix{}) },
		"guest-net-read.sh": func() { _, _ = s.ReadGuestNet(ctx, "sdb", "") },
		"windows-fix.sh":    func() { _, _ = s.FixWindowsGuest(ctx, []string{"sdb"}, "keep", "") },
	}
	for name, call := range calls {
		n := len(r.scripts)
		call()
		if len(r.scripts) != n+1 {
			t.Fatalf("%s: %d scripts sent", name, len(r.scripts)-n)
		}
		got := r.last()
		if !strings.Contains(got, wantKeyArgs) {
			t.Errorf("%s: script lacks %s:\n%s", name, wantKeyArgs, got)
		}
		noSecrets(t, name, got)
	}
}

func TestKeyOptionsReachTheToolsInTheScripts(t *testing.T) {
	t.Parallel()
	for script, tool := range map[string]string{
		"inplace-start.sh":  "virt-v2v-in-place $V2V_ARGS $KEY_ARGS",
		"v2v-start.sh":      "virt-v2v -v -x $V2V_OPTS $KEY_ARGS",
		"inspect.sh":        "virt-inspector --format=raw $KEY_ARGS",
		"guest-net-read.sh": `guestfish --ro $KEY_ARGS -a`,
	} {
		b, err := scripts.ReadFile("scripts/" + script)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), tool) {
			t.Errorf("%s does not pass the key options: want %q", script, tool)
		}
	}
	b, _ := scripts.ReadFile("scripts/fix-guest.sh")
	for _, want := range []string{"read -ra keyargs", `virt-cat $KEY_ARGS -a`, `virt-customize $KEY_ARGS -a "$BOOT_DEV" --selinux-relabel`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("fix-guest.sh lacks %q", want)
		}
	}
}

func TestFixGuestScriptPutsTheKeyOptionsAfterTheDisk(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	ctx := context.Background()
	if err := s.UploadKeys(ctx, testKeys()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FixGuest(ctx, "vdb", GuestFix{}); err != nil {
		t.Fatal(err)
	}
	args := runFixGuestScript(t, r.last())
	want := []string{"-a", "/dev/vdb", "--key", "all:file:/run/v2v-keys/0", "--key", "/dev/sda2:file:/run/v2v-keys/1", "--upload"}
	if len(args) < len(want) || strings.Join(args[:len(want)], "\n") != strings.Join(want, "\n") {
		t.Errorf("args = %q", args)
	}
}

func TestEncryptedVolumesParsesTheWorkersAnswer(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) {
		return "sdb /dev/sdb2 crypto_LUKS\nsdc /dev/sdc1 BitLocker\n", nil
	})
	vols, err := s.EncryptedVolumes(context.Background(), []string{"sdb", "sdc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vols) != 2 || vols[0] != (EncryptedVolume{Device: "sdb", Partition: "sdb2", Type: "crypto_LUKS"}) ||
		vols[1] != (EncryptedVolume{Device: "sdc", Partition: "sdc1", Type: "BitLocker"}) {
		t.Fatalf("%+v", vols)
	}
	for _, want := range []string{"DEVS='/dev/sdb /dev/sdc'", "blkid", "crypto_LUKS", "BitLocker"} {
		if !strings.Contains(r.last(), want) {
			t.Errorf("script lacks %q:\n%s", want, r.last())
		}
	}
	for _, bad := range []string{"cryptsetup", "mount ", "dd ", "virt-"} {
		if strings.Contains(r.last(), bad) {
			t.Errorf("the look must open and write nothing; script has %q", bad)
		}
	}
}

func TestEncryptedVolumesIgnoresLinesItDoesNotUnderstand(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "garbage\nsdb /dev/sdb2 ext4\n\n", nil })
	vols, err := s.EncryptedVolumes(context.Background(), []string{"sdb"})
	if err != nil || len(vols) != 0 {
		t.Fatalf("%+v %v", vols, err)
	}
}

func TestWindowsFixPassesTheKeyOptionsToEveryLibguestfsTool(t *testing.T) {
	t.Parallel()
	b, err := scripts.ReadFile("scripts/windows-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{`virt-inspector $KEY_ARGS "$BOOT_DEV"`, `virt-customize $KEY_ARGS -a "$BOOT_DEV"`, `guestfish --ro $KEY_ARGS -a "$BOOT_DEV"`, `guestfish $KEY_ARGS -a "$BOOT_DEV"`,
		`virt-cat $KEY_ARGS -a "$BOOT_DEV"`, `virt-edit $KEY_ARGS -a "$BOOT_DEV"`} {
		if !strings.Contains(text, want) {
			t.Errorf("windows-fix.sh lacks %q", want)
		}
	}
	// every call of each tool carries the options
	for _, tool := range []string{"virt-inspector", "virt-customize", "virt-cat", "virt-edit", "guestfish"} {
		for _, line := range strings.Split(text, "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "#") || !strings.Contains(code, tool+" ") {
				continue
			}
			if !strings.Contains(code, "$KEY_ARGS") {
				t.Errorf("a %s call has no key options: %s", tool, line)
			}
		}
	}
}

func TestScriptsThatDoNotOpenTheGuestThroughLibguestfsNeedNoKeys(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"windows-overlays.sh", "identity-read.sh", "identity-write.sh"} {
		b, err := scripts.ReadFile("scripts/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"guestfish", "virt-", "libguestfs"} {
			for _, line := range strings.Split(string(b), "\n") {
				if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, tool) {
					t.Errorf("%s runs %s, so it needs KEY_ARGS: %s", name, tool, line)
				}
			}
		}
	}
}

// #293, #299: cryptsetup before 2.8.2 refuses a BitLocker volume whose protection is suspended; the worker reads the
// header (read-only) and its own cryptsetup version, so the tool can say before converting whether the volume opens.
func TestBitLockerStateReadsTheHeaderAndTheVersionOnly(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) {
		return "\tProtection: \tVMK protected with clear key\n\tProtection: \tVMK protected with recovery passphrase\ncryptsetup-version 2.8.9\n", nil
	})
	got, err := s.BitLockerState(context.Background(), "sdb2")
	if err != nil || !got.Suspended || got.Cryptsetup != "2.8.9" || !got.OpensClearKey() {
		t.Fatalf("got %+v err %v", got, err)
	}
	for _, want := range []string{"DEV='/dev/sdb2'", "bitlkDump", "cryptsetup --version"} {
		if !strings.Contains(r.last(), want) {
			t.Errorf("script lacks %q:\n%s", want, r.last())
		}
	}
	for _, bad := range []string{" open ", "bitlkOpen", "mount ", "dd ", "virt-"} {
		if strings.Contains(r.last(), bad) {
			t.Errorf("the look must open and write nothing; script has %q", bad)
		}
	}
}

func TestBitLockerStateIsNotSuspendedWithoutAClearKeyProtector(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) {
		return "\tProtection: \tVMK protected with TPM\n\tProtection: \tVMK protected with recovery passphrase\ncryptsetup-version 2.7.0\n", nil
	})
	got, err := s.BitLockerState(context.Background(), "sdb2")
	if err != nil || got.Suspended || got.Cryptsetup != "2.7.0" || got.OpensClearKey() {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestBitLockerStateRefusesAnUnsafeDeviceName(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.BitLockerState(context.Background(), "sdb2; rm -rf /"); err == nil {
		t.Fatal("an unsafe name passed")
	}
}

// 2.8.2 added opening a clear key; 2.8.2 and 2.8.3 cannot open some volumes by recovery key (fixed in 2.8.4, release
// notes v2.8.4), so 2.8.4 is the first version the tool trusts. A version it cannot read counts as too old.
func TestOpensClearKeyFromCryptsetup284(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{
		"2.8.4": true, "2.8.9": true, "2.9.0": true, "3.0.0": true, "2.10.1": true,
		"2.8.3": false, "2.8.2": false, "2.7.0": false, "1.9.9": false, "": false, "unknown": false, "2.8": false, "2.8.x": false,
	} {
		if got := (BitLockerState{Cryptsetup: v}).OpensClearKey(); got != want {
			t.Errorf("%q: got %v, want %v", v, got, want)
		}
	}
}

// The script itself, run with a stand-in cryptsetup: the protector lines and the version, and the version line even
// when the header cannot be read.
func TestBitLockerStateScriptPrintsProtectorsAndVersion(t *testing.T) {
	t.Parallel()
	body, err := scripts.ReadFile("scripts/bitlocker-state.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dump, want string }{
		{`echo Keyslots:; printf '\tProtection: \tVMK protected with clear key\n'`, "\tProtection: \tVMK protected with clear key\ncryptsetup-version 2.8.9\n"},
		{`echo 'Device /dev/x is not a valid BITLK device.' >&2; exit 1`, "cryptsetup-version 2.8.9\n"},
	} {
		bin := t.TempDir()
		stub := "#!/bin/bash\ncase \"$1\" in\n--version) echo 'cryptsetup 2.8.9 flags: UDEV BLKID KEYRING' ;;\nbitlkDump) " + tc.dump + " ;;\n*) exit 9 ;;\nesac\n"
		if err := os.WriteFile(filepath.Join(bin, "cryptsetup"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", "DEV=/dev/sdb2\n"+string(body))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		out, err := cmd.Output()
		if err != nil || string(out) != tc.want {
			t.Errorf("got %q err %v, want %q", out, err, tc.want)
		}
	}
}

// #307: virt-win-reg of guestfs-tools 1.52.0 (Ubuntu 24.04, the worker image) has no --key option (virt-win-reg(1),
// OPTIONS: --help, --version, --debug, -c, --format, --merge, --encoding and the like), so it died with
// "Unknown option: key" on a BitLocker volume. The man pages of the same version document --key for virt-inspector,
// virt-customize, virt-cat, virt-edit and guestfish, and for virt-v2v and virt-v2v-in-place (virt-v2v(1)).
// Any other tool handed KEY_ARGS must be added here only after its man page shows --key.
var keyArgsAllowList = map[string]bool{
	"virt-inspector": true, "virt-customize": true, "virt-cat": true, "virt-edit": true,
	"guestfish": true, "virt-v2v": true, "virt-v2v-in-place": true,
}

func TestKeyArgsGoOnlyToToolsThatAcceptKey(t *testing.T) {
	t.Parallel()
	entries, err := scripts.ReadDir("scripts")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range entries {
		b, err := scripts.ReadFile("scripts/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "#") || !strings.Contains(code, "$KEY_ARGS") {
				continue
			}
			fields := strings.Fields(code)
			tool := ""
			for i, f := range fields {
				if strings.Contains(f, "$KEY_ARGS") {
					for j := i - 1; j >= 0; j-- {
						if strings.HasPrefix(fields[j], "virt-") || fields[j] == "guestfish" || strings.HasPrefix(fields[j], "hivex") {
							tool = fields[j]
							break
						}
					}
					break
				}
			}
			if tool == "" {
				continue // an assignment or an environment hand-over, not a tool call
			}
			seen++
			if !keyArgsAllowList[tool] {
				t.Errorf("%s passes KEY_ARGS to %s, which has no --key option: %s", e.Name(), tool, line)
			}
		}
	}
	if seen == 0 {
		t.Error("found no tool call with KEY_ARGS; the check is not looking at anything")
	}
}

func TestWindowsFixEditsTheRegistryWithoutVirtWinReg(t *testing.T) {
	t.Parallel()
	b, err := scripts.ReadFile("scripts/windows-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, "virt-win-reg") {
			t.Errorf("windows-fix.sh still runs virt-win-reg: %s", line)
		}
	}
	for _, want := range []string{`download /Windows/System32/config/SYSTEM`, `upload "$work/SYSTEM" /Windows/System32/config/SYSTEM`,
		`hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM'`} {
		if !strings.Contains(text, want) {
			t.Errorf("windows-fix.sh lacks %q", want)
		}
	}
}
