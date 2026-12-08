// Copied from veeam-vpc-restore@14e0e58 internal/version/version.go; changed: import path; the package comment says v2vd and v2v, not vvrd and vvr.

// Package version holds the version that v2vd and v2v report. A release build sets Version with
// -ldflags "-X github.com/neil1taylor/vsphere-2-vpc/internal/version.Version=<version>" (scripts/build.sh does);
// a plain go build leaves it as dev.
package version

// Version is the build's version, or dev for a plain go build.
var Version = "dev"
