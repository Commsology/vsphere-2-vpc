// Package rescue is the control side's one login to a Classic server's rescue system (spec 5.2 step 4, D227). The recorded
// root password logs in once; the same session installs the move's key, puts the copy agent on the server and marks it,
// and closes password login in the rescue system's memory. From then on only the key is used. The connection goes through
// the worker's own SSH connection, so the password reaches the rescue system and nothing in between but ciphertext.
package rescue

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// MarkerPath is the file in the rescue system's memory that holds the move's marker. A server that restarted into its own
// system has no such file, so a later step that finds it missing stops instead of reading a running disk.
const MarkerPath = "/run/v2v-rescue-marker"

// AgentDir is the folder on the rescue system that holds the copy agent. /run is not used: it may be mounted noexec.
const AgentDir = "/var/lib/v2v-agent"

// Dialer opens a connection to addr, "host:port". The engine's is the worker's: a connection made through it.
type Dialer func(ctx context.Context, addr string) (net.Conn, error)

// Config is one login.
type Config struct {
	// Addr is the rescue system's private address and port.
	Addr string
	Dial Dialer
	// Password is the recorded root password. Prepare clears it before it returns.
	Password []byte
	// PrivateKey is the move's SSH key (PEM); its public half is installed.
	PrivateKey []byte
	// Agent is the copy agent, a static binary.
	Agent []byte
	// Marker is written to MarkerPath.
	Marker string
	// Verify checks through the Classic API that the server is in its rescue system. It is called before each attempt to
	// log in, and the password is not sent unless it returns nil. A Config with no Verify is refused.
	Verify func(ctx context.Context) error
	// Wait is how long the rescue system is given to answer, and Retry the pause between tries.
	Wait, Retry time.Duration
}

// Disk is one disk of the rescue system.
type Disk struct {
	Path      string
	SizeBytes int64
}

// Result is what Prepare found out.
type Result struct {
	// HostKey is the rescue system's host key as a known_hosts line, for the worker to pin.
	HostKey string
	// Disks are the whole disks of the rescue system, in name order. The rescue system names them differently from the
	// guest, so a caller matches them by size.
	Disks []Disk
}

var markerRE = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// isLiveImage reports whether a kernel command line is the rescue system's: a live image, which has the word
// rd.live.image and a root of the form root=live:. A guest's own system never has both, whatever its root file system.
func isLiveImage(cmdline string) bool {
	var word, root bool
	for _, f := range strings.Fields(cmdline) {
		word = word || f == "rd.live.image"
		root = root || strings.HasPrefix(f, "root=live:")
	}
	return word && root
}

// seenRoot is the root= word of a kernel command line, for the refusal; it is "none" when the line has none.
func seenRoot(cmdline string) string {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, "root="); ok {
			return v
		}
	}
	return "none"
}

// authRetries is how many more times a refused password is tried: one login 13 seconds before the system was ready was
// refused once and then accepted (finding S-503), but a wrong password must not wait out the whole time.
const authRetries = 3

