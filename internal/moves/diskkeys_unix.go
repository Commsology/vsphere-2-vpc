//go:build !windows

package moves

import (
	"io/fs"
	"syscall"
)

// modeBitsApply is true where a file mode says who can read the file.
const modeBitsApply = true

// ownedBy reports whether the file belongs to the user uid.
func ownedBy(info fs.FileInfo, uid int) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}
