package moves

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const ovaQuery = "X-Amz-Signature=SECRET123"

func ovaOVF(osType, firmware string) string {
	fw := ""
	if firmware != "" {
		fw = `<vmw:Config ovf:required="false" vmw:key="firmware" vmw:value="` + firmware + `"/>`
	}
	return `<?xml version="1.0"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1"
 xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vmw="http://www.vmware.com/schema/ovf">
 <References><File ovf:href="disk1.vmdk" ovf:id="f1" ovf:size="3000"/><File ovf:href="disk2.vmdk" ovf:id="f2" ovf:size="2000"/></References>
 <DiskSection><Info>d</Info>
  <Disk ovf:capacity="40" ovf:capacityAllocationUnits="byte * 2^30" ovf:diskId="d1" ovf:fileRef="f1"/>
  <Disk ovf:capacity="20" ovf:capacityAllocationUnits="byte * 2^30" ovf:diskId="d2" ovf:fileRef="f2"/>
 </DiskSection>
 <VirtualSystem ovf:id="web01">
  <OperatingSystemSection ovf:id="94" vmw:osType="` + osType + `"><Info>os</Info><Description>Some Linux (64-bit)</Description></OperatingSystemSection>
  <VirtualHardwareSection><Info>hw</Info>` + fw + `
   <Item><rasd:ResourceType>3</rasd:ResourceType><rasd:VirtualQuantity>3</rasd:VirtualQuantity></Item>
   <Item><rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits><rasd:ResourceType>4</rasd:ResourceType><rasd:VirtualQuantity>8192</rasd:VirtualQuantity></Item>
   <Item><rasd:ResourceType>10</rasd:ResourceType></Item>
  </VirtualHardwareSection>
 </VirtualSystem>
</Envelope>`
}

func ovaTar(t *testing.T, ovfText string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []struct {
		name string
		b    []byte
	}{{"web01.ovf", []byte(ovfText)}, {"disk1.vmdk", bytes.Repeat([]byte{1}, 3000)}, {"disk2.vmdk", bytes.Repeat([]byte{2}, 2000)}} {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.b))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(m.b)
	}
	_ = tw.Close()
	return buf.Bytes()
}

// sparse is data followed by zeros up to size, so a server can claim an OVA of any size and give out only what is asked.
type sparse struct {
	data      []byte
	size, off int64
}

func (s *sparse) Read(p []byte) (int, error) {
	if s.off >= s.size {
		return 0, io.EOF
	}
	if int64(len(p)) > s.size-s.off {
		p = p[:s.size-s.off]
	}
	n := 0
	for i := range p {
		p[i] = 0
		if s.off+int64(i) < int64(len(s.data)) {
			p[i] = s.data[s.off+int64(i)]
		}
		n++
	}
	s.off += int64(n)
	return n, nil
}

func (s *sparse) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.off = off
	case io.SeekCurrent:
		s.off += off
	case io.SeekEnd:
		s.off = s.size + off
	}
	return s.off, nil
}

type ovaHost struct {
	*httptest.Server
	mu   sync.Mutex
	hits int
}

func newOVAHost(t *testing.T, data []byte, size int64, ranges bool) *ovaHost {
	t.Helper()
	h := &ovaHost{}
	h.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.hits++
		h.mu.Unlock()
		if strings.Contains(r.URL.Path, "missing") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !ranges {
			_, _ = w.Write(data)
			return
		}
		http.ServeContent(w, r, "a.ova", time.Time{}, &sparse{data: data, size: size})
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *ovaHost) url() string { return h.URL + "/bucket/web01.ova?" + ovaQuery }

func ovaHarness(t *testing.T, osType, firmware string, ranges bool, size int64) (*harness, *ovaHost, Deps) {
	t.Helper()
	data := ovaTar(t, ovaOVF(osType, firmware))
	if size == 0 {
		size = int64(len(data))
	}
	host := newOVAHost(t, data, size, ranges)
	h := newHarness(t)
	d := h.deps()
	d.HTTPClient = host.Client()
	return h, host, d
}

