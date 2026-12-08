package moves

import (
	"context"
	"encoding/pem"
	"errors"
	"io/fs"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const (
	londonSDK = "https://vc-london.example.com/sdk"
	parisSDK  = "https://vc-paris.example.com/sdk"
)

// testCA is a certificate as a source's caPem holds it.
var testCA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not parsed by these tests")}))

// twoVCenters is a sources file with two vCenters (London the default), a VBR server with its own certificate, two
// Hyper-V hosts and two OpenShift clusters, none of which has a default.
var twoVCenters = `sources:
  - name: london-vc
    kind: vcenter
    url: ` + londonSDK + `
    thumbprint: AB:CD
    default: true
  - name: paris-vc
    kind: vcenter
    url: ` + parisSDK + `
    thumbprint: "12:34"
  - name: paris-vbr
    kind: vbr
    url: https://10.40.0.20:9419
    caPem: |
` + indent(testCA, "      ") + `
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    caPem: |
` + indent(testCA, "      ") + `
  - name: hv-b
    kind: hyperv
    url: https://hv-b.example:5986/wsman
    share: '\\hv-b\VMs'
    insecureTls: true
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    caPem: |
` + indent(testCA, "      ") + `
  - name: ocp-b
    kind: ocpv
    url: https://api.b.example:6443
    insecureTls: true
`

func indent(s, by string) string {
	out := ""
	for _, line := range splitLines(s) {
		out += by + line + "\n"
	}
	return out[:len(out)-1]
}

func splitLines(s string) []string {
	var out []string
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] != '\n' {
			i++
		}
		out = append(out, s[:i])
		if i < len(s) {
			i++
		}
		s = s[i:]
	}
	return out
}

