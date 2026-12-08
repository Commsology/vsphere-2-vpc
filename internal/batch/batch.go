// Package batch holds a batch of moves: the file or request that names the VMs to move, their waves and their own
// values, and the check that refuses the whole batch, with every reason, before any VM starts (spec section 14).
package batch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// Batch is the file or request: an optional mapping for every entry, the mode entries take when they name none, and
// the entries.
type Batch struct {
	Mapping string `yaml:"mapping,omitempty" json:"mapping,omitempty"`
	Mode    string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// SourceName names the source of every VM entry that names none, as Mapping does; OVA entries ignore it.
	SourceName string  `yaml:"sourceName,omitempty" json:"sourceName,omitempty"`
	VMs        []Entry `yaml:"vms" json:"vms"`
}

// Entry is one move of the batch. Either VM, with the values of moves.ProposeRequest that the entry sets, or Plan,
// the path of a plan file (the command line only) that is used as it is. Wave is 1 when empty; Mode is the batch's
// mode, then cold, when empty.
type Entry struct {
	VM   string `yaml:"vm,omitempty" json:"vm,omitempty"`
	Plan string `yaml:"plan,omitempty" json:"plan,omitempty"`
	Wave int    `yaml:"wave,omitempty" json:"wave,omitempty"`
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`

	Subnet               string   `yaml:"subnet,omitempty" json:"subnet,omitempty"`
	IP                   string   `yaml:"ip,omitempty" json:"ip,omitempty"`
	Region               string   `yaml:"region,omitempty" json:"region,omitempty"`
	Name                 string   `yaml:"name,omitempty" json:"name,omitempty"`
	Profile              string   `yaml:"profile,omitempty" json:"profile,omitempty"`
	StockImage           string   `yaml:"stockImage,omitempty" json:"stockImage,omitempty"`
	WorkerImage          string   `yaml:"workerImage,omitempty" json:"workerImage,omitempty"`
	WorkerPrebuilt       bool     `yaml:"workerPrebuilt,omitempty" json:"workerPrebuilt,omitempty"`
	WorkerProfile        string   `yaml:"workerProfile,omitempty" json:"workerProfile,omitempty"`
	SSHKey               string   `yaml:"sshKey,omitempty" json:"sshKey,omitempty"`
	WorkerBootGB         int      `yaml:"workerBootGB,omitempty" json:"workerBootGB,omitempty"`
	Tags                 []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	SecurityGroups       []string `yaml:"securityGroups,omitempty" json:"securityGroups,omitempty"`
	WorkerSecurityGroups []string `yaml:"workerSecurityGroups,omitempty" json:"workerSecurityGroups,omitempty"`
	Source               string   `yaml:"source,omitempty" json:"source,omitempty"`
	RestorePoint         string   `yaml:"restorePoint,omitempty" json:"restorePoint,omitempty"`
	BootDisk             string   `yaml:"bootDisk,omitempty" json:"bootDisk,omitempty"`
	MalwareReason        string   `yaml:"malwareReason,omitempty" json:"malwareReason,omitempty"`
	Licence              string   `yaml:"licence,omitempty" json:"licence,omitempty"`
	AcceptDoubleCharge   bool     `yaml:"acceptDoubleCharge,omitempty" json:"acceptDoubleCharge,omitempty"`
	Firmware             string   `yaml:"firmware,omitempty" json:"firmware,omitempty"`
	// BitLockerAfterMove is keep or suspend (issue #314); the entry's disk keys come from its plan file or are given on a
	// plan page.
	BitLockerAfterMove string `yaml:"bitlockerAfterMove,omitempty" json:"bitlockerAfterMove,omitempty"`
	// DiskKeys says where the move reads each encrypted disk's key, as in a plan; a reference, never a key.
	DiskKeys []plan.DiskKey `yaml:"diskKeys,omitempty" json:"diskKeys,omitempty"`
	// Namespace is the namespace of the VM of an OpenShift Virtualization entry, which VM names.
	Namespace string `yaml:"namespace,omitempty" json:"namespace,omitempty"`
	// StopSource and AllowTurnOff are the stop choices of the entry's plan: StopSource for Hyper-V and OpenShift
	// Virtualization, AllowTurnOff for Hyper-V.
	StopSource   bool `yaml:"stopSource,omitempty" json:"stopSource,omitempty"`
	AllowTurnOff bool `yaml:"allowTurnOff,omitempty" json:"allowTurnOff,omitempty"`
	// Mapping, when set, replaces the batch's mapping for this entry.
	Mapping string `yaml:"mapping,omitempty" json:"mapping,omitempty"`
	// SourceName names the source the VM is read from, of the kind Source says; when empty, the batch's, then the default
	// of the kind. An OVA entry ignores it.
	SourceName string `yaml:"sourceName,omitempty" json:"sourceName,omitempty"`
}

func invalid(format string, args ...any) error {
	return help.Errorf("batch-invalid", fmt.Sprintf(format, args...))
}

// label is what a reason calls the entry: the VM, or the plan file.
func (e Entry) label() string {
	if e.VM != "" {
		return e.VM
	}
	return e.Plan
}

// request is what the entry asks the proposal for; the batch's mapping and source apply when the entry names none. An OVA
// entry names no source.
func (e Entry) request(batchMapping, batchSource string) moves.ProposeRequest {
	r := moves.ProposeRequest{
		VM: e.VM, Subnet: e.Subnet, IP: e.IP, Region: e.Region, Name: e.Name, Profile: e.Profile,
		StockImage: e.StockImage, WorkerImage: e.WorkerImage, WorkerPrebuilt: e.WorkerPrebuilt,
		WorkerProfile: e.WorkerProfile, SSHKey: e.SSHKey, WorkerBootGB: e.WorkerBootGB, Warm: e.Mode == plan.ModeWarm,
		Tags: e.Tags, SecurityGroups: e.SecurityGroups, WorkerSecurityGroups: e.WorkerSecurityGroups,
		Source: e.Source, RestorePoint: e.RestorePoint, BootDisk: e.BootDisk, MalwareReason: e.MalwareReason,
		DiskKeys: e.DiskKeys, Licence: e.Licence, BitLockerAfterMove: e.BitLockerAfterMove, AcceptDoubleCharge: e.AcceptDoubleCharge, Firmware: e.Firmware, Namespace: e.Namespace, StopSource: e.StopSource, AllowTurnOff: e.AllowTurnOff, Mapping: e.Mapping,
	}
	if r.Mapping == "" {
		r.Mapping = batchMapping
	}
	r.SourceName = e.SourceName
	if r.SourceName == "" {
		r.SourceName = batchSource
	}
	if r.Source == plan.SourceOVA {
		r.SourceName = ""
	}
	return r
}

// Parse reads a batch as YAML or JSON (JSON is YAML), refusing fields it does not know, and fills each entry's wave
// and mode.
func Parse(b []byte) (Batch, error) {
	var out Batch
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		return Batch{}, invalid("%v", err)
	}
	return out.Normalise()
}

// Normalise checks a batch and gives each entry its wave and mode.
func (b Batch) Normalise() (Batch, error) {
	if b.Mode != "" && b.Mode != plan.ModeCold && b.Mode != plan.ModeWarm {
		return Batch{}, invalid("the batch's mode %q must be cold or warm", b.Mode)
	}
	if len(b.VMs) == 0 {
		return Batch{}, invalid("the batch names no VMs; list them under vms")
	}
	out := b
	out.VMs = make([]Entry, len(b.VMs))
	for i, e := range b.VMs {
		n := i + 1
		switch {
		case e.VM == "" && e.Plan == "":
			return Batch{}, invalid("entry %d names neither a vm nor a plan", n)
		case e.VM != "" && e.Plan != "":
			return Batch{}, invalid("entry %d (%s) names both a vm and a plan; use one", n, e.VM)
		}
		if e.Plan != "" && !reflect.DeepEqual(e, Entry{Plan: e.Plan, Wave: e.Wave}) {
			return Batch{}, invalid("entry %d (%s) names a plan, which is used as it is; set only its wave", n, e.Plan)
		}
		if e.Wave < 0 {
			return Batch{}, invalid("entry %d (%s) has wave %d; waves count from 1", n, e.label(), e.Wave)
		}
		if e.Wave == 0 {
			e.Wave = 1
		}
		if e.Mode != "" && e.Mode != plan.ModeCold && e.Mode != plan.ModeWarm {
			return Batch{}, invalid("entry %d (%s) has mode %q; it must be cold or warm", n, e.label(), e.Mode)
		}
		if e.Plan == "" && e.Mode == "" {
			e.Mode = b.Mode
			if e.Mode == "" {
				e.Mode = plan.ModeCold
			}
		}
		out.VMs[i] = e
	}
	return out, nil
}

// Deps are what the check needs from the helper: moves.Deps.
type Deps interface {
	Propose(ctx context.Context, req moves.ProposeRequest) (plan.Plan, []help.Message, error)
	CheckPlan(ctx context.Context, p plan.Plan) ([]help.Message, error)
	// SourceOf is the source a plan means, for the batch to keep with the entry.
	SourceOf(p plan.Plan) (*store.SourceRef, error)
	// SourceSet is the one snapshot of the sources the whole check uses, for the limits; nil when none is held.
	SourceSet() *sources.Set
}

// Checked is an entry that passed, with the plan it will run and the plan's warnings. Entry.Mode is the mode of the
// plan.
type Checked struct {
	Entry    Entry
	Plan     plan.Plan
	Warnings []help.Message
	// SourceName is the source the plan was checked against, kept so that every wave starts the plan on it; empty for an
	// OVA plan and a kind with no source configured.
	SourceName string
}

// Check proposes each entry (or reads its plan file with readPlan) and runs the plan check a single move gets, then
// checks the batch as a whole against itself and against the running moves. Anything refused comes back as one
// help.Refusals holding every reason, each naming its entry; nothing is refused halfway. Only a failure that has no
// code, such as a cancelled context, stops the check and is returned as it is.
//
// Before any entry is proposed, the sources the entries name are checked with reach (spec 3.4), so an entry whose
// source does not answer is refused with that reason and nothing waits on that source. A nil reach checks nothing.
func Check(ctx context.Context, d Deps, b Batch, running []moves.RunningMove, readPlan func(path string) (plan.Plan, error), reach *sources.Checker) ([]Checked, error) {
	b, err := b.Normalise()
	if err != nil {
		return nil, err
	}
	down := unreachable(ctx, d.SourceSet(), b, readPlan, reach)
	var reasons help.Refusals
	ok := make([]Checked, 0, len(b.VMs))
	index := make([]int, 0, len(b.VMs)) // the entry number of each passed entry
	var moving []moves.RunningMove      // each passed entry as the limits see it, with its source
	for i, e := range b.VMs {
		if why, ok := down[i]; ok {
			reasons = append(reasons, help.New("batch-entry-refused", i+1, e.label(), why))
			continue
		}
		p, warnings, err := checkEntry(ctx, d, b, e, readPlan)
		var src *store.SourceRef
		if err == nil {
			src, err = d.SourceOf(p)
		}
		if err != nil {
			var r help.Refusals
			switch {
			case errors.As(err, &r):
				for _, m := range r {
					reasons = append(reasons, help.New("batch-entry-refused", i+1, e.label(), m.Message))
				}
			case help.CodeOf(err) != "":
				reasons = append(reasons, help.New("batch-entry-refused", i+1, e.label(), err.Error()))
			default:
				return nil, err
			}
			continue
		}
		e.Mode = p.Mode
		c := Checked{Entry: e, Plan: p, Warnings: warnings}
		if src != nil {
			c.SourceName = src.Name
		}
		ok = append(ok, c)
		index = append(index, i+1)
		moving = append(moving, moves.RunningMove{Plan: p, Source: src})
	}
	for i, c := range ok {
		if c.Plan.IsClassic() {
			reasons = append(reasons, help.New("batch-entry-refused", index[i], c.Entry.label(), help.Text("batch-classic-not-supported")))
		}
	}
	set := d.SourceSet()
	for i, c := range ok {
		for _, r := range running {
			// only the running move holding this entry's VM or server is refused here; the NFC and Veeam counts are
			// checked below for the whole first wave
			err := moves.CheckFit(set, moving[i], []moves.RunningMove{{ID: r.ID, Plan: r.Plan, Source: r.Source}})
			if code := help.CodeOf(err); code == "move-target-in-use" || code == "move-vm-in-use" || code == "bm-reuse-in-use" {
				reasons = append(reasons, help.New("batch-entry-refused", index[i], c.Entry.label(), err.Error()))
				break
			}
		}
	}
	reasons = append(reasons, wholeChecks(set, ok, moving, index)...)
	room, err := bareMetalRoom(ctx, d, ok)
	if err != nil {
		return nil, err
	}
	reasons = append(reasons, room...)
	var wave []moves.RunningMove
	for i, c := range ok {
		if c.Entry.Wave == 1 {
			wave = append(wave, moving[i])
		}
	}
	for _, err := range moves.CheckWave(set, wave, running) {
		reasons = append(reasons, help.FromError(err))
	}
	if len(reasons) > 0 {
		return nil, reasons
	}
	return ok, nil
}

// unreachable is why each entry whose source does not answer is refused, by entry index. The sources the entries name are
// checked together, once, through reach, which keeps each result for sources.ReachTTL. An entry whose source cannot be
// chosen here is left to the proposal, which gives the reason.
func unreachable(ctx context.Context, set *sources.Set, b Batch, readPlan func(string) (plan.Plan, error), reach *sources.Checker) map[int]string {
	if reach == nil || set == nil {
		return nil
	}
	named := map[int]sources.Source{}
	var srcs []sources.Source
	seen := map[string]bool{}
	for i, e := range b.VMs {
		src, ok := entrySource(set, b, e, readPlan)
		if !ok {
			continue
		}
		named[i] = src
		if !seen[src.Name] {
			seen[src.Name] = true
			srcs = append(srcs, src)
		}
	}
	if len(srcs) == 0 {
		return nil
	}
	status := reach.Status(ctx, srcs)
	down := map[int]string{}
	for i, src := range named {
		if r, ok := status[src.Name]; ok && !r.Reachable {
			down[i] = help.Errorf("source-unreachable", src.Name, r.Problem).Error()
		}
	}
	return down
}

// entrySource is the source an entry means in set, chosen as its proposal or plan check would choose it, without
// connecting to anything.
func entrySource(set *sources.Set, b Batch, e Entry, readPlan func(string) (plan.Plan, error)) (sources.Source, bool) {
	var (
		kind              sources.Kind
		name, vcenterAddr string
		ok                bool
	)
	if e.Plan != "" {
		p, err := readPlan(e.Plan)
		if err != nil {
			return sources.Source{}, false
		}
		if kind, ok = sources.KindOfPlan(p.SourceKind()); !ok {
			return sources.Source{}, false
		}
		name = p.SourceName
		if kind == sources.VCenter {
			vcenterAddr = p.VM.VCenter
		}
	} else {
		req := e.request(b.Mapping, b.SourceName)
		if kind, ok = sources.KindOfPlan(req.Source); !ok {
			return sources.Source{}, false
		}
		name = req.SourceName
	}
	src, err := set.Resolve(kind, name, vcenterAddr)
	return src, err == nil
}

func checkEntry(ctx context.Context, d Deps, b Batch, e Entry, readPlan func(string) (plan.Plan, error)) (plan.Plan, []help.Message, error) {
	if e.Plan != "" {
		p, err := readPlan(e.Plan)
		if err != nil {
			return plan.Plan{}, nil, err
		}
		w, err := d.CheckPlan(ctx, p)
		return p, w, err
	}
	return d.Propose(ctx, e.request(b.Mapping, b.SourceName))
}

// roomCounter is the part of Deps that counts how many more bare metal servers the account can have in a region:
// moves.Deps.BareMetalRoom.
type roomCounter interface {
	BareMetalRoom(ctx context.Context, region string) (int, error)
}

// bareMetalRoom refuses a batch whose bare metal entries, in every wave, do not fit the account's room for bare metal
// servers in their region together, so no entry starts when the last could not (spec 3.10). Each entry's own check
// already counted it alone.
func bareMetalRoom(ctx context.Context, d Deps, ok []Checked) (help.Refusals, error) {
	count := map[string]int{}
	var regions []string
	for _, c := range ok {
		if r := c.Plan.Target.Region; c.Plan.Target.IsBareMetal() && !c.Plan.Target.ReusesServer() {
			if count[r] == 0 {
				regions = append(regions, r)
			}
			count[r]++
		}
	}
	if len(regions) == 0 {
		return nil, nil
	}
	rc, has := d.(roomCounter)
	if !has {
		return help.Refusals{help.New("bm-not-available")}, nil
	}
	var out help.Refusals
	for _, r := range regions {
		room, err := rc.BareMetalRoom(ctx, r)
		switch {
		case err != nil && help.CodeOf(err) == "":
			return nil, err
		case err != nil:
			out = append(out, help.FromError(err))
		case count[r] > room:
			out = append(out, help.New("batch-bm-over-limit", count[r], r, max(room, 0), moves.BareMetalLimit))
		}
	}
	return out, nil
}

// wholeChecks refuses two entries that move the same VM from the same source address, or would make the same server or
// take the same address.
func wholeChecks(set *sources.Set, ok []Checked, moving []moves.RunningMove, index []int) help.Refusals {
	var r help.Refusals
	for i := range ok {
		for j := i + 1; j < len(ok); j++ {
			a, b := ok[i], ok[j]
			if moves.SameMachine(set, moving[i], moving[j]) {
				r = append(r, help.New("batch-duplicate-vm", index[i], a.Entry.label(), index[j], b.Entry.label()))
			}
			if server := a.Plan.Target.ReusedServer(); server != "" && server == b.Plan.Target.ReusedServer() && a.Plan.Target.Region == b.Plan.Target.Region {
				r = append(r, help.New("batch-duplicate-target", index[i], a.Entry.label(), index[j], b.Entry.label(), "the existing bare metal server "+server, a.Plan.Target.VPC))
			}
			if moves.SameTarget(a.Plan.Target, b.Plan.Target) {
				what := fmt.Sprintf("the server name %s", a.Plan.Target.Name)
				if a.Plan.Target.Name != b.Plan.Target.Name {
					what = fmt.Sprintf("the address %s in subnet %s", a.Plan.Target.IP, a.Plan.Target.Subnet)
				}
				r = append(r, help.New("batch-duplicate-target", index[i], a.Entry.label(), index[j], b.Entry.label(), what, a.Plan.Target.VPC))
			}
		}
	}
	return r
}