func ovaRequest(host *ovaHost) ProposeRequest {
	return ProposeRequest{Source: plan.SourceOVA, OVA: host.url(), SHA256: strings.Repeat("ab", 32), Subnet: "sn-1", IP: "10.1.0.20",
		StockImage: "ibm-ubuntu-24-04-3-minimal-amd64-2"}
}

func TestProposeOVABuildsThePlan(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "efi", true, 0)
	p, warns, err := d.Propose(context.Background(), ovaRequest(host))
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceOVA || p.Mode != plan.ModeCold || p.OVA == nil || p.OVA.URL != host.url() || p.OVA.SHA256 != strings.Repeat("ab", 32) || p.OVA.TotalFileBytes == 0 {
		t.Fatalf("plan %+v ova %+v", p, p.OVA)
	}
	if p.VM.MoRef != "" || p.Backup != nil || p.Target.IP != "10.1.0.20" || p.Target.Zone != "eu-de-3" || p.Target.VPC != "v2v-vpc" || p.Target.Subnet != "v2v-sn" {
		t.Fatalf("target %+v vm %+v", p.Target, p.VM)
	}
	if p.Guest.Family != "linux" || p.Guest.Firmware != "efi" || p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" {
		t.Fatalf("guest %+v", p.Guest)
	}
	// 3 vCPU and 8 GB of memory, EFI: the smallest third-generation profile that covers them
	if p.Target.Profile != "bx3d-4x20" || p.Target.Name != "web01" {
		t.Fatalf("profile %q name %q", p.Target.Profile, p.Target.Name)
	}
	if len(p.Disks) != 2 || p.Disks[0].Name != "disk1.vmdk" || p.Disks[0].Role != plan.RoleBoot || p.Disks[0].SizeBytes != 40*gib || p.Disks[0].CapacityGB != 40 ||
		p.Disks[1].Name != "disk2.vmdk" || p.Disks[1].Role != plan.RoleData || p.Disks[1].CapacityGB != 20 {
		t.Fatalf("disks %+v", p.Disks)
	}
	if p.Worker.Image != "ibm-ubuntu-24-04-3-minimal-amd64-2" || p.Worker.Profile != DefaultWorkerProfile {
		t.Fatalf("worker %+v", p.Worker)
	}
	found := false
	for _, w := range warns {
		found = found || w.Code == "plan-ova-address-unchecked"
	}
	if !found {
		t.Fatalf("warnings %+v", warns)
	}
}

func TestProposeOVACarriesChoicesAndBIOS(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	req := ovaRequest(host)
	req.BootDisk, req.Name, req.WorkerScratchGB = "disk2.vmdk", "web01-new", 300
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Guest.Firmware != "bios" || p.Target.Name != "web01-new" || p.Worker.ScratchGB != 300 {
		t.Fatalf("plan %+v", p)
	}
	for _, dk := range p.Disks {
		if (dk.Name == "disk2.vmdk") != (dk.Role == plan.RoleBoot) {
			t.Fatalf("disk %+v", dk)
		}
	}
}

func TestProposeOVAChoosesTheStockImageOfTheGuest(t *testing.T) {
	h, host, d := ovaHarness(t, "rhel9_64Guest", "", true, 0)
	h.vpc.images = []vpc.Image{{Name: "ibm-redhat-9-6-minimal-amd64-1"}, {Name: "ibm-ubuntu-24-04-3-minimal-amd64-2"}}
	req := ovaRequest(host)
	req.StockImage = ""
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.StockImage != "ibm-redhat-9-6-minimal-amd64-1" || p.Guest.OSSystem != "rhel" || p.Guest.OSVersion != "9" {
		t.Fatalf("stock image %q guest %+v", p.Target.StockImage, p.Guest)
	}
}

