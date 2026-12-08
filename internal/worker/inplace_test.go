package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func contains(args []string, a ...string) bool {
	for i := range args {
		if i+len(a) <= len(args) && strings.Join(args[i:i+len(a)], "\x00") == strings.Join(a, "\x00") {
			return true
		}
	}
	return false
}

func TestInPlaceArgsWindowsUsesVirtioSCSI(t *testing.T) {
	if !contains(InPlaceArgs(true), "--block-driver", "virtio-scsi") {
		t.Fatalf("windows args = %v", InPlaceArgs(true))
	}
	if contains(InPlaceArgs(false), "--block-driver") {
		t.Fatalf("linux args = %v", InPlaceArgs(false))
	}
	if !contains(InPlaceArgs(false), "-i", "libvirtxml") {
		t.Fatalf("args = %v", InPlaceArgs(false))
	}
}

func TestLibvirtXMLListsDevicesAsSCSIDisks(t *testing.T) {
	x := LibvirtXML("v2vmove1", []string{"vdb", "vdc"})
	for _, want := range []string{"<name>v2vmove1</name>", "<source dev='/dev/vdb'/>", "<target dev='sda' bus='scsi'/>", "<source dev='/dev/vdc'/>", "<target dev='sdb' bus='scsi'/>"} {
		if !strings.Contains(x, want) {
			t.Errorf("missing %s in %s", want, x)
		}
	}
}

func TestStartInPlaceSendsXMLAndArgs(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, true, ""); err != nil {
		t.Fatal(err)
	}
	sc := r.last()
	for _, want := range []string{"virtio-scsi", "<source dev=", "virt-v2v-in-place"} {
		if !strings.Contains(sc, want) {
			t.Errorf("script lacks %q:\n%s", want, sc)
		}
	}
}

func TestInPlaceStatusRunningAndDone(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "running\nvirt-v2v: Converting\n", nil })
	st, err := s.InPlaceStatus(context.Background())
	if err != nil || st.Done || st.Dirty || !strings.Contains(st.Tail, "Converting") {
		t.Fatalf("%+v %v", st, err)
	}
	s, _ = newSession(func(string) (string, error) { return "exit 0\nok\n", nil })
	st, err = s.InPlaceStatus(context.Background())
	if err != nil || !st.Done || st.ExitCode != 0 || st.Err() != nil {
		t.Fatalf("%+v %v", st, err)
	}
	s, _ = newSession(func(string) (string, error) { return "exit 1\nboom\n", nil })
	st, _ = s.InPlaceStatus(context.Background())
	if st.Err() == nil || help.CodeOf(st.Err()) != "" {
		t.Fatalf("%+v %v", st, st.Err())
	}
}

func TestInPlaceStatusDirtyNTFS(t *testing.T) {
	out := "exit 1\nvirt-v2v: error: filesystem was mounted read-only, even though we asked for it to be mounted read-write. This usually means that the filesystem was not cleanly unmounted.\n"
	s, _ := newSession(func(string) (string, error) { return out, nil })
	st, err := s.InPlaceStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Dirty || !st.Done || st.ExitCode != 1 {
		t.Fatalf("%+v", st)
	}
	if code := help.CodeOf(st.Err()); code != "ntfs-dirty" {
		t.Fatalf("code = %q, err = %v", code, st.Err())
	}
}

func TestInPlaceStatusUnreadable(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "what\n", nil })
	if _, err := s.InPlaceStatus(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

// P-10.3b: virt-v2v-in-place 2.4.0 rejects --no-trim; trim is turned off by a qemu wrapper that
// changes discard=unmap to discard=ignore, chosen through LIBGUESTFS_HV under the direct backend.
func TestStartInPlaceTurnsTrimOffWithQemuWrapper(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, false, ""); err != nil {
		t.Fatal(err)
	}
	sc := r.last()
	for _, want := range []string{"LIBGUESTFS_BACKEND=direct", "LIBGUESTFS_HV=", "discard=unmap/discard=ignore", "exec /usr/bin/qemu-system-x86_64"} {
		if !strings.Contains(sc, want) {
			t.Errorf("script lacks %q:\n%s", want, sc)
		}
	}
	if strings.Contains(sc, "--no-trim") {
		t.Errorf("script passes --no-trim, which virt-v2v-in-place 2.4.0 rejects:\n%s", sc)
	}
}

