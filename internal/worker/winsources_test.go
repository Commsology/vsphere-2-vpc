// Copied from veeam-vpc-restore@14e0e58 internal/worker/winsources_test.go; changed: none.

package worker

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestPrepareWindowsSourcesPassesDevicesAndReturnsOverlays(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) {
		return "/scratch/vvr-overlay-sdb.qcow2\n/scratch/vvr-overlay-sdc.qcow2\n", nil
	})
	got, err := s.PrepareWindowsSources(context.Background(), []string{"sdb", "sdc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "/scratch/vvr-overlay-sdb.qcow2" || got[1] != "/scratch/vvr-overlay-sdc.qcow2" {
		t.Fatalf("overlays = %v", got)
	}
	for _, want := range []string{"DEVS='/dev/sdb /dev/sdc'", "qemu-img create -f qcow2", "qemu-nbd", "ntfsfix -d"} {
		if !strings.Contains(r.last(), want) {
			t.Errorf("script lacks %q", want)
		}
	}
}

func TestPrepareWindowsSourcesNeedsOneOverlayPerDevice(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "/scratch/vvr-overlay-sdb.qcow2\n", nil })
	if _, err := s.PrepareWindowsSources(context.Background(), []string{"sdb", "sdc"}); err == nil {
		t.Fatal("want error when an overlay is missing")
	}
}

func TestPrepareWindowsSourcesErrorIsPlain(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", errors.New("exit 1: ntfsfix failed") })
	_, err := s.PrepareWindowsSources(context.Background(), []string{"sdb"})
	if err == nil || !strings.Contains(err.Error(), "NTFS") || !strings.Contains(err.Error(), "ntfsfix failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestReleaseWindowsSourcesRunsAtLogoutOnlyAfterPrepare(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "/scratch/vvr-overlay-sdb.qcow2\n", nil })
	if err := s.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 1 {
		t.Fatalf("a Linux logout runs one script, ran %d", len(r.scripts))
	}
	if _, err := s.PrepareWindowsSources(context.Background(), []string{"sdb"}); err != nil {
		t.Fatal(err)
	}
	r.scripts = nil
	if err := s.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 2 || !strings.Contains(r.scripts[0], "qemu-nbd -d") || !strings.Contains(r.scripts[1], "iscsiadm -m node --logout") {
		t.Fatalf("logout must release the overlays before leaving iSCSI: %v", r.scripts)
	}
}

func TestReleaseWindowsSourcesCanBeRunOnItsOwn(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.ReleaseWindowsSources(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "rm -f /scratch/vvr-overlay-") {
		t.Errorf("release script: %s", r.last())
	}
}

func TestLibvirtXMLFilesDescribesQcow2Overlays(t *testing.T) {
	t.Parallel()
	x := LibvirtXMLFiles("vvrr1", []string{"/scratch/vvr-overlay-sdb.qcow2", "/scratch/vvr-overlay-sda.qcow2"})
	for _, want := range []string{
		"<name>vvrr1</name>",
		"<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/scratch/vvr-overlay-sdb.qcow2'/><target dev='sda' bus='scsi'/></disk>",
		"<source file='/scratch/vvr-overlay-sda.qcow2'/><target dev='sdb' bus='scsi'/>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("xml lacks %q:\n%s", want, x)
		}
	}
}

func TestStartConvertOptionsDependOnFamily(t *testing.T) {
	t.Parallel()
	linux, lr := newSession(func(string) (string, error) { return "", nil })
	if err := linux.StartConvert(context.Background(), ConvertSpec{Name: "n", SourceDevs: []string{"sdb"}, TargetDevs: []string{"vdc"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lr.last(), "V2V_OPTS=''") || strings.Contains(lr.last(), "block-driver") || strings.Contains(lr.last(), "qcow2") {
		t.Errorf("Linux must get no extra option:\n%s", lr.last())
	}

	win, wr := newSession(func(string) (string, error) { return "", nil })
	spec := ConvertSpec{Name: "n", SourceDevs: []string{"sdb"}, TargetDevs: []string{"vdc"}, Windows: true, Overlays: []string{"/scratch/vvr-overlay-sdb.qcow2"}}
	if err := win.StartConvert(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"V2V_OPTS='--block-driver virtio-scsi'", "qcow2", "/scratch/vvr-overlay-sdb.qcow2"} {
		if !strings.Contains(wr.last(), want) {
			t.Errorf("Windows start script lacks %q:\n%s", want, wr.last())
		}
	}
	if strings.Contains(wr.last(), "<source dev=") {
		t.Error("Windows must read the overlay, never the presented device")
	}
}

func TestStartConvertWindowsNeedsOverlays(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", nil })
	err := s.StartConvert(context.Background(), ConvertSpec{Name: "n", SourceDevs: []string{"sdb"}, TargetDevs: []string{"vdc"}, Windows: true})
	if err == nil || !strings.Contains(err.Error(), "overlay") {
		t.Fatalf("err = %v", err)
	}
}

func TestEveryScriptIsValidShell(t *testing.T) {
	t.Parallel()
	entries, err := scripts.ReadDir("scripts")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		body, _ := scripts.ReadFile("scripts/" + e.Name())
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(string(body))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", e.Name(), err, out)
		}
	}
}
