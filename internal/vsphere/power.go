package vsphere

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// StopMethod says how StopGuest stopped a VM.
type StopMethod string

const (
	// AlreadyStopped: the VM was not running, and nothing was done.
	AlreadyStopped StopMethod = "already-stopped"
	// StoppedByShutdown: VMware Tools shut the guest down cleanly.
	StoppedByShutdown StopMethod = "shutdown"
	// StoppedByPowerOff: Tools was not running or the guest did not stop in
	// time, so the VM was powered off, as if the power were cut.
	StoppedByPowerOff StopMethod = "power-off"
)

// PowerState returns "poweredOn", "poweredOff" or "suspended".
func (c *Client) PowerState(ctx context.Context, vm string) (string, error) {
	var m mo.VirtualMachine
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, vmRef(vm), []string{"runtime.powerState"}, &m); err != nil {
		return "", fmt.Errorf("vsphere: read power state of %s: %w", vm, err)
	}
	return string(m.Runtime.PowerState), nil
}

// StopGuest stops a VM for switchover: it
// asks VMware Tools for a clean shutdown and waits up to wait for the VM to
// power off; if Tools is not running, or the guest does not stop in time, it
// powers the VM off. It returns only when the VM is powered off.
//
// Power is one of the three things the move changes on a source.
func (c *Client) StopGuest(ctx context.Context, vm string, wait time.Duration) (StopMethod, error) {
	state, err := c.PowerState(ctx, vm)
	if err != nil {
		return "", err
	}
	if state == string(types.VirtualMachinePowerStatePoweredOff) {
		return AlreadyStopped, nil
	}
	obj := object.NewVirtualMachine(c.c, vmRef(vm))
	if state == string(types.VirtualMachinePowerStatePoweredOn) && obj.ShutdownGuest(ctx) == nil {
		deadline := time.Now().Add(wait)
		for {
			if s, err := c.PowerState(ctx, vm); err == nil && s == string(types.VirtualMachinePowerStatePoweredOff) {
				return StoppedByShutdown, nil
			}
			if time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(min(250*time.Millisecond, max(wait/20, time.Millisecond))):
			}
		}
	}
	task, err := obj.PowerOff(ctx)
	if err != nil {
		return "", fmt.Errorf("vsphere: power off %s: %w", vm, err)
	}
	if err := task.Wait(ctx); err != nil {
		return "", fmt.Errorf("vsphere: power off %s: %w", vm, err)
	}
	return StoppedByPowerOff, nil
}

// PowerOn starts a VM. A VM that is already running is not an error: a
// fallback may run twice after a restart, and the second must be harmless.
func (c *Client) PowerOn(ctx context.Context, vm string) error {
	state, err := c.PowerState(ctx, vm)
	if err != nil {
		return err
	}
	if state == string(types.VirtualMachinePowerStatePoweredOn) {
		return nil
	}
	task, err := object.NewVirtualMachine(c.c, vmRef(vm)).PowerOn(ctx)
	if err != nil {
		return fmt.Errorf("vsphere: power on %s: %w", vm, err)
	}
	if err := task.Wait(ctx); err != nil {
		return fmt.Errorf("vsphere: power on %s: %w", vm, err)
	}
	return nil
}

// GetVM reads one VM, as ListVMs reads each of a folder's.
func (c *Client) GetVM(ctx context.Context, moref string) (VM, error) {
	var m mo.VirtualMachine
	if err := property.DefaultCollector(c.c).RetrieveOne(ctx, vmRef(moref), vmProps, &m); err != nil {
		return VM{}, fmt.Errorf("vsphere: read VM %s: %w", moref, err)
	}
	names, err := c.names(ctx, []mo.VirtualMachine{m})
	if err != nil {
		return VM{}, err
	}
	return toVM(&m, names), nil
}

// AddressesByMAC returns the addresses VMware Tools reports for the card with
// this MAC address, in the order Tools gave them. The comparison ignores case.
func AddressesByMAC(nets []types.GuestNicInfo, mac string) []string {
	for _, n := range nets {
		if strings.EqualFold(n.MacAddress, mac) {
			return append([]string(nil), n.IpAddress...)
		}
	}
	return nil
}
