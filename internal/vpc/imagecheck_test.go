// Copied from veeam-vpc-restore@14e0e58 internal/vpc/imagecheck_test.go; changed: none.

package vpc

import (
	"strings"
	"testing"
)

func TestCheckImage(t *testing.T) {
	cases := []struct {
		name, role, image, status string
		found                     bool
		want                      []string // all must appear in the refusal; empty means accepted
	}{
		{"an available image is accepted", "stock", "ubuntu-24-04-amd64", "available", true, nil},
		{"an image that is not in the region", "stock", "no-such-image", "", false, []string{"stock image", `"no-such-image"`, "not exist", "region"}},
		{"a worker image that is not in the region", "worker", "no-such-worker", "", false, []string{"worker image", `"no-such-worker"`, "not exist"}},
		{"an image still being created", "worker", "vvr-worker", "pending", true, []string{"worker image", `"vvr-worker"`, "pending", "available"}},
		{"an image that is deprecated", "stock", "old-image", "deprecated", true, []string{"deprecated", "available"}},
		{"an image that is obsolete", "stock", "old-image", "obsolete", true, []string{"obsolete"}},
		{"an image given by id", "stock", "r010-0b0f6e1a-0000-4000-8000-000000000000", "available", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckImage(c.role, c.image, c.status, c.found)
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal %q lacks %q", err, w)
				}
			}
		})
	}
}