func TestProposeOVARequiresAnAddress(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	req := ovaRequest(host)
	req.IP = ""
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "plan-ova-needs-ip" {
		t.Fatalf("got %v", err)
	}
	if host.hits != 0 {
		t.Fatal("the OVA was read before the missing address was refused")
	}
}

func TestProposeOVAUnknownVersionAsksForAStockImage(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	req := ovaRequest(host)
	req.StockImage = ""
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "guest-os-version-unknown" || !strings.Contains(err.Error(), "--stock-image") {
		t.Fatalf("got %v", err)
	}
}

func TestProposeOVARefusals(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	for name, tc := range map[string]struct {
		edit func(*ProposeRequest)
		code string
	}{
		"no url":  {func(r *ProposeRequest) { r.OVA = "" }, "plan-no-ova"},
		"http":    {func(r *ProposeRequest) { r.OVA = strings.Replace(host.url(), "https", "http", 1) }, "plan-ova-url-not-https"},
		"bad sha": {func(r *ProposeRequest) { r.SHA256 = "xyz" }, "plan-ova-sha256-invalid"},
		"warm":    {func(r *ProposeRequest) { r.Warm = true }, "move-warm-needs-vsphere"},
	} {
		req := ovaRequest(host)
		tc.edit(&req)
		_, _, err := d.Propose(context.Background(), req)
		if help.CodeOf(err) != tc.code || (err != nil && strings.Contains(err.Error(), "SECRET123")) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestProposeOVARefusesAServerWithoutRange(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", false, 0)
	_, _, err := d.Propose(context.Background(), ovaRequest(host))
	if help.CodeOf(err) != "ova-range-unsupported" || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("got %v", err)
	}
}

func TestProposeOVARefusesAnOVAOverTheScratchLimit(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 3*gib)
	req := ovaRequest(host)
	req.WorkerScratchGB = 2
	_, _, err := d.Propose(context.Background(), req)
	if !strings.Contains(refusalCodes(err), "plan-ova-over-scratch") || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("got %v", err)
	}
	req.WorkerScratchGB = 4
	if _, _, err := d.Propose(context.Background(), req); err != nil {
		t.Fatalf("an OVA under a raised limit: %v", err)
	}
}

func refusalCodes(err error) string {
	var r help.Refusals
	if errors.As(err, &r) {
		var c []string
		for _, m := range r {
			c = append(c, m.Code)
		}
		return strings.Join(c, ",")
	}
	return help.CodeOf(err)
}

// The URL's query string is a secret: no message, warning or plan-check answer shows it. Only the plan holds it.
func TestOVAURLQueryIsInNoMessage(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	var seen []string
	p, warns, err := d.Propose(context.Background(), ovaRequest(host))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		seen = append(seen, w.Message)
	}
	checked, err := d.CheckPlan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range checked {
		seen = append(seen, w.Message)
	}
	// a plan edited to an http URL, and one over the scratch limit, are refused without the query
	for _, edit := range []func(*plan.Plan){
		func(p *plan.Plan) { p.OVA.URL = strings.Replace(p.OVA.URL, "https", "http", 1) },
		func(p *plan.Plan) { p.OVA.TotalFileBytes = 900 * gib },
	} {
		q := p
		o := *p.OVA
		q.OVA = &o
		edit(&q)
		_, err := d.CheckPlan(context.Background(), q)
		if err == nil {
			t.Fatal("an edited plan was accepted")
		}
		seen = append(seen, err.Error())
	}
	// errors from reading the OVA
	for _, bad := range []string{host.URL + "/missing.ova?" + ovaQuery, "https://127.0.0.1:1/a.ova?" + ovaQuery} {
		req := ovaRequest(host)
		req.OVA = bad
		if _, _, err := d.Propose(context.Background(), req); err != nil {
			seen = append(seen, err.Error())
		}
	}
	if len(seen) < 6 {
		t.Fatalf("only %d messages were collected", len(seen))
	}
	for _, s := range seen {
		if strings.Contains(s, "SECRET123") || strings.Contains(s, "X-Amz") {
			t.Fatalf("a message shows the URL's query: %s", s)
		}
	}
	if !strings.Contains(p.OVA.URL, "SECRET123") {
		t.Fatal("the plan must keep the full URL")
	}
}

