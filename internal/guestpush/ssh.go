package guestpush

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Dialer opens a connection to addr, "host:port". The engine's is the worker's: a connection made through it.
type Dialer func(ctx context.Context, addr string) (net.Conn, error)

// SSHConfig is one login to a Linux server as root.
type SSHConfig struct {
	// Addr is the server's private address and port.
	Addr string
	// Dial is how the connection is made; nil dials directly.
	Dial Dialer
	// Password is the recorded root password. The function clears it before it returns. Either it or PrivateKey is given.
	Password []byte
	// PrivateKey is a PEM key that root accepts, for a later login that does not use the password.
	PrivateKey []byte
	// HostKey is the known_hosts line a push returned. When it is set, a server that shows another key gets nothing.
	// The first push has none and trusts the key it is shown: no trusted channel gives the fingerprint of a Classic server.
	HostKey string
}

// Result is what a push found out and what the agent printed.
type Result struct {
	// Output is what install (or uninstall) printed.
	Output string
	// HostKey is the server's host key as a known_hosts line, to pin for the uninstall.
	HostKey string
}

// pushCommand takes the file on standard input: nothing secret is on the command line. It stages the file in a new folder
// that mktemp makes with mode 0700 inside root's home, never at a fixed name, checks its SHA-256, runs install from it, and
// removes the folder, also when a step fails.
func pushCommand(sha256Hex string) string {
	return "umask 077; d=$(mktemp -d -p /root v2v-push.XXXXXXXXXX) || exit 1; trap 'rm -rf \"$d\"' EXIT; " +
		"cat > \"$d/v2v-guest\" && echo '" + sha256Hex + "  '\"$d/v2v-guest\" | sha256sum -c - >/dev/null && chmod 0700 \"$d/v2v-guest\" && \"$d/v2v-guest\" install"
}

const uninstallCommand = guestinstall.BinaryPath + " uninstall"

// PushLinux logs in as root, copies the per-move file and runs its install, on one connection. A refused password is not
// tried again.
func PushLinux(ctx context.Context, cfg SSHConfig, file []byte) (Result, error) {
	defer clear(cfg.Password)
	secrets := []string{string(cfg.Password)}
	if s, _, err := guestlink.Extract(file); err == nil {
		secrets = append(secrets, s.ClientKeyPEM)
	}
	sum := sha256.Sum256(file)
	client, hostKey, err := dialSSH(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	defer client.Close()
	clear(cfg.Password)
	out, errOut, err := runSSH(client, pushCommand(hex.EncodeToString(sum[:])), file)
	if err != nil {
		return Result{}, help.Errorf("agent-push-failed", cfg.Addr, failure(err, errOut, secrets))
	}
	return Result{Output: redact(out, secrets), HostKey: hostKey}, nil
}

// UninstallLinux runs the agent's uninstall and returns what it removed. It needs the host key pinned by the push.
func UninstallLinux(ctx context.Context, cfg SSHConfig) (string, error) {
	defer clear(cfg.Password)
	if cfg.HostKey == "" {
		return "", help.Errorf("agent-uninstall-needs-pin", cfg.Addr)
	}
	secrets := []string{string(cfg.Password), string(cfg.PrivateKey)}
	client, _, err := dialSSH(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer client.Close()
	out, errOut, err := runSSH(client, uninstallCommand, nil)
	if err != nil {
		return redact(out, secrets), help.Errorf("agent-uninstall-failed", cfg.Addr, failure(err, errOut, secrets), CustomerUninstallLinux)
	}
	return redact(out, secrets), nil
}

var errChangedKey = errors.New("the host key changed")

func dialSSH(ctx context.Context, cfg SSHConfig) (*ssh.Client, string, error) {
	host, _, err := net.SplitHostPort(cfg.Addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !(ip.IsPrivate() || ip.IsLoopback()) {
		// a password is sent on the first login: never to an address that is not on the private network
		return nil, "", help.Errorf("agent-address-not-private", cfg.Addr)
	}
	var pinned ssh.PublicKey
	if cfg.HostKey != "" {
		if _, _, pinned, _, _, err = ssh.ParseKnownHosts([]byte(cfg.HostKey)); err != nil {
			return nil, "", help.Errorf("agent-push-failed", cfg.Addr, "the pinned host key cannot be read")
		}
	}
	var auth ssh.AuthMethod
	switch {
	case len(cfg.PrivateKey) > 0:
		signer, err := ssh.ParsePrivateKey(cfg.PrivateKey)
		if err != nil {
			return nil, "", help.Errorf("agent-push-failed", cfg.Addr, "the SSH key cannot be read")
		}
		auth = ssh.PublicKeys(signer)
	case len(cfg.Password) > 0:
		auth = ssh.Password(string(cfg.Password))
	default:
		return nil, "", help.Errorf("agent-push-failed", cfg.Addr, "no password or key was given")
	}
	var seen ssh.PublicKey
	cc := &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{auth},
		// the host key is checked in the handshake, before any password is sent
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if pinned != nil && subtle.ConstantTimeCompare(k.Marshal(), pinned.Marshal()) != 1 {
				return errChangedKey
			}
			seen = k
			return nil
		}}
	dial := cfg.Dial
	if dial == nil {
		dial = func(ctx context.Context, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, "tcp", addr)
		}
	}
	nc, err := dial(ctx, cfg.Addr)
	if err != nil {
		return nil, "", help.Errorf("agent-push-failed", cfg.Addr, "the server did not answer SSH: "+err.Error())
	}
	// a connection through the worker has no deadline of its own
	stop := time.AfterFunc(30*time.Second, func() { nc.Close() })
	defer stop.Stop()
	conn, chans, reqs, err := ssh.NewClientConn(nc, cfg.Addr, cc)
	if err != nil {
		nc.Close()
		switch {
		case errors.Is(err, errChangedKey):
			return nil, "", help.Errorf("agent-host-key-changed", cfg.Addr)
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, "", help.Errorf("agent-login-refused", cfg.Addr, "root", CustomerInstallLinux)
		}
		return nil, "", help.Errorf("agent-push-failed", cfg.Addr, "the SSH login failed: "+err.Error())
	}
	return ssh.NewClient(conn, chans, reqs), knownhosts.Line([]string{host}, seen), nil
}

// runSSH runs one command with stdin on its input and returns its output and the end of its error output.
func runSSH(client *ssh.Client, cmd string, stdin []byte) (string, string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", "", err
	}
	defer sess.Close()
	var out, errOut bytes.Buffer
	sess.Stdout, sess.Stderr = &out, &errOut
	if stdin != nil {
		sess.Stdin = bytes.NewReader(stdin)
	}
	err = sess.Run(cmd)
	return out.String(), errOut.String(), err
}

// failure is the reason a step failed: what the server said last, or the error if it said nothing.
func failure(err error, errOut string, secrets []string) string {
	e := strings.TrimSpace(redact(errOut, secrets))
	if len(e) > 400 {
		e = e[len(e)-400:]
	}
	if e == "" {
		return redact(err.Error(), secrets)
	}
	return e
}

// redact removes every secret from text that is about to be shown. A secret of several lines, such as a PEM key, is
// removed whole and line by line, so a cut or a changed line break still hides it.
func redact(text string, secrets []string) string {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		text = strings.ReplaceAll(text, s, "***")
		for _, line := range strings.Split(s, "\n") {
			if line = strings.TrimSpace(line); len(line) >= 8 && !strings.HasPrefix(line, "-----") {
				text = strings.ReplaceAll(text, line, "***")
			}
		}
	}
	return text
}
