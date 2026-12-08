package guestwin

import "fmt"

// CheckVersion refuses Windows older than Windows Server 2016, build 14393 (D268). Go no longer supports older Windows,
// so the agent does not start there.
func CheckVersion(major, minor, build uint32) error {
	if major > 10 || major == 10 && build >= 14393 {
		return nil
	}
	return fmt.Errorf("this is Windows %d.%d build %d; the agent needs Windows Server 2016 (build 14393) or later and does not support Windows Server 2012 R2 or older", major, minor, build)
}
