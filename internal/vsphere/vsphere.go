package vsphere

import (
	"context"
	"fmt"
	"sort"

	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
)

// Client makes a move's vSphere calls through one logged-in vCenter session.
type Client struct {
	c *vim25.Client
}

// New wraps a logged-in vCenter session.
func New(c *vim25.Client) *Client { return &Client{c: c} }

// Product is what one vCenter or ESXi server says it is.
type Product struct {
	Name       string
	Version    string
	Build      string
	APIVersion string
}

// Host is one ESXi host and the version it runs.
type Host struct {
	Moref   string
	Name    string
	Version string
	Build   string
}

// Versions is what pre-flight reports about the source's software.
type Versions struct {
	VCenter Product
	Hosts   []Host
}

// Versions reports vCenter's version and every ESXi host's, sorted by name.
func (c *Client) Versions(ctx context.Context) (Versions, error) {
	a := c.c.ServiceContent.About
	out := Versions{VCenter: Product{Name: a.FullName, Version: a.Version, Build: a.Build, APIVersion: a.ApiVersion}}

	v, err := view.NewManager(c.c).CreateContainerView(ctx, c.c.ServiceContent.RootFolder, []string{"HostSystem"}, true)
	if err != nil {
		return Versions{}, fmt.Errorf("vsphere: list hosts: %w", err)
	}
	defer func() { _ = v.Destroy(context.WithoutCancel(ctx)) }()
	var hosts []mo.HostSystem
	if err := v.Retrieve(ctx, []string{"HostSystem"}, []string{"name", "summary.config.product"}, &hosts); err != nil {
		return Versions{}, fmt.Errorf("vsphere: read hosts: %w", err)
	}
	for _, h := range hosts {
		host := Host{Moref: h.Self.Value, Name: h.Name}
		if p := h.Summary.Config.Product; p != nil {
			host.Version, host.Build = p.Version, p.Build
		}
		out.Hosts = append(out.Hosts, host)
	}
	sort.Slice(out.Hosts, func(i, j int) bool { return out.Hosts[i].Name < out.Hosts[j].Name })
	return out, nil
}
