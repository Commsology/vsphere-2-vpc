package rescue

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const testPassword = "rescue-root-password-marker"

// fakeRescue is an SSH server that stands for the rescue system: it takes the root password and the move's key, runs each
// command through handle, and records every command and what was sent to it.
type fakeRescue struct {
	t        *testing.T
	addr     string
	hostKey  ssh.Signer
	userKey  ssh.PublicKey
	mu       sync.Mutex
	commands []string
	stdins   []string
	// authFailures is how many password logins are refused before one is accepted
	authFailures int
	passwordSeen int
	keyLogins    int
	refuseKey    bool
	// cmdline is what /proc/cmdline holds; passwordLogin is what sshd -T says once the drop-in is written
	cmdline       string
	passwordLogin string
	disks         string
}

// The kernel command lines captured on 5 December 2026: the Classic rescue system (a Rocky 9 live image) and an Ubuntu
// 24.04 guest.
const (
	rescueCmdline = "BOOT_IMAGE=vmlinuz0 initrd=initrd0.img root=live:CDLABEL=rockylinux9_rescuelayer rootfstype=auto ro rd.live.image quiet  rd.luks=0 rd.md=0 rd.dm=0"
	guestCmdline  = "BOOT_IMAGE=/boot/vmlinuz-6.8.0-31-generic root=UUID=6c1a7c0e-3b0f-4f43-9d7e-0d4c1f1b7a11 ro"
)

func newFakeRescue(t *testing.T, userKey ssh.PublicKey) *fakeRescue {
	t.Helper()
	_, hk, _ := ed25519.GenerateKey(rand.Reader)
	hs, err := ssh.NewSignerFromKey(hk)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRescue{t: t, hostKey: hs, userKey: userKey, cmdline: rescueCmdline, passwordLogin: "no",
		disks: "xvda 26843545600 disk\nxvdb 2147483648 disk\nxvdc 26843545600 disk\nxvdi 67108864 disk\nsr0 1073741312 rom\nloop0 500000000 loop\n"}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.passwordSeen++
			if string(pw) != testPassword || f.authFailures > 0 {
				if string(pw) == testPassword {
					f.authFailures--
				}
				return nil, fmt.Errorf("denied")
			}
			return nil, nil
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.refuseKey || !bytes.Equal(k.Marshal(), f.userKey.Marshal()) {
				return nil, fmt.Errorf("denied")
			}
			f.keyLogins++
			return nil, nil
		},
	}
	cfg.AddHostKey(hs)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.addr = l.Addr().String()
	go func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(nc, cfg)
		}
	}()
	return f
}

func (f *fakeRescue) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	defer nc.Close()
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		ch, creqs, err := nch.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range creqs {
				if r.Type != "exec" {
					r.Reply(false, nil)
					continue
				}
				r.Reply(true, nil)
				cmd := string(r.Payload[4:])
				in, _ := io.ReadAll(ch)
				out, code := f.handle(cmd, string(in))
				io.WriteString(ch, out)
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{uint32(code)}))
				ch.Close()
				return
			}
		}()
	}
}

func (f *fakeRescue) handle(cmd, in string) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, cmd)
	f.stdins = append(f.stdins, in)
	switch {
	case strings.Contains(cmd, "/proc/cmdline"):
		return f.cmdline + "\n", 0
	case strings.Contains(cmd, "lsblk"):
		return f.disks, 0
	case strings.Contains(cmd, "sshd -T"):
		return "passwordauthentication " + f.passwordLogin + "\n", 0
	}
	return "", 0
}

