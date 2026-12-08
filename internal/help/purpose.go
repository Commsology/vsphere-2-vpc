// Copied from veeam-vpc-restore@14e0e58 internal/help/purpose.go; changed: the workerimage purpose says v2v chooses the newest Ubuntu 24.04 image when none is given, not VVR_DEFAULT_WORKER_IMAGE.

package help

import "strings"

// planPurposes says what each option of a plan is for, keyed by its name with no dashes, dots or capitals.
var planPurposes = map[string]string{
	"vm":            "it names the machine to restore",
	"region":        "it is the region where the restored server is created, for example eu-de",
	"zone":          "it is the availability zone of the restored server, for example eu-de-1",
	"resourcegroup": "it is the resource group of the VPC that receives the restored server",
	"vpc":           "it is the VPC that receives the restored server",
	"subnet":        "it is the subnet where the restored server gets its address",
	"profile":       "it is the size (profile) of the restored server, for example bx2-2x8",
	"stockimage":    "it is the IBM stock image of the guest's operating system family that makes the boot volume",
	"workerimage":   "it is the image the worker starts from; v2v chooses the newest Ubuntu 24.04 image when it is not set",
}

// PlanPurpose returns the reason a plan option is needed. name may be a command option (--resource-group), a
// request field (target.resourceGroup); one that is not listed gets a plain fallback.
func PlanPurpose(name string) string {
	key := strings.ToLower(strings.NewReplacer("-", "", "_", "", ".", "", " ", "").Replace(name))
	key = strings.TrimPrefix(key, "target")
	if p, ok := planPurposes[key]; ok {
		return p
	}
	return "the plan cannot be made without it"
}
