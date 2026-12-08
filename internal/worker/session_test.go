// Copied from veeam-vpc-restore@14e0e58 internal/worker/session_test.go; changed: the tests of the iSCSI, boot layout, virt-v2v start and status and logout methods are back; added TestLogoutLeavesISCSI and TestConvertWithoutVirtioFails.

package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

type fakeRunner struct {
	mu      sync.Mutex
	scripts []string
	inputs  []string // what RunInput was given on stdin, in step with scripts
	reply   func(script string) (string, error)
}

func (f *fakeRunner) RunInput(ctx context.Context, script string, stdin io.Reader) (string, error) {
	b, _ := io.ReadAll(stdin)
	f.mu.Lock()
	f.inputs = append(f.inputs, string(b))
	f.mu.Unlock()
	return f.Run(ctx, script)
}

func (f *fakeRunner) Run(ctx context.Context, script string) (string, error) {
	f.mu.Lock()
	f.scripts = append(f.scripts, script)
	f.mu.Unlock()
	return f.reply(script)
}

func (f *fakeRunner) last() string { return f.scripts[len(f.scripts)-1] }

func newSession(reply func(string) (string, error)) (*Session, *fakeRunner) {
	r := &fakeRunner{reply: reply}
	return &Session{R: r, Poll: time.Millisecond}, r
}

func TestWaitReadyRetriesUntilMarker(t *testing.T) {
	t.Parallel()
	n := 0
	s, _ := newSession(func(string) (string, error) {
		n++
		if n < 3 {
			return "", errors.New("ssh: connection refused")
		}
		return "ready\n", nil
	})
	if err := s.WaitReady(context.Background(), 30*time.Second); err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestWaitReadyTimesOut(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", errors.New("down") })
	if err := s.WaitReady(context.Background(), 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Fatalf("err = %v", err)
	}
}

func TestEnvHeaderQuotesValues(t *testing.T) {
	t.Parallel()
	h := envHeader(map[string]string{"A": "it's", "B": "x y"})
	if !strings.Contains(h, `A='it'\''s'`) || !strings.Contains(h, "B='x y'") {
		t.Fatalf("header %q", h)
	}
}

// The guest fix script runs inside the guest. Run it here against a fake root.
func TestGuestFixScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(rel string) bool { _, err := os.Stat(filepath.Join(root, rel)); return err == nil }
	read := func(rel string) string { b, _ := os.ReadFile(filepath.Join(root, rel)); return string(b) }

	// a Classic RHEL guest (P-03b): static ifcfg with a hardware address, two route files
	write("etc/sysconfig/network-scripts/ifcfg-eth0", "DEVICE=eth0\nHWADDR=06:00:00:00:00:01\nBOOTPROTO=none\nIPADDR=10.215.86.100\nNETMASK=255.255.255.192\nGATEWAY=10.215.86.65\nDNS1=10.0.80.11\nONBOOT=yes\n")
	write("etc/sysconfig/network-scripts/ifcfg-lo", "DEVICE=lo\nIPADDR=127.0.0.1\n")
	write("etc/sysconfig/network-scripts/route-eth0", "10.0.0.0/8 via 10.215.86.65\n")
	write("etc/sysconfig/network-scripts/route6-eth0", "x\n")
	write("etc/NetworkManager/system-connections/eth0.nmconnection", "[ipv4]\nmethod=manual\naddress1=1.2.3.4/24\n")
	write("etc/NetworkManager/system-connections/dhcp.nmconnection", "[ipv4]\nmethod=auto\n")
	write("etc/udev/rules.d/70-persistent-net.rules", "SUBSYSTEM==\"net\"\n")
	write("var/lib/cloud/instances/i-1/boot-finished", "")
	write("var/lib/cloud/instance", "link")
	write("var/lib/cloud/data/instance-id", "i-1")
	write("var/lib/cloud/sem/config_ssh", "")
	write("var/log/cloud-init.log", "old")
	write("etc/cloud/cloud.cfg.d/99-disable-network-config.cfg", "network: {config: disabled}\n")
	write("etc/cloud/cloud.cfg", "keep me")

	script, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}

	for _, gone := range []string{
		"etc/sysconfig/network-scripts/route-eth0", "etc/sysconfig/network-scripts/route6-eth0",
		"etc/NetworkManager/system-connections/eth0.nmconnection", "etc/udev/rules.d/70-persistent-net.rules",
		"var/lib/cloud/instances", "var/lib/cloud/instance", "var/lib/cloud/data", "var/lib/cloud/sem",
		"var/log/cloud-init.log", "etc/cloud/cloud.cfg.d/99-disable-network-config.cfg",
	} {
		if exists(gone) {
			t.Errorf("%s should have been removed", gone)
		}
	}
	for _, kept := range []string{"etc/NetworkManager/system-connections/dhcp.nmconnection", "etc/cloud/cloud.cfg", "etc/sysconfig/network-scripts/ifcfg-lo"} {
		if !exists(kept) {
			t.Errorf("%s should have been kept", kept)
		}
	}
	ifcfg := read("etc/sysconfig/network-scripts/ifcfg-eth0")
	if !strings.Contains(ifcfg, "BOOTPROTO=dhcp") || !strings.Contains(ifcfg, "ONBOOT=yes") || !strings.Contains(ifcfg, "DEVICE=eth0") {
		t.Errorf("ifcfg not set to DHCP: %q", ifcfg)
	}
	for _, bad := range []string{"IPADDR", "NETMASK", "GATEWAY", "DNS1", "HWADDR"} {
		if strings.Contains(ifcfg, bad) {
			t.Errorf("ifcfg still has %s: %q", bad, ifcfg)
		}
	}
	if !strings.Contains(read("etc/sysconfig/network-scripts/ifcfg-lo"), "IPADDR=127.0.0.1") {
		t.Error("the loopback file must not change")
	}
}

