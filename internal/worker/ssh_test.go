// Copied from veeam-vpc-restore@14e0e58 internal/worker/ssh_test.go; changed: none.

package worker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startSSHServer runs an in-process SSH server that accepts one client key and answers
// "sudo -n bash -s" by echoing the script it was sent on stdin, or failing when the script says so.
func startSSHServer(t *testing.T, authorized ssh.PublicKey) string {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() == "ubuntu" && string(k.Marshal()) == string(authorized.Marshal()) {
			return nil, nil
		}
		return nil, io.EOF
	}}
	cfg.AddHostKey(hostSigner)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					c, creqs, _ := ch.Accept()
					go func() {
						for r := range creqs {
							if r.Type != "exec" {
								r.Reply(false, nil)
								continue
							}
							r.Reply(true, nil)
							cmd := string(r.Payload[4:])
							body, _ := io.ReadAll(c)
							status := uint32(0)
							if cmd == "sudo -n bash -s" && strings.Contains(string(body), "FAIL") {
								c.Stderr().Write([]byte("it broke\n"))
								status = 3
							} else if cmd == "sudo -n bash -s" {
								c.Write(body)
							}
							st := make([]byte, 4)
							binary.BigEndian.PutUint32(st, status)
							c.SendRequest("exit-status", false, st)
							c.Close()
						}
					}()
				}
			}()
		}
	}()
	return l.Addr().String()
}

func TestSSHRunnerSendsScriptOnStdin(t *testing.T) {
	kp, _ := NewKeyPair()
	addr := startSSHServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: kp.Signer, DialTimeout: 30 * time.Second}
	out, err := r.Run(context.Background(), "echo hello\n")
	if err != nil || out != "echo hello\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestSSHRunnerReportsExitCodeAndStderr(t *testing.T) {
	kp, _ := NewKeyPair()
	addr := startSSHServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: kp.Signer, DialTimeout: 30 * time.Second}
	_, err := r.Run(context.Background(), "FAIL")
	if err == nil || !strings.Contains(err.Error(), "exit 3") || !strings.Contains(err.Error(), "it broke") {
		t.Fatalf("err = %v", err)
	}
}

func TestSSHRunnerRefusedKey(t *testing.T) {
	kp, _ := NewKeyPair()
	other, _ := NewKeyPair()
	addr := startSSHServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: other.Signer, DialTimeout: 30 * time.Second}
	if _, err := r.Run(context.Background(), "x"); err == nil {
		t.Fatal("a key the worker does not know must be refused")
	}
}

func TestSSHRunnerUnreachable(t *testing.T) {
	kp, _ := NewKeyPair()
	r := &SSHRunner{Addr: "127.0.0.1:1", User: "ubuntu", Signer: kp.Signer, DialTimeout: 300 * time.Millisecond}
	if _, err := r.Run(context.Background(), "x"); err == nil {
		t.Fatal("want error")
	}
}
