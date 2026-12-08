package vsphere_test

import (
	"net"
	"sort"
	"testing"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

func TestDatastoreHostsNamesEveryHostThatMountsTheDatastore(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	var m mo.VirtualMachine
	if err := vm.Properties(s.ctx, vm.Reference(), []string{"datastore"}, &m); err != nil {
		t.Fatal(err)
	}
	var ds mo.Datastore
	if err := s.propsOf(m.Datastore[0], []string{"name", "host"}, &ds); err != nil {
		t.Fatal(err)
	}
	if len(ds.Host) == 0 {
		t.Fatal("the simulated datastore has no host: the test proves nothing")
	}
	want := map[string]bool{}
	for _, h := range ds.Host {
		var host mo.HostSystem
		if err := s.propsOf(h.Key, []string{"name"}, &host); err != nil {
			t.Fatal(err)
		}
		want[host.Name] = true
	}

	got, err := s.src.DatastoreHosts(s.ctx, []string{ds.Name})
	if err != nil {
		t.Fatal(err)
	}
	names := append([]string(nil), got...)
	sort.Strings(names)
	if len(names) != len(want) {
		t.Fatalf("got hosts %v, want %v", names, want)
	}
	for _, n := range names {
		if !want[n] {
			t.Errorf("got host %s, which does not mount the datastore", n)
		}
	}
}

func TestDatastoreHostsRefusesADatastoreThatIsNotThere(t *testing.T) {
	s := newSim(t)
	if _, err := s.src.DatastoreHosts(s.ctx, []string{"no-such-datastore"}); err == nil {
		t.Fatal("a datastore the source does not have was not refused")
	}
}

func TestMissingRightsIsEmptyWhenTheLoginHoldsThemAll(t *testing.T) {
	s := newSim(t)
	vm := s.vm(t, "/DC0/vm/DC0_H0_VM0")
	got, err := s.src.MissingRights(s.ctx, vm.Reference().Value, []string{"System.View", "VirtualMachine.State.CreateSnapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("missing %v, want none", got)
	}
}

func (s *sim) propsOf(ref types.ManagedObjectReference, props []string, into any) error {
	return property.DefaultCollector(s.client).RetrieveOne(s.ctx, ref, props, into)
}

// The ticket names an ESXi host; this is the address to connect to instead.
func TestHostAddressesGivesEveryESXiHostsNameAndManagementAddress(t *testing.T) {
	s := newSim(t)
	got, err := s.src.HostAddresses(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []mo.HostSystem
	refs, err := find.NewFinder(s.client).HostSystemList(s.ctx, "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		var h mo.HostSystem
		if err := s.propsOf(r.Reference(), []string{"name"}, &h); err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	if len(hosts) == 0 {
		t.Fatal("the simulator has no hosts: the test proves nothing")
	}
	for _, h := range hosts {
		ip, ok := got[h.Name]
		if !ok || net.ParseIP(ip) == nil {
			t.Errorf("host %s: address %q (%v); want an IP address", h.Name, ip, ok)
		}
	}
}