func TestOnlyAnOVAPlanTakesTheOVAFields(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	for _, src := range []string{"", plan.SourceVSphere, plan.SourceVeeam} {
		req := ProposeRequest{Source: src, VM: "app01", Subnet: "sn-1", OVA: host.url()}
		_, _, err := d.Propose(context.Background(), req)
		if refusalCodes(err) != "plan-ova-option-needs-ova" || strings.Contains(err.Error(), "SECRET123") {
			t.Errorf("source %q: got %v", src, err)
		}
	}
}

func TestProposeOVAWithNoHardwareNeedsAProfile(t *testing.T) {
	ovf := strings.NewReplacer(`<Item><rasd:ResourceType>3</rasd:ResourceType><rasd:VirtualQuantity>3</rasd:VirtualQuantity></Item>`, "").Replace(ovaOVF("ubuntu64Guest", ""))
	data := ovaTar(t, ovf)
	host := newOVAHost(t, data, int64(len(data)), true)
	d := newHarness(t).deps()
	d.HTTPClient = host.Client()
	_, _, err := d.Propose(context.Background(), ovaRequest(host))
	if help.CodeOf(err) != "ova-no-size" {
		t.Fatalf("got %v", err)
	}
	req := ovaRequest(host)
	req.Profile = "bx3d-4x20"
	if _, _, err := d.Propose(context.Background(), req); err != nil {
		t.Fatalf("with --profile: %v", err)
	}
}

func TestPrepareBuildsAnOVAEngineAndLogsInToNeitherVCenterNorVBR(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	d.NewVPC = func(string, string) (VPC, error) { return h.vpc, nil }
	d.Getenv = func(k string) string {
		if k == "IC_API_KEY" {
			return "key"
		}
		return ""
	}
	logins, ovaEngines, others := 0, 0, 0
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) { logins++; return &fakeSource{}, nil }
	d.NewBackup = func(vbr.Config) (engine.Backup, error) { logins++; return nil, nil }
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewVeeamEngine = func(engine.Backup, vpc.Client, *store.FileStore) Mover { others++; return fakeMover{} }
	d.NewOVAEngine = func(vpc.Client, *store.FileStore) Mover { ovaEngines++; return fakeMover{} }
	d.Reader = func() []byte { return nil } // no reader is uploaded, so none need be built in
	m, err := d.Prepare(context.Background(), kindPlan(plan.SourceOVA), nil)
	if err != nil || m == nil {
		t.Fatalf("got %v, %v", m, err)
	}
	if logins != 0 || others != 0 || ovaEngines != 1 {
		t.Fatalf("logins %d, other engines %d, OVA engines %d", logins, others, ovaEngines)
	}
}

func TestACancelOfAnOVAMoveUsesTheOVAEngineAndNoVCenter(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	logins, ovaEngines := 0, 0
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) { logins++; return &fakeSource{}, nil }
	d.NewOVAEngine = func(vpc.Client, *store.FileStore) Mover { ovaEngines++; return fakeMover{} }
	rec := store.Record{ID: "o1", Plan: plan.Plan{Kind: plan.SourceOVA, Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}}
	if _, err := d.recordEngine(rec, h.vpc); err != nil {
		t.Fatal(err)
	}
	if ovaEngines != 1 || logins != 0 {
		t.Fatalf("OVA engines %d, vCenter logins %d", ovaEngines, logins)
	}
}

