package classiccopy

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// e2tool finds an e2fsprogs program on the PATH or in the usual Homebrew place, or skips the test.
func e2tool(t *testing.T, name string) string {
	t.Helper()
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, dir := range []string{"/opt/homebrew/opt/e2fsprogs/sbin", "/usr/local/opt/e2fsprogs/sbin", "/sbin", "/usr/sbin"} {
		if p := filepath.Join(dir, name); fileExists(p) {
			return p
		}
	}
	t.Skipf("%s is not installed, so the real ext4 images are not tested", name)
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// populate fills dir with files and directories of many sizes: small and large files, a directory of thousands of entries
// (an indexed directory), nested directories and links.
func populate(t *testing.T, dir string) {
	t.Helper()
	rng := rand.New(rand.NewSource(7))
	write := func(rel string, n int) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, n)
		rng.Read(b)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 60; i++ {
		write(fmt.Sprintf("etc/conf%d/file%d", i%7, i), 1+rng.Intn(20000))
	}
	for i := 0; i < 2500; i++ {
		write(fmt.Sprintf("big dir/entry with a fairly long name number %d", i), rng.Intn(200))
	}
	write("data/large.bin", 3<<20)
	write("data/medium.bin", 300<<10)
	write("a/b/c/d/e/deep", 5000)
	if err := os.Symlink(strings.Repeat("x/", 80), filepath.Join(dir, "longlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("etc", filepath.Join(dir, "shortlink")); err != nil {
		t.Fatal(err)
	}
}

func runTool(t *testing.T, name string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	}
	t.Fatalf("%s: %v", name, err)
	return "", -1
}

// TestExt4UsedOnRealImages makes filesystems with mke2fs, fills them, copies only the listed bytes into a zeroed image, and
// checks that e2fsck finds the copy clean and every file in it equals the original: a block the list left out would show up
// as damage or as a different file.
func TestExt4UsedOnRealImages(t *testing.T) {
	mke2fs, e2fsck, debugfs := e2tool(t, "mke2fs"), e2tool(t, "e2fsck"), e2tool(t, "debugfs")
	variants := map[string][]string{
		"ext4 default":        {"-t", "ext4", "-b", "4096"},
		"ext4 1 KiB blocks":   {"-t", "ext4", "-b", "1024"},
		"ext4 no flex_bg":     {"-t", "ext4", "-b", "4096", "-O", "^flex_bg"},
		"ext4 meta_bg":        {"-t", "ext4", "-b", "1024", "-O", "meta_bg,^resize_inode"},
		"ext4 no checksums":   {"-t", "ext4", "-b", "4096", "-O", "^metadata_csum,^64bit"},
		"ext4 64bit":          {"-t", "ext4", "-b", "4096", "-O", "64bit,metadata_csum"},
		"ext3":                {"-t", "ext3", "-b", "4096"},
		"ext2":                {"-t", "ext2", "-b", "4096"},
		"sparse_super2":       {"-t", "ext4", "-b", "4096", "-O", "sparse_super2"},
		"small groups":        {"-t", "ext4", "-b", "1024", "-g", "2048"},
		"small groups no csm": {"-t", "ext4", "-b", "4096", "-g", "1024", "-O", "^metadata_csum", "-E", "lazy_itable_init=1"},
	}
	for name, opts := range variants {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			src := filepath.Join(tmp, "src")
			populate(t, src)
			img := filepath.Join(tmp, "fs.img")
			args := append([]string{"-q", "-F", "-d", src}, opts...)
			args = append(args, img, "48M")
			if out, rc := runTool(t, mke2fs, args...); rc != 0 {
				t.Skipf("mke2fs cannot make this variant: %s", out)
			}
			orig, err := os.ReadFile(img)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Ext4Used(bytes.NewReader(orig), uint64(len(orig)))
			if err != nil {
				t.Fatal(err)
			}
			if res.Listed >= uint64(len(orig)) {
				t.Errorf("the list holds the whole image (%d of %d)", res.Listed, len(orig))
			}
			cp := make([]byte, len(orig))
			for _, e := range res.Extents {
				copy(cp[e.Offset:e.Offset+e.Length], orig[e.Offset:e.Offset+e.Length])
			}
			verify := func(cp []byte) error {
				cpath := filepath.Join(tmp, "copy.img")
				if err := os.WriteFile(cpath, cp, 0o644); err != nil {
					return err
				}
				if out, rc := runTool(t, e2fsck, "-fn", cpath); rc != 0 {
					return fmt.Errorf("e2fsck of the copy exited %d:\n%s", rc, out)
				}
				dump := filepath.Join(tmp, "dump")
				_ = os.RemoveAll(dump)
				if err := os.MkdirAll(dump, 0o755); err != nil {
					return err
				}
				if out, rc := runTool(t, debugfs, "-R", "rdump / "+dump, cpath); rc != 0 {
					return fmt.Errorf("rdump: %s", out)
				}
				same := 0
				err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
					if err != nil || !fi.Mode().IsRegular() {
						return err
					}
					rel, _ := filepath.Rel(src, p)
					want, _ := os.ReadFile(p)
					got, err := os.ReadFile(filepath.Join(dump, rel))
					if err != nil {
						return fmt.Errorf("%s is missing from the copy: %w", rel, err)
					}
					if !bytes.Equal(got, want) {
						return fmt.Errorf("%s differs in the copy", rel)
					}
					same++
					return nil
				})
				if err == nil && same < 2500 {
					err = fmt.Errorf("only %d files were compared", same)
				}
				return err
			}
			if err := verify(cp); err != nil {
				t.Fatal(err)
			}
			// control: the check does notice a list that leaves out its biggest extent after the first MiB
			var big [2]uint64 // start and end of the largest extent after the first MiB
			for _, e := range res.Extents {
				if from := max(e.Offset, bootBytes); e.Offset+e.Length > from && e.Offset+e.Length-from > big[1]-big[0] {
					big = [2]uint64{from, e.Offset + e.Length}
				}
			}
			bad := bytes.Clone(cp)
			clear(bad[big[0]:big[1]])
			if verify(bad) == nil {
				t.Errorf("the check passed a copy that lacks the bytes %v", big)
			}
		})
	}
}

