// Copied from veeam-vpc-restore@14e0e58 web/embed.go; changed: the package comment names v2vd, not vvrd.

// Package web holds the built web interface (web/dist), embedded so v2vd is one file and a clean-room
// build needs only Go.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built files, with index.html at its root.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time, so the sub-directory always exists
	}
	return sub
}
