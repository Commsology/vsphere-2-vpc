package hyperv

import (
	"context"
	"encoding/json"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	defaultPoll     = 2 * time.Second
	defaultStopWait = 10 * time.Minute
	turnOffWait     = 2 * time.Minute
)

// Start starts the VM. A VM that already runs is left as it is.
func (c *Client) Start(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, err := c.call(ctx, "starting VM", startScript(name))
	return err
}

// Stop stops the VM and returns when it is Off. With graceful false it turns the VM off at once. With graceful true it asks
// the guest to shut down through the integration services and waits: for turnOffAfter and then turns the VM off, when
// turnOffAfter is more than zero; otherwise for DefaultStopWait, and then it fails with hyperv-stop-timeout and leaves the
// VM as it is.
func (c *Client) Stop(ctx context.Context, name string, graceful bool, turnOffAfter time.Duration) error {
	if err := checkName(name); err != nil {
		return err
	}
	if !graceful {
		return c.turnOff(ctx, name)
	}
	wait := turnOffAfter
	if wait <= 0 {
		if wait = c.DefaultStopWait; wait <= 0 {
			wait = defaultStopWait
		}
	}
	gctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	// the shutdown call returns when the VM is off; when it runs out of time the context ends it, and the state decides
	if _, err := c.run.Run(gctx, stopScript(name, true)); err != nil && gctx.Err() == nil {
		return help.Errorf("hyperv-request-failed", c.hostName(), c.redact("stopping VM: "+err.Error()))
	}
	off, err := c.waitOff(ctx, gctx, name)
	if err != nil {
		return err
	}
	if off {
		return nil
	}
	if turnOffAfter <= 0 {
		return help.Errorf("hyperv-stop-timeout", name, wait)
	}
	return c.turnOff(ctx, name)
}

// turnOff turns the VM off and waits for it to be Off.
func (c *Client) turnOff(ctx context.Context, name string) error {
	if _, err := c.call(ctx, "turning VM off", stopScript(name, false)); err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, turnOffWait)
	defer cancel()
	off, err := c.waitOff(ctx, wctx, name)
	if err != nil {
		return err
	}
	if !off {
		return help.Errorf("hyperv-request-failed", c.hostName(), "VM "+name+" is not off after it was turned off")
	}
	return nil
}

// waitOff looks at the VM's state until it is Off or until limit ends, and looks once more when it ends. The state is
// asked with ctx, which is the caller's, so the last look still works after limit has expired.
func (c *Client) waitOff(ctx, limit context.Context, name string) (bool, error) {
	poll := c.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	for {
		out, err := c.call(ctx, "reading the state of VM", stateScript(name))
		if err != nil {
			return false, err
		}
		var state string
		if err := json.Unmarshal([]byte(out), &state); err != nil {
			return false, help.Errorf("hyperv-output-unreadable", "the VM state", "not the JSON the tool expects")
		}
		if state == "Off" {
			return true, nil
		}
		if limit.Err() != nil {
			return false, nil
		}
		select {
		case <-limit.Done():
		case <-time.After(poll):
		}
	}
}
