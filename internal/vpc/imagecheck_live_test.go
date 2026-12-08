//go:build live

// Copied from veeam-vpc-restore@14e0e58 internal/vpc/imagecheck_live_test.go; changed: none.

package vpc

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestLiveImageCheck reads the images of one real region (read-only; nothing is created) and runs CheckImage on
// an image by name, the same image by id, and a name that does not exist.
// Run: IC_API_KEY=... LIVE_REGION=eu-de go test -tags live -run TestLiveImageCheck -v ./internal/vpc
func TestLiveImageCheck(t *testing.T) {
	key := os.Getenv("IC_API_KEY")
	if key == "" {
		t.Skip("IC_API_KEY is not set")
	}
	c, err := NewSDKClient(key, os.Getenv("LIVE_REGION"), Endpoints{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	images, err := c.Images(ctx)
	if err != nil || len(images) == 0 {
		t.Fatalf("images %d err %v", len(images), err)
	}
	for _, tc := range []struct{ what, image string }{{"by name", images[0].Name}, {"by id", images[0].ID}, {"missing", "vvr-no-such-image"}} {
		status, found, err := c.FindImage(ctx, tc.image)
		if err != nil {
			t.Fatal(err)
		}
		verdict := "ACCEPTED"
		if cerr := CheckImage("stock", tc.image, status, found); cerr != nil {
			verdict = "REFUSED: " + cerr.Error()
		}
		fmt.Printf("%s %s -> found=%v status=%q %s\n", tc.what, tc.image, found, status, verdict)
		if (tc.what == "missing") == found {
			t.Errorf("%s: found=%v", tc.what, found)
		}
	}
}