func (f *fakeRescue) ran(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.commands {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

func privateKey(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := ssh.NewPublicKey(pub)
	return pem.EncodeToMemory(blk), sp
}

func config(f *fakeRescue, key []byte) Config {
	return Config{Addr: f.addr, Dial: func(ctx context.Context, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	}, Password: []byte(testPassword), PrivateKey: key, Agent: []byte("AGENT-BYTES"), Marker: "marker-123", Wait: 3 * time.Second, Retry: 5 * time.Millisecond,
		Verify: func(context.Context) error { return nil }}
}

func TestPrepareLogsInOnceSwapsToTheKeyClosesPasswordLoginAndReportsTheDisks(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	cfg := config(f, key)
	res, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if f.passwordSeen != 1 {
		t.Fatalf("the password was used %d times", f.passwordSeen)
	}
	if f.keyLogins != 2 {
		t.Fatalf("the key was used %d times (once to prove it works, once after sshd reloaded)", f.keyLogins)
	}
	// every disk, by name order as the system lists them; a rom and a loop device are not disks
	want := []Disk{{"/dev/xvda", 26843545600}, {"/dev/xvdb", 2147483648}, {"/dev/xvdc", 26843545600}, {"/dev/xvdi", 67108864}}
	if fmt.Sprint(res.Disks) != fmt.Sprint(want) {
		t.Fatalf("disks %v", res.Disks)
	}
	hostLine := strings.Fields(res.HostKey)
	if len(hostLine) != 3 || hostLine[0] != "127.0.0.1" || hostLine[1] != f.hostKey.PublicKey().Type() {
		t.Fatalf("host key line %q", res.HostKey)
	}
	if got := strings.Join(f.stdins, "|"); !strings.Contains(got, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))) || !strings.Contains(got, "AGENT-BYTES") || !strings.Contains(got, "marker-123") {
		t.Fatalf("the key, the agent and the marker were not sent: %q", got)
	}
	if f.ran("sshd -T") != 1 || f.ran("PasswordAuthentication no") != 1 {
		t.Fatalf("password login was not closed and checked: %v", f.commands)
	}
	if cfg.Password[0] != 0 {
		t.Fatal("the password was not cleared")
	}
}

func TestThePasswordIsInNoCommandInputOrError(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	if _, err := Prepare(t.Context(), config(f, key)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(f.commands, "\n") + strings.Join(f.stdins, "\n")
	if strings.Contains(all, testPassword) {
		t.Fatal("the password was sent in a command or its input")
	}
	f2 := newFakeRescue(t, pub)
	f2.authFailures = 100
	_, err := Prepare(t.Context(), config(f2, key))
	if err == nil || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("%v", err)
	}
}

func TestPrepareStopsBeforeAnyChangeWhenTheSystemIsNotARescueSystem(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	f.cmdline = guestCmdline
	_, err := Prepare(t.Context(), config(f, key))
	if help.CodeOf(err) != "classic-not-in-rescue" {
		t.Fatalf("%v", err)
	}
	if f.ran("authorized_keys") != 0 || f.ran("v2v-agent") != 0 || f.ran("sshd") != 0 {
		t.Fatalf("something was changed on a system that is not rescue: %v", f.commands)
	}
}

func TestOnlyALiveImageCommandLineIsTheRescueSystem(t *testing.T) {
	for name, tc := range map[string]struct {
		cmdline string
		rescue  bool
	}{
		"the Classic rescue system":                  {rescueCmdline, true},
		"a guest with its root on a disk by UUID":    {guestCmdline, false},
		"a guest with its root on device-mapper LVM": {"BOOT_IMAGE=/vmlinuz root=/dev/mapper/vg-root ro rd.lvm.lv=vg/root", false},
		"rd.live.image without a live root":          {"BOOT_IMAGE=vmlinuz root=UUID=1234 ro rd.live.image", false},
		"a live root without rd.live.image":          {"BOOT_IMAGE=vmlinuz root=live:CDLABEL=x ro", false},
		"rd.live.image only inside another word":     {"BOOT_IMAGE=vmlinuz root=live:CDLABEL=x ro xrd.live.image rd.live.imagefoo", false},
		"an empty command line":                      {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := isLiveImage(tc.cmdline); got != tc.rescue {
				t.Fatalf("isLiveImage(%q) = %v", tc.cmdline, got)
			}
		})
	}
}

