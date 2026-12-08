package moves

import (
	"sort"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// The limits v2vd keeps to when it starts moves.
const (
	// NFCPerDisk is how many NFC connections the reader opens to read one disk (spec section 9).
	NFCPerDisk = 8
	// NFCMax is the most NFC connections the running moves may hold on one vCenter, under its limit of about 52.
	NFCMax = 48
	// VBRMax is the most Veeam moves one VBR server feeds at once (P-11, B-110).
	VBRMax = 2
)

// RunningMove is a move whose record says it is running, or one about to start. Live says a process still holds it;
// only a live move holds NFC connections or feeds VBR. Source is the source the record keeps, or the source a move about
// to start was resolved to; nil for a record made before sources were named, an OVA move, and a kind with no source
// configured.
type RunningMove struct {
	ID     string
	Plan   plan.Plan
	Source *store.SourceRef
	Live   bool
}

// SameTarget says whether two moves would make a server of the same name in the same VPC, or take the same fixed
// address in the same subnet. The second would copy for hours and then fail when VPC refuses the name or address.
func SameTarget(a, b plan.Target) bool {
	if a.Region != b.Region || a.VPC != b.VPC {
		return false
	}
	return a.Name == b.Name || (b.IP != "" && a.IP == b.IP && a.Subnet == b.Subnet)
}

// SameVM says whether two plans name the same machine on their source: the same moref (vSphere), the same Veeam
// machine, the same Hyper-V VM on the same host, or the same OpenShift VM (namespace and name), or the same Classic server (kind and id). It does not compare the
// sources; SameMachine does. An OVA plan names no machine, so it is never the same as another plan: only its server
// name and address can clash.
func SameVM(a, b plan.Plan) bool {
	if a.SourceKind() == plan.SourceOVA || b.SourceKind() == plan.SourceOVA {
		return false
	}
	if a.IsClassic() || b.IsClassic() {
		return a.SourceKind() == b.SourceKind() && a.Classic != nil && b.Classic != nil && a.Classic.ID == b.Classic.ID
	}
	if a.SourceKind() == plan.SourceOCPV || b.SourceKind() == plan.SourceOCPV {
		return a.SourceKind() == b.SourceKind() && a.OCPV != nil && b.OCPV != nil && a.OCPV.Namespace == b.OCPV.Namespace && a.OCPV.VM == b.OCPV.VM
	}
	if a.SourceKind() == plan.SourceHyperV || b.SourceKind() == plan.SourceHyperV {
		return a.SourceKind() == b.SourceKind() && a.HyperV != nil && b.HyperV != nil && a.HyperV.Host == b.HyperV.Host && a.HyperV.VM == b.HyperV.VM
	}
	if a.SourceKind() == plan.SourceVeeam || b.SourceKind() == plan.SourceVeeam {
		return a.SourceKind() == b.SourceKind() && a.Backup != nil && b.Backup != nil && a.Backup.Machine == b.Backup.Machine
	}
	return a.VM.MoRef == b.VM.MoRef
}

// SameMachine says whether two moves move the same machine: the same source address and the same machine on it
// (SameVM). Two names for one address are one server, and the same moref on two vCenters is two VMs. set is the one
// snapshot of the sources the whole check uses; it may be nil.
func SameMachine(set *sources.Set, a, b RunningMove) bool {
	if !SameVM(a.Plan, b.Plan) {
		return false
	}
	ka, _ := serverOf(set, a)
	kb, _ := serverOf(set, b)
	return ka == kb
}

// serverOf is the server a move reads from, as the limits key it, and the source name a refusal gives. A move whose
// record keeps its source is keyed by that source's address. A record made before sources were named is keyed by its
// normalised vm.vcenter (vSphere) or by the default source of its kind, so it still counts; with no such source, all
// moves of the kind share one key, as they did before several sources.
func serverOf(set *sources.Set, m RunningMove) (key, name string) {
	if m.Source != nil {
		return m.Source.Address, m.Source.Name
	}
	k, ok := sources.KindOfPlan(m.Plan.SourceKind())
	if !ok {
		return "", ""
	}
	if k == sources.VCenter {
		addr := sources.NormalizeAddress(m.Plan.VM.VCenter)
		if set != nil {
			if src, err := set.Resolve(k, "", m.Plan.VM.VCenter); err == nil {
				return addr, src.Name
			}
		}
		return addr, addr
	}
	if set != nil {
		if src, ok := set.Default(k); ok {
			return src.Address, src.Name
		}
	}
	return string(k), string(k)
}

func nfcNeed(p plan.Plan) int { return NFCPerDisk * len(p.Disks) }

// usesNFC is whether a move of this plan reads a vSphere VM over NFC connections. A Veeam move reads a backup and an
// OVA move downloads a file; neither holds one.
func usesNFC(p plan.Plan) bool {
	return p.SourceKind() != plan.SourceVeeam && p.SourceKind() != plan.SourceOVA && p.SourceKind() != plan.SourceHyperV && p.SourceKind() != plan.SourceOCPV && !p.IsClassic()
}

func isVeeam(p plan.Plan) bool { return p.SourceKind() == plan.SourceVeeam }

// held is what the live running moves of one kind hold on the server key: NFC connections (vSphere) or moves (Veeam).
func held(set *sources.Set, key string, running []RunningMove, of func(plan.Plan) bool, weight func(plan.Plan) int) int {
	n := 0
	for _, r := range running {
		if r.Live && of(r.Plan) {
			if k, _ := serverOf(set, r); k == key {
				n += weight(r.Plan)
			}
		}
	}
	return n
}

func one(plan.Plan) int { return 1 }

// CheckFit says whether move m may start beside the running moves: none makes the same server or takes the same
// address, none moves the same machine from the same source, and the NFC connections of m's vCenter, or the Veeam moves
// of m's VBR server, stay within the limits. Each source address has limits of its own; a refusal names m's source. set
// is the one snapshot of the sources the whole check uses; it may be nil.
func CheckFit(set *sources.Set, m RunningMove, running []RunningMove) error {
	p := m.Plan
	for _, r := range running {
		o := r.Plan
		if SameTarget(o.Target, p.Target) {
			ip := o.Target.IP
			if ip == "" {
				ip = "(none)"
			}
			return help.Errorf("move-target-in-use", r.ID, o.Target.Name, ip)
		}
		if server := p.Target.ReusedServer(); server != "" && o.Target.ReusedServer() == server && o.Target.Region == p.Target.Region {
			return help.Errorf("bm-reuse-in-use", r.ID, server)
		}
		if SameMachine(set, r, m) {
			name := o.VM.Name
			if isVeeam(o) && o.Backup != nil {
				name = o.Backup.Machine
			}
			_, src := serverOf(set, r)
			return help.Errorf("move-vm-in-use", r.ID, name, src)
		}
	}
	key, src := serverOf(set, m)
	if isVeeam(p) {
		if n := held(set, key, running, isVeeam, one); n >= VBRMax {
			return help.Errorf("vbr-moves-at-limit", n, src)
		}
		return nil
	}
	if !usesNFC(p) {
		return nil
	}
	if need, h := nfcNeed(p), held(set, key, running, usesNFC, nfcNeed); h+need > NFCMax {
		return help.Errorf("nfc-connections-over-limit", need, src, h, NFCMax)
	}
	return nil
}

// CheckWave says whether the moves of a batch's first wave may all copy together beside the running moves. Each source
// address is checked on its own: it returns one error for each vCenter whose NFC connections would pass the limit, and
// one for each VBR server whose Veeam moves would, naming the source. set is the one snapshot of the sources the whole
// check uses; it may be nil.
func CheckWave(set *sources.Set, wave []RunningMove, running []RunningMove) []error {
	type server struct {
		name       string
		nfc, vbr   int
		hasVeeam   bool
		hasVCenter bool
	}
	servers := map[string]*server{}
	var keys []string
	for _, m := range wave {
		veeam, nfc := isVeeam(m.Plan), usesNFC(m.Plan)
		if !veeam && !nfc {
			continue
		}
		key, name := serverOf(set, m)
		s, ok := servers[key]
		if !ok {
			s = &server{name: name}
			servers[key] = s
			keys = append(keys, key)
		}
		if veeam {
			s.vbr++
			s.hasVeeam = true
		} else {
			s.nfc += nfcNeed(m.Plan)
			s.hasVCenter = true
		}
	}
	sort.Strings(keys)
	var errs []error
	for _, key := range keys {
		s := servers[key]
		if h := held(set, key, running, usesNFC, nfcNeed); s.hasVCenter && h+s.nfc > NFCMax {
			errs = append(errs, help.Errorf("batch-nfc-over-limit", s.nfc, s.name, h, NFCMax))
		}
	}
	for _, key := range keys {
		s := servers[key]
		if n := held(set, key, running, isVeeam, one); s.hasVeeam && n+s.vbr > VBRMax {
			errs = append(errs, help.Errorf("batch-vbr-over-limit", s.vbr, s.name, n, VBRMax))
		}
	}
	return errs
}
