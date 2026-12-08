package ocpv

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const testToken = "sha256~s3cr3t-cluster-token"

// kube is a TLS API server that answers the paths of its map with the JSON of the map, 404 for any other, and counts the
// requests. Every request must carry the bearer token.
type kube struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	paths    []string
	answers  map[string]string
	status   map[string]int
	echoAuth bool
}

func newKube(t *testing.T, answers map[string]string) *kube {
	k := &kube{t: t, answers: answers, status: map[string]int{}}
	k.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		k.paths = append(k.paths, r.URL.EscapedPath())
		k.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"kind":"Status","message":"Unauthorized"}`))
			return
		}
		if code, ok := k.status[r.URL.Path]; ok {
			w.WriteHeader(code)
			msg := "denied"
			if k.echoAuth {
				msg = "token " + testToken + " may not read this"
			}
			_, _ = w.Write([]byte(`{"kind":"Status","message":"` + msg + `"}`))
			return
		}
		body, ok := k.answers[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"kind":"Status","reason":"NotFound","message":"not found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(k.srv.Close)
	return k
}

func (k *kube) client() *Client {
	c, err := New(Config{URL: k.srv.URL, Token: testToken, InsecureTLS: true})
	if err != nil {
		k.t.Fatal(err)
	}
	return c
}

func (k *kube) requests() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.paths)
}

const vmPath = "/apis/kubevirt.io/v1/namespaces/v2v-b17/virtualmachines/web01"
const vmiPath = "/apis/kubevirt.io/v1/namespaces/v2v-b17/virtualmachineinstances/web01"

func pvc(size string) string {
	return `{"kind":"PersistentVolumeClaim","spec":{"resources":{"requests":{"storage":"` + size + `"}}},"status":{"capacity":{"storage":"` + size + `"}}}`
}

// runningVM is a VM with an EFI bootloader, 2 cores and 2 threads, 8Gi, a boot DataVolume, a PVC data disk, a cdrom and a cloud-init volume.
const runningVM = `{
 "metadata":{"name":"web01","namespace":"v2v-b17"},
 "spec":{"runStrategy":"Always","template":{"spec":{
  "domain":{
   "cpu":{"cores":2,"sockets":1,"threads":2},
   "memory":{"guest":"8Gi"},
   "firmware":{"bootloader":{"efi":{}}},
   "devices":{
    "disks":[
     {"name":"data","disk":{"bus":"virtio"}},
     {"name":"rootdisk","bootOrder":1,"disk":{"bus":"virtio"}},
     {"name":"installer","cdrom":{"bus":"sata"}},
     {"name":"cloudinitdisk","disk":{"bus":"virtio"}}],
    "interfaces":[{"name":"default","macAddress":"02:AB:CD:00:00:01","masquerade":{}},{"name":"second","bridge":{}}]}},
  "volumes":[
   {"name":"data","persistentVolumeClaim":{"claimName":"web01-data"}},
   {"name":"rootdisk","dataVolume":{"name":"web01-root"}},
   {"name":"installer","persistentVolumeClaim":{"claimName":"iso"}},
   {"name":"cloudinitdisk","cloudInitNoCloud":{"userData":"#cloud-config"}}]}}},
 "status":{"printableStatus":"Running"}}`

const runningVMI = `{
 "metadata":{"name":"web01"},
 "status":{
  "guestOSInfo":{"id":"ubuntu","name":"Ubuntu","prettyName":"Ubuntu 24.04.1 LTS","version":"24.04.1 LTS (Noble Numbat)","versionId":"24.04"},
  "interfaces":[
   {"name":"default","mac":"02:ab:cd:00:00:01","ipAddress":"10.0.2.2","ipAddresses":["10.0.2.2","fe80::1"]},
   {"name":"second","mac":"02:ab:cd:00:00:02","ipAddress":"192.168.5.20","ipAddresses":["192.168.5.20"]}]}}`

func runningKube(t *testing.T) *kube {
	return newKube(t, map[string]string{
		vmPath:  runningVM,
		vmiPath: runningVMI,
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/web01-root": pvc("40Gi"),
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/web01-data": pvc("21474836480"),
	})
}

func TestDescribeVMReadsTheMachine(t *testing.T) {
	k := runningKube(t)
	vm, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Name != "web01" || vm.Namespace != "v2v-b17" || vm.Status != "Running" || vm.RunStrategy != "Always" || vm.Firmware != "efi" ||
		vm.CPUs != 4 || vm.MemoryMB != 8192 {
		t.Fatalf("%+v", vm)
	}
	if len(vm.Disks) != 3 {
		t.Fatalf("the cdrom is not a disk to carry; got %+v", vm.Disks)
	}
	data, root := vm.Disks[0], vm.Disks[1]
	if data.Name != "data" || data.Kind != KindPVC || data.Claim != "web01-data" || data.SizeBytes != 20<<30 || data.BootOrder != 0 {
		t.Fatalf("%+v", data)
	}
	if root.Name != "rootdisk" || root.Kind != KindDataVolume || root.Claim != "web01-root" || root.SizeBytes != 40<<30 || root.BootOrder != 1 {
		t.Fatalf("%+v", root)
	}
	if vm.Disks[2].Name != "cloudinitdisk" || vm.Disks[2].Kind != KindOther {
		t.Fatalf("a volume that holds no VM data is kept as other: %+v", vm.Disks[2])
	}
	if len(vm.NICs) != 2 || vm.NICs[0].Name != "default" || vm.NICs[0].MAC != "02:ab:cd:00:00:01" || vm.NICs[0].IPs[0] != "10.0.2.2" ||
		vm.NICs[1].MAC != "02:ab:cd:00:00:02" || vm.NICs[1].IPs[0] != "192.168.5.20" {
		t.Fatalf("%+v", vm.NICs)
	}
	if vm.GuestID != "ubuntu" || vm.GuestVersionID != "24.04" || vm.GuestName != "Ubuntu" || !vm.HasInstance {
		t.Fatalf("%+v", vm)
	}
}

func TestDescribeVMStoppedBiosDefaults(t *testing.T) {
	k := newKube(t, map[string]string{
		vmPath: `{"metadata":{"name":"web01"},"spec":{"running":false,"template":{"spec":{"domain":{
		  "resources":{"requests":{"memory":"2048Mi"}},
		  "devices":{"disks":[{"name":"root","disk":{}}],"interfaces":[{"name":"default"}]}},
		 "volumes":[{"name":"root","persistentVolumeClaim":{"claimName":"root"}}]}}},"status":{"printableStatus":"Stopped"}}`,
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/root": pvc("10Gi"),
	})
	vm, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Firmware != "bios" || vm.CPUs != 1 || vm.MemoryMB != 2048 || vm.Status != "Stopped" || vm.HasInstance || vm.GuestID != "" || vm.RunStrategy != "Halted" {
		t.Fatalf("%+v", vm)
	}
	if len(vm.NICs) != 1 || vm.NICs[0].MAC != "" {
		t.Fatalf("%+v", vm.NICs)
	}
}

func TestDescribeVMKindsOfVolume(t *testing.T) {
	k := newKube(t, map[string]string{
		vmPath: `{"metadata":{"name":"web01"},"spec":{"runStrategy":"Halted","template":{"spec":{"domain":{"devices":{"disks":[
		  {"name":"a","disk":{}},{"name":"b","disk":{}},{"name":"c","disk":{}},{"name":"d","disk":{}},{"name":"e","disk":{}},{"name":"f","disk":{}}]}},
		 "volumes":[
		  {"name":"a","containerDisk":{"image":"quay.io/x"}},
		  {"name":"b","hostDisk":{"path":"/d","type":"Disk"}},
		  {"name":"c","emptyDisk":{"capacity":"1Gi"}},
		  {"name":"d","ephemeral":{"persistentVolumeClaim":{"claimName":"x"}}},
		  {"name":"e","persistentVolumeClaim":{"claimName":"hot","hotpluggable":true}},
		  {"name":"f","dataVolume":{"name":"hotdv","hotpluggable":true}}]}}},"status":{"printableStatus":"Stopped"}}`,
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/hot":   pvc("1Gi"),
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/hotdv": pvc("1Gi"),
	})
	vm, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{KindContainerDisk, KindHostDisk, KindEmptyDisk, KindEphemeral, KindPVC, KindDataVolume}
	for i, w := range want {
		if vm.Disks[i].Kind != w {
			t.Errorf("disk %d: %s, want %s", i, vm.Disks[i].Kind, w)
		}
	}
	if vm.Disks[4].Hotplug != true || vm.Disks[5].Hotplug != true || vm.Disks[0].Hotplug {
		t.Errorf("hotplug: %+v", vm.Disks)
	}
}

func TestDescribeVMHotplugSeenOnTheInstance(t *testing.T) {
	k := newKube(t, map[string]string{
		vmPath: `{"metadata":{"name":"web01"},"spec":{"template":{"spec":{"domain":{"devices":{"disks":[{"name":"r","disk":{}},{"name":"x","disk":{}}]}},
		 "volumes":[{"name":"r","persistentVolumeClaim":{"claimName":"r"}},{"name":"x","persistentVolumeClaim":{"claimName":"x"}}]}}},"status":{"printableStatus":"Running"}}`,
		vmiPath: `{"status":{"volumeStatus":[{"name":"r"},{"name":"x","hotplugVolume":{"attachPodName":"hp"}}]}}`,
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/r": pvc("1Gi"),
		"/api/v1/namespaces/v2v-b17/persistentvolumeclaims/x": pvc("1Gi"),
	})
	vm, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Disks[0].Hotplug || !vm.Disks[1].Hotplug {
		t.Fatalf("%+v", vm.Disks)
	}
}

func TestDescribeVMSizeFromTheDataVolumeWhenThePVCIsNotThereYet(t *testing.T) {
	k := newKube(t, map[string]string{
		vmPath: `{"metadata":{"name":"web01"},"spec":{"template":{"spec":{"domain":{"devices":{"disks":[{"name":"r","disk":{}},{"name":"s","disk":{}}]}},
		 "volumes":[{"name":"r","dataVolume":{"name":"r"}},{"name":"s","dataVolume":{"name":"s"}}]}}},"status":{"printableStatus":"Stopped"}}`,
		"/apis/cdi.kubevirt.io/v1beta1/namespaces/v2v-b17/datavolumes/r": `{"spec":{"storage":{"resources":{"requests":{"storage":"5Gi"}}}}}`,
	})
	vm, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Disks[0].SizeBytes != 5<<30 || vm.Disks[1].SizeBytes != 0 {
		t.Fatalf("a size nobody reports is 0: %+v", vm.Disks)
	}
}

func TestNamesAreCheckedBeforeAnyRequest(t *testing.T) {
	k := runningKube(t)
	c := k.client()
	for _, bad := range []string{"", "../x", "a/b", "a%2Fb", "%2e%2e", "UPPER", "a.b", "-a", "a-", "web 01", "web01?x=1", "web01#f", strings.Repeat("a", 64), "a\nb", "ünï"} {
		if _, err := c.DescribeVM(context.Background(), "v2v-b17", bad); help.CodeOf(err) != "ocpv-name-invalid" {
			t.Errorf("vm %q: %v", bad, err)
		}
		if _, err := c.DescribeVM(context.Background(), bad, "web01"); help.CodeOf(err) != "ocpv-name-invalid" {
			t.Errorf("namespace %q: %v", bad, err)
		}
		if _, err := c.ListVMs(context.Background(), bad); help.CodeOf(err) != "ocpv-name-invalid" {
			t.Errorf("list namespace %q: %v", bad, err)
		}
	}
	if n := k.requests(); n != 0 {
		t.Fatalf("%d requests were made for names that are not valid", n)
	}
}

func TestAClaimNameThatIsNotAName(t *testing.T) {
	k := newKube(t, map[string]string{
		vmPath: `{"metadata":{"name":"web01"},"spec":{"template":{"spec":{"domain":{"devices":{"disks":[{"name":"r","disk":{}}]}},
		 "volumes":[{"name":"r","persistentVolumeClaim":{"claimName":"../../secrets/x"}}]}}},"status":{"printableStatus":"Stopped"}}`,
	})
	_, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if help.CodeOf(err) != "ocpv-name-invalid" {
		t.Fatal(err)
	}
	for _, p := range k.paths {
		if strings.Contains(p, "secrets") || strings.Contains(p, "..") {
			t.Fatalf("request %s", p)
		}
	}
}

func TestErrorsNeverHoldTheToken(t *testing.T) {
	k := runningKube(t)
	k.echoAuth = true
	k.status[vmPath] = 403
	_, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if help.CodeOf(err) != "ocpv-access-denied" || strings.Contains(err.Error(), testToken) {
		t.Fatalf("%v", err)
	}
	k.status[vmPath] = 500
	_, err = k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if help.CodeOf(err) != "ocpv-request-failed" || strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "500") {
		t.Fatalf("%v", err)
	}
	// a wrong token is refused with 401
	c, _ := New(Config{URL: k.srv.URL, Token: "wrong", InsecureTLS: true})
	_, err = c.DescribeVM(context.Background(), "v2v-b17", "web01")
	if help.CodeOf(err) != "ocpv-access-denied" || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("%v", err)
	}
}

func TestVMNotFound(t *testing.T) {
	k := runningKube(t)
	_, err := k.client().DescribeVM(context.Background(), "v2v-b17", "nope")
	if help.CodeOf(err) != "ocpv-vm-not-found" {
		t.Fatal(err)
	}
}

func TestAnswerThatIsNotJSON(t *testing.T) {
	k := newKube(t, map[string]string{vmPath: "<html>"})
	_, err := k.client().DescribeVM(context.Background(), "v2v-b17", "web01")
	if help.CodeOf(err) != "ocpv-output-unreadable" {
		t.Fatal(err)
	}
}

func TestListVMs(t *testing.T) {
	k := newKube(t, map[string]string{
		"/apis/kubevirt.io/v1/namespaces/v2v-b17/virtualmachines": `{"items":[
		 {"metadata":{"name":"b"},"status":{"printableStatus":"Running"}},
		 {"metadata":{"name":"a"},"spec":{"template":{"spec":{"domain":{"firmware":{"bootloader":{"efi":{}}}}}}},"status":{"printableStatus":"Stopped"}}]}`,
	})
	vms, err := k.client().ListVMs(context.Background(), "v2v-b17")
	if err != nil || len(vms) != 2 || vms[0].Name != "b" || vms[0].Status != "Running" || vms[0].Firmware != "bios" || vms[1].Name != "a" || vms[1].Status != "Stopped" || vms[1].Firmware != "efi" {
		t.Fatalf("%+v %v", vms, err)
	}
}

func TestTheCertificateIsCheckedUnlessToldOtherwise(t *testing.T) {
	k := runningKube(t)
	c, err := New(Config{URL: k.srv.URL, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DescribeVM(context.Background(), "v2v-b17", "web01"); help.CodeOf(err) != "ocpv-request-failed" || strings.Contains(err.Error(), testToken) {
		t.Fatalf("an untrusted certificate must fail: %v", err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: k.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = New(Config{URL: k.srv.URL, Token: testToken, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DescribeVM(context.Background(), "v2v-b17", "web01"); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(bad, []byte("nothing"), 0o600)
	if _, err := New(Config{URL: k.srv.URL, Token: testToken, CAFile: bad}); help.CodeOf(err) != "ocpv-ca-file-unusable" {
		t.Fatal(err)
	}
}

func TestParseQuantity(t *testing.T) {
	for in, want := range map[string]int64{"1Gi": 1 << 30, "512Mi": 512 << 20, "20Ki": 20 << 10, "1Ti": 1 << 40, "1G": 1e9, "500M": 5e8, "2k": 2000, "1234": 1234, "0": 0} {
		if got, ok := parseQuantity(in); !ok || got != want {
			t.Errorf("%s: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "Gi", "1.5Gi", "x", "-1Gi", "1Zi"} {
		if _, ok := parseQuantity(in); ok {
			t.Errorf("%q parsed", in)
		}
	}
}
