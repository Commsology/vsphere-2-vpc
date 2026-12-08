package classic

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The calls below are the whole of what the tool does to a Classic server (spec 5.1 item 3, D229): stop it, start it, start
// rescue, end rescue, and read the root password Classic records for it. Each name is a Classic method, named once here. A
// test drives every call against a fake and lists the verb and method of each request, so a call that is not listed here
// cannot be made without that test failing.
const (
	callPowerOffSoft = "powerOffSoft"
	callPowerOff     = "powerOff"
	callPowerOn      = "powerOn"
	callRescueVSI    = "executeRescueLayer"
	callRescueBM     = "bootToRescueLayer"
	callEndRescue    = "rebootDefault"
	callOSPasswords  = "getOperatingSystem"
)

// act runs one Classic method on a server and checks that it answered true. Classic answers false when it did not do it.
func (c *Client) act(ctx context.Context, method string, kind Kind, id int, call string) error {
	var done bool
	body := ""
	if method != http.MethodGet {
		body = `{"parameters":[]}`
	}
	path := "/" + kind.service() + "/" + strconv.Itoa(id) + "/" + call
	if err := c.send(ctx, method, path, nil, body, &done); err != nil {
		return err
	}
	if !done {
		return help.Errorf("classic-action-refused", call, id)
	}
	return nil
}

// PowerOffSoft asks the guest of a virtual server to shut itself down. A bare metal server has no such call: its stop is
// PowerOff, or the start of rescue.
func (c *Client) PowerOffSoft(ctx context.Context, kind Kind, id int) error {
	if kind == BareMetal {
		return help.Errorf("classic-no-soft-power-off", id)
	}
	return c.act(ctx, http.MethodGet, kind, id, callPowerOffSoft)
}

// PowerOff turns the server off at once. Classic keeps reporting a virtual server as running after its guest shut itself
// down, until this is called.
func (c *Client) PowerOff(ctx context.Context, kind Kind, id int) error {
	return c.act(ctx, http.MethodGet, kind, id, callPowerOff)
}

// PowerOn turns the server on.
func (c *Client) PowerOn(ctx context.Context, kind Kind, id int) error {
	return c.act(ctx, http.MethodGet, kind, id, callPowerOn)
}

// StartRescue restarts the server into IBM's rescue system, which stops its own system at once (finding S-503).
func (c *Client) StartRescue(ctx context.Context, kind Kind, id int) error {
	if kind == BareMetal {
		return c.act(ctx, http.MethodPost, kind, id, callRescueBM)
	}
	return c.act(ctx, http.MethodGet, kind, id, callRescueVSI)
}

// EndRescue restarts the server out of rescue, into its own system.
func (c *Client) EndRescue(ctx context.Context, kind Kind, id int) error {
	return c.act(ctx, http.MethodGet, kind, id, callEndRescue)
}

// RootPassword reads the root password Classic records for the server, which the rescue system accepts (finding S-503). The
// caller holds it in memory only and clears it after use. It is never in an error.
func (c *Client) RootPassword(ctx context.Context, kind Kind, id int) ([]byte, error) {
	var os struct {
		Passwords []struct {
			Username string
			Password string
		}
	}
	path := "/" + kind.service() + "/" + strconv.Itoa(id) + "/" + callOSPasswords
	if err := c.get(ctx, path, url.Values{"objectMask": {"mask[passwords[username,password]]"}}, &os); err != nil {
		return nil, err
	}
	for _, p := range os.Passwords {
		if p.Username == "root" && p.Password != "" {
			return []byte(p.Password), nil
		}
	}
	return nil, help.Errorf("classic-no-root-password", id)
}
