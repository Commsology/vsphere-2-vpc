// Copied from veeam-vpc-restore@14e0e58 internal/engine/fakes_test.go; changed: the fake VBR and the iSCSI worker replaced by a fake vSphere source and a reader-and-in-place worker; the fake VPC is kept.

package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const gib = int64(1) << 30

// world holds every fake and the shared call log, so tests can check order.
type world struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]error // call name -> error to return
	block map[string]chan struct{}
	st    *store.FileStore

	vpc        *fakeVPC
	source     *fakeSource
	worker     *fakeWorker
	probeErr   error
	console    string
	consoleErr error
	// answerAfterTypes, when above 0, makes the probe fail until the fake VPC has been asked to type that many times
	answerAfterTypes int
	// silentProbes is how many probes fail before the server answers, whatever is typed
	silentProbes int
	noTargetIP   bool
	// probeClock, when set, is the confirm step's clock and moves on a fixed step at every probe, so the confirm step's boot
	// limit and retype wait pass by the number of probes made and not by how fast the machine runs them
	probeClock *fakeClock
}

// probeStep is how far a probe moves probeClock; the confirm step's Boot limit in newWorld is ten of these.
const probeStep = 5 * time.Millisecond

func (w *world) log(call string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
	if ch := w.block[call]; ch != nil {
		w.mu.Unlock()
		<-ch
		w.mu.Lock()
	}
	err := w.fail[call]
	delete(w.fail, call) // an injected failure happens once, so the tidy-up can retry the call
	return err
}

func (w *world) injected(call string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fail[call]
}

func (w *world) index(call string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, c := range w.calls {
		if c == call {
			return i
		}
	}
	return -1
}

