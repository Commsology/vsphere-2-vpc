package ramenv

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// entry is one record of a newc archive as the kernel reads it.
type entry struct {
	name           string
	mode           uint32
	major, minor   uint32
	data, linkDest string
}

// readNewc reads a gzip-compressed newc archive the way the kernel's initramfs unpacker does, and fails on anything
// it would not accept: a bad magic, a header that is not hex, or a missing trailer.
func readNewc(t *testing.T, b []byte) []entry {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var out []entry
	off := 0
	field := func(h []byte, i int) uint32 {
		v, err := strconv.ParseUint(string(h[6+8*i:14+8*i]), 16, 32)
		if err != nil {
			t.Fatalf("header field %d is not hex: %q", i, h[6+8*i:14+8*i])
		}
		return uint32(v)
	}
	pad := func(n int) int { return (n + 3) &^ 3 }
	for {
		if off+110 > len(raw) {
			t.Fatal("archive ends without a trailer")
		}
		h := raw[off : off+110]
		if string(h[:6]) != "070701" {
			t.Fatalf("bad magic %q at %d", h[:6], off)
		}
		mode, size, namesize := field(h, 1), int(field(h, 6)), int(field(h, 11))
		maj, min := field(h, 9), field(h, 10)
		name := string(raw[off+110 : off+110+namesize-1])
		if raw[off+110+namesize-1] != 0 {
			t.Fatalf("name %q is not NUL-terminated", name)
		}
		off = pad(off + 110 + namesize)
		data := string(raw[off : off+size])
		off = pad(off + size)
		if name == "TRAILER!!!" {
			return out
		}
		e := entry{name: name, mode: mode, major: maj, minor: min}
		if mode&0o170000 == 0o120000 {
			e.linkDest = data
		} else {
			e.data = data
		}
		out = append(out, e)
	}
}

func byName(es []entry) map[string]entry {
	m := map[string]entry{}
	for _, e := range es {
		m[e.name] = e
	}
	return m
}

func TestWriteImageHoldsTheTreeAndAConsole(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "etc/ssh"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "usr/lib/systemd"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "dev"), 0o755))
	must(os.WriteFile(filepath.Join(root, "etc/ssh/ssh_host_ed25519_key"), []byte("host key"), 0o600))
	must(os.WriteFile(filepath.Join(root, "usr/lib/systemd/systemd"), []byte("\x7fELF"), 0o755))
	must(os.Symlink("usr/lib", filepath.Join(root, "lib")))
	var buf bytes.Buffer
	must(WriteImage(&buf, root))
	got := byName(readNewc(t, buf.Bytes()))
	if e := got["etc/ssh/ssh_host_ed25519_key"]; e.data != "host key" || e.mode&0o7777 != 0o600 || e.mode&0o170000 != 0o100000 {
		t.Errorf("host key entry %+v", e)
	}
	if e := got["usr/lib/systemd/systemd"]; e.mode&0o7777 != 0o755 {
		t.Errorf("systemd entry %+v", e)
	}
	if e := got["lib"]; e.linkDest != "usr/lib" {
		t.Errorf("symlink entry %+v", e)
	}
	if e := got["etc"]; e.mode&0o170000 != 0o040000 {
		t.Errorf("directory entry %+v", e)
	}
	// The kernel opens /dev/console for the first process before anything has mounted /dev.
	if e := got["dev/console"]; e.mode&0o170000 != 0o020000 || e.major != 5 || e.minor != 1 {
		t.Errorf("console entry %+v", e)
	}
	if _, ok := got["."]; ok {
		t.Error("the root itself must not be an entry")
	}
}

func TestWriteImageDirectoriesComeBeforeTheirFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a/b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a/b/c"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteImage(&buf, root); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range readNewc(t, buf.Bytes()) {
		if dir := filepath.Dir(e.name); dir != "." && !seen[dir] {
			t.Errorf("%s comes before its directory %s", e.name, dir)
		}
		seen[e.name] = true
	}
}

func TestWriteImageRefusesARootThatIsNotADirectory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteImage(io.Discard, f); err == nil {
		t.Fatal("accepted a file as the root")
	}
}

// The stock command line of IBM's RHEL 9.8 image on a bare metal server (S-354 read root=UUID=...), with the parts
// the tool's environment must drop: the root file system, the stock initramfs's own options and the SELinux mode.
const rhelCmdline = "BOOT_IMAGE=(hd0,gpt3)/vmlinuz-5.14.0-611.el9.x86_64 root=UUID=6f3c-1 ro console=tty0 " +
	"console=ttyS1,115200n8 crashkernel=1G-4G:192M,4G-64G:256M,64G-:512M rd.lvm.lv=x resume=UUID=99 " +
	"rootflags=pquota net.ifnames=0 enforcing=1 selinux=1 no_timer_check\n"

func TestCmdlineBootsTheImageNotTheDrive(t *testing.T) {
	got := strings.Fields(Cmdline(rhelCmdline, "a1b2c3"))
	want := []string{"console=tty0", "console=ttyS1,115200n8", "net.ifnames=0", "no_timer_check",
		"rdinit=/usr/lib/systemd/systemd", "selinux=0", "systemd.gpt_auto=0", "v2v.env=a1b2c3"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestCmdlineAddsTheSerialConsoleWhenTheStockLineHasNone(t *testing.T) {
	got := Cmdline("BOOT_IMAGE=/vmlinuz root=/dev/nvme0n1p4 ro quiet", "m")
	if got != "quiet console=ttyS1,115200 rdinit=/usr/lib/systemd/systemd selinux=0 systemd.gpt_auto=0 v2v.env=m" {
		t.Fatalf("got %q", got)
	}
}

func TestMarker(t *testing.T) {
	m, err := NewMarker()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := hex.DecodeString(m); err != nil || len(b) != 16 {
		t.Fatalf("marker %q is not 16 random bytes in hex", m)
	}
	for _, bad := range []string{"", "a b", "x;y", strings.Repeat("a", 65)} {
		if ValidMarker(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestLoadPassesTheFilesAndTheLine(t *testing.T) {
	dir := t.TempDir()
	kernel, initrd := filepath.Join(dir, "vmlinuz"), filepath.Join(dir, "initrd.img")
	for _, p := range []string{kernel, initrd} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	load := func(k, i *os.File, cmdline string) error {
		got = []string{k.Name(), i.Name(), cmdline}
		return nil
	}
	if err := loadWith(load, kernel, initrd, "c"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != kernel+"|"+initrd+"|c" {
		t.Fatalf("got %q", got)
	}
	failing := func(_, _ *os.File, _ string) error { return errors.New("operation not permitted") }
	if err := loadWith(failing, kernel, initrd, "c"); err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("got %v", err)
	}
	if err := loadWith(load, filepath.Join(dir, "none"), initrd, "c"); err == nil {
		t.Fatal("a missing kernel was accepted")
	}
}
