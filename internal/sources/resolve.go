package sources

import (
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Resolve is the source a request of kind k means (spec 3.3), for new work: a plan, a listing, a check or a start.
//
//  1. name given: that source, of kind k; for a vSphere plan, vcenterAddr (its vm.vcenter) must be the source's address.
//  2. no name, a vSphere plan's vcenterAddr: the source with that address, the default of them when several share it.
//     An address no vCenter has is refused (source-address-mismatch), with one vCenter as with several, so a moref is
//     never run against another vCenter. Addresses are compared normalised, so a host name, https://host and
//     https://host/sdk are one vCenter.
//  3. otherwise the default source of the kind.
//  4. otherwise source-name-required, listing the names of the kind.
//
// A source being removed takes no new work (source-removing).
func (s *Set) Resolve(k Kind, name, vcenterAddr string) (Source, error) {
	src, err := s.choose(k, name, vcenterAddr)
	if err != nil {
		return Source{}, err
	}
	if src.State == Removing {
		return Source{}, help.Errorf("source-removing", src.Name)
	}
	return src, nil
}

func (s *Set) choose(k Kind, name, vcenterAddr string) (Source, error) {
	addr := ""
	if k == VCenter {
		addr = NormalizeAddress(vcenterAddr)
	}
	if name != "" {
		src, ok := s.Get(name)
		if !ok {
			return Source{}, help.Errorf("source-unknown", name, k, s.names(k))
		}
		if src.Kind != k {
			return Source{}, help.Errorf("source-kind-mismatch", name, src.Kind, k, k)
		}
		if addr != "" && addr != src.Address {
			return Source{}, help.Errorf("source-address-mismatch", name, src.Address, "plan's vm.vcenter", addr)
		}
		return src, nil
	}
	all := s.OfKind(k)
	if addr != "" {
		var same, active []Source
		for _, src := range all {
			if src.Address == addr {
				same = append(same, src)
				if src.State != Removing {
					active = append(active, src)
				}
			}
		}
		// a source being removed is chosen by its address only when no other source has that address
		if len(active) > 0 {
			same = active
		}
		switch {
		case len(same) == 1:
			return same[0], nil
		case len(same) > 1:
			for _, src := range same {
				if src.Default {
					return src, nil
				}
			}
			return Source{}, help.Errorf("source-name-required", k, joinNames(same))
		}
		if def, ok := s.Default(k); ok {
			return Source{}, help.Errorf("source-address-mismatch", def.Name, def.Address, "plan's vm.vcenter", addr)
		}
		return Source{}, help.Errorf("source-name-required", k, joinNames(all))
	}
	if def, ok := s.Default(k); ok {
		return def, nil
	}
	return Source{}, help.Errorf("source-name-required", k, joinNames(all))
}

// ResolveRecord is the source a move record names, for a later step of that move: a resume, a warm pass, a cancel or a
// release (spec 3.4). A source that is gone is source-removed and one now at another address is source-address-mismatch.
// A source being removed still serves the moves that started on it.
func (s *Set) ResolveRecord(name string, k Kind, address string) (Source, error) {
	src, ok := s.Get(name)
	if !ok {
		return Source{}, help.Errorf("source-removed", name)
	}
	if src.Kind != k {
		return Source{}, help.Errorf("source-kind-mismatch", name, src.Kind, k, k)
	}
	if NormalizeAddress(address) != src.Address {
		return Source{}, help.Errorf("source-address-mismatch", name, src.Address, "move record", NormalizeAddress(address))
	}
	return src, nil
}

func (s *Set) names(k Kind) string { return joinNames(s.OfKind(k)) }

func joinNames(list []Source) string {
	if len(list) == 0 {
		return "none"
	}
	names := make([]string, 0, len(list))
	for _, src := range list {
		names = append(names, src.Name)
	}
	return strings.Join(names, ", ")
}
