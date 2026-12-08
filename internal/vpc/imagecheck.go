// Copied from veeam-vpc-restore@14e0e58 internal/vpc/imagecheck.go; changed: import path.

package vpc

import "github.com/neil1taylor/vsphere-2-vpc/internal/help"

// CheckImage says why an image cannot make a volume or a worker, or returns nil. role is "stock" or "worker" and
// only shapes the words. found and status come from Client.FindImage: the restore needs the image to exist in
// the region and to be available, the same test the SDK client applies when it resolves an image by name.
func CheckImage(role, image, status string, found bool) error {
	if !found {
		return help.Errorf("image-not-found", role, image)
	}
	if status != "available" {
		return help.Errorf("image-not-available", role, image, status)
	}
	return nil
}
