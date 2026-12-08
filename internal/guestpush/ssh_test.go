package guestpush

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const testPassword = "classic-root-password-marker"

// fakeLinux is an SSH server that stands for a Classic Linux server: it takes the root password or one key, runs each
// command through reply, and records every command and what was sent to it.
type fakeLinux struct {
	addr         string
	hostKey      ssh.Signer
	userKey      ssh.PublicKey
	mu           sync.Mutex
	passwordSeen int
	keyLogins    int
	commands     []string
	stdins       [][]byte
	// reply answers a command; the default prints what install prints.
	reply func(cmd string) (out, errOut string, code int)
}

func newFakeLinux(t *testing.T) *fakeLinux {
	t.Helper()
	_, hk, _ := ed25519.GenerateKey(rand.Reader)
	hs, err := ssh.NewSignerFromKey(hk)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeLinux{hostKey: hs, reply: func(cmd string) (string, string, int) {
		if strings.HasSuffix(cmd, " uninstall") {
			return "removed file /usr/local/bin/v2v-guest\nremoved dir /var/lib/v2v-guest\n", "", 0
		}
		return "installed for move m-1, worker 10.1.2.3:9443:\n  file /usr/local/bin/v2v-guest\n", "", 0
	}}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.passwordSeen++
			if string(pw) != testPassword {
				return nil, fmt.Errorf("denied")
			}
			return nil, nil
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.userKey == nil || !bytes.Equal(k.Marshal(), f.userKey.Marshal()) {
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

func (f *fakeLinux) serve(nc net.Conn, cfg *ssh.ServerConfig) {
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
				f.mu.Lock()
				f.commands = append(f.commands, cmd)
				f.stdins = append(f.stdins, in)
				f.mu.Unlock()
				out, errOut, code := f.reply(cmd)
				io.WriteString(ch, out)
				io.WriteString(ch.Stderr(), errOut)
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{uint32(code)}))
				ch.Close()
				return
			}
		}()
	}
}

func userKey(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := ssh.NewPublicKey(pub)
	return pem.EncodeToMemory(blk), sp
}

func sshConfig(f *fakeLinux) SSHConfig {
	return SSHConfig{Addr: f.addr, Password: []byte(testPassword), Dial: func(ctx context.Context, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	}}
}

func moveFile(t *testing.T) File {
	t.Helper()
	f, err := Build([]byte("\x7fELF agent"), params(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func secretsOf(t *testing.T, f File) []string {
	t.Helper()
	s, _, err := guestlink.Extract(f.Data)
	if err != nil {
		t.Fatal(err)
	}
	return []string{testPassword, s.ClientKeyPEM, strings.TrimSpace(strings.Split(s.ClientKeyPEM, "\n")[1])}
}

func noSecret(t *testing.T, where string, text string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Fatalf("%s shows a secret: %q", where, text)
		}
	}
}

func TestPushLinuxCopiesTheFileOnInputRunsInstallAndShowsWhatItPrinted(t *testing.T) {
	f := newFakeLinux(t)
	file := moveFile(t)
	res, err := PushLinux(t.Context(), sshConfig(f), file.Data)
	if err != nil {
		t.Fatal(err)
	}
	if f.passwordSeen != 1 {
		t.Fatalf("the password was used %d times", f.passwordSeen)
	}
	if len(f.commands) != 1 || !bytes.Equal(f.stdins[0], file.Data) {
		t.Fatalf("want one command carrying the file on input; got %d commands", len(f.commands))
	}
	sum := sha256.Sum256(file.Data)
	for _, want := range []string{"mktemp -d", "rm -rf", " install", hex.EncodeToString(sum[:]) + "  ", "sha256sum -c"} {
		if !strings.Contains(f.commands[0], want) {
			t.Fatalf("command lacks %q: %s", want, f.commands[0])
		}
	}
	for _, bad := range []string{".v2v-guest-push", "/tmp/"} {
		if strings.Contains(f.commands[0], bad) {
			t.Fatalf("the command stages in a fixed or shared place (%s): %s", bad, f.commands[0])
		}
	}
	if !strings.Contains(res.Output, "installed for move m-1") || !strings.Contains(res.Output, guestinstall.BinaryPath) {
		t.Fatalf("output %q", res.Output)
	}
	fields := strings.Fields(res.HostKey)
	if len(fields) != 3 || fields[0] != "127.0.0.1" {
		t.Fatalf("host key line %q", res.HostKey)
	}
	secrets := secretsOf(t, file)
	for _, c := range f.commands {
		noSecret(t, "a command line", c, secrets)
	}
	noSecret(t, "the output", res.Output, secrets)
}

func TestPushLinuxClearsThePasswordItWasGiven(t *testing.T) {
	f := newFakeLinux(t)
	cfg := sshConfig(f)
	pw := cfg.Password
	if _, err := PushLinux(t.Context(), cfg, moveFile(t).Data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pw), "password") {
		t.Fatalf("the password is still in memory: %q", pw)
	}
}