// P-10.3b: without VIRTIO_WIN a Windows conversion installs no virtio drivers and still exits 0.
func TestStartInPlaceSuppliesVirtioWinISO(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartInPlace(context.Background(), "v2vmove1", []string{"vdb"}, true, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "VIRTIO_WIN="+quote(virtioWinISO)) {
		t.Errorf("script does not set VIRTIO_WIN=%s:\n%s", virtioWinISO, r.last())
	}
}

func TestInPlaceStatusNoVirtioDriversIsAFailureEvenOnExitZero(t *testing.T) {
	out := "exit 0\nvirt-v2v: warning: there are no virtio drivers available for this version of Windows\nThis guest does not have virtio drivers installed.\n"
	s, _ := newSession(func(string) (string, error) { return out, nil })
	st, err := s.InPlaceStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Done || !st.NoVirtio {
		t.Fatalf("%+v", st)
	}
	if code := help.CodeOf(st.Err()); code != "convert-no-virtio" {
		t.Fatalf("code = %q, err = %v", code, st.Err())
	}
}

func TestInPlaceStatusScriptReportsVirtioLine(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "running\n", nil })
	if _, err := s.InPlaceStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "does not have virtio drivers installed") {
		t.Errorf("status script does not look for the no-virtio line:\n%s", r.last())
	}
}

func TestConversionLogReadsTheWorkersLog(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "fstrim took 0.2s\n", nil })
	got, err := s.ConversionLog(context.Background())
	if err != nil || got != "fstrim took 0.2s\n" {
		t.Fatalf("got %q err %v", got, err)
	}
	if !strings.Contains(r.last(), "/scratch/inplace.log") {
		t.Fatalf("script %q", r.last())
	}
}

// #293: the status used to show kernel lines; the real cause (virt-v2v-in-place's error and libguestfs' "Original
// error:" line, which carries the cryptsetup message) must be what the status carries.
func TestInPlaceStatusCarriesTheErrorLinesNotKernelNoise(t *testing.T) {
	out := "exit 1\n[    0.4] Invalid ELF header magic\n" +
		"virt-v2v-in-place: could not find key to open LUKS encrypted /dev/sda3.\n" +
		"Original error: cryptsetup_open: cryptsetup exited with status 1: Activation of partially decrypted BITLK device is not supported. (0)\n"
	s, _ := newSession(func(string) (string, error) { return out, nil })
	st, err := s.InPlaceStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Tail, "Activation of partially decrypted BITLK device is not supported") {
		t.Errorf("tail lacks the cryptsetup message: %q", st.Tail)
	}
	if strings.Contains(st.Tail, "Invalid ELF header magic") {
		t.Errorf("tail still has kernel noise: %q", st.Tail)
	}
	if e := st.Err(); e == nil || !strings.Contains(e.Error(), "Activation of partially decrypted") {
		t.Errorf("the failure text lacks the cause: %v", e)
	}
}

func TestInPlaceStatusKeepsTheTailWhenThereAreNoErrorLines(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "exit 1\n[ 1.0] Converting\n", nil })
	st, err := s.InPlaceStatus(context.Background())
	if err != nil || !strings.Contains(st.Tail, "Converting") {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestInPlaceStatusScriptReportsErrorLines(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "running\n", nil })
	if _, err := s.InPlaceStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Original error:", "virt-v2v-in-place"} {
		if !strings.Contains(r.last(), want) {
			t.Errorf("status script does not look for %q:\n%s", want, r.last())
		}
	}
}
