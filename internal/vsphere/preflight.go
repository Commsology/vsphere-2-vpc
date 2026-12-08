package vsphere

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// DatastoreHosts returns the name of every ESXi host that mounts any of the
// named datastores, sorted and without repeats. A snapshot read may be sent to
// any of them, so pre-flight must reach each one. A datastore the source does
// not have is an error: a plan that names it cannot be checked.
func (c *Client) DatastoreHosts(ctx context.Context, datastores []string) ([]string, error) {
	seen := map[string]bool{}
	finder := find.NewFinder(c.c)
	pc := property.DefaultCollector(c.c)
	for _, name := range datastores {
		dsList, err := finder.DatastoreList(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("vsphere: find datastore %q: %w", name, err)
		}
		for _, d := range dsList {
			var ds mo.Datastore
			if err := pc.RetrieveOne(ctx, d.Reference(), []string{"host"}, &ds); err != nil {
				return nil, fmt.Errorf("vsphere: read datastore %q: %w", name, err)
			}
			for _, h := range ds.Host {
				var host mo.HostSystem
				if err := pc.RetrieveOne(ctx, h.Key, []string{"name"}, &host); err != nil {
					return nil, fmt.Errorf("vsphere: read host %s: %w", h.Key.Value, err)
				}
				seen[host.Name] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// MissingRights returns the rights, of those asked, that the logged-in user
// does not hold on the VM. vCenter answers for the session's own user.
func (c *Client) MissingRights(ctx context.Context, vm string, rights []string) ([]string, error) {
	me, err := session.NewManager(c.c).UserSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("vsphere: read the login's own session: %w", err)
	}
	if me == nil {
		return nil, errors.New("vsphere: the login has no session")
	}
	req := types.HasPrivilegeOnEntities{
		This:      *c.c.ServiceContent.AuthorizationManager,
		Entity:    []types.ManagedObjectReference{vmRef(vm)},
		SessionId: me.Key,
		PrivId:    rights,
	}
	res, err := methods.HasPrivilegeOnEntities(ctx, c.c, &req)
	if err != nil {
		return nil, fmt.Errorf("vsphere: ask which rights the login holds on %s: %w", vm, err)
	}
	return rightsNotGranted(rights, res.Returnval), nil
}

// rightsNotGranted is the asked rights that the answer does not grant, in the
// order they were asked. A right the answer leaves out is not granted.
func rightsNotGranted(asked []string, answer []types.EntityPrivilege) []string {
	granted := map[string]bool{}
	for _, e := range answer {
		for _, p := range e.PrivAvailability {
			if p.IsGranted {
				granted[p.PrivId] = true
			}
		}
	}
	var out []string
	for _, r := range asked {
		if !granted[r] {
			out = append(out, r)
		}
	}
	return out
}