func TestGuestFixScriptOnGuestWithNothingToFix(t *testing.T) {
	t.Parallel()
	root := t.TempDir() // an Ubuntu guest: none of these paths exist
	script, _ := scripts.ReadFile("scripts/guest-fix.sh")
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script must succeed on a guest with nothing to fix: %v\n%s", err, out)
	}
}

func TestLoginISCSIPassesPortalPortAndMount(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.LoginISCSI(context.Background(), "10.250.0.180", 3261, "dd773869-b1e1-4ff7-aba9-ffbb98a1145b"); err != nil {
		t.Fatal(err)
	}
	got := r.last()
	for _, want := range []string{"PORTAL='10.250.0.180'", "PORT='3261'", "MOUNT_ID='dd773869-b1e1-4ff7-aba9-ffbb98a1145b'", "iscsiadm -m discovery"} {
		if !strings.Contains(got, want) {
			t.Errorf("script lacks %q", want)
		}
	}
}

func TestDevicesAndBootLayout(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "sfdisk --json") {
			return `{"partitiontable":{"label":"dos","partitions":[]}}`, nil
		}
		return workerLsblk, nil
	})
	devs, err := s.Devices(context.Background())
	if err != nil || len(devs) != 7 {
		t.Fatalf("%v %d", err, len(devs))
	}
	layout, err := s.BootLayout(context.Background(), "sdb")
	if err != nil || layout != "mbr" {
		t.Fatalf("%q %v", layout, err)
	}
	if !strings.Contains(r.last(), "DEV='sdb'") {
		t.Error("device not passed")
	}
}

func TestConvertStartAndStatus(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "v2v.exit") && !strings.Contains(script, "setsid") {
			return "running\nsome progress line\n", nil
		}
		return "", nil
	})
	spec := ConvertSpec{Name: "vvrr1", SourceDevs: []string{"sdb", "sda"}, TargetDevs: []string{"vdc", "vdb"}}
	if err := s.StartConvert(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	got := r.last()
	for _, want := range []string{"NAME='vvrr1'", "LINKS='vvrr1-sda=/dev/vdc vvrr1-sdb=/dev/vdb'", "virt-v2v", "-i libvirtxml", "-o disk", "-of raw", "DOMAIN_XML=", "/dev/sdb"} {
		if !strings.Contains(got, want) {
			t.Errorf("start script lacks %q", want)
		}
	}
	st, err := s.ConvertStatus(context.Background())
	if err != nil || st.Done || st.Tail == "" {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestConvertStatusExitCodes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		out  string
		done bool
		code int
	}{
		{"exit 0\ndone\n", true, 0},
		{"exit 1\nvirt-v2v: error: boom\n", true, 1},
	} {
		s, _ := newSession(func(string) (string, error) { return c.out, nil })
		st, err := s.ConvertStatus(context.Background())
		if err != nil || st.Done != c.done || st.ExitCode != c.code {
			t.Fatalf("%q -> %+v %v", c.out, st, err)
		}
	}
}

