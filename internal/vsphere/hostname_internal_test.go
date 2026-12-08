package vsphere

import (
	"testing"

	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

func TestAVMReportsTheHostNameVMwareToolsGave(t *testing.T) {
	m := &mo.VirtualMachine{
		Config: &types.VirtualMachineConfigInfo{},
		Guest:  &types.GuestInfo{HostName: "web-01.example"},
	}
	if got := toVM(m, nil).HostName; got != "web-01.example" {
		t.Errorf("HostName = %q, want web-01.example", got)
	}
}

func TestAVMWithNoToolsHasNoHostName(t *testing.T) {
	m := &mo.VirtualMachine{Config: &types.VirtualMachineConfigInfo{}}
	if got := toVM(m, nil).HostName; got != "" {
		t.Errorf("HostName = %q, want none", got)
	}
}