func TestProposeOVASizesTheScratchForTheOVAWhenTheRequestGivesNone(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 0)
	p, _, err := d.Propose(context.Background(), ovaRequest(host))
	if err != nil || p.Worker.ScratchGB != plan.DefaultScratchGB {
		t.Fatalf("a small OVA keeps the floor of %d: %d %v", plan.DefaultScratchGB, p.Worker.ScratchGB, err)
	}
	_, host, d = ovaHarness(t, "ubuntu64Guest", "", true, 300*gib)
	p, _, err = d.Propose(context.Background(), ovaRequest(host))
	if err != nil || p.Worker.ScratchGB != 340 || p.OVA.LargestDiskBytes != 3000 {
		t.Fatalf("a 300 GiB OVA with a 3000 byte disk needs a little over 330 GB, so 340 GB of scratch: %d %v %+v", p.Worker.ScratchGB, err, p.OVA)
	}
	req := ovaRequest(host)
	req.WorkerScratchGB = 400
	if p, _, err = d.Propose(context.Background(), req); err != nil || p.Worker.ScratchGB != 400 {
		t.Fatalf("a size the request gives stays: %d %v", p.Worker.ScratchGB, err)
	}
}

func TestProposeOVARefusesAnAutomaticScratchOverTheBoundButAnExplicitOneIsHonoured(t *testing.T) {
	_, host, d := ovaHarness(t, "ubuntu64Guest", "", true, 2100*gib) // needs about 2310 GB
	_, _, err := d.Propose(context.Background(), ovaRequest(host))
	if help.CodeOf(err) != "ova-scratch-too-large" || !strings.Contains(err.Error(), "--worker-scratch-gb") || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("got %v", err)
	}
	req := ovaRequest(host)
	req.WorkerScratchGB = 2500
	if p, _, err := d.Propose(context.Background(), req); err != nil || p.Worker.ScratchGB != 2500 {
		t.Fatalf("an explicit size: %v", err)
	}
	req.WorkerScratchGB = 17000
	if _, _, err := d.Propose(context.Background(), req); !strings.Contains(refusalCodes(err), "plan-ova-scratch-over-max") && help.CodeOf(err) != "plan-ova-scratch-over-max" {
		t.Fatalf("over the volume maximum: %v", err)
	}
}

// bmOVAHarness is ovaHarness with a VPC client that has the bare metal calls.
func bmOVAHarness(t *testing.T, osType, firmware string) (*harness, *ovaHost, *bmVPC, Deps) {
	t.Helper()
	h, host, d := ovaHarness(t, osType, firmware, true, 0)
	b := newBMVPC()
	b.fakeVPC = h.vpc
	d.NewVPC = func(string, string) (VPC, error) { return b, nil }
	return h, host, b, d
}

func bmOVARequest(host *ovaHost) ProposeRequest {
	req := ovaRequest(host)
	req.TargetKind, req.Profile, req.StockImage = plan.TargetBareMetal, bmProfile, bmUbuntu
	return req
}

func TestProposeOVAOntoBareMetalFillsTheServerImageAndMapsEachDiskToADriveByName(t *testing.T) {
	_, host, b, d := bmOVAHarness(t, "ubuntu64Guest", "efi")
	p, warns, err := d.Propose(context.Background(), bmOVARequest(host))
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceOVA || !p.Target.IsBareMetal() || p.Target.Profile != bmProfile || p.Target.StockImage != bmUbuntu || p.Target.BareMetal == nil {
		t.Fatalf("plan %+v target %+v", p.Kind, p.Target)
	}
	want := []plan.BareMetalDisk{{Disk: "disk1.vmdk", Drive: 0, DriveGB: 480}, {Disk: "disk2.vmdk", Drive: 1, DriveGB: 3200}}
	if !slices.Equal(p.Target.BareMetal.Disks, want) {
		t.Fatalf("disks %+v, want %+v", p.Target.BareMetal.Disks, want)
	}
	if p.Guest.OSSystem != "ubuntu" || p.Guest.OSVersion != "24.04" || p.Mode != plan.ModeCold || p.Worker.ScratchGB == 0 {
		t.Fatalf("guest %+v worker %+v", p.Guest, p.Worker)
	}
	if _, ok := warning(warns, "note-bm-cost"); !ok {
		t.Errorf("no cost note in %v", warns)
	}
	if !slices.Contains(b.zonesAsked, "eu-de-3") {
		t.Errorf("capacity in the subnet's zone was not asked: %v", b.zonesAsked)
	}
}