// The first login trusts the host key it is shown: the rescue system makes a new key at each boot and no trusted channel
// gives its fingerprint. Every later connection must present that same key (proveKey), and the worker pins it (HostKey).
//
// Prepare waits for the rescue system, logs in with the password, checks that it is a rescue system, installs the key, the
// marker and the agent, proves the key works, closes password login and proves the key still works.
func Prepare(ctx context.Context, cfg Config) (Result, error) {
	defer clear(cfg.Password)
	if !markerRE.MatchString(cfg.Marker) || len(cfg.Agent) == 0 || cfg.Dial == nil {
		return Result{}, errors.New("the rescue login needs a marker, an agent and a dialer")
	}
	host, _, err := net.SplitHostPort(cfg.Addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !(ip.IsPrivate() || ip.IsLoopback()) {
		// the password is sent on the first login: never to an address that is not on the private network (D228)
		return Result{}, help.Errorf("classic-rescue-address-not-private", cfg.Addr)
	}
	if cfg.Verify == nil {
		return Result{}, help.Errorf("classic-rescue-not-confirmed", cfg.Addr, "no check was given")
	}
	signer, err := ssh.ParsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return Result{}, fmt.Errorf("the move's SSH key cannot be read: %w", err)
	}
	client, hostKey, err := login(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	defer client.Close()

	out, err := run(client, "lsblk -dnb -o NAME,SIZE,TYPE", nil)
	if err != nil {
		return Result{}, err
	}
	disks, err := parseDisks(out)
	if err != nil {
		return Result{}, err
	}
	pub := bytes.TrimSpace(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	steps := []struct {
		cmd   string
		stdin []byte
	}{
		{"umask 077; cat > " + MarkerPath, []byte(cfg.Marker + "\n")},
		{"umask 077; mkdir -p /root/.ssh && cat >> /root/.ssh/authorized_keys", append(pub, '\n')},
		{putAgent, cfg.Agent},
	}
	for _, s := range steps {
		if _, err := run(client, s.cmd, s.stdin); err != nil {
			return Result{}, err
		}
	}
	if err := proveKey(ctx, cfg, signer, hostKey); err != nil {
		return Result{}, err
	}
	// the password has done its work: clear it before anything else is asked of the server
	clear(cfg.Password)
	if _, err := run(client, closePasswordLogin, nil); err != nil {
		return Result{}, err
	}
	effective, err := run(client, "sshd -T -C user=root,host=localhost,addr=127.0.0.1 | grep -iE '^(password|kbdinteractive)authentication '", nil)
	if err != nil {
		return Result{}, err
	}
	if !allNo(effective) {
		return Result{}, help.Errorf("classic-rescue-password-login-open", host)
	}
	if err := proveKey(ctx, cfg, signer, hostKey); err != nil {
		return Result{}, err
	}
	return Result{HostKey: knownhosts.Line([]string{host}, hostKey), Disks: disks}, nil
}

// putAgent puts the agent, sent on standard input, in AgentDir as an executable file that appears only when whole.
const putAgent = "umask 077; mkdir -p " + AgentDir + " && chmod 0700 " + AgentDir + " && o=$(findmnt -no OPTIONS --target " + AgentDir +
	") && case ,$o, in *,noexec,*) echo 'the agent folder is mounted noexec' >&2; exit 1;; esac && cat > " + AgentDir + "/v2v-agent.new && chmod 0700 " +
	AgentDir + "/v2v-agent.new && mv -f " + AgentDir + "/v2v-agent.new " + AgentDir + "/v2v-agent"

// closePasswordLogin turns off password and keyboard-interactive login in the rescue system's sshd, which lives in memory,
// and makes sshd read it. The first matching line of sshd's settings wins, so the drop-in is named to sort first.
const closePasswordLogin = "umask 022; mkdir -p /etc/ssh/sshd_config.d && printf 'PasswordAuthentication no\\nKbdInteractiveAuthentication no\\nPermitRootLogin prohibit-password\\n' " +
	"> /etc/ssh/sshd_config.d/00-v2v.conf && { systemctl reload sshd 2>/dev/null || systemctl reload sshd.service 2>/dev/null || kill -HUP \"$(cat /var/run/sshd.pid)\"; }"

func allNo(out string) bool {
	lines := 0
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || !strings.EqualFold(f[1], "no") {
			return false
		}
		lines++
	}
	return lines > 0
}

func parseDisks(out string) ([]Disk, error) {
	var disks []Disk
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 3 {
			return nil, fmt.Errorf("the disk list of the rescue system is not readable: %q", l)
		}
		if f[2] != "disk" {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("the disk list of the rescue system is not readable: %q", l)
		}
		disks = append(disks, Disk{Path: "/dev/" + f[0], SizeBytes: n})
	}
	return disks, nil
}

