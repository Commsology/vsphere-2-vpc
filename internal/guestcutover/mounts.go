package guestcutover

import (
	"bufio"
	"io"
	"slices"
	"strconv"
	"strings"
)

// freezable are the filesystems that fsfreeze(8) freezes safely: it halts new writes and flushes all dirty data, metadata and
// log information, so the disk holds a stable image.
var freezable = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "jfs": true, "f2fs": true,
	"nilfs2": true, "reiserfs": true}

// SelectMounts reads /proc/self/mountinfo and returns the filesystems to freeze, deepest path first and the root last, and
// the filesystems on a local disk that are left out, with the reason. A filesystem is frozen once however many times it is
// mounted (bind mounts, btrfs subvolumes): the mount that shows its whole tree, then the shallowest path, stands for it.
// Read-only mounts, and filesystems that are not on a block device (proc, tmpfs, NFS, FUSE), are not listed at all.
func SelectMounts(r io.Reader) ([]Mount, []Skipped) {
	type entry struct {
		Mount
		whole bool
	}
	var all []entry
	var skipped []Skipped
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		sep := slices.Index(f, "-")
		if sep < 6 || len(f) < sep+3 {
			continue
		}
		root, path, opts := unescape(f[3]), unescape(f[4]), strings.Split(f[5], ",")
		fsType, source := f[sep+1], unescape(f[sep+2])
		var superOpts []string
		if len(f) > sep+3 {
			superOpts = strings.Split(f[sep+3], ",")
		}
		if !strings.HasPrefix(source, "/") || slices.Contains(opts, "ro") || slices.Contains(superOpts, "ro") {
			continue
		}
		if !freezable[fsType] {
			skipped = append(skipped, Skipped{Path: path, FSType: fsType, Reason: fsType + " is not a filesystem that can be frozen, so writes to it during the final pass can be missed"})
			continue
		}
		all = append(all, entry{Mount{Path: path, Source: source, FSType: fsType}, root == "/"})
	}
	// one stands for each filesystem
	chosen := map[string]entry{}
	var keys []string
	for _, e := range all {
		k := e.FSType + " " + e.Source
		cur, ok := chosen[k]
		switch {
		case !ok:
			keys = append(keys, k)
			chosen[k] = e
		case e.whole && !cur.whole, e.whole == cur.whole && depth(e.Path) < depth(cur.Path):
			chosen[k] = e
		}
	}
	var out []Mount
	for _, k := range keys {
		out = append(out, chosen[k].Mount)
	}
	slices.SortStableFunc(out, func(a, b Mount) int {
		switch {
		case a.Path == "/" && b.Path != "/":
			return 1
		case b.Path == "/" && a.Path != "/":
			return -1
		case depth(a.Path) != depth(b.Path):
			return depth(b.Path) - depth(a.Path)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out, skipped
}

func depth(p string) int { return strings.Count(strings.Trim(p, "/"), "/") + btoi(p != "/") }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// unescape reverses the kernel's octal escapes in mountinfo (a space is \040).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
