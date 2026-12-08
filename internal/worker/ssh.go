// Copied from veeam-vpc-restore@14e0e58 internal/worker/ssh.go; changed: added RunInput, Upload and Forward; Run and RunInput share one exec method.

package worker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHRunner runs scripts on the worker over SSH. The worker is created for one restore and holds
// no secret, so its host key is not pinned: the address is a private VPC address the engine just created.
type SSHRunner struct {
	Addr        string // host:port
	User        string
	Signer      ssh.Signer
	DialTimeout time.Duration
}

var _ Runner = (*SSHRunner)(nil)

// dial opens one SSH connection to the worker. The caller closes the client.
func (r *SSHRunner) dial(ctx context.Context) (*ssh.Client, error) {
	timeout := r.DialTimeout
	if timeout == 0 {
		timeout = 20 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	nc, err := d.DialContext(ctx, "tcp", r.Addr)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the worker at %s: %w", r.Addr, err)
	}
	cc, chans, reqs, err := ssh.NewClientConn(nc, r.Addr, &ssh.ClientConfig{
		User:            r.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(r.Signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106: see the type comment
		Timeout:         timeout,
	})
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("SSH to the worker at %s failed: %w", r.Addr, err)
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

// DialThrough opens a connection to addr, "host:port", from the worker, over the SSH connection to the worker. What is
// sent on it travels as ciphertext to the worker and on to the target, so a login made over it (the one login to a Classic
// rescue system) never shows its password to the worker. Closing the connection closes the SSH connection to the worker.
func (r *SSHRunner) DialThrough(ctx context.Context, addr string) (net.Conn, error) {
	client, err := r.dial(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := client.Dial("tcp", addr)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("the worker could not reach %s: %w", addr, err)
	}
	stop := make(chan struct{})
	go keepAlive(client, stop)
	return &throughConn{Conn: conn, client: client, stop: stop}, nil
}

// throughConn is a connection made through the worker; closing it ends the SSH connection that carries it.
type throughConn struct {
	net.Conn
	client *ssh.Client
	stop   chan struct{}
	once   sync.Once
}

func (c *throughConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.stop); c.client.Close() })
	return err
}

// keepAlive keeps long checks, copies and forwards from being dropped by idle timeouts, until stop closes.
func keepAlive(client *ssh.Client, stop <-chan struct{}) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			client.SendRequest("keepalive@openssh.com", true, nil)
		}
	}
}

// Run sends the script to `sudo -n bash -s` on stdin and returns standard output.
func (r *SSHRunner) Run(ctx context.Context, script string) (string, error) {
	return r.exec(ctx, "sudo -n bash -s", strings.NewReader(script))
}

// RunInput runs the script with `sudo -n bash -c`, so the script's own standard input is stdin. The
// script text is part of the command; put nothing secret in it.
func (r *SSHRunner) RunInput(ctx context.Context, script string, stdin io.Reader) (string, error) {
	return r.exec(ctx, "sudo -n bash -c "+quote(script), stdin)
}

func (r *SSHRunner) exec(ctx context.Context, command string, stdin io.Reader) (string, error) {
	client, err := r.dial(ctx)
	if err != nil {
		return "", err
	}
	defer client.Close()

	stop := make(chan struct{})
	defer close(stop)
	go keepAlive(client, stop)

	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var stdout, stderr bytes.Buffer
	sess.Stdin = stdin
	sess.Stdout, sess.Stderr = &stdout, &stderr

	done := make(chan error, 1)
	go func() { done <- sess.Run(command) }()
	select {
	case <-ctx.Done():
		sess.Close()
		return "", ctx.Err()
	case err := <-done:
		if err != nil {
			code := -1
			if ee, ok := err.(*ssh.ExitError); ok {
				code = ee.ExitStatus()
			}
			return stdout.String(), fmt.Errorf("exit %d: %s", code, tail(stderr.String(), 1200))
		}
	}
	return stdout.String(), nil
}

// Upload writes r to path on the worker as root with the given mode. The file appears under its
// name only when complete.
func (r *SSHRunner) Upload(ctx context.Context, path string, src io.Reader, mode os.FileMode) error {
	body, err := scripts.ReadFile("scripts/upload.sh")
	if err != nil {
		return err
	}
	env := envHeader(map[string]string{"DEST": path, "MODE": fmt.Sprintf("%04o", mode.Perm())})
	if _, err := r.RunInput(ctx, env+string(body), src); err != nil {
		return fmt.Errorf("could not upload %s to the worker: %w", path, err)
	}
	return nil
}

// Forward makes the worker's 127.0.0.1:remotePort an SSH remote port forward to h: a connection
// to that port on the worker is served by h on the control side. stop closes the forward; the
// forward also ends when ctx is cancelled.
func (r *SSHRunner) Forward(ctx context.Context, remotePort int, h http.Handler) (func(), error) {
	client, err := r.dial(ctx)
	if err != nil {
		return nil, err
	}
	l, err := client.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", remotePort))
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("could not forward port %d on the worker: %w", remotePort, err)
	}
	stopKeep := make(chan struct{})
	go keepAlive(client, stopKeep)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	go srv.Serve(l)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(stopKeep)
			srv.Close()
			l.Close()
			client.Close()
		})
	}
	go func() {
		<-ctx.Done()
		stop()
	}()
	return stop, nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}
