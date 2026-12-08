package moves

import (
	"context"
	"fmt"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// at is d for the source a new request of kind k means (sources.Set.Resolve): a copy whose Getenv answers the source
// variables from that source, with the source. name is the source the request names, and vcenterAddr a vSphere plan's
// vm.vcenter. With no set held, or no source of the kind in it, d is returned as it is, so the settings are read as
// they were before sources were named and a missing one gives the same message; a name is then refused, and so is a
// vSphere plan whose vm.vcenter is not the address of the vCenter in the environment.
func (d Deps) at(k sources.Kind, name, vcenterAddr string) (Deps, *sources.Source, error) {
	if d.SourcesFault != nil {
		return d, nil, d.SourcesFault
	}
	set := d.Sources.Current()
	if set == nil {
		if name != "" {
			return d, nil, help.Errorf("source-unknown", name, k, "none")
		}
		if k == sources.VCenter {
			return d, nil, sources.CheckLegacyVCenter(d.Getenv, vcenterAddr)
		}
		return d, nil, nil
	}
	if name == "" && len(set.OfKind(k)) == 0 {
		return d, nil, nil
	}
	src, err := set.Resolve(k, name, vcenterAddr)
	if err != nil {
		return d, nil, err
	}
	return d.forSource(set, src), &src, nil
}

// Pinned is a copy of d that holds the set of sources in force now and no later one, so every step of one request (a
// check, the choice of source and the login of a start; each entry of a batch check) uses the same set even when a
// reload swaps it meanwhile (spec 3.4a).
func (d Deps) Pinned() Deps {
	if d.Sources != nil {
		d.Sources = sources.NewHolder(d.Sources.Current())
	}
	return d
}

// SourceSet is the set of sources d holds now; nil when it holds none. On a Pinned copy it is the one snapshot every
// step of the request uses, such as the limits of a start or a batch check.
func (d Deps) SourceSet() *sources.Set { return d.Sources.Current() }

// forSource is a copy of d whose Getenv is the view of src, and that carries src for what the view does not hold, such
// as an inline certificate.
func (d Deps) forSource(set *sources.Set, src sources.Source) Deps {
	d.Getenv = set.Env(src.Name, d.Getenv)
	d.source = src
	return d
}

// planKind is the source kind of a plan and, for a vSphere plan, its vCenter's address. An OVA plan has no kind.
func planKind(p plan.Plan) (k sources.Kind, vcenterAddr string, ok bool) {
	k, ok = sources.KindOfPlan(p.SourceKind())
	if k == sources.VCenter {
		vcenterAddr = p.VM.VCenter
	}
	return k, vcenterAddr, ok
}

// atPlan is d for the source a plan means (sources.Set.Resolve). An OVA plan has none and ignores sourceName.
func (d Deps) atPlan(p plan.Plan) (Deps, *sources.Source, error) {
	k, addr, ok := planKind(p)
	if !ok {
		return d, nil, nil
	}
	return d.at(k, p.SourceName, addr)
}

// atRecord is d for the source a move record names, for a later step of that move (sources.Set.ResolveRecord): gone is
// source-removed and at another address is source-address-mismatch. A record made before sources were named resolves as
// its plan does. With no set held, a record that names the legacy source of its kind is read from the environment as
// before; any other name is gone.
func (d Deps) atRecord(p plan.Plan, ref *store.SourceRef) (Deps, *sources.Source, error) {
	if ref == nil {
		return d.atPlan(p)
	}
	if d.SourcesFault != nil {
		return d, nil, d.SourcesFault
	}
	set := d.Sources.Current()
	if set == nil {
		if ref.Name == ref.Kind {
			return d, nil, nil
		}
		return d, nil, help.Errorf("source-removed", ref.Name)
	}
	src, err := set.ResolveRecord(ref.Name, sources.Kind(ref.Kind), ref.Address)
	if err != nil {
		return d, nil, err
	}
	return d.forSource(set, src), &src, nil
}

// SourceOf is the source a plan means, as a move record keeps it, for a move about to start. It is nil for an OVA plan
// and where no set is held or the set has no source of the plan's kind, so such a record reads as before.
func (d Deps) SourceOf(p plan.Plan) (*store.SourceRef, error) {
	_, src, err := d.atPlan(p)
	if err != nil || src == nil {
		return nil, err
	}
	return refOf(*src), nil
}

// RecordFrom says whether a move record is of a move from the named source. A record made before sources were named
// counts as from the source its plan means now. The API and the command line both use it, so they cannot differ.
func (d Deps) RecordFrom(rec store.Record, name string) bool {
	if rec.Source != nil {
		return rec.Source.Name == name
	}
	ref, err := d.SourceOf(rec.Plan)
	return err == nil && ref != nil && ref.Name == name
}

func refOf(src sources.Source) *store.SourceRef {
	return &store.SourceRef{Name: src.Name, Kind: string(src.Kind), Address: src.Address}
}

// CheckRecordSource checks that the source a move record names is still there, at the same address, before the move is
// resumed, so a resume that cannot run is refused at once with the reason.
func (d Deps) CheckRecordSource(rec store.Record) error {
	_, _, err := d.atRecord(rec.Plan, rec.Source)
	return err
}

// recordSource is the vSphere source a cancel of a cold move ends with, so the engine removes the tool's snapshot from
// the source VM (#131). When the record's vCenter is gone, at another address, not configured or does not answer, it
// returns nil and logs why: the move still ends and removes what it made in VPC, and its notes name the snapshot left on
// the source. It never logs in to a vCenter other than the move's own.
func (d Deps) recordSource(ctx context.Context, rec store.Record, log func(string)) source.Source {
	dd, _, err := d.atRecord(rec.Plan, rec.Source)
	if err != nil {
		log(fmt.Sprintf("the move's vCenter cannot be used, so the tool's snapshot is not removed from the source VM: %v", err))
		return nil
	}
	return dd.cancelSource(ctx, log)
}
