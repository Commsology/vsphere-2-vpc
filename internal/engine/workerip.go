package engine

import (
	"context"
	"sync"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// planLister is what a store that keeps plans, batches and move records offers. The engine reads it to learn which
// addresses other work wants to keep; a store without it names only the move's own address.
type planLister interface {
	ListPlans() ([]store.SavedPlan, error)
	ListBatches() ([]store.SavedBatch, error)
	ListRecords() ([]store.Record, error)
}

// workerIPMu makes one worker at a time choose and reserve its address, so two moves of this server do not pick the
// same one. VPC refuses a second reservation of an address, which covers a second server.
var workerIPMu sync.Mutex

func (r *run) workerIPName() string { return r.base + "-worker-ip" }

// workerSubnetPlacement is the subnet workers go to, with no server's settings: the install's worker subnet when it
// has one, otherwise the target's subnet.
func (r *run) workerSubnetPlacement(p plan.Plan) vpc.Placement {
	pl := placement(p, nil)
	if sn := r.e.d.WorkerSubnet; sn != "" {
		pl.Subnet = sn
	}
	return pl
}

// workerPlacement is where the worker goes, with the address reserved for it once it has one.
func (r *run) workerPlacement(p plan.Plan) vpc.Placement {
	wp := r.workerSubnetPlacement(p)
	wp.SecurityGroups = p.Worker.SecurityGroups
	if len(wp.SecurityGroups) == 0 {
		wp.SecurityGroups = p.Target.SecurityGroups
	}
	wp.ReservedIPID, _ = r.ledgerID("reserved-ip", r.workerIPName())
	return wp
}

// namedAddresses are the addresses that other work wants to keep: the move's own, those of every saved plan, those
// of every batch entry that has not finished (waiting, or started with a move that is still running) and those of
// every running move. The worker must take none of them. The address of work that has finished is held by its server
// in VPC, which the subnet's reserved IPs show.
func (r *run) namedAddresses(p plan.Plan) (map[string]bool, error) {
	named := map[string]bool{}
	add := func(pl plan.Plan) {
		if pl.Target.IP != "" {
			named[pl.Target.IP] = true
		}
	}
	add(p)
	l, ok := r.e.d.Store.(planLister)
	if !ok {
		return named, nil
	}
	plans, err := l.ListPlans()
	if err != nil {
		return nil, err
	}
	for _, sp := range plans {
		add(sp.Plan)
	}
	records, err := l.ListRecords()
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, rec := range records {
		if rec.Outcome.Status == store.StatusRunning {
			running[rec.ID] = true
			add(rec.Plan)
		}
	}
	batches, err := l.ListBatches()
	if err != nil {
		return nil, err
	}
	for _, b := range batches {
		for _, en := range b.Entries {
			switch {
			case en.State == store.BatchWaiting && !b.Cancelled:
				add(en.Plan)
			case en.State == store.BatchStarted && running[en.MoveID]:
				add(en.Plan)
			}
		}
	}
	return named, nil
}

// reserveWorkerIP gives the worker an address of its own before the worker exists, taken from the top of the subnet's
// range and never one that other work names. Without it VPC gives the worker the first free address of the subnet,
// which can be the address another move keeps; that move is then refused for as long as the conversion runs (#320).
// A move that resumes finds the reservation in the ledger or in VPC and makes no second one.
func (r *run) reserveWorkerIP(p plan.Plan) error {
	if id, ok := r.ledgerID("reserved-ip", r.workerIPName()); ok && id != "" {
		return nil
	}
	d := r.e.d
	pl := r.workerSubnetPlacement(p)
	workerIPMu.Lock()
	defer workerIPMu.Unlock()
	if id, found, err := d.VPC.FindReservedIP(r.ctx, pl, r.workerIPName()); err != nil {
		return err
	} else if found {
		return r.led.Created("reserved-ip", r.workerIPName(), id)
	}
	named, err := r.namedAddresses(p)
	if err != nil {
		return err
	}
	addrs, err := d.VPC.SubnetAddresses(r.ctx, p.Target.VPC, pl.Subnet)
	if err != nil {
		return err
	}
	ip, ok := vpc.FreeAddressFromTop(addrs, named)
	if !ok {
		return help.Errorf("worker-ip-none-free", pl.Subnet, addrs.CIDR)
	}
	_, err = r.led.Create(r.ctx, "reserved-ip", r.workerIPName(), "the worker's address, chosen so that no planned move needs it, released with the worker", func() (string, error) {
		return r.create(d.Timeouts.IPCreate, func(ctx context.Context) (string, error) {
			return d.VPC.ReserveIP(ctx, pl, r.workerIPName(), ip)
		})
	})
	return err
}

// releaseWorkerIP deletes the worker's reserved IP once the worker is gone. A failure is left to the tidy-up, which
// finds the entry open and tries again.
func (r *run) releaseWorkerIP(p plan.Plan) {
	id, ok := r.ledgerID("reserved-ip", r.workerIPName())
	if !ok || id == "" {
		return
	}
	if err := r.e.d.VPC.DeleteReservedIP(r.ctx, r.workerSubnetPlacement(p), id); err == nil {
		_ = r.led.Mark("reserved-ip", r.workerIPName(), store.EntryDeleted, "deleted with the worker")
	}
}
