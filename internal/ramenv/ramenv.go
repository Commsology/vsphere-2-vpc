// Package ramenv makes and starts the tool's own environment on a bare metal server whose stock image cannot free its
// boot drive by moving to RAM (spec 3.5, issue #380, D141 to D147). The copy agent uses it on the server:
//
//   - WriteImage packs a copy of the server's own root, already in RAM, into an initramfs (gzip-compressed newc cpio).
//   - Cmdline turns the stock kernel command line into one that runs that initramfs as the root, never the drive.
//   - Load hands the server's own kernel and the initramfs to the running kernel with kexec_file_load; Exec starts
//     them.
//
// The new kernel never mounts a file system from the boot drive, so nothing holds the drive (S-354).
package ramenv

import (
	"bufio"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Init is the first process of the environment: the server's own systemd, which brings up the network (DHCP on the
// server's card gives the reserved address) and its SSH server, as the stock image does.
const Init = "/usr/lib/systemd/systemd"

// MarkerKey is the kernel command line word that names the environment. The worker checks /proc/cmdline for its own
// marker after the kexec, because the environment answers SSH with the stock image's host key, as a firmware restart
// of the stock image would.
const MarkerKey = "v2v.env"

var markerRE = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

// NewMarker is a fresh marker: 16 random bytes in hex.
func NewMarker() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ValidMarker says whether m can stand on the kernel command line as one word.
func ValidMarker(m string) bool { return markerRE.MatchString(m) }

// dropped are the stock words the environment must not keep: the root file system and how to mount it, the stock
// initramfs's options, resume from swap, the crash kernel's memory, and the SELinux mode (the image carries no labels).
var dropped = []string{"BOOT_IMAGE=", "root=", "rootflags=", "rootfstype=", "rootwait", "ro", "rw", "rd.", "resume=",
	"initrd=", "crashkernel=", "selinux=", "enforcing=", "rdinit=", "init=", "systemd.gpt_auto=", MarkerKey + "="}

// Cmdline is the environment's kernel command line, made from the stock one: the stock words that do not name the drive
// or the stock initramfs, the serial console the bare metal console reads (D128) when the stock line has none, then
// the environment's own words.
func Cmdline(stock, marker string) string {
	var keep []string
	serial := false
	for _, w := range strings.Fields(stock) {
		drop := false
		for _, d := range dropped {
			if w == d || (strings.HasSuffix(d, "=") || strings.HasSuffix(d, ".")) && strings.HasPrefix(w, d) {
				drop = true
				break
			}
		}
		if drop {
			continue
		}
		if strings.HasPrefix(w, "console=ttyS1") {
			serial = true
		}
		keep = append(keep, w)
	}
	if !serial {
		keep = append(keep, "console=ttyS1,115200")
	}
	keep = append(keep, "rdinit="+Init, "selinux=0", "systemd.gpt_auto=0", MarkerKey+"="+marker)
	return strings.Join(keep, " ")
}

// WriteImage writes the tree at root to w as a gzip-compressed newc cpio archive, the format the kernel unpacks as its
// first root file system. Every directory comes before what it holds. A hard link is written as a copy, and sockets
// are left out. /dev/console is added, because the kernel opens it for the first process before /dev is mounted.
func WriteImage(w io.Writer, root string) error {
	st, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}
	zw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(zw, 1<<20)
	cw := &newcWriter{w: bw}
	hasDev := false
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		if rel == "dev" && d.IsDir() {
			hasDev = true
		}
		return cw.add(path, rel)
	})
	if err != nil {
		return err
	}
	if !hasDev {
		if err := cw.header("dev", 0o040755, 0, 0, 0, 0, 0); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "dev", "console")); errors.Is(err, fs.ErrNotExist) {
		if err := cw.header("dev/console", syscall.S_IFCHR|0o600, 0, 0, 0, 5, 1); err != nil {
			return err
		}
	}
	if err := cw.header("TRAILER!!!", 0, 0, 0, 0, 0, 0); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return zw.Close()
}