func (w *world) count(prefix string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// ---- fake VPC ----

type fvol struct {
	id, name string
	capGB    int
	attached map[string]string // instance id -> attachment id
	autoDel  bool
	// what VPC reports; status is available when empty
	profile      string
	iops, bwMbps int
	status       string
}

type finst struct {
	id, name, ip, kind string
	boot               string   // volume id
	data               []string // volume ids
}

// frip is a reserved IP in the fake subnet. bound is the name of the server it is bound to, empty when unbound.
type frip struct {
	id, name, addr, bound string
	autoDelete            bool
}

type fakeVPC struct {
	w  *world
	mu sync.Mutex
	// typed is what TypeAtVNC was asked to type, as "<server id>|<text>"; typeErrs are its answers
	typed    []string
	typeErrs []error
	n        int
	insts    map[string]*finst
	vols     map[string]*fvol
	keys     map[string]string // id -> name
	// keys made by a call whose context was cancelled: VPC made them, the call answered with the context error, and
	// the key list does not show them yet
	unlisted map[string]bool
	rips     map[string]*frip  // reserved IPs by id
	onCreate func(call string) // called after the call is logged, before it acts
	// WaitRunning ends with the context's error once the context is cancelled, as the real wait does
	waitHonoursCancel bool
	// calls named here never answer: they end with the context, or fail after ten seconds
	hang map[string]bool
	// what FindKeyType says about every key name: missing when keyMissing, otherwise keyKind (rsa when empty)
	keyMissing bool
	keyKind    string
	// what FindImage says about an image by name: "available" and found unless it is listed here, where "missing" is not found
	imageStatus map[string]string
	// the security groups FindSecurityGroup does not find; every other name is found
	missingSG map[string]bool
	// the inbound port rules OpenPort made, and the rules that were there before it (the same port from the same address)
	ports      []*fport
	portBefore bool
	// the security group lists OpenPort was asked to use, one entry per call
	portGroups [][]string
	// what SubnetAddresses says about the plan's subnet: 10.0.0.0/24 with nothing reserved when empty
	subnet vpc.SubnetAddresses
	// what ImageOS says about every image: "Windows Server windows-server-2022-amd64" when empty
	imageOS string
	// what ImageMinimumGB says about an image by name: 0 unless listed here
	imageMin map[string]int
	// the last worker asked for, and what InstanceProfileBandwidth says (8000 when zero)
	workerSpec vpc.WorkerSpec
	workerIP   string // the address the last worker was given
	// hideReserved makes SubnetAddresses leave out the reserved IPs that the fake holds, as a listing that lags would
	hideReserved bool
	stockSpec    vpc.StockSpec
	targetSpec   vpc.TargetSpec
	// SetVolumeProfile refuses the volume with this name
	refuseProfileFor string
	profileBW        int
	// parallel tests: every worker gets its own address, and a fakeWorker with an address looks at its own worker only
	uniqueWorkerIPs bool
	workers         int
	// tagging: every Tag call, the name behind every CRN handed out, and an error to give Tag
	tagCalls []tagCall
	crnNames map[string]string
	tagErr   error
}

func (f *fakeVPC) SubnetAddresses(ctx context.Context, vpcName, subnet string) (vpc.SubnetAddresses, error) {
	if err := f.w.log("SubnetAddresses:" + subnet); err != nil {
		return vpc.SubnetAddresses{}, err
	}
	sa := vpc.SubnetAddresses{Name: subnet, CIDR: "10.0.0.0/24"}
	if f.subnet.CIDR != "" {
		sa = f.subnet
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sa.Reserved = append([]vpc.ReservedIP(nil), sa.Reserved...)
	for _, r := range f.rips {
		if f.hideReserved {
			break
		}
		sa.Reserved = append(sa.Reserved, vpc.ReservedIP{Address: r.addr, Name: r.name})
	}
	return sa, nil
}

func (f *fakeVPC) FindImage(ctx context.Context, image string) (string, bool, error) {
	if err := f.w.log("FindImage:" + image); err != nil {
		return "", false, err
	}
	switch st := f.imageStatus[image]; st {
	case "":
		return "available", true, nil
	case "missing":
		return "", false, nil
	default:
		return st, true, nil
	}
}

func (f *fakeVPC) ImageOS(ctx context.Context, image string) (string, error) {
	f.w.log("ImageOS:" + image)
	if f.imageOS != "" {
		return f.imageOS, nil
	}
	return "Windows Server windows-server-2022-amd64", nil
}

func (f *fakeVPC) ImageMinimumGB(ctx context.Context, image string) (int, error) {
	f.w.log("ImageMinimumGB:" + image)
	return f.imageMin[image], nil
}

func (f *fakeVPC) FindKeyType(ctx context.Context, name string) (string, bool, error) {
	f.w.log("FindKeyType:" + name)
	if f.keyMissing {
		return "", false, nil
	}
	if f.keyKind != "" {
		return f.keyKind, true, nil
	}
	return "rsa", true, nil
}

func (f *fakeVPC) next(prefix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return fmt.Sprintf("%s-%04d", prefix, f.n)
}

func (f *fakeVPC) CreateKey(ctx context.Context, p vpc.Placement, name, pub string) (string, error) {
	if f.onCreate != nil {
		f.onCreate("CreateKey")
	}
	if err := f.w.log("CreateKey"); err != nil {
		return "", err
	}
	id := f.next("key")
	f.mu.Lock()
	f.keys[id] = name
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		f.mu.Lock()
		f.unlisted[id] = true
		f.mu.Unlock()
		return "", err
	}
	return id, nil
}

// lose is what a create call does when its context ended while VPC was making the resource: VPC made it, the call
// answers with the context error, and the listing does not show the resource yet.
func (f *fakeVPC) lose(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loseLocked(ctx, id)
}

func (f *fakeVPC) loseLocked(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		f.unlisted[id] = true
		return err
	}
	return nil
}