// The server's image and the licence are chosen by the same rules as for a vSphere guest (spec 3.3): a RHEL guest that keeps
// its own licence is written over the Ubuntu image, and one that asks IBM to bill the licence is refused until the RHEL
// image can run from RAM.
func TestProposeOVAOntoBareMetalChoosesTheServerImageByTheLicenceRules(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "rhel9_64Guest", "efi")
	req := bmOVARequest(host)
	req.StockImage, req.Licence = "", plan.LicenceKeep
	p, _, err := d.Propose(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.StockImage != bmUbuntu || p.Guest.OSSystem != "rhel" || p.Guest.LicenceMode() != plan.LicenceKeep {
		t.Fatalf("image %q guest %+v", p.Target.StockImage, p.Guest)
	}
	req.Licence = plan.LicenceIBM
	_, _, err = d.Propose(context.Background(), req)
	refusal(t, err, "bm-licence-no-image")
}

func TestProposeOVAOntoBareMetalWithNoProfileListsTheProfilesWithCapacity(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "ubuntu64Guest", "efi")
	req := bmOVARequest(host)
	req.Profile = ""
	_, _, err := d.Propose(context.Background(), req)
	m := refusal(t, err, "bm-profile-required")
	mustContain(t, m.Message, "eu-de-3", bmProfile)
}

func TestProposeOVAOntoBareMetalIsColdOnly(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "ubuntu64Guest", "efi")
	req := bmOVARequest(host)
	req.Warm = true
	_, _, err := d.Propose(context.Background(), req)
	if help.CodeOf(err) != "move-warm-needs-vsphere" {
		t.Fatalf("got %v", err)
	}
}

func TestProposeOVAOntoBareMetalRefusesADiskThatDoesNotFitTheDrive(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "ubuntu64Guest", "efi")
	req := bmOVARequest(host)
	req.BareMetalDrives = []plan.BareMetalDisk{{Disk: "disk1.vmdk", Drive: 0}, {Disk: "disk2.vmdk", Drive: 1}}
	if _, _, err := d.Propose(context.Background(), req); err != nil {
		t.Fatalf("a choice that fits was refused: %v", err)
	}
	req.BareMetalDrives = []plan.BareMetalDisk{{Disk: "no-such.vmdk", Drive: 1}}
	if _, _, err := d.Propose(context.Background(), req); err == nil {
		t.Fatal("a drive choice for a disk the OVA does not have was accepted")
	}
}

func TestProposeOVAOntoBareMetalRefusesAWindowsGuest(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "windows2019srv_64Guest", "efi")
	req := bmOVARequest(host)
	req.StockImage = "ibm-windows-server-2019-full-amd64-1"
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-windows-not-supported")
}

func TestABareMetalOptionOnAnOVAPlanForAVirtualServerIsRefused(t *testing.T) {
	_, host, _, d := bmOVAHarness(t, "ubuntu64Guest", "efi")
	req := ovaRequest(host)
	req.NICDriver = plan.NICNewerKernel
	_, _, err := d.Propose(context.Background(), req)
	refusal(t, err, "bm-block-on-vsi-target")
}

// The engine of an OVA move is given the bare metal calls the client has, so a plan for a bare metal server is not stopped
// at its first step with bm-not-available (the vSphere engine is given them the same way).
func TestTheDepsOfAnOVAEngineHaveTheBareMetalCallsOfItsClient(t *testing.T) {
	b := newBMVPC()
	d := bareMetalDeps(b)
	if d.BareMetal == nil {
		t.Fatal("the bare metal client was not passed to the engine")
	}
	if got := bareMetalDeps(&fakeVPC{}); got.BareMetal != nil {
		t.Fatal("a client with no bare metal calls was given some")
	}
}