type newcWriter struct {
	w   *bufio.Writer
	ino uint32
	off int64
}

func (c *newcWriter) add(path, rel string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	uid, gid, major, minor := owner(fi)
	perm := uint32(fi.Mode().Perm())
	if fi.Mode()&fs.ModeSetuid != 0 {
		perm |= syscall.S_ISUID
	}
	if fi.Mode()&fs.ModeSetgid != 0 {
		perm |= syscall.S_ISGID
	}
	if fi.Mode()&fs.ModeSticky != 0 {
		perm |= syscall.S_ISVTX
	}
	switch m := fi.Mode(); {
	case m.IsDir():
		return c.header(rel, syscall.S_IFDIR|perm, uid, gid, 0, 0, 0)
	case m&fs.ModeSymlink != 0:
		dest, err := os.Readlink(path)
		if err != nil {
			return err
		}
		if err := c.header(rel, syscall.S_IFLNK|0o777, uid, gid, int64(len(dest)), 0, 0); err != nil {
			return err
		}
		return c.data(strings.NewReader(dest), int64(len(dest)))
	case m.IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := c.header(rel, syscall.S_IFREG|perm, uid, gid, fi.Size(), 0, 0); err != nil {
			return err
		}
		return c.data(f, fi.Size())
	case m&fs.ModeCharDevice != 0:
		return c.header(rel, syscall.S_IFCHR|perm, uid, gid, 0, major, minor)
	case m&fs.ModeDevice != 0:
		return c.header(rel, syscall.S_IFBLK|perm, uid, gid, 0, major, minor)
	case m&fs.ModeNamedPipe != 0:
		return c.header(rel, syscall.S_IFIFO|perm, uid, gid, 0, 0, 0)
	}
	return nil
}

func (c *newcWriter) header(name string, mode, uid, gid uint32, size int64, rmajor, rminor uint32) error {
	if size > 0xffffffff {
		return fmt.Errorf("%s is larger than an initramfs entry can hold", name)
	}
	c.ino++
	nlink := uint32(1)
	if mode&syscall.S_IFMT == syscall.S_IFDIR {
		nlink = 2
	}
	h := fmt.Sprintf("070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		c.ino, mode, uid, gid, nlink, 0, size, 0, 0, rmajor, rminor, len(name)+1, 0)
	if err := c.write([]byte(h + name + "\x00")); err != nil {
		return err
	}
	return c.pad()
}

func (c *newcWriter) data(r io.Reader, size int64) error {
	n, err := io.Copy(c.w, io.LimitReader(r, size))
	c.off += n
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("a file changed size while it was packed (%d of %d bytes)", n, size)
	}
	return c.pad()
}

func (c *newcWriter) write(b []byte) error {
	n, err := c.w.Write(b)
	c.off += int64(n)
	return err
}

func (c *newcWriter) pad() error {
	if r := c.off % 4; r != 0 {
		return c.write(make([]byte, 4-r))
	}
	return nil
}

// Load reads the kernel and the initramfs and hands them, with cmdline, to the running kernel, which starts them at the
// next Exec. Nothing is started yet, so a refusal (a kernel that is not signed while lockdown is on, for example)
// leaves the server as it was.
func Load(kernel, initrd, cmdline string) error {
	return loadWith(kexecFileLoad, kernel, initrd, cmdline)
}

func loadWith(load func(k, i *os.File, cmdline string) error, kernel, initrd, cmdline string) error {
	k, err := os.Open(kernel)
	if err != nil {
		return err
	}
	defer k.Close()
	i, err := os.Open(initrd)
	if err != nil {
		return err
	}
	defer i.Close()
	if err := load(k, i, cmdline); err != nil {
		return fmt.Errorf("the kernel refused to load %s with %s: %w", kernel, initrd, err)
	}
	return nil
}