func TestRunnerErrorsAreWrappedWithStep(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "", errors.New("exit 1: no target") })
	err := s.LoginISCSI(context.Background(), "p", 1, "m")
	if err == nil || !strings.Contains(err.Error(), "iSCSI") || !strings.Contains(err.Error(), "no target") {
		t.Fatalf("err = %v", err)
	}
}

func TestLogoutLeavesISCSI(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "iscsiadm -m node --logout") {
		t.Errorf("logout script: %s", r.last())
	}
}

// D16: virt-v2v exits 0 when it installed no virtio drivers; the guest would not boot on VPC, so the run fails.
func TestConvertWithoutVirtioFails(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) {
		return "exit 0\nvirt-v2v: warning: this guest does not have virtio drivers installed\n", nil
	})
	st, err := s.ConvertStatus(context.Background())
	if err != nil || !st.Done || st.ExitCode != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	if code := help.CodeOf(st.Err()); code != "convert-no-virtio" {
		t.Fatalf("code = %q, err = %v", code, st.Err())
	}
	script, _ := scripts.ReadFile("scripts/v2v-status.sh")
	if !strings.Contains(string(script), "does not have virtio drivers installed") {
		t.Error("v2v-status.sh does not report the no-virtio line")
	}
}

func TestConvertFailureOnTheBackupPathIsVirtV2VFailed(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) { return "exit 1\nvirt-v2v: error: boom\n", nil })
	st, err := s.ConvertStatus(context.Background())
	if err != nil || !st.Done {
		t.Fatalf("%+v %v", st, err)
	}
	if code := help.CodeOf(st.Err()); code != "virt-v2v-failed" {
		t.Fatalf("code = %q, err = %v", code, st.Err())
	}
	if msg := st.Err().Error(); !strings.Contains(msg, "1") || !strings.Contains(msg, "boom") {
		t.Fatalf("message lacks the exit code or tail: %q", msg)
	}
}

func TestRestoreConversionLogReadsVirtV2VsOwnLog(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "virt-v2v: error\n", nil })
	got, err := s.RestoreConversionLog(context.Background())
	if err != nil || got != "virt-v2v: error\n" {
		t.Fatalf("got %q err %v", got, err)
	}
	if !strings.Contains(r.last(), "/scratch/v2v.log") {
		t.Fatalf("script %q", r.last())
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "dial tcp 10.1.0.9:22: i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// A worker whose port 22 never answers is nearly always behind a security group that does not admit this server, so
// the wait gives up after the unreachable time, long before the ready time, and says so.
func TestWaitReadyNamesTheSecurityGroupWhenPort22NeverAnswers(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) {
		return "", fmt.Errorf("cannot reach the worker at 10.1.0.9:22: %w", timeoutErr{})
	})
	s.UnreachableAfter = 20 * time.Millisecond
	start := time.Now()
	err := s.WaitReady(context.Background(), time.Minute)
	if err == nil || !strings.Contains(err.Error(), "security group") || !strings.Contains(err.Error(), "tcp port 22") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("it waited for the whole ready time")
	}
}

// A refused connection means the worker is up and sshd is not yet listening, which is the normal boot; it keeps waiting.
func TestWaitReadyKeepsWaitingWhileTheWorkerRefusesConnections(t *testing.T) {
	t.Parallel()
	n := 0
	s, _ := newSession(func(string) (string, error) {
		n++
		if n < 30 {
			return "", fmt.Errorf("cannot reach the worker at 10.1.0.9:22: %w", errors.New("connect: connection refused"))
		}
		return "ready\n", nil
	})
	s.UnreachableAfter = time.Millisecond
	if err := s.WaitReady(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestWaitReadyTimeOutAfterConnectingMentionsTheLastError(t *testing.T) {
	t.Parallel()
	s, _ := newSession(func(string) (string, error) {
		return "", errors.New("SSH to the worker at 10.1.0.9:22 failed: unable to authenticate")
	})
	s.UnreachableAfter = time.Millisecond
	err := s.WaitReady(context.Background(), 30*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "unable to authenticate") || strings.Contains(err.Error(), "security group") {
		t.Fatalf("err = %v", err)
	}
}
