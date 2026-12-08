//go:build windows

package moves

import "io/fs"

// modeBitsApply is false: Windows reports every file as 0666, whoever can read it.
const modeBitsApply = false

// ownedBy cannot read a file's owner without the Windows security API, and Windows has no group or other mode bits
// either, so a key file there is checked for being a regular file only.
func ownedBy(fs.FileInfo, int) bool { return true }
