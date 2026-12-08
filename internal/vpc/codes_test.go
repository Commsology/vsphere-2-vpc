// Copied from veeam-vpc-restore@14e0e58 internal/vpc/codes_test.go; changed: import path.

package vpc

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestImageRefusalsCarryTheirCodes(t *testing.T) {
	if c := help.CodeOf(CheckImage("stock", "x", "", false)); c != "image-not-found" {
		t.Errorf("code = %q", c)
	}
	if c := help.CodeOf(CheckImage("worker", "x", "pending", true)); c != "image-not-available" {
		t.Errorf("code = %q", c)
	}
	if err := CheckImage("worker", "x", "available", true); err != nil {
		t.Errorf("an available image is accepted: %v", err)
	}
}
