package ova

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	secretQuery = "X-Amz-Signature=SECRET123"
	gib         = int64(1) << 30
)

func ovf(firmware, osType string) string {
	fw := ""
	if firmware != "" {
		fw = `<vmw:Config ovf:required="false" vmw:key="firmware" vmw:value="` + firmware + `"/>`
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<Envelope vmw:buildId="1" xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1"
 xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData"
 xmlns:vmw="http://www.vmware.com/schema/ovf" xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData">
 <References>
  <File ovf:href="disk1.vmdk" ovf:id="file1" ovf:size="3000"/>
  <File ovf:href="disk2.vmdk" ovf:id="file2" ovf:size="2000"/>
 </References>
 <DiskSection>
  <Info>Virtual disk information</Info>
  <Disk ovf:capacity="40" ovf:capacityAllocationUnits="byte * 2^30" ovf:diskId="vmdisk1" ovf:fileRef="file1" ovf:format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"/>
  <Disk ovf:capacity="21474836480" ovf:diskId="vmdisk2" ovf:fileRef="file2"/>
 </DiskSection>
 <VirtualSystem ovf:id="web01">
  <OperatingSystemSection ovf:id="94" vmw:osType="` + osType + `"><Info>The kind of installed guest operating system</Info><Description>Ubuntu Linux (64-bit)</Description></OperatingSystemSection>
  <VirtualHardwareSection>
   <Info>Virtual hardware requirements</Info>
   ` + fw + `
   <Item><rasd:AllocationUnits>hertz * 10^6</rasd:AllocationUnits><rasd:ElementName>4 virtual CPU</rasd:ElementName><rasd:InstanceID>1</rasd:InstanceID><rasd:ResourceType>3</rasd:ResourceType><rasd:VirtualQuantity>4</rasd:VirtualQuantity></Item>
   <Item><rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits><rasd:ElementName>8192MB of memory</rasd:ElementName><rasd:InstanceID>2</rasd:InstanceID><rasd:ResourceType>4</rasd:ResourceType><rasd:VirtualQuantity>8192</rasd:VirtualQuantity></Item>
   <Item><rasd:Connection>VM Network</rasd:Connection><rasd:ElementName>Ethernet 1</rasd:ElementName><rasd:InstanceID>3</rasd:InstanceID><rasd:ResourceType>10</rasd:ResourceType></Item>
   <Item><rasd:Connection>Other</rasd:Connection><rasd:ElementName>Ethernet 2</rasd:ElementName><rasd:InstanceID>4</rasd:InstanceID><rasd:ResourceType>10</rasd:ResourceType></Item>
   <Item><rasd:ElementName>Hard Disk 1</rasd:ElementName><rasd:HostResource>ovf:/disk/vmdisk1</rasd:HostResource><rasd:InstanceID>5</rasd:InstanceID><rasd:ResourceType>17</rasd:ResourceType></Item>
  </VirtualHardwareSection>
 </VirtualSystem>
</Envelope>`
}

// buildOVA is a tar of the OVF and two disk members whose bytes are 0xAA and 0xBB, so a read of one is visible.
func buildOVA(t *testing.T, ovfText string) (data []byte, diskStart, diskEnd int) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	write := func(name string, b []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	write("web01.ovf", []byte(ovfText))
	diskStart = buf.Len()
	write("disk1.vmdk", bytes.Repeat([]byte{0xAA}, 3000))
	write("disk2.vmdk", bytes.Repeat([]byte{0xBB}, 2000))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), diskStart, buf.Len()
}

// ovaServer serves data with HTTP range support (or without), and records each request's range.
type ovaServer struct {
	*httptest.Server
	mu     sync.Mutex
	ranges []string
	paths  []string
}

func newOVAServer(t *testing.T, data []byte, honourRange bool) *ovaServer {
	t.Helper()
	s := &ovaServer{}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.ranges = append(s.ranges, r.Header.Get("Range"))
		s.paths = append(s.paths, r.URL.RequestURI())
		s.mu.Unlock()
		if !honourRange {
			w.WriteHeader(200)
			_, _ = w.Write(data)
			return
		}
		http.ServeContent(w, r, "x.ova", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(s.Close)
	return s
}

// bytesAsked is every byte offset the server was asked for, from its Range headers.
func (s *ovaServer) bytesAsked(t *testing.T) (spans [][2]int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.ranges {
		var a, b int
		if _, err := fmt.Sscanf(r, "bytes=%d-%d", &a, &b); err != nil {
			t.Fatalf("a request had no usable Range header: %q", r)
		}
		spans = append(spans, [2]int{a, b})
	}
	return spans
}

func (s *ovaServer) url() string { return s.Server.URL + "/bucket/web01.ova?" + secretQuery }

func describe(t *testing.T, s *ovaServer, limit int64) (Descriptor, error) {
	t.Helper()
	return Describe(context.Background(), s.Client(), s.url(), limit)
}

func TestDescribeReadsTheDescriptorWithoutTouchingTheDisks(t *testing.T) {
	data, diskStart, _ := buildOVA(t, ovf("efi", "ubuntu64Guest"))
	s := newOVAServer(t, data, true)
	d, err := describe(t, s, 100*gib)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Disks) != 2 {
		t.Fatalf("disks %+v", d.Disks)
	}
	if d.Disks[0].File != "disk1.vmdk" || d.Disks[0].CapacityBytes != 40*gib || d.Disks[0].FileSizeBytes != 3000 {
		t.Fatalf("disk 1 %+v", d.Disks[0])
	}
	if d.Disks[1].File != "disk2.vmdk" || d.Disks[1].CapacityBytes != 20*gib || d.Disks[1].FileSizeBytes != 2000 {
		t.Fatalf("disk 2 %+v", d.Disks[1])
	}
	if d.Firmware != "efi" || d.OSType != "ubuntu64Guest" || d.OSDescription != "Ubuntu Linux (64-bit)" {
		t.Fatalf("firmware/os %+v", d)
	}
	if d.CPUs != 4 || d.MemoryMB != 8192 || d.NICs != 2 {
		t.Fatalf("cpus %d memory %d nics %d", d.CPUs, d.MemoryMB, d.NICs)
	}
	if d.TotalFileBytes != int64(len(data)) {
		t.Fatalf("total %d, want %d", d.TotalFileBytes, len(data))
	}
	spans := s.bytesAsked(t)
	if len(spans) == 0 {
		t.Fatal("no request was made")
	}
	// the headers of the disk members are read to check the sizes the descriptor gives (one block each, and the end block); their content is not
	for _, sp := range spans {
		if sp[1] >= diskStart && !(sp[1]-sp[0]+1 == 512 && sp[0]%512 == 0) {
			t.Fatalf("the server was asked for bytes %d-%d, inside a disk member that starts at %d, and not for one header block", sp[0], sp[1], diskStart)
		}
	}
}

func TestDescribeFirmware(t *testing.T) {
	for _, tc := range []struct{ in, want string }{{"efi", "efi"}, {"bios", "bios"}, {"", "bios"}} {
		data, _, _ := buildOVA(t, ovf(tc.in, "ubuntu64Guest"))
		d, err := describe(t, newOVAServer(t, data, true), 100*gib)
		if err != nil || d.Firmware != tc.want {
			t.Fatalf("firmware %q: got %q, %v", tc.in, d.Firmware, err)
		}
	}
}

func TestDescribeRefusesAServerThatIgnoresRange(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	_, err := describe(t, newOVAServer(t, data, false), 100*gib)
	if help.CodeOf(err) != "ova-range-unsupported" {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeRefusesAFileThatIsNotATar(t *testing.T) {
	s := newOVAServer(t, bytes.Repeat([]byte("not a tar "), 200), true)
	if _, err := describe(t, s, 100*gib); help.CodeOf(err) != "ova-not-tar" {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeRefusesATarWithNoOVF(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "disk1.vmdk", Mode: 0o644, Size: 10})
	_, _ = tw.Write(make([]byte, 10))
	_ = tw.Close()
	if _, err := describe(t, newOVAServer(t, buf.Bytes(), true), 100*gib); help.CodeOf(err) != "ova-no-ovf" {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeRefusesBadOVF(t *testing.T) {
	data, _, _ := buildOVA(t, "<Envelope><oops")
	if _, err := describe(t, newOVAServer(t, data, true), 100*gib); help.CodeOf(err) != "ova-ovf-invalid" {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeRefusesAnOVAOverTheScratchLimit(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	_, err := describe(t, newOVAServer(t, data, true), 4096)
	if help.CodeOf(err) != "plan-ova-over-scratch" || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("got %v", err)
	}
}

func TestSafeURLDropsTheQuery(t *testing.T) {
	for in, want := range map[string]string{
		"https://s3.example/bucket/a.ova?" + secretQuery: "https://s3.example/bucket/a.ova",
		"https://user:pw@s3.example/a.ova?x=1#frag":      "https://s3.example/a.ova",
		"https://s3.example/a.ova":                       "https://s3.example/a.ova",
		"https://alice@s3.example/a%2Fb.ova?x=%22#f%20g": "https://s3.example/a%2Fb.ova",
		"https://s3.example/a%3Fb.ova?sig=SECRET123":     "https://s3.example/a%3Fb.ova",
		"https://s3.example/a.ova#SECRET123":             "https://s3.example/a.ova",
	} {
		if got := SafeURL(in); got != want {
			t.Errorf("SafeURL(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SafeURL("https://%zz?" + secretQuery); strings.Contains(got, "SECRET") {
		t.Errorf("an unparseable URL leaked: %q", got)
	}
}

func TestErrorsNeverCarryTheQuery(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	s := newOVAServer(t, data, false)
	_, err := describe(t, s, 100*gib)
	if err == nil || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("range refusal: %v", err)
	}
	// an unreachable server: the transport's own error names the URL
	s2 := newOVAServer(t, data, true)
	url := s2.url()
	s2.Close()
	_, err = Describe(context.Background(), &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}, url, 1)
	if err == nil || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("unreachable: %v", err)
	}
	// an error status
	s3 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer s3.Close()
	_, err = Describe(context.Background(), s3.Client(), s3.URL+"/a.ova?"+secretQuery, 1)
	if err == nil || strings.Contains(err.Error(), "SECRET123") || !strings.Contains(err.Error(), strconv.Itoa(403)) {
		t.Fatalf("403: %v", err)
	}
}

func TestDescribeRefusesWhatItWillNotRead(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	s := newOVAServer(t, data, true)
	// not https, before any request
	_, err := Describe(context.Background(), s.Client(), strings.Replace(s.url(), "https", "http", 1), 0)
	if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRET123") || len(s.bytesAsked(t)) != 0 {
		t.Fatalf("http: %v", err)
	}
	// a redirect to http
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/a.ova?"+secretQuery, http.StatusFound)
	}))
	defer redir.Close()
	_, err = Describe(context.Background(), redir.Client(), redir.URL+"/a.ova?"+secretQuery, 0)
	if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("redirect to http: %v", err)
	}
	// more than three redirects
	var loop *httptest.Server
	loop = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loop.URL+r.URL.Path+"x?"+secretQuery, http.StatusFound)
	}))
	defer loop.Close()
	_, err = Describe(context.Background(), loop.Client(), loop.URL+"/a?"+secretQuery, 0)
	if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRET123") {
		t.Fatalf("redirect loop: %v", err)
	}
}

func TestTheProductionClientRefusesLoopbackAndMetadataAddresses(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	s := newOVAServer(t, data, true) // listens on 127.0.0.1
	for _, u := range []string{s.url(), "https://169.254.169.254/latest/meta-data?" + secretQuery, "https://[::1]/a.ova?" + secretQuery,
		"https://[fd00::1]/a.ova?" + secretQuery, "https://0.0.0.0/a.ova?" + secretQuery, "https://224.0.0.1/a.ova?" + secretQuery} {
		_, err := Describe(context.Background(), nil, u, 0)
		if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRET123") {
			t.Errorf("%s: %v", SafeURL(u), err)
		}
	}
	if len(s.bytesAsked(t)) != 0 {
		t.Fatal("the loopback server was reached")
	}
	for _, ok := range []string{"10.0.0.5", "192.168.1.1", "172.16.0.1", "8.8.8.8"} {
		if blockedIP(net.ParseIP(ok)) {
			t.Errorf("%s is refused", ok)
		}
	}
}

func TestScratchNeededIsTheOVAPlusItsLargestDiskFilePlusTenPercentRoundedUpToTenGB(t *testing.T) {
	if got := ScratchNeededBytes(100*gib, 40*gib); got != 154*gib {
		t.Fatalf("got %d, want %d", got, 154*gib)
	}
	for _, c := range []struct {
		total, largest int64
		gb             int
	}{{100 * gib, 40 * gib, 160}, {300 * gib, 0, 330}, {1, 1, 10}, {150 * gib, 0, 170}} {
		if got := ScratchNeededGB(c.total, c.largest); got != c.gb {
			t.Errorf("ScratchNeededGB(%d, %d) = %d, want %d", c.total, c.largest, got, c.gb)
		}
	}
	d := Descriptor{Disks: []Disk{{FileSizeBytes: 5}, {FileSizeBytes: 9}, {FileSizeBytes: 7}}}
	if d.LargestDiskFileBytes() != 9 {
		t.Fatalf("largest %d", d.LargestDiskFileBytes())
	}
}

func TestDescribeRefusesAnOVAWhoseCopyAndDiskWouldNotFitTheScratchLimit(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	limit := int64(len(data)) + int64(len(data))/20 // above the file, below the file plus the 10 per cent
	_, err := describe(t, newOVAServer(t, data, true), limit)
	if help.CodeOf(err) != "plan-ova-over-scratch" || !strings.Contains(err.Error(), "--worker-scratch-gb") {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeReportsTheFinalAddressAfterARedirect(t *testing.T) {
	data, _, _ := buildOVA(t, ovf("", "ubuntu64Guest"))
	srv := newOVAServer(t, data, true)
	d, err := describe(t, srv, 100*gib)
	if err != nil || d.FinalURL != "" {
		t.Fatalf("no redirect, so no final address: %q %v", d.FinalURL, err)
	}
}

func TestDescribeRefusesADescriptorThatNamesAMemberTheOVADoesNotHold(t *testing.T) {
	text := strings.Replace(ovf("", "ubuntu64Guest"), `ovf:href="disk2.vmdk"`, `ovf:href="disk9.vmdk"`, 1)
	data, _, _ := buildOVA(t, text)
	_, err := describe(t, newOVAServer(t, data, true), 0)
	if help.CodeOf(err) != "ova-size-mismatch" || strings.Contains(err.Error(), "SECRET123") {
		t.Errorf("%v", err)
	}
}

// govc export.ovf writes File ovf:size values that differ from the tar members; the archive is what is read, so the
// descriptor's number is not a reason to refuse.
func TestDescribeAcceptsADescriptorWhoseSizeDiffersFromTheTarHeaderAndUsesTheHeader(t *testing.T) {
	for name, text := range map[string]string{
		"larger":  strings.Replace(ovf("", "ubuntu64Guest"), `ovf:size="3000"`, `ovf:size="5000000000000"`, 1),
		"smaller": strings.Replace(ovf("", "ubuntu64Guest"), `ovf:size="2000"`, `ovf:size="1"`, 1),
	} {
		data, _, _ := buildOVA(t, text)
		d, err := describe(t, newOVAServer(t, data, true), 0)
		if err != nil || d.Disks[0].FileSizeBytes != 3000 || d.Disks[1].FileSizeBytes != 2000 {
			t.Errorf("%s: %+v %v", name, d.Disks, err)
		}
	}
}

func TestDescribeTakesTheDiskSizesFromTheTarHeaders(t *testing.T) {
	text := strings.NewReplacer(`ovf:size="3000"`, "", `ovf:size="2000"`, "").Replace(ovf("", "ubuntu64Guest"))
	data, _, _ := buildOVA(t, text)
	d, err := describe(t, newOVAServer(t, data, true), 0)
	if err != nil || d.Disks[0].FileSizeBytes != 3000 || d.Disks[1].FileSizeBytes != 2000 || d.LargestDiskFileBytes() != 3000 {
		t.Fatalf("%+v %v", d.Disks, err)
	}
	data, _, _ = buildOVA(t, ovf("", "ubuntu64Guest"))
	if d, err = describe(t, newOVAServer(t, data, true), 0); err != nil || d.Disks[0].FileSizeBytes != 3000 {
		t.Fatalf("%+v %v", d.Disks, err)
	}
}