func TestPushLinuxRefusedLoginStopsAtOnceAndPointsToTheCustomerInstall(t *testing.T) {
	f := newFakeLinux(t)
	cfg := sshConfig(f)
	cfg.Password = []byte("wrong-password-marker")
	_, err := PushLinux(t.Context(), cfg, moveFile(t).Data)
	if help.CodeOf(err) != "agent-login-refused" {
		t.Fatalf("code %q: %v", help.CodeOf(err), err)
	}
	if f.passwordSeen != 1 {
		t.Fatalf("a refused password was tried %d times", f.passwordSeen)
	}
	if !strings.Contains(err.Error(), "sudo ./v2v-guest install") || strings.Contains(err.Error(), "wrong-password-marker") {
		t.Fatalf("error %q", err)
	}
}

func TestPushLinuxNeverSendsThePasswordToAnAddressThatIsNotPrivate(t *testing.T) {
	dialled := 0
	cfg := SSHConfig{Addr: "8.8.8.8:22", Password: []byte(testPassword), Dial: func(context.Context, string) (net.Conn, error) {
		dialled++
		return nil, io.EOF
	}}
	_, err := PushLinux(t.Context(), cfg, moveFile(t).Data)
	if help.CodeOf(err) != "agent-address-not-private" || dialled != 0 {
		t.Fatalf("code %q, dialled %d", help.CodeOf(err), dialled)
	}
}

func TestPushLinuxRefusesAChangedHostKeyBeforeTheLogin(t *testing.T) {
	first := newFakeLinux(t)
	res, err := PushLinux(t.Context(), sshConfig(first), moveFile(t).Data)
	if err != nil {
		t.Fatal(err)
	}
	other := newFakeLinux(t)
	cfg := sshConfig(other)
	cfg.HostKey = res.HostKey
	_, err = PushLinux(t.Context(), cfg, moveFile(t).Data)
	if help.CodeOf(err) != "agent-host-key-changed" {
		t.Fatalf("code %q: %v", help.CodeOf(err), err)
	}
	if other.passwordSeen != 0 {
		t.Fatal("the password reached a server with a changed host key")
	}
}

func TestPushLinuxFailureShowsTheEndOfWhatTheServerSaidWithoutSecrets(t *testing.T) {
	f := newFakeLinux(t)
	file := moveFile(t)
	secrets := secretsOf(t, file)
	f.reply = func(string) (string, string, int) {
		return "", "v2v-guest: kernel too old; password " + testPassword + "\n" + secrets[1], 1
	}
	_, err := PushLinux(t.Context(), sshConfig(f), file.Data)
	if help.CodeOf(err) != "agent-push-failed" || !strings.Contains(err.Error(), "kernel too old") {
		t.Fatalf("code %q: %v", help.CodeOf(err), err)
	}
	noSecret(t, "the error", err.Error(), secrets)
}

func TestUninstallLinuxRunsUninstallAndShowsWhatWasRemoved(t *testing.T) {
	f := newFakeLinux(t)
	res, err := PushLinux(t.Context(), sshConfig(f), moveFile(t).Data)
	if err != nil {
		t.Fatal(err)
	}
	cfg := sshConfig(f)
	cfg.HostKey = res.HostKey
	out, err := UninstallLinux(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if last := f.commands[len(f.commands)-1]; last != guestinstall.BinaryPath+" uninstall" {
		t.Fatalf("command %q", last)
	}
	if !strings.Contains(out, "removed dir /var/lib/v2v-guest") {
		t.Fatalf("output %q", out)
	}
}

func TestUninstallLinuxNeedsThePinnedHostKeyAndWorksWithTheMovesKey(t *testing.T) {
	f := newFakeLinux(t)
	cfg := sshConfig(f)
	if _, err := UninstallLinux(t.Context(), cfg); help.CodeOf(err) != "agent-uninstall-needs-pin" {
		t.Fatalf("code %q", help.CodeOf(err))
	}
	res, err := PushLinux(t.Context(), sshConfig(f), moveFile(t).Data)
	if err != nil {
		t.Fatal(err)
	}
	pem, pub := userKey(t)
	f.userKey = pub
	cfg = SSHConfig{Addr: f.addr, PrivateKey: pem, HostKey: res.HostKey, Dial: cfg.Dial}
	before := f.passwordSeen
	if _, err := UninstallLinux(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if f.keyLogins != 1 || f.passwordSeen != before {
		t.Fatalf("key logins %d, password tries %d", f.keyLogins, f.passwordSeen-before)
	}
}

func TestUninstallLinuxFailureNamesTheCommandToRunByHand(t *testing.T) {
	f := newFakeLinux(t)
	res, err := PushLinux(t.Context(), sshConfig(f), moveFile(t).Data)
	if err != nil {
		t.Fatal(err)
	}
	f.reply = func(string) (string, string, int) { return "", "no such file", 127 }
	cfg := sshConfig(f)
	cfg.HostKey = res.HostKey
	_, err = UninstallLinux(t.Context(), cfg)
	if help.CodeOf(err) != "agent-uninstall-failed" || !strings.Contains(err.Error(), "sudo v2v-guest uninstall") {
		t.Fatalf("code %q: %v", help.CodeOf(err), err)
	}
}
