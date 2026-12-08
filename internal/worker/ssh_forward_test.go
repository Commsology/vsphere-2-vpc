package worker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startExecServer runs an in-process SSH server that accepts one client key, runs the exec
// command it is given with the "sudo -n " prefix removed (as the current user, with the channel's
// stdin), and serves tcpip-forward requests by listening on the requested local address.
func startExecServer(t *testing.T, authorized ssh.PublicKey) string {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) == string(authorized.Marshal()) {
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
			go serveExec(nc, cfg)
		}
	}()
	return l.Addr().String()
}

func serveExec(nc net.Conn, cfg *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			l.Close()
		}
	}()
	go func() {
		for r := range chans {
			ch, creqs, err := r.Accept()
			if err != nil {
				continue
			}
			go func() {
				for q := range creqs {
					if q.Type != "exec" {
						q.Reply(false, nil)
						continue
					}
					q.Reply(true, nil)
					cmd := strings.TrimPrefix(string(q.Payload[4:]), "sudo -n ")
					c := exec.Command("bash", "-c", cmd)
					var out bytes.Buffer
					c.Stdin, c.Stdout = ch, &out
					status := uint32(0)
					if c.Run() != nil {
						status = 1
					}
					ch.Write(out.Bytes())
					st := make([]byte, 4)
					binary.BigEndian.PutUint32(st, status)
					ch.SendRequest("exit-status", false, st)
					ch.Close()
				}
			}()
		}
	}()
	for r := range reqs {
		if r.Type != "tcpip-forward" {
			r.Reply(false, nil)
			continue
		}
		var p struct {
			Addr string
			Port uint32
		}
		ssh.Unmarshal(r.Payload, &p)
		l, err := net.Listen("tcp", net.JoinHostPort(p.Addr, itoa(int(p.Port))))
		if err != nil {
			r.Reply(false, nil)
			continue
		}
		listeners = append(listeners, l)
		r.Reply(true, nil)
		go func() {
			for {
				in, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					payload := ssh.Marshal(struct {
						Addr     string
						Port     uint32
						OrigAddr string
						OrigPort uint32
					}{p.Addr, p.Port, "127.0.0.1", 1})
					ch, creqs, err := conn.OpenChannel("forwarded-tcpip", payload)
					if err != nil {
						in.Close()
						return
					}
					go ssh.DiscardRequests(creqs)
					go func() { io.Copy(ch, in); ch.CloseWrite() }()
					io.Copy(in, ch)
					in.Close()
				}()
			}
		}()
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestSSHRunnerUploadWritesFileWithMode(t *testing.T) {
	t.Parallel()
	kp, _ := NewKeyPair()
	addr := startExecServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: kp.Signer, DialTimeout: 30 * time.Second}
	dest := filepath.Join(t.TempDir(), "bin", "v2v-reader")
	if err := r.Upload(context.Background(), dest, strings.NewReader("payload bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "payload bytes" {
		t.Fatalf("content=%q err=%v", b, err)
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", fi.Mode())
	}
}

func TestSSHRunnerRunInputPassesStdin(t *testing.T) {
	t.Parallel()
	kp, _ := NewKeyPair()
	addr := startExecServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: kp.Signer, DialTimeout: 30 * time.Second}
	out, err := r.RunInput(context.Background(), "cat", strings.NewReader("job-json"))
	if err != nil || out != "job-json" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestSSHRunnerForwardServesHandlerOnWorkerLoopback(t *testing.T) {
	t.Parallel()
	kp, _ := NewKeyPair()
	addr := startExecServer(t, kp.Signer.PublicKey())
	r := &SSHRunner{Addr: addr, User: "ubuntu", Signer: kp.Signer, DialTimeout: 30 * time.Second}
	port := freePort(t)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ticket") })
	stop, err := r.Forward(context.Background(), port, h)
	if err != nil {
		t.Fatal(err)
	}
	url := "http://127.0.0.1:" + itoa(port) + "/"
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "ticket" {
		t.Fatalf("body = %q", b)
	}
	stop()
	stop() // safe to call twice
	time.Sleep(50 * time.Millisecond)
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+itoa(port), 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("the forward still accepts connections after stop")
	}
}

func TestSSHRunnerForwardUnreachable(t *testing.T) {
	t.Parallel()
	kp, _ := NewKeyPair()
	r := &SSHRunner{Addr: "127.0.0.1:1", User: "ubuntu", Signer: kp.Signer, DialTimeout: 300 * time.Millisecond}
	if _, err := r.Forward(context.Background(), 8099, http.NotFoundHandler()); err == nil {
		t.Fatal("want error")
	}
}