// loadGolden reads a fixture saved from a real mke2fs image: its superblock and its first four group descriptors.
func loadGolden(t *testing.T, name string) (sb []byte, descs [][]byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	sb, err = hex.DecodeString(lines[0])
	if err != nil {
		t.Fatal(err)
	}
	gd, err := hex.DecodeString(lines[1])
	if err != nil {
		t.Fatal(err)
	}
	size := len(gd) / 4
	for i := 0; i < 4; i++ {
		descs = append(descs, gd[i*size:(i+1)*size])
	}
	return sb, descs
}

// TestDescriptorChecksumOnRealDescriptors checks the descriptor checksum rule against descriptors that mke2fs wrote, not
// against a copy of the rule: crc32c (metadata_csum, with a stored seed) and crc16 (gdt_csum).
func TestDescriptorChecksumOnRealDescriptors(t *testing.T) {
	for name, metadata := range map[string]bool{"mke2fs-metadata_csum.hex": true, "mke2fs-gdt_csum.hex": false} {
		t.Run(name, func(t *testing.T) {
			sb, descs := loadGolden(t, name)
			seed := ext4Seed(sb[0x68:0x78])
			if metadata {
				seed = binary.LittleEndian.Uint32(sb[0x270:])
			}
			is64 := len(descs[0]) == 64
			for g, d := range descs {
				if !descChecksumOK(d, sb[0x68:0x78], uint64(g), metadata, seed, is64) {
					t.Errorf("group %d: a descriptor mke2fs wrote is refused", g)
				}
				bad := bytes.Clone(d)
				bad[0x1C] ^= 1 // bg_itable_unused
				if descChecksumOK(bad, sb[0x68:0x78], uint64(g), metadata, seed, is64) {
					t.Errorf("group %d: a changed descriptor is accepted", g)
				}
			}
			if binary.LittleEndian.Uint16(descs[1][0x12:])&1 == 0 {
				t.Error("the fixture has no group flagged INODE_UNINIT")
			}
		})
	}
}

// TestExt4UsedSkipsTablesOfRealLazyImages makes filesystems the way a large disk is made (inode tables not written), copies
// only the listed bytes into a zeroed image and checks that e2fsck finds the copy clean and the files equal.
func TestExt4UsedSkipsTablesOfRealLazyImages(t *testing.T) {
	mke2fs, e2fsck, debugfs := e2tool(t, "mke2fs"), e2tool(t, "e2fsck"), e2tool(t, "debugfs")
	variants := map[string][]string{
		"metadata_csum, 256-byte inodes": {"-t", "ext4", "-b", "1024", "-I", "256", "-O", "metadata_csum,64bit,flex_bg"},
		"gdt_csum, 256-byte inodes":      {"-t", "ext4", "-b", "1024", "-I", "256", "-O", "^metadata_csum,uninit_bg,^64bit,flex_bg"},
		"gdt_csum, 128-byte inodes":      {"-t", "ext4", "-b", "4096", "-I", "128", "-O", "^metadata_csum,uninit_bg,^64bit,flex_bg", "-N", "20000"},
	}
	for name, opts := range variants {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			src := filepath.Join(tmp, "src")
			populate(t, src)
			img := filepath.Join(tmp, "fs.img")
			args := append([]string{"-q", "-F", "-d", src, "-E", "lazy_itable_init=1"}, opts...)
			args = append(args, img, "512M")
			if out, rc := runTool(t, mke2fs, args...); rc != 0 {
				t.Skipf("mke2fs cannot make this variant: %s", out)
			}
			orig, err := os.ReadFile(img)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Ext4Used(bytes.NewReader(orig), uint64(len(orig)))
			if err != nil {
				t.Fatal(err)
			}
			if res.Skipped == 0 {
				t.Fatal("no inode table bytes were skipped on a lazily initialised image")
			}
			cp := make([]byte, len(orig))
			for _, e := range res.Extents {
				copy(cp[e.Offset:e.Offset+e.Length], orig[e.Offset:e.Offset+e.Length])
			}
			cpath := filepath.Join(tmp, "copy.img")
			if err := os.WriteFile(cpath, cp, 0o644); err != nil {
				t.Fatal(err)
			}
			if out, rc := runTool(t, e2fsck, "-fn", cpath); rc != 0 {
				t.Fatalf("e2fsck of the copy exited %d:\n%s", rc, out)
			}
			dump := filepath.Join(tmp, "dump")
			if err := os.MkdirAll(dump, 0o755); err != nil {
				t.Fatal(err)
			}
			if out, rc := runTool(t, debugfs, "-R", "rdump / "+dump, cpath); rc != 0 {
				t.Fatalf("rdump: %s", out)
			}
			data, _ := os.ReadFile(filepath.Join(src, "data/large.bin"))
			got, _ := os.ReadFile(filepath.Join(dump, "data/large.bin"))
			if !bytes.Equal(data, got) {
				t.Error("data/large.bin differs in the copy")
			}
		})
	}
}
