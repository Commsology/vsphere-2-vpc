// Copied from veeam-vpc-restore@14e0e58 internal/vpc/endpoint_test.go; changed: none.

package vpc

import "testing"

func TestAPIURLPublicAndPrivate(t *testing.T) {
	if got := APIURL("eu-de", false); got != "https://eu-de.iaas.cloud.ibm.com/v1" {
		t.Errorf("public = %s", got)
	}
	if got := APIURL("eu-de", true); got != "https://eu-de.private.iaas.cloud.ibm.com/v1" {
		t.Errorf("private = %s", got)
	}
}
