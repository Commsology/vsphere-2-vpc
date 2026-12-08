package vsphere_test

import (
	"testing"
	"time"

	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

func (s *sim) power(t *testing.T, moref string) types.VirtualMachinePowerState {
	t.Helper()
	var m mo.VirtualMachine
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	if vm.Reference().Value != moref {
		t.Fatalf("test reads VM %s, not %s", vm.Reference().Value, moref)
	}
	if err := vm.Properties(s.ctx, vm.Reference(), []string{"runtime.powerState"}, &m); err != nil {
		t.Fatal(err)
	}
	return m.Runtime.PowerState
}

func TestStopGuestPowersOffARunningVMAndSaysHow(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	ref := vm.Reference().Value
	if got := s.power(t, ref); got != types.VirtualMachinePowerStatePoweredOn {
		t.Fatalf("test VM starts %s", got)
	}
	how, err := s.src.StopGuest(s.ctx, ref, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if how != vsphere.StoppedByShutdown && how != vsphere.StoppedByPowerOff {
		t.Fatalf("how = %q", how)
	}
	if got := s.power(t, ref); got != types.VirtualMachinePowerStatePoweredOff {
		t.Fatalf("after StopGuest the VM is %s", got)
	}
}

func TestStopGuestOnAStoppedVMDoesNothing(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	s.run(t)(vm.PowerOff(s.ctx))
	how, err := s.src.StopGuest(s.ctx, vm.Reference().Value, time.Second)
	if err != nil || how != vsphere.AlreadyStopped {
		t.Fatalf("how = %q, err = %v", how, err)
	}
}

func TestPowerOnStartsAStoppedVMAndIsHappyWithARunningOne(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	ref := vm.Reference().Value
	s.run(t)(vm.PowerOff(s.ctx))
	if err := s.src.PowerOn(s.ctx, ref); err != nil {
		t.Fatal(err)
	}
	if got := s.power(t, ref); got != types.VirtualMachinePowerStatePoweredOn {
		t.Fatalf("after PowerOn the VM is %s", got)
	}
	if err := s.src.PowerOn(s.ctx, ref); err != nil {
		t.Fatalf("PowerOn of a running VM: %v", err)
	}
}

func TestPowerStateNamesTheState(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	got, err := s.src.PowerState(s.ctx, vm.Reference().Value)
	if err != nil || got != "poweredOn" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGetVMReadsOneVMWithItsNICsAndTheirAddresses(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	got, err := s.src.GetVM(s.ctx, vm.Reference().Value)
	if err != nil {
		t.Fatal(err)
	}
	if got.Moref != vm.Reference().Value || got.Name != "DC0_H0_VM0" || len(got.NICs) == 0 || got.NICs[0].MAC == "" {
		t.Fatalf("got %+v", got)
	}
	if got.NumCPU < 1 || got.MemoryMB < 1 {
		t.Fatalf("a VVM copy needs the source's size: cpus %d, memory %d MB", got.NumCPU, got.MemoryMB)
	}
	if got.Firmware != "bios" && got.Firmware != "efi" {
		t.Fatalf("firmware = %q, want bios or efi", got.Firmware)
	}
	if got.InstanceUUID == "" {
		t.Fatal("the VM's instance UUID, which a move names it by, is missing")
	}
	if _, err := s.src.GetVM(s.ctx, "vm-does-not-exist"); err == nil {
		t.Fatal("a VM that does not exist was read")
	}
}

// Addresses come from VMware Tools in the guest, matched to a card by MAC.
func TestANICCarriesTheAddressesToolsReportForItsMAC(t *testing.T) {
	nets := []types.GuestNicInfo{
		{MacAddress: "00:50:56:AA:BB:CC", IpAddress: []string{"10.1.0.20", "fe80::1"}},
		{MacAddress: "00:50:56:11:22:33", IpAddress: []string{"10.2.0.5"}},
	}
	got := vsphere.AddressesByMAC(nets, "00:50:56:aa:bb:cc")
	if len(got) != 2 || got[0] != "10.1.0.20" {
		t.Fatalf("got %v", got)
	}
	if got := vsphere.AddressesByMAC(nets, "00:50:56:00:00:00"); len(got) != 0 {
		t.Fatalf("an unmatched MAC got %v", got)
	}
}