func TestTheRefusalSaysWhatKernelCommandLineWasSeen(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	f.cmdline = "BOOT_IMAGE=/vmlinuz root=/dev/mapper/vg-root ro"
	_, err := Prepare(t.Context(), config(f, key))
	if help.CodeOf(err) != "classic-not-in-rescue" || !strings.Contains(err.Error(), "/dev/mapper/vg-root") ||
		!strings.Contains(err.Error(), "not a live image") {
		t.Fatalf("%v", err)
	}
}

// dialSequence sends the first connections to the servers in order and every later one to the last.
func dialSequence(servers ...*fakeRescue) func(context.Context, string) (net.Conn, error) {
	n := 0
	return func(ctx context.Context, _ string) (net.Conn, error) {
		target := servers[min(n, len(servers)-1)].addr
		n++
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", target)
	}
}

func TestPrepareWaitsPastAnOldSystemThatAnswersFirstAndTakesTheRescueSystemsOtherKey(t *testing.T) {
	key, pub := privateKey(t)
	old := newFakeRescue(t, pub)
	old.cmdline = guestCmdline
	rescue := newFakeRescue(t, pub)
	cfg := config(rescue, key)
	cfg.Dial = dialSequence(old, old, rescue)
	res, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Disks) == 0 || rescue.ran("authorized_keys") == 0 {
		t.Fatalf("the rescue system was not prepared: %+v", res)
	}
	for _, c := range old.commands {
		if !strings.Contains(c, "/proc/cmdline") {
			t.Fatalf("a command other than the read-only check ran on the old system: %v", old.commands)
		}
	}
}

func TestOnceTheRescueKeyIsPinnedAChangedKeyIsRefusedWithoutThePassword(t *testing.T) {
	key, pub := privateKey(t)
	old := newFakeRescue(t, pub)
	old.cmdline = guestCmdline
	rescue := newFakeRescue(t, pub)
	rescue.authFailures = 1
	other := newFakeRescue(t, pub)
	cfg := config(rescue, key)
	cfg.Dial = dialSequence(old, rescue, other)
	_, err := Prepare(t.Context(), cfg)
	if help.CodeOf(err) != "classic-rescue-key-refused" || !strings.Contains(err.Error(), "host key changed") {
		t.Fatalf("%v", err)
	}
	if other.passwordSeen != 0 || rescue.passwordSeen != 1 {
		t.Fatalf("the password was sent %d times to the rescue server and %d to the other", rescue.passwordSeen, other.passwordSeen)
	}
}

