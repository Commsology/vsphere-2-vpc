package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const luksResult = "var/lib/v2v/luks-initramfs.result"

// luksTools makes stand-ins for update-initramfs and unmkinitramfs. update-initramfs logs the crypttab it saw, and, as the
// real cryptsetup hook does, writes conf/conf.d/cryptroot with one target=<crypttab name> line for each crypttab entry that
// has the initramfs option. unmkinitramfs -d <dir> <image> unpacks that file under <dir>/main.
func luksTools(t *testing.T, writesConfig bool) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(t.TempDir(), "calls")
	update := `#!/bin/sh
echo "update-initramfs $*" >> "$FAKE_LOG"
echo "crypttab-during: $(tr '\n' '|' < "$ROOT/etc/crypttab")" >> "$FAKE_LOG"
out="$ROOT/boot/initrd.img-6.8.0-139-generic"
echo "usr/bin/cryptsetup" > "$out"
if [ "$FAKE_WRITES_CONFIG" = 1 ]; then
  awk '$4 ~ /(^|,)initramfs(,|$)/ { print "target=" $1 ",source=" $2 ",key=none" }' "$ROOT/etc/crypttab" >> "$out"
fi
`
	unpack := `#!/bin/sh
[ "$1" = -d ] || exit 2
mkdir -p "$2/main/conf/conf.d"
grep '^target=' "$ROOT$3" > "$2/main/conf/conf.d/cryptroot"
exit 0
`
	for n, body := range map[string]string{"update-initramfs": update, "unmkinitramfs": unpack} {
		if err := writeStub(filepath.Join(dir, n), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, log
}

func runLuksFix(t *testing.T, root, tools, log string, writesConfig bool) string {
	t.Helper()
	script, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	w := "0"
	if writesConfig {
		w = "1"
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root, "PATH="+tools+":/usr/bin:/bin", "FAKE_LOG="+log, "FAKE_WRITES_CONFIG="+w)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	} else if strings.Contains(string(out), "VVR_LUKS") {
		t.Errorf("the result goes to the file only, because virt-customize hides a command's output: %q", out)
	}
	return strings.TrimSpace(readOr(filepath.Join(root, luksResult)))
}

const uuid = "9e24eb50-7075-4736-a17f-bbc78ee5fd33"
const crypttab = "dm_crypt-0 UUID=" + uuid + " none luks\n"

func luksGuest(t *testing.T, tab string) string {
	root := t.TempDir()
	writeFile(t, root, "etc/crypttab", tab)
	writeFile(t, root, "etc/fstab", "/dev/mapper/ubuntu--vg-ubuntu--lv / ext4 defaults 0 1\nUUID=abcd /boot ext4 defaults 0 1\n")
	writeFile(t, root, "boot/initrd.img-6.8.0-139-generic", "old\n")
	return root
}

func TestLuksRootInitramfsGetsTheCryptrootConfig(t *testing.T) {
	t.Parallel()
	root := luksGuest(t, crypttab)
	tools, log := luksTools(t, true)
	if res := runLuksFix(t, root, tools, log, true); res != "VVR_LUKS_INITRAMFS=ok" {
		t.Errorf("result %q", res)
	}
	calls := readOr(log)
	if !strings.Contains(calls, "update-initramfs -u -k all") {
		t.Errorf("calls %q", calls)
	}
	if !strings.Contains(calls, "dm_crypt-0 UUID="+uuid+" none luks,initramfs|") {
		t.Errorf("update-initramfs must see the guest's own entry, under its own name, with the initramfs option: %q", calls)
	}
	if strings.Contains(calls, "luks-"+uuid) {
		t.Errorf("no entry under the libguestfs name is wanted: %q", calls)
	}
	if got := readOr(filepath.Join(root, "etc/crypttab")); got != crypttab {
		t.Errorf("the guest's crypttab must be put back exactly, got %q", got)
	}
}

func TestLuksRootFailsClearlyWhenTheInitramfsHasNoCryptroot(t *testing.T) {
	t.Parallel()
	root := luksGuest(t, crypttab)
	tools, log := luksTools(t, false)
	res := runLuksFix(t, root, tools, log, false)
	if !strings.HasPrefix(res, "VVR_LUKS_INITRAMFS=failed:") || !strings.Contains(res, "initrd.img-6.8.0-139-generic") {
		t.Errorf("result %q", res)
	}
	if got := readOr(filepath.Join(root, "etc/crypttab")); got != crypttab {
		t.Errorf("crypttab not restored: %q", got)
	}
}