// severalEnv is the environment of an install with only the sources file: no legacy variable, a login per source.
func severalEnv() map[string]string {
	e := map[string]string{"IC_API_KEY": secretKey, sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range []string{"london-vc", "paris-vc", "paris-vbr", "hv-a", "hv-b"} {
		e[sources.LoginVar(n, sources.UsernamePart)] = "user-" + n
		e[sources.LoginVar(n, sources.PasswordPart)] = "pw-" + n
	}
	for _, n := range []string{"ocp-a", "ocp-b"} {
		e[sources.LoginVar(n, sources.TokenPart)] = "token-" + n
	}
	return e
}

func loadSetFrom(t *testing.T, e map[string]string, body string) *sources.Set {
	t.Helper()
	set, err := sources.Load(func(k string) string { return e[k] }, func(p string) ([]byte, error) {
		if p != "/etc/v2vd-sources.yaml" {
			return nil, fs.ErrNotExist
		}
		return []byte(body), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// namedVCenter is a vCenter fake that knows which address it was logged in to; every vCenter holds vm-12.
type namedVCenter struct {
	fakeSource
	url string
}

func (f *namedVCenter) FindVM(context.Context, string) (string, error) { return "vm-12", nil }

func (f *namedVCenter) Describe(ctx context.Context, moref string) (source.VMInfo, error) {
	info, err := f.fakeSource.Describe(ctx, moref)
	info.Moref, info.Name = "vm-12", "VM of "+f.url
	return info, err
}

// several is a harness for an install with only a sources file. It records each login's settings.
type several struct {
	*harness
	env    map[string]string
	set    *sources.Set
	logins []nfc.VCenterConfig
	vbrs   []vbr.Config
	hvs    []hyperv.Config
	ocps   []ocpv.Config
}

func newSeveral(t *testing.T) *several {
	t.Helper()
	e := severalEnv()
	return &several{harness: newHarness(t), env: e, set: loadSetFrom(t, e, twoVCenters)}
}

func (s *several) deps() Deps {
	d := s.harness.deps()
	d.Getenv = func(k string) string { return s.env[k] }
	d.Sources = sources.NewHolder(s.set)
	d.NewSource = func(_ context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
		s.logins = append(s.logins, cfg)
		return &namedVCenter{url: cfg.URL}, nil
	}
	d.NewBackup = func(cfg vbr.Config) (engine.Backup, error) {
		s.vbrs = append(s.vbrs, cfg)
		return nil, errors.New("no VBR in this test")
	}
	d.NewHyperV = func(cfg hyperv.Config) (HyperV, error) {
		s.hvs = append(s.hvs, cfg)
		return nil, errors.New("no Hyper-V host in this test")
	}
	d.NewOCPV = func(cfg ocpv.Config) (OCPV, error) {
		s.ocps = append(s.ocps, cfg)
		return nil, errors.New("no cluster in this test")
	}
	return d
}

func (s *several) lastLogin(t *testing.T) nfc.VCenterConfig {
	t.Helper()
	if len(s.logins) == 0 {
		t.Fatal("no vCenter login was made")
	}
	return s.logins[len(s.logins)-1]
}

func TestAProposalNamesTheSourceOnlyWhenItIsNotTheDefault(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	req := proposeRequest()
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceName != "" || p.VM.VCenter != londonSDK {
		t.Fatalf("default: sourceName %q, vcenter %q", p.SourceName, p.VM.VCenter)
	}
	if got := s.lastLogin(t); got.User != "user-london-vc" || got.Password != "pw-london-vc" || got.Thumbprint != "AB:CD" {
		t.Fatalf("the default's login was not used: %+v", got)
	}
	req.SourceName = "paris-vc"
	if p, _, err = d.Propose(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if p.SourceName != "paris-vc" || p.VM.VCenter != parisSDK || p.VM.MoRef != "vm-12" {
		t.Fatalf("named: sourceName %q, vcenter %q, moref %q", p.SourceName, p.VM.VCenter, p.VM.MoRef)
	}
	if got := s.lastLogin(t); got.User != "user-paris-vc" || got.Password != "pw-paris-vc" || got.URL != parisSDK {
		t.Fatalf("the named source's login was not used: %+v", got)
	}
}

func TestAPlanProposedForTheDefaultSourceIsByteForByteTodaysPlan(t *testing.T) {
	h := newHarness(t)
	today, _, err := h.deps().Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	d := h.deps()
	d.Sources = sources.NewHolder(loadSetFrom(t, testEnv, ""))
	now, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := plan.Marshal(today)
	b, _ := plan.Marshal(now)
	if string(a) != string(b) {
		t.Fatalf("the plan changed:\n%s\nwant:\n%s", b, a)
	}
}

func TestTwoVCentersWithTheSameMorefAreTwoVMs(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	london := plan.Plan{VM: plan.Source{VCenter: londonSDK, MoRef: "vm-12"}, Target: plan.Target{Region: "eu-de"}}
	paris := plan.Plan{VM: plan.Source{VCenter: parisSDK, MoRef: "vm-12"}, Target: plan.Target{Region: "eu-de"}}
	a, err := d.SourceOf(london)
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.SourceOf(paris)
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "london-vc" || b.Name != "paris-vc" || a.Address == b.Address {
		t.Fatalf("got %+v and %+v", a, b)
	}
	if _, err := d.Prepare(context.Background(), paris, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.lastLogin(t); got.URL != parisSDK || got.User != "user-paris-vc" {
		t.Fatalf("the Paris plan logged in to %+v", got)
	}
	if _, err := d.Prepare(context.Background(), london, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.lastLogin(t); got.URL != londonSDK || got.User != "user-london-vc" {
		t.Fatalf("the London plan logged in to %+v", got)
	}
}

func TestAPlanWhoseSourceNameAndAddressDisagreeIsRefused(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	p := plan.Plan{SourceName: "paris-vc", VM: plan.Source{VCenter: londonSDK, MoRef: "vm-12"}, Target: plan.Target{Region: "eu-de"}}
	if _, err := d.SourceOf(p); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("SourceOf: %v", err)
	}
	if _, err := d.CheckPlan(context.Background(), p); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("CheckPlan: %v", err)
	}
	if _, err := d.Prepare(context.Background(), p, nil); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("Prepare: %v", err)
	}
	if len(s.logins) != 0 {
		t.Fatal("vCenter was logged in to for a refused plan")
	}
}

func TestAKindWithSeveralSourcesAndNoDefaultNeedsASourceName(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	req := ProposeRequest{Source: plan.SourceOCPV, Namespace: "apps", VM: "db", Subnet: "sn-1", Profile: "bx2-2x8"}
	if _, _, err := d.Propose(context.Background(), req); help.CodeOf(err) != "source-name-required" {
		t.Fatalf("propose: %v", err)
	}
	if _, err := d.OCPVVMs(context.Background(), "", "apps"); help.CodeOf(err) != "source-name-required" {
		t.Fatalf("listing: %v", err)
	}
	if _, err := d.HyperVVMs(context.Background(), ""); help.CodeOf(err) != "source-name-required" {
		t.Fatalf("Hyper-V listing: %v", err)
	}
	if len(s.ocps)+len(s.hvs) != 0 {
		t.Fatal("a source was connected to with no source chosen")
	}
}

func TestListingsUseTheNamedSource(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	var listed []nfc.VCenterConfig
	d.ListVMs = func(_ context.Context, cfg nfc.VCenterConfig, _ string) ([]vsphere.VM, error) {
		listed = append(listed, cfg)
		return nil, nil
	}
	if _, err := d.VMs(context.Background(), "paris-vc", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.VMs(context.Background(), "", ""); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].User != "user-paris-vc" || listed[1].User != "user-london-vc" {
		t.Fatalf("listed with %+v", listed)
	}
	if _, err := d.VMs(context.Background(), "rome-vc", ""); help.CodeOf(err) != "source-unknown" {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := d.VMs(context.Background(), "ocp-a", ""); help.CodeOf(err) != "source-kind-mismatch" {
		t.Fatalf("kind: %v", err)
	}
	_, _ = d.OCPVVMs(context.Background(), "ocp-b", "apps")
	_, _ = d.HyperVVMs(context.Background(), "hv-b")
	_, _ = d.Backups(context.Background(), "")
	if len(s.ocps) != 1 || s.ocps[0].URL != "https://api.b.example:6443" || s.ocps[0].Token != "token-ocp-b" || !s.ocps[0].InsecureTLS {
		t.Fatalf("OpenShift: %+v", s.ocps)
	}
	if len(s.hvs) != 1 || s.hvs[0].URL != "https://hv-b.example:5986/wsman" || s.hvs[0].Username != "user-hv-b" || s.hvs[0].Share != `\\hv-b\VMs` {
		t.Fatalf("Hyper-V: %+v", s.hvs)
	}
	if len(s.vbrs) != 1 || s.vbrs[0].BaseURL != "https://10.40.0.20:9419" || s.vbrs[0].Username != "user-paris-vbr" {
		t.Fatalf("VBR: %+v", s.vbrs)
	}
}

func TestEachSourcesInlineCertificateReachesItsClient(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	_, _ = d.Backups(context.Background(), "paris-vbr")
	_, _ = d.HyperVVMs(context.Background(), "hv-a")
	_, _ = d.OCPVVMs(context.Background(), "ocp-a", "apps")
	_, _ = d.HyperVVMs(context.Background(), "hv-b")
	if len(s.vbrs) != 1 || s.vbrs[0].CAPEM != testCA {
		t.Errorf("VBR: %+v", s.vbrs)
	}
	if len(s.hvs) != 2 || s.hvs[0].CAPEM != testCA || s.hvs[1].CAPEM != "" {
		t.Errorf("Hyper-V: a certificate rule reached another source: %+v", s.hvs)
	}
	if len(s.ocps) != 1 || s.ocps[0].CAPEM != testCA {
		t.Errorf("OpenShift: %+v", s.ocps)
	}
}

func TestAnInstallWithOnlyASourcesFileProposesAndStartsAMove(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := d.SourceOf(p)
	if err != nil {
		t.Fatal(err)
	}
	if ref == nil || *ref != (store.SourceRef{Name: "london-vc", Kind: "vcenter", Address: "https://vc-london.example.com"}) {
		t.Fatalf("source = %+v", ref)
	}
	if _, err := d.Prepare(context.Background(), p, ref); err != nil {
		t.Fatal(err)
	}
	if s.engines != 1 {
		t.Fatalf("%d engines were built", s.engines)
	}
}

func TestALaterStepOfAMoveUsesTheSourceItsRecordNames(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	// the plan names no source and holds no address: only the record says Paris
	p := plan.Plan{Target: plan.Target{Region: "eu-de"}}
	ref := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris.example.com"}
	if _, err := d.Prepare(context.Background(), p, ref); err != nil {
		t.Fatal(err)
	}
	if got := s.lastLogin(t); got.URL != parisSDK {
		t.Fatalf("resumed on %s", got.URL)
	}
	if err := d.CheckRecordSource(store.Record{Plan: p, Source: ref}); err != nil {
		t.Fatal(err)
	}
}

func TestAMoveWhoseSourceIsGoneOrMovedIsRefused(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	p := plan.Plan{Target: plan.Target{Region: "eu-de"}}
	gone := &store.SourceRef{Name: "rome-vc", Kind: "vcenter", Address: "https://vc-rome.example.com"}
	if _, err := d.Prepare(context.Background(), p, gone); help.CodeOf(err) != "source-removed" {
		t.Fatalf("gone: %v", err)
	}
	if err := d.CheckRecordSource(store.Record{Plan: p, Source: gone}); help.CodeOf(err) != "source-removed" {
		t.Fatalf("gone, check: %v", err)
	}
	moved := &store.SourceRef{Name: "paris-vc", Kind: "vcenter", Address: "https://vc-paris-old.example.com"}
	if _, err := d.Prepare(context.Background(), p, moved); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("moved: %v", err)
	}
	if len(s.logins) != 0 {
		t.Fatal("vCenter was logged in to for a refused move")
	}
}

func TestAColdCancelOfAMoveWhoseSourceIsGoneStillEndsItWithoutTheSource(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	var built []source.Source
	d.NewEngine = func(src source.Source, _ vpc.Client, _ *store.FileStore) Mover {
		built = append(built, src)
		return fakeMover{}
	}
	var lines []string
	src := d.recordSource(context.Background(), store.Record{Source: &store.SourceRef{Name: "rome-vc", Kind: "vcenter", Address: "https://vc-rome.example.com"}},
		func(l string) { lines = append(lines, l) })
	if src != nil || len(s.logins) != 0 {
		t.Fatalf("a vCenter was used for a move whose source is gone: %v", s.logins)
	}
	if len(lines) != 1 {
		t.Fatalf("the reason was not logged: %q", lines)
	}
}

func TestAnOVAPlanIgnoresSourceName(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	ref, err := d.SourceOf(plan.Plan{Kind: plan.SourceOVA, SourceName: "paris-vc"})
	if err != nil || ref != nil {
		t.Fatalf("got %+v, %v", ref, err)
	}
}

func TestAnInstallWithNoSetBehavesAsToday(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	ref, err := d.SourceOf(plan.Plan{VM: plan.Source{VCenter: "https://vc.example/sdk"}})
	if err != nil || ref != nil {
		t.Fatalf("got %+v, %v", ref, err)
	}
	if _, err := d.VMs(context.Background(), "paris-vc", ""); help.CodeOf(err) != "source-unknown" {
		t.Fatalf("a name with no sources file: %v", err)
	}
}

func TestAHyperVOrOpenShiftPlanNamingASourceUsesIt(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	_, _ = d.Prepare(context.Background(), plan.Plan{Kind: plan.SourceOCPV, SourceName: "ocp-b", Target: plan.Target{Region: "eu-de"}}, nil)
	_, _ = d.Prepare(context.Background(), plan.Plan{Kind: plan.SourceHyperV, SourceName: "hv-a", Target: plan.Target{Region: "eu-de"}}, nil)
	if len(s.ocps) != 1 || s.ocps[0].URL != "https://api.b.example:6443" || s.ocps[0].Token != "token-ocp-b" {
		t.Errorf("OpenShift: %+v", s.ocps)
	}
	if len(s.hvs) != 1 || s.hvs[0].URL != "https://hv-a.example:5986/wsman" || s.hvs[0].Username != "user-hv-a" {
		t.Errorf("Hyper-V: %+v", s.hvs)
	}
	if _, err := d.Prepare(context.Background(), plan.Plan{Kind: plan.SourceOCPV, Target: plan.Target{Region: "eu-de"}}, nil); help.CodeOf(err) != "source-name-required" {
		t.Errorf("no name with two clusters: %v", err)
	}
}

func TestAPlanWithNoNameGoesToTheOnlyClusterOfItsKind(t *testing.T) {
	e := severalEnv()
	s := &several{harness: newHarness(t), env: e, set: loadSetFrom(t, e, `sources:
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    insecureTls: true
`)}
	d := s.deps()
	ref, err := d.SourceOf(plan.Plan{Kind: plan.SourceOCPV})
	if err != nil || ref == nil || ref.Name != "ocp-a" {
		t.Fatalf("got %+v, %v", ref, err)
	}
	_, _ = d.Prepare(context.Background(), plan.Plan{Kind: plan.SourceOCPV, Target: plan.Target{Region: "eu-de"}}, nil)
	if len(s.ocps) != 1 || s.ocps[0].Token != "token-ocp-a" {
		t.Fatalf("OpenShift: %+v", s.ocps)
	}
}

func TestAVeeamProposalNamingASecondServerUsesItsLogin(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	req := ProposeRequest{Source: plan.SourceVeeam, SourceName: "paris-vbr", VM: "web01", Subnet: "sn-1", Profile: "bx2-2x8"}
	_, _, _ = d.Propose(context.Background(), req)
	if len(s.vbrs) != 1 || s.vbrs[0].Username != "user-paris-vbr" || s.vbrs[0].CAPEM != testCA {
		t.Fatalf("VBR: %+v", s.vbrs)
	}
}

func TestWithNoSetHeldAVSpherePlanForAnotherVCenterIsRefused(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	other := plan.Plan{VM: plan.Source{VCenter: "https://vc-other.example/sdk", MoRef: "vm-9"}, Target: plan.Target{Region: "eu-de"}}
	if _, err := d.Prepare(context.Background(), other, nil); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("another vCenter: %v", err)
	}
	same := plan.Plan{VM: plan.Source{VCenter: "https://vc.example/sdk", MoRef: "vm-9"}, Target: plan.Target{Region: "eu-de"}}
	if _, err := d.Prepare(context.Background(), same, nil); err != nil {
		t.Fatalf("the same vCenter: %v", err)
	}
}

func TestAPinnedCopyKeepsTheSetItTookWhenTheSetInForceIsSwapped(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	pinned := d.Pinned()
	d.Sources.Swap(loadSetFrom(t, s.env, "sources:\n  - name: london-vc\n    kind: vcenter\n    url: "+londonSDK+"\n    thumbprint: AB:CD\n"))
	paris := plan.Plan{VM: plan.Source{VCenter: parisSDK}}
	if ref, err := pinned.SourceOf(paris); err != nil || ref == nil || ref.Name != "paris-vc" {
		t.Fatalf("pinned: %+v, %v", ref, err)
	}
	if _, err := d.SourceOf(paris); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("in force: %v", err)
	}
}