func TestPrepareWaitsForARescueSystemThatIsNotUpYet(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	cfg := config(f, key)
	real := cfg.Dial
	n := 0
	cfg.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
		n++
		if n <= 3 {
			return nil, fmt.Errorf("connection refused")
		}
		return real(ctx, addr)
	}
	if _, err := Prepare(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareGivesUpWhenTheRescueSystemNeverAnswers(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	cfg := config(f, key)
	cfg.Dial = func(context.Context, string) (net.Conn, error) { return nil, fmt.Errorf("connection refused") }
	cfg.Wait = 50 * time.Millisecond
	if _, err := Prepare(t.Context(), cfg); help.CodeOf(err) != "classic-rescue-not-reachable" {
		t.Fatalf("%v", err)
	}
}

func TestPrepareRetriesOneEarlyRefusalOfTheRecordedPasswordButNotAWrongOne(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	f.authFailures = 1
	if _, err := Prepare(t.Context(), config(f, key)); err != nil {
		t.Fatal(err)
	}
	f2 := newFakeRescue(t, pub)
	cfg := config(f2, key)
	cfg.Password = []byte("wrong")
	_, err := Prepare(t.Context(), cfg)
	if help.CodeOf(err) != "classic-rescue-login-failed" {
		t.Fatalf("%v", err)
	}
	if f2.passwordSeen > 4 {
		t.Fatalf("a wrong password was tried %d times", f2.passwordSeen)
	}
}

func TestPasswordLoginStaysOpenIsAFailure(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	f.passwordLogin = "yes"
	if _, err := Prepare(t.Context(), config(f, key)); help.CodeOf(err) != "classic-rescue-password-login-open" {
		t.Fatalf("%v", err)
	}
}

func TestPasswordLoginIsNotClosedBeforeTheKeyWorks(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	f.refuseKey = true
	_, err := Prepare(t.Context(), config(f, key))
	if help.CodeOf(err) != "classic-rescue-key-refused" {
		t.Fatalf("%v", err)
	}
	if f.ran("PasswordAuthentication") != 0 {
		t.Fatal("password login was closed although the key does not work")
	}
}

// dialOther sends the second and later connections to a server with another host key, as a party that took the address
// over after the first login would.
func TestAChangedHostKeyOnALaterConnectionIsRefused(t *testing.T) {
	key, pub := privateKey(t)
	real := newFakeRescue(t, pub)
	other := newFakeRescue(t, pub)
	cfg := config(real, key)
	n := 0
	cfg.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
		n++
		target := real.addr
		if n > 1 {
			target = other.addr
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", target)
	}
	_, err := Prepare(t.Context(), cfg)
	if help.CodeOf(err) != "classic-rescue-key-refused" || !strings.Contains(err.Error(), "host key changed") {
		t.Fatalf("%v", err)
	}
	if real.ran("PasswordAuthentication") != 0 || other.passwordSeen != 0 {
		t.Fatal("something went on after the host key changed")
	}
}

func TestTheFirstLoginIsOnlyToAPrivateAddress(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	for _, addr := range []string{"169.45.10.20:22", "[2606:4700::1]:22", "web01.example.test:22", "10.215.86.115"} {
		cfg := config(f, key)
		cfg.Addr = addr
		dialed := false
		cfg.Dial = func(context.Context, string) (net.Conn, error) { dialed = true; return nil, fmt.Errorf("no") }
		_, err := Prepare(t.Context(), cfg)
		if help.CodeOf(err) != "classic-rescue-address-not-private" || dialed {
			t.Errorf("%s: %v (dialed %v)", addr, err, dialed)
		}
	}
}

func TestARetryThatPresentsADifferentHostKeyIsRefusedAndThePasswordIsNotSentAgain(t *testing.T) {
	key, pub := privateKey(t)
	first := newFakeRescue(t, pub)
	first.authFailures = 1
	other := newFakeRescue(t, pub)
	cfg := config(first, key)
	n := 0
	cfg.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
		n++
		target := first.addr
		if n > 1 {
			target = other.addr
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", target)
	}
	_, err := Prepare(t.Context(), cfg)
	if help.CodeOf(err) != "classic-rescue-key-refused" || !strings.Contains(err.Error(), "host key changed") {
		t.Fatalf("%v", err)
	}
	if other.passwordSeen != 0 || first.passwordSeen != 1 {
		t.Fatalf("the password was sent %d times to the first server and %d to the second", first.passwordSeen, other.passwordSeen)
	}
}

func TestThePasswordIsNotSentUntilTheAPIConfirmsTheServerIsInRescue(t *testing.T) {
	key, pub := privateKey(t)
	f := newFakeRescue(t, pub)
	cfg := config(f, key)
	cfg.Verify = func(context.Context) error { return fmt.Errorf("the server reports its own system") }
	cfg.Wait = 50 * time.Millisecond
	if _, err := Prepare(t.Context(), cfg); help.CodeOf(err) != "classic-rescue-not-confirmed" || f.passwordSeen != 0 {
		t.Fatalf("%v, password sent %d times", err, f.passwordSeen)
	}
	cfg = config(f, key)
	cfg.Verify = nil
	if _, err := Prepare(t.Context(), cfg); help.CodeOf(err) != "classic-rescue-not-confirmed" || f.passwordSeen != 0 {
		t.Fatalf("a login with no check: %v", err)
	}
	// a check that passes after a while lets the login go on
	cfg = config(f, key)
	n := 0
	cfg.Verify = func(context.Context) error {
		if n++; n < 3 {
			return fmt.Errorf("not yet")
		}
		return nil
	}
	if _, err := Prepare(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
}