func (f *fakeVPC) DeleteKey(ctx context.Context, id string) error {
	if err := f.w.log("DeleteKey"); err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.keys, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeVPC) FindKey(ctx context.Context, name string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, n := range f.keys {
		if n == name && !f.unlisted[id] {
			return id, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeVPC) addVol(name string, capGB int, auto bool) *fvol {
	v := &fvol{id: f.next("vol"), name: name, capGB: capGB, attached: map[string]string{}, autoDel: auto, profile: "general-purpose", iops: 3000, bwMbps: 393}
	f.mu.Lock()
	f.vols[v.id] = v
	f.mu.Unlock()
	return v
}

func (f *fakeVPC) CreateStockInstance(ctx context.Context, s vpc.StockSpec) (vpc.Instance, error) {
	if f.onCreate != nil {
		f.onCreate("CreateStockInstance")
	}
	if err := f.w.log("CreateStockInstance"); err != nil {
		return vpc.Instance{}, err
	}
	f.mu.Lock()
	f.stockSpec = s
	f.mu.Unlock()
	in := &finst{id: f.next("inst"), name: s.Name, ip: "10.0.0.50", kind: "stock"}
	b := f.addVol(s.Boot.Name, s.Boot.CapacityGB, false)
	f.setSpec(b, s.Boot)
	in.boot = b.id
	for _, d := range s.Data {
		dv := f.addVol(d.Name, d.CapacityGB, false)
		f.setSpec(dv, d)
		in.data = append(in.data, dv.id)
	}
	f.mu.Lock()
	f.insts[in.id] = in
	f.mu.Unlock()
	if err := f.lose(ctx, in.id); err != nil {
		return vpc.Instance{}, err
	}
	// the real create call answers before the volumes have ids (seen in the B-16 proving run)
	out := f.toInstance(in)
	out.BootVolume.ID, out.BootVolume.CRN = "", ""
	for i := range out.DataVolumes {
		out.DataVolumes[i].ID, out.DataVolumes[i].CRN = "", ""
	}
	return out, nil
}

func (f *fakeVPC) setSpec(v *fvol, s vpc.VolumeSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v.profile = s.Profile
	if s.IOPS > 0 {
		v.iops = s.IOPS
	}
	if s.BandwidthMbps > 0 {
		v.bwMbps = s.BandwidthMbps
	}
}

func (f *fakeVPC) CreateWorker(ctx context.Context, s vpc.WorkerSpec) (vpc.Instance, error) {
	if f.onCreate != nil {
		f.onCreate("CreateWorker")
	}
	if err := f.w.log("CreateWorker"); err != nil {
		return vpc.Instance{}, err
	}
	if f.hang["CreateWorker"] {
		select {
		case <-ctx.Done():
			return vpc.Instance{}, ctx.Err()
		case <-time.After(10 * time.Second):
			return vpc.Instance{}, errors.New("the call was never bounded")
		}
	}
	f.mu.Lock()
	f.workerSpec = s
	f.mu.Unlock()
	ip := "10.0.0.20"
	if f.uniqueWorkerIPs {
		f.mu.Lock()
		f.workers++
		ip = fmt.Sprintf("10.0.1.%d", f.workers)
		f.mu.Unlock()
	}
	f.mu.Lock()
	for taken := true; taken; {
		taken = false
		for _, r := range f.rips {
			if r.addr == ip {
				ip, taken = "10.0.0."+fmt.Sprint(atoi(ip[len("10.0.0."):])+1), true
			}
		}
	}
	if id := s.Placement.ReservedIPID; id != "" {
		r := f.rips[id]
		if r == nil || r.bound != "" {
			f.mu.Unlock()
			return vpc.Instance{}, fmt.Errorf("reserved IP %s is missing or already bound", id)
		}
		r.bound, ip = s.Name, r.addr
	}
	f.mu.Unlock()
	f.workerIP = ip
	in := &finst{id: f.next("inst"), name: s.Name, ip: ip, kind: "worker"}
	in.boot = f.addVol(s.Name+"-boot", s.BootGB, true).id
	if s.ScratchGB > 0 {
		in.data = append(in.data, f.addVol(s.Name+"-scratch", s.ScratchGB, true).id)
	}
	f.mu.Lock()
	f.insts[in.id] = in
	f.mu.Unlock()
	if err := f.lose(ctx, in.id); err != nil {
		return vpc.Instance{}, err
	}
	return f.toInstance(in), nil
}

func (f *fakeVPC) CreateTarget(ctx context.Context, s vpc.TargetSpec) (vpc.Instance, error) {
	if f.onCreate != nil {
		f.onCreate("CreateTarget")
	}
	if err := f.w.log("CreateTarget"); err != nil {
		return vpc.Instance{}, err
	}
	f.mu.Lock()
	f.targetSpec = s
	for _, other := range f.insts {
		if other.name == s.Name {
			f.mu.Unlock()
			return vpc.Instance{}, fmt.Errorf("a server named %s already exists in the VPC", s.Name)
		}
	}
	f.mu.Unlock()
	in := &finst{id: f.next("inst"), name: s.Name, ip: "10.0.0.77", kind: "target", boot: s.BootVolumeID, data: s.DataVolumeIDs}
	f.mu.Lock()
	if id := s.Placement.ReservedIPID; id != "" {
		r := f.rips[id]
		if r == nil || r.bound != "" {
			f.mu.Unlock()
			return vpc.Instance{}, fmt.Errorf("reserved IP %s is missing or already bound", id)
		}
		r.bound, in.ip = s.Name, r.addr
	}
	for _, id := range append([]string{s.BootVolumeID}, s.DataVolumeIDs...) {
		v := f.vols[id]
		if v == nil || len(v.attached) > 0 {
			f.mu.Unlock()
			return vpc.Instance{}, fmt.Errorf("volume %s in use", id)
		}
		v.autoDel = true
	}
	f.insts[in.id] = in
	f.mu.Unlock()
	if err := f.lose(ctx, in.id); err != nil {
		return vpc.Instance{}, err
	}
	// the real create call answers with the address 0.0.0.0 until the server has one (B-16 proving run)
	out := f.toInstance(in)
	out.PrimaryIP = "0.0.0.0"
	return out, nil
}

func (f *fakeVPC) toInstance(in *finst) vpc.Instance {
	out := vpc.Instance{ID: in.id, Name: in.name, Status: "running", PrimaryIP: in.ip}
	f.mu.Lock()
	defer f.mu.Unlock()
	out.CRN = f.crnLocked("instance", in.id, in.name)
	if v := f.vols[in.boot]; v != nil {
		out.BootVolume = vpc.Volume{ID: v.id, Name: v.name, CRN: f.crnLocked("volume", v.id, v.name)}
	}
	for _, id := range in.data {
		out.DataVolumes = append(out.DataVolumes, vpc.Volume{ID: id, Name: f.vols[id].name, CRN: f.crnLocked("volume", id, f.vols[id].name)})
	}
	return out
}

func (f *fakeVPC) GetInstance(ctx context.Context, id string) (vpc.Instance, error) {
	f.mu.Lock()
	in := f.insts[id]
	f.mu.Unlock()
	if in == nil {
		return vpc.Instance{}, errors.New("not found")
	}
	out := f.toInstance(in)
	if f.w.noTargetIP && in.kind == "target" {
		out.PrimaryIP = "0.0.0.0"
	}
	return out, nil
}

func (f *fakeVPC) FindInstance(ctx context.Context, name string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, in := range f.insts {
		if in.name == name && !f.unlisted[id] {
			return id, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeVPC) WaitRunning(ctx context.Context, id string, t time.Duration) (vpc.Instance, error) {
	if err := f.w.log("WaitRunning"); err != nil {
		return vpc.Instance{}, err
	}
	if f.waitHonoursCancel && ctx.Err() != nil {
		return vpc.Instance{}, ctx.Err()
	}
	return f.GetInstance(ctx, id)
}

func (f *fakeVPC) StopInstance(ctx context.Context, id string, t time.Duration) error {
	f.mu.Lock()
	in := f.insts[id]
	f.mu.Unlock()
	kind := ""
	if in != nil {
		kind = in.kind
	}
	return f.w.log("StopInstance:" + kind)
}

func (f *fakeVPC) DeleteInstance(ctx context.Context, id string) error {
	f.mu.Lock()
	in := f.insts[id]
	f.mu.Unlock()
	if in != nil {
		f.w.log("DeleteInstance:" + in.kind)
	}
	if err := f.w.injected("DeleteInstance"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if in == nil {
		return nil
	}
	for _, vid := range append([]string{in.boot}, in.data...) {
		v := f.vols[vid]
		if v == nil {
			continue
		}
		delete(v.attached, id)
		if v.autoDel && in.kind != "stock" {
			delete(f.vols, vid)
		}
	}
	for _, v := range f.vols {
		delete(v.attached, id) // volumes attached later, such as the worker's targets
	}
	if in.kind == "worker" {
		for _, r := range f.rips {
			if r.bound == in.name && !r.autoDelete {
				r.bound = "" // a reserved IP is unbound when its server is deleted
			}
		}
	}
	delete(f.insts, id)
	return nil
}

func (f *fakeVPC) WaitInstanceGone(ctx context.Context, id string, t time.Duration) error { return nil }

func (f *fakeVPC) AttachVolume(ctx context.Context, instanceID, volumeID, name string) (string, error) {
	if f.onCreate != nil {
		f.onCreate("AttachVolume")
	}
	if err := f.w.log("AttachVolume"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[volumeID]
	if v == nil {
		return "", errors.New("no such volume")
	}
	f.n++
	att := fmt.Sprintf("02d7-%08x-aaaa-bbbb-cccccccccccc", f.n*7919)
	v.attached[instanceID] = att
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return att, nil
}

func (f *fakeVPC) DetachVolume(ctx context.Context, instanceID, attID string) error {
	if err := f.w.log("DetachVolume"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vols {
		if v.attached[instanceID] == attID {
			delete(v.attached, instanceID)
		}
	}
	return nil
}

func (f *fakeVPC) WaitVolumeFree(ctx context.Context, id string, t time.Duration) error { return nil }

func (f *fakeVPC) FindVolume(ctx context.Context, name string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, v := range f.vols {
		if v.name == name {
			return id, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeVPC) DeleteVolume(ctx context.Context, id string) error {
	f.w.log("DeleteVolume")
	f.mu.Lock()
	defer f.mu.Unlock()
	if v := f.vols[id]; v != nil && len(v.attached) > 0 {
		return errors.New("volume in use")
	}
	delete(f.vols, id)
	return nil
}

func (f *fakeVPC) volume(id string) (*fvol, error) {
	v := f.vols[id]
	if v == nil {
		return nil, fmt.Errorf("no volume %s", id)
	}
	return v, nil
}

func (f *fakeVPC) GetVolume(ctx context.Context, id string) (vpc.VolumeState, error) {
	if err := f.w.log("GetVolume"); err != nil {
		return vpc.VolumeState{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.volume(id)
	if err != nil {
		return vpc.VolumeState{}, err
	}
	st := v.status
	if st == "" {
		st = "available"
	}
	return vpc.VolumeState{Profile: v.profile, IOPS: v.iops, BandwidthMbps: v.bwMbps, Status: st, CapacityGB: v.capGB}, nil
}

// SetVolumeProfile follows VPC's rule that a tiered volume changes only while attached to a running server.
func (f *fakeVPC) SetVolumeProfile(ctx context.Context, id, profile string) error {
	if err := f.w.log("SetVolumeProfile:" + profile); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.volume(id)
	if err != nil {
		return err
	}
	if len(v.attached) == 0 {
		return errors.New("the volume must be attached to a running server to change its profile")
	}
	if f.refuseProfileFor != "" && v.name == f.refuseProfileFor {
		return errors.New("volume busy")
	}
	v.profile = profile
	if profile == "general-purpose" {
		v.iops = 3000
	}
	return nil
}

func (f *fakeVPC) SetVolumeIOPS(ctx context.Context, id string, iops int) error {
	if err := f.w.log("SetVolumeIOPS"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.volume(id)
	if err != nil {
		return err
	}
	v.iops = iops
	return nil
}

func (f *fakeVPC) SetVolumeBandwidth(ctx context.Context, id string, mbps int) error {
	if err := f.w.log("SetVolumeBandwidth"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.volume(id)
	if err != nil {
		return err
	}
	v.bwMbps = mbps
	return nil
}

// ExpandVolume grows the volume at once, as VPC does for an attached volume once the change is applied.
func (f *fakeVPC) ExpandVolume(ctx context.Context, id string, gb int) error {
	if err := f.w.log(fmt.Sprintf("ExpandVolume:%d", gb)); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.volume(id)
	if err != nil {
		return err
	}
	v.capGB = gb
	return nil
}

func (f *fakeVPC) WaitVolumeAvailable(ctx context.Context, id string, t time.Duration) error {
	return f.w.log("WaitVolumeAvailable")
}

func (f *fakeVPC) InstanceProfileBandwidth(ctx context.Context, profile string) (int, error) {
	if err := f.w.log("InstanceProfileBandwidth"); err != nil {
		return 0, err
	}
	if f.profileBW == 0 {
		return 8000, nil
	}
	return f.profileBW, nil
}

// TypeAtVNC records what it was asked to type, with the server's ID, and returns the next of typeErrs (the last one
// repeats); no entry means success.
func (f *fakeVPC) TypeAtVNC(ctx context.Context, id, text string) error {
	f.w.log("TypeAtVNC")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.typed = append(f.typed, id+"|"+text)
	if len(f.typeErrs) == 0 {
		return nil
	}
	i := len(f.typed) - 1
	if i >= len(f.typeErrs) {
		i = len(f.typeErrs) - 1
	}
	return f.typeErrs[i]
}

func (f *fakeVPC) typedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.typed)
}

func (f *fakeVPC) SerialConsole(ctx context.Context, id string, d time.Duration) (string, error) {
	f.w.log("SerialConsole")
	return f.w.console, f.w.consoleErr
}

// leftovers lists everything the fake VPC still holds, except the target server and its volumes.
func (f *fakeVPC) leftovers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keep := map[string]bool{}
	var out []string
	for _, in := range f.insts {
		if in.kind == "target" {
			keep[in.boot] = true
			for _, d := range in.data {
				keep[d] = true
			}
			continue
		}
		out = append(out, "instance "+in.name)
	}
	for id, v := range f.vols {
		if !keep[id] {
			out = append(out, "volume "+v.name)
		}
	}
	for _, n := range f.keys {
		out = append(out, "key "+n)
	}
	for _, r := range f.rips {
		if r.bound == "" {
			out = append(out, "reserved-ip "+r.name)
		}
	}
	for _, r := range f.ports {
		if r.open && r.made {
			out = append(out, fmt.Sprintf("port-rule %s:%d from %s", r.group, r.port, r.from))
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeVPC) target() *finst {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, in := range f.insts {
		if in.kind == "target" {
			return in
		}
	}
	return nil
}

// byName finds a volume by name, for tests that look at what VPC holds at the end.
func (f *fakeVPC) byName(name string) *fvol {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vols {
		if v.name == name {
			return v
		}
	}
	return nil
}

func atoi(s string) int {
	n := 0
	fmt.Sscan(s, &n)
	return n
}

func (f *fakeVPC) ReserveIP(ctx context.Context, p vpc.Placement, name, address string) (string, error) {
	if f.onCreate != nil {
		f.onCreate("ReserveIP")
	}
	if err := f.w.log("ReserveIP"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rips {
		if r.name == name && r.addr == address {
			return r.id, nil
		}
		if r.addr == address || r.name == name {
			return "", fmt.Errorf("address %s or name %s is already held by reserved IP %s", address, name, r.name)
		}
	}
	id := fmt.Sprintf("rip-%d", len(f.rips)+1)
	if f.rips == nil {
		f.rips = map[string]*frip{}
	}
	f.rips[id] = &frip{id: id, name: name, addr: address}
	if err := f.loseLocked(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

func (f *fakeVPC) FindReservedIP(ctx context.Context, p vpc.Placement, name string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rips {
		if r.name == name && !f.unlisted[r.id] {
			return r.id, true, nil
		}
	}
	return "", false, nil
}

func (f *fakeVPC) SetReservedIPAutoDelete(ctx context.Context, p vpc.Placement, id string, autoDelete bool) error {
	f.w.log("SetReservedIPAutoDelete")
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.rips[id]; r != nil {
		r.autoDelete = autoDelete
	}
	return nil
}

func (f *fakeVPC) DeleteReservedIP(ctx context.Context, p vpc.Placement, id string) error {
	f.w.log("DeleteReservedIP")
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rips, id)
	return nil
}

// reservedIPs lists the reserved IPs the fake subnet holds, as name=address.
func (f *fakeVPC) reservedIPs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rips {
		out = append(out, r.name+"="+r.addr)
	}
	sort.Strings(out)
	return out
}