// login waits for the rescue system and logs in with the password. A connection that fails is tried again until Wait is
// up; a refused password is tried again authRetries times. A running server keeps answering with its own system for
// minutes after the rescue call, so a system whose kernel command line is not a live image is "not up yet": it is closed with nothing
// changed on it, its host key is forgotten, and the rescue system's different key is taken as the first key seen.
func login(ctx context.Context, cfg Config) (*ssh.Client, ssh.PublicKey, error) {
	host, _, _ := net.SplitHostPort(cfg.Addr)
	deadline := time.Now().Add(cfg.Wait)
	refused := 0
	// pinned is the first host key seen. The host key is checked before the password is sent, so a retry that reaches a
	// system with another key is stopped without the password.
	var pinned ssh.PublicKey
	pause := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cfg.Retry):
			return nil
		}
	}
	for {
		var seen ssh.PublicKey
		verr := cfg.Verify(ctx)
		var err error
		if verr == nil {
			pw := string(cfg.Password)
			var client *ssh.Client
			client, err = connect(ctx, cfg, &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.Password(pw)},
				HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
					if pinned != nil && subtle.ConstantTimeCompare(k.Marshal(), pinned.Marshal()) != 1 {
						return errChangedKey
					}
					seen = k
					return nil
				}})
			if err == nil {
				cmdline, ferr := run(client, "cat /proc/cmdline", nil)
				if ferr == nil && isLiveImage(cmdline) {
					return client, seen, nil
				}
				client.Close()
				if ferr != nil {
					return nil, nil, ferr
				}
				pinned = nil
				if time.Now().After(deadline) {
					return nil, nil, help.Errorf("classic-not-in-rescue", host, seenRoot(cmdline))
				}
				if err := pause(); err != nil {
					return nil, nil, err
				}
				continue
			}
			if errors.Is(err, errChangedKey) {
				return nil, nil, help.Errorf("classic-rescue-key-refused", cfg.Addr, errChangedKey)
			}
		} else {
			err = verr
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if seen != nil {
			pinned = seen
			// the system answered and did not take the password
			if refused++; refused > authRetries {
				return nil, nil, help.Errorf("classic-rescue-login-failed", cfg.Addr, err)
			}
		}
		if time.Now().After(deadline) {
			if verr != nil {
				return nil, nil, help.Errorf("classic-rescue-not-confirmed", cfg.Addr, verr)
			}
			return nil, nil, help.Errorf("classic-rescue-not-reachable", cfg.Addr, cfg.Wait.Round(time.Millisecond), err)
		}
		if err := pause(); err != nil {
			return nil, nil, err
		}
	}
}

var errChangedKey = errors.New("the host key changed")

// connect opens one SSH connection through the dialer. The handshake is bounded: a connection through the worker has no
// deadline of its own.
func connect(ctx context.Context, cfg Config, cc *ssh.ClientConfig) (*ssh.Client, error) {
	nc, err := cfg.Dial(ctx, cfg.Addr)
	if err != nil {
		return nil, err
	}
	stop := time.AfterFunc(30*time.Second, func() { nc.Close() })
	defer stop.Stop()
	conn, chans, reqs, err := ssh.NewClientConn(nc, cfg.Addr, cc)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// proveKey logs in with the move's key and checks that the host is the one the password login reached.
func proveKey(ctx context.Context, cfg Config, signer ssh.Signer, want ssh.PublicKey) error {
	client, err := connect(ctx, cfg, &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if subtle.ConstantTimeCompare(k.Marshal(), want.Marshal()) != 1 {
				return errChangedKey
			}
			return nil
		}})
	if err != nil {
		return help.Errorf("classic-rescue-key-refused", cfg.Addr, err)
	}
	defer client.Close()
	_, err = run(client, "true", nil)
	return err
}

// run runs one command and returns its standard output. A failure carries the end of standard error.
func run(client *ssh.Client, cmd string, stdin []byte) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var out, errOut bytes.Buffer
	sess.Stdout, sess.Stderr = &out, &errOut
	if stdin != nil {
		sess.Stdin = bytes.NewReader(stdin)
	}
	if err := sess.Run(cmd); err != nil {
		e := strings.TrimSpace(errOut.String())
		if len(e) > 400 {
			e = e[len(e)-400:]
		}
		return out.String(), fmt.Errorf("the rescue system could not run a step (%v): %s", err, e)
	}
	return out.String(), nil
}
