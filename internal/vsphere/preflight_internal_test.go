package vsphere

import (
	"reflect"
	"testing"

	"github.com/vmware/govmomi/vim25/types"
)

// vcsim grants every right, so the path that names a right the login lacks is
// proved on the answer vCenter gives, not on the simulator.
func TestRightsNotGrantedNamesOnlyTheRightsTheAnswerDenies(t *testing.T) {
	ask := []string{"System.View", "VirtualMachine.State.CreateSnapshot", "VirtualMachine.Config.Settings"}
	answer := []types.EntityPrivilege{{PrivAvailability: []types.PrivilegeAvailability{
		{PrivId: "System.View", IsGranted: true},
		{PrivId: "VirtualMachine.State.CreateSnapshot", IsGranted: false},
	}}}
	got := rightsNotGranted(ask, answer)
	want := []string{"VirtualMachine.State.CreateSnapshot", "VirtualMachine.Config.Settings"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v: a right the answer leaves out is not granted", got, want)
	}
}

func TestRightsNotGrantedWithNoAnswerDeniesEverything(t *testing.T) {
	got := rightsNotGranted([]string{"System.View"}, nil)
	if !reflect.DeepEqual(got, []string{"System.View"}) {
		t.Fatalf("got %v", got)
	}
}