func TestLuksEntryWithTheInitramfsOptionAlreadyIsNotChanged(t *testing.T) {
	t.Parallel()
	tab := "dm_crypt-0 UUID=" + uuid + " none luks,initramfs\n"
	root := luksGuest(t, tab)
	tools, log := luksTools(t, true)
	if res := runLuksFix(t, root, tools, log, true); res != "VVR_LUKS_INITRAMFS=ok" {
		t.Errorf("result %q", res)
	}
	if c := readOr(log); strings.Count(c, "initramfs|") != 1 || strings.Contains(c, "initramfs,initramfs") {
		t.Errorf("the option must not be added twice: %q", c)
	}
}

func TestLuksEntryWithoutOptionsGetsTheInitramfsOption(t *testing.T) {
	t.Parallel()
	tab := "dm_crypt-0 UUID=" + uuid + " none\n"
	root := luksGuest(t, tab)
	tools, log := luksTools(t, true)
	runLuksFix(t, root, tools, log, true)
	if c := readOr(log); !strings.Contains(c, "dm_crypt-0 UUID="+uuid+" none initramfs|") {
		t.Errorf("calls %q", c)
	}
	if got := readOr(filepath.Join(root, "etc/crypttab")); got != tab {
		t.Errorf("crypttab not restored: %q", got)
	}
}

func TestLuksStepKeepsCommentsAndDoesNotTouchKeyfileEntries(t *testing.T) {
	t.Parallel()
	tab := "# guest\n" + crypttab + "data UUID=abc /root/keyfile luks\n"
	root := luksGuest(t, tab)
	tools, log := luksTools(t, true)
	runLuksFix(t, root, tools, log, true)
	c := readOr(log)
	if !strings.Contains(c, "data UUID=abc /root/keyfile luks|") || !strings.Contains(c, "# guest|") {
		t.Errorf("calls %q", c)
	}
	if got := readOr(filepath.Join(root, "etc/crypttab")); got != tab {
		t.Errorf("crypttab not restored: %q", got)
	}
}

func TestLuksRootFailsWhenTheCryptrootNamesAnotherTarget(t *testing.T) {
	t.Parallel()
	root := luksGuest(t, crypttab)
	tools, log := luksTools(t, true)
	// an initramfs built by a hook that did not use the guest's name
	update := "#!/bin/sh\nprintf 'target=luks-" + uuid + ",source=UUID=" + uuid + "\\n' > \"$ROOT/boot/initrd.img-6.8.0-139-generic\"\n"
	if err := writeStub(filepath.Join(tools, "update-initramfs"), []byte(update), 0o755); err != nil {
		t.Fatal(err)
	}
	res := runLuksFix(t, root, tools, log, true)
	if !strings.HasPrefix(res, "VVR_LUKS_INITRAMFS=failed:") || !strings.Contains(res, "dm_crypt-0") {
		t.Errorf("result %q", res)
	}
}

func TestLuksStepDoesNothingOnADracutGuest(t *testing.T) {
	t.Parallel()
	root := luksGuest(t, crypttab)
	tools, log := luksTools(t, true)
	os.Remove(filepath.Join(tools, "update-initramfs"))
	if res := runLuksFix(t, root, tools, log, true); res != "" {
		t.Errorf("a guest without update-initramfs must not be touched: %q", res)
	}
	if readOr(log) != "" {
		t.Errorf("calls %q", readOr(log))
	}
}

func TestLuksStepDoesNothingWithoutACrypttab(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	tools, log := luksTools(t, true)
	if res := runLuksFix(t, root, tools, log, true); res != "" || readOr(log) != "" {
		t.Errorf("result %q calls %q", res, readOr(log))
	}
}

func TestLuksStepIgnoresACryptDeviceThatIsNotTheRoot(t *testing.T) {
	t.Parallel()
	root := luksGuest(t, "data UUID=abc /root/keyfile luks\n")
	writeFile(t, root, "etc/fstab", "UUID=abcd / ext4 defaults 0 1\n")
	tools, log := luksTools(t, false)
	if res := runLuksFix(t, root, tools, log, false); strings.Contains(res, "failed") {
		t.Errorf("a data volume without a cryptroot config is not a failure: %q", res)
	}
}

func TestFixGuestFailsWhenTheLuksInitramfsIsMissingItsConfig(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) {
		return "VVR_SERIAL_CONSOLE=already\nVVR_LUKS_INITRAMFS=failed:/boot/initrd.img-6.8.0 has no conf/conf.d/cryptroot\n", nil
	})
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err == nil || !strings.Contains(err.Error(), "cryptroot") {
		t.Errorf("err = %v", err)
	}
}

func TestFixGuestScriptReadsTheLuksResultBack(t *testing.T) {
	t.Parallel()
	b, _ := scripts.ReadFile("scripts/fix-guest.sh")
	for _, want := range []string{"luks-initramfs.result"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("fix-guest.sh lacks %q", want)
		}
	}
}
