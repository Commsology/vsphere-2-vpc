package nbdagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// client is the smallest NBD client the tests need: newstyle handshake with GO, then simple requests.
type client struct {
	t    *testing.T
	conn net.Conn
	size uint64
	flag uint16
}

func (c *client) u16() uint16 { var b [2]byte; c.read(b[:]); return binary.BigEndian.Uint16(b[:]) }
func (c *client) u32() uint32 { var b [4]byte; c.read(b[:]); return binary.BigEndian.Uint32(b[:]) }
func (c *client) u64() uint64 { var b [8]byte; c.read(b[:]); return binary.BigEndian.Uint64(b[:]) }
func (c *client) read(p []byte) {
	c.t.Helper()
	if _, err := io.ReadFull(c.conn, p); err != nil {
		c.t.Fatalf("read: %v", err)
	}
}

func (c *client) send(v ...any) {
	c.t.Helper()
	var buf bytes.Buffer
	for _, x := range v {
		if b, ok := x.([]byte); ok {
			buf.Write(b)
			continue
		}
		binary.Write(&buf, binary.BigEndian, x)
	}
	if _, err := c.conn.Write(buf.Bytes()); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func dial(t *testing.T, addr, export string) *client {
	t.Helper()
	conn, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return handshakeOn(t, conn, export)
}

// handshakeOn runs the client's side of the handshake on conn and asks for export with GO.
func handshakeOn(t *testing.T, conn net.Conn, export string) *client {
	t.Helper()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	c := &client{t: t, conn: conn}
	magic := make([]byte, 8)
	c.read(magic)
	if string(magic) != "NBDMAGIC" {
		t.Fatalf("magic %q", magic)
	}
	c.read(magic)
	if string(magic) != "IHAVEOPT" {
		t.Fatalf("opt magic %q", magic)
	}
	if f := c.u16(); f != 3 {
		t.Fatalf("handshake flags %d, want fixed newstyle + no zeroes", f)
	}
	c.send(uint32(3))
	name := []byte(export)
	data := append(binary.BigEndian.AppendUint32(nil, uint32(len(name))), name...)
	data = append(data, 0, 0)
	c.send([]byte("IHAVEOPT"), uint32(7), uint32(len(data)), data)
	for {
		if m := c.u64(); m != 0x3e889045565a9 {
			t.Fatalf("reply magic %x", m)
		}
		c.u32()
		typ := c.u32()
		n := c.u32()
		body := make([]byte, n)
		c.read(body)
		switch typ {
		case 3: // NBD_REP_INFO
			c.size = binary.BigEndian.Uint64(body[2:10])
			c.flag = binary.BigEndian.Uint16(body[10:12])
		case 1: // ACK
			return c
		default:
			t.Fatalf("option reply type %d", typ)
		}
	}
}

func (c *client) request(typ uint16, off uint64, length uint32, payload []byte) (errno uint32, data []byte) {
	c.t.Helper()
	c.send(uint32(0x25609513), uint16(0), typ, uint64(7), off, length)
	if payload != nil {
		c.send(payload)
	}
	if m := c.u32(); m != 0x67446698 {
		c.t.Fatalf("reply magic %x", m)
	}
	errno = c.u32()
	if h := c.u64(); h != 7 {
		c.t.Fatalf("handle %d", h)
	}
	if typ == 0 && errno == 0 {
		data = make([]byte, length)
		c.read(data)
	}
	return
}

const mib = 1 << 20

func makeDrive(t *testing.T, size int, fill byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "drive")
	if err := os.WriteFile(p, bytes.Repeat([]byte{fill}, size), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func start(t *testing.T, drives ...Drive) (*Agent, context.CancelFunc, chan error) {
	t.Helper()
	a, err := newAgent(drives, noCheck)
	if err != nil {
		t.Fatal(err)
	}
	a.ownerUID = uint32(os.Getuid())
	a.peerUID = func(net.Conn) (uint32, error) { return 0, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx) }()
	t.Cleanup(cancel)
	return a, cancel, done
}

func TestReadWriteFlushRoundTrip(t *testing.T) {
	p := makeDrive(t, 4*mib, 0xAA)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c := dial(t, a.Addrs()[0], "d0")
	if c.size != 4*mib {
		t.Fatalf("size %d", c.size)
	}
	if c.flag&1 == 0 || c.flag&4 == 0 || c.flag&2 != 0 {
		t.Fatalf("transmission flags %b: want has-flags and flush, not read-only", c.flag)
	}
	payload := bytes.Repeat([]byte{1, 2, 3, 4}, 1024)
	if e, _ := c.request(1, 2*mib, uint32(len(payload)), payload); e != 0 {
		t.Fatalf("write errno %d", e)
	}
	if e, _ := c.request(3, 0, 0, nil); e != 0 {
		t.Fatalf("flush errno %d", e)
	}
	e, got := c.request(0, 2*mib, uint32(len(payload)), nil)
	if e != 0 || !bytes.Equal(got, payload) {
		t.Fatalf("read errno %d equal %v", e, bytes.Equal(got, payload))
	}
	onDisk, _ := os.ReadFile(p)
	if !bytes.Equal(onDisk[2*mib:2*mib+len(payload)], payload) {
		t.Fatal("write did not reach the drive")
	}
}

func TestRefusals(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c := dial(t, a.Addrs()[0], "d0")
	size := uint64(4 * mib)
	cases := []struct {
		name    string
		typ     uint16
		off     uint64
		length  uint32
		payload []byte
	}{
		{"read past end", 0, size - 10, 100, nil},
		{"read starts past end", 0, size + 1, 1, nil},
		{"read offset overflows", 0, ^uint64(0) - 5, 100, nil},
		{"write past end", 1, size - 10, 100, make([]byte, 100)},
		{"write offset overflows", 1, ^uint64(0) - 5, 100, make([]byte, 100)},
		{"trim not offered", 4, 0, 4096, nil},
		{"write zeroes not offered", 6, 0, 4096, nil},
		{"unknown command", 99, 0, 0, nil},
	}
	for _, tc := range cases {
		e, _ := c.request(tc.typ, tc.off, tc.length, tc.payload)
		if e != 22 {
			t.Errorf("%s: errno %d, want EINVAL 22", tc.name, e)
		}
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, make([]byte, 4*mib)) {
		t.Fatal("a refused request changed the drive")
	}
	// the connection still works after refusals
	if e, _ := c.request(0, 0, 4096, nil); e != 0 {
		t.Fatalf("read after refusals errno %d", e)
	}
}

func TestOversizeRequestClosesConnection(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c := dial(t, a.Addrs()[0], "d0")
	c.send(uint32(0x25609513), uint16(0), uint16(0), uint64(1), uint64(0), uint32(maxRequest+1))
	if _, err := io.ReadAll(c.conn); err != nil {
		t.Fatalf("connection should close cleanly, got %v", err)
	}
}

func TestBootGuardRefusesFirstMiBUntilUnlock(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "boot", Boot: true})
	c := dial(t, a.Addrs()[0], "boot")
	data := bytes.Repeat([]byte{9}, 4096)
	for _, off := range []uint64{0, mib - 4096, mib - 1} {
		n := uint32(4096)
		pl := data
		if off == mib-1 { // straddles the 1 MiB line
			n, pl = 2, data[:2]
		}
		if e, _ := c.request(1, off, n, pl); e != 1 {
			t.Errorf("write at %d before unlock: errno %d, want EPERM 1", off, e)
		}
	}
	if e, _ := c.request(1, mib, 4096, data); e != 0 {
		t.Fatalf("write at 1 MiB must be allowed, errno %d", e)
	}
	if e, _ := c.request(0, 0, 4096, nil); e != 0 {
		t.Fatalf("read of the held-back MiB must be allowed, errno %d", e)
	}
	a.Unlock()
	if e, _ := c.request(1, 0, 4096, data); e != 0 {
		t.Fatalf("write after unlock errno %d", e)
	}
}

func TestDataDriveHasNoGuard(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d1"})
	c := dial(t, a.Addrs()[0], "d1")
	if e, _ := c.request(1, 0, 4, []byte{1, 2, 3, 4}); e != 0 {
		t.Fatalf("errno %d", e)
	}
}

func TestExportNameMustMatch(t *testing.T) {
	p := makeDrive(t, mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	conn, err := net.Dial("unix", a.Addrs()[0])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, 18)
	io.ReadFull(conn, hdr)
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(3))
	name := []byte("/etc/shadow")
	data := append(binary.BigEndian.AppendUint32(nil, uint32(len(name))), name...)
	data = append(data, 0, 0)
	b.WriteString("IHAVEOPT")
	binary.Write(&b, binary.BigEndian, []uint32{7, uint32(len(data))})
	b.Write(data)
	conn.Write(b.Bytes())
	rep := make([]byte, 20)
	io.ReadFull(conn, rep)
	if typ := binary.BigEndian.Uint32(rep[12:16]); typ != 1<<31|6 { // NBD_REP_ERR_UNKNOWN
		t.Fatalf("reply type %x, want unknown export", typ)
	}
}

func TestStopsCleanlyAndClosesConnections(t *testing.T) {
	p := makeDrive(t, mib, 0)
	a, cancel, done := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c := dial(t, a.Addrs()[0], "d0")
	addr := a.Addrs()[0]
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	if _, err := io.ReadAll(c.conn); err != nil && err != io.EOF {
		// a reset is also a close
		t.Logf("connection ended with %v", err)
	}
	if _, err := net.DialTimeout("unix", addr, time.Second); err == nil {
		t.Fatal("listener still open after stop")
	}
}

// sock returns a socket path in a fresh directory that only this user can enter (mode 0700). It is under /tmp because a
// Unix socket path is limited to about 100 bytes.
func sock(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nbd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "d.sock")
}

func serveErr(t *testing.T, mutate func(*Agent), d Drive) error {
	t.Helper()
	a, err := newAgent([]Drive{d}, noCheck)
	if err != nil {
		return err
	}
	a.ownerUID = uint32(os.Getuid())
	if mutate != nil {
		mutate(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx) }()
	select {
	case <-a.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	if len(a.addrs) > 0 {
		cancel()
		<-done
		return nil
	}
	return <-done
}

func TestSocketIsMode0600AndNoTCPListenerExists(t *testing.T) {
	p := makeDrive(t, mib, 0)
	d := Drive{Path: p, Socket: sock(t), Name: "d0"}
	a, _, _ := start(t, d)
	if got := a.Addrs()[0]; got != d.Socket {
		t.Fatalf("serving on %q, want the socket %q", got, d.Socket)
	}
	fi, err := os.Lstat(d.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v, want a socket with 0600", fi.Mode())
	}
}

func TestRefusesUnsafeSocketPlaces(t *testing.T) {
	p := makeDrive(t, mib, 0)
	t.Run("existing file", func(t *testing.T) {
		d := Drive{Path: p, Socket: sock(t), Name: "d0"}
		os.WriteFile(d.Socket, []byte("x"), 0o600)
		if err := serveErr(t, nil, d); err == nil {
			t.Fatal("served over an existing file")
		}
	})
	t.Run("existing symlink", func(t *testing.T) {
		d := Drive{Path: p, Socket: sock(t), Name: "d0"}
		os.Symlink("/etc/passwd", d.Socket)
		if err := serveErr(t, nil, d); err == nil {
			t.Fatal("served over a symlink")
		}
		if _, err := os.Stat("/etc/passwd"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("directory open to others", func(t *testing.T) {
		d := Drive{Path: p, Socket: sock(t), Name: "d0"}
		os.Chmod(filepath.Dir(d.Socket), 0o755)
		if err := serveErr(t, nil, d); err == nil {
			t.Fatal("served in a 0755 directory")
		}
	})
	t.Run("directory owned by another user", func(t *testing.T) {
		d := Drive{Path: p, Socket: sock(t), Name: "d0"}
		if err := serveErr(t, func(a *Agent) { a.ownerUID = uint32(os.Getuid()) + 1 }, d); err == nil {
			t.Fatal("served in a directory the required owner does not own")
		}
	})
	t.Run("directory is a symlink", func(t *testing.T) {
		real := sock(t)
		link := filepath.Join(t.TempDir(), "l")
		os.Symlink(filepath.Dir(real), link)
		d := Drive{Path: p, Socket: filepath.Join(link, "d.sock"), Name: "d0"}
		if err := serveErr(t, nil, d); err == nil {
			t.Fatal("served through a symlinked directory")
		}
	})
	t.Run("relative path", func(t *testing.T) {
		if _, err := newAgent([]Drive{{Path: p, Socket: "d.sock", Name: "d0"}}, noCheck); err == nil {
			t.Fatal("accepted a relative socket path")
		}
	})
}

func TestPeerOtherThanRootIsClosedBeforeTheHandshake(t *testing.T) {
	p := makeDrive(t, mib, 0)
	a, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0"}}, noCheck)
	if err != nil {
		t.Fatal(err)
	}
	a.ownerUID = uint32(os.Getuid())
	var asked, unreadable atomic.Int32
	a.peerUID = func(net.Conn) (uint32, error) {
		asked.Add(1)
		if unreadable.Load() == 1 {
			return 0, errors.New("no credentials")
		}
		return 1000, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Serve(ctx)
	conn, err := net.Dial("unix", a.Addrs()[0])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if b, _ := io.ReadAll(conn); len(b) != 0 {
		t.Fatalf("a non-root peer was sent %d bytes", len(b))
	}
	if asked.Load() == 0 {
		t.Fatal("the peer was never checked")
	}
	// a peer whose uid cannot be read is refused too
	unreadable.Store(1)
	conn2, _ := net.Dial("unix", a.Addrs()[0])
	defer conn2.Close()
	conn2.SetDeadline(time.Now().Add(5 * time.Second))
	if b, _ := io.ReadAll(conn2); len(b) != 0 {
		t.Fatal("a peer with unreadable credentials was served")
	}
}

func TestNewRefusesBadDrives(t *testing.T) {
	small := makeDrive(t, mib, 0)
	ok := makeDrive(t, 4*mib, 0)
	cases := map[string][]Drive{
		"none":             {},
		"missing file":     {{Path: "/nonexistent/x", Socket: sock(t), Name: "a"}},
		"duplicate name":   {{Path: ok, Socket: sock(t), Name: "a"}, {Path: small, Socket: sock(t), Name: "a"}},
		"empty name":       {{Path: ok, Socket: sock(t), Name: ""}},
		"boot under 2 MiB": {{Path: small, Socket: sock(t), Name: "a", Boot: true}},
	}
	for name, ds := range cases {
		if _, err := newAgent(ds, noCheck); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
}

func noCheck(string) error { return nil }

func TestNewRefusesRegularFile(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	if _, err := New([]Drive{{Path: p, Socket: sock(t), Name: "d0"}}); err == nil {
		t.Fatal("New served a regular file")
	}
}

func TestReadOnlyDriveAdvertisesReadOnlyRefusesWritesAndNeverChangesTheDrive(t *testing.T) {
	p := makeDrive(t, 4*mib, 0xAA)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0", ReadOnly: true})
	c := dial(t, a.Addrs()[0], "d0")
	if c.flag&2 == 0 {
		t.Fatalf("transmission flags %b: want the read-only flag", c.flag)
	}
	if e, got := c.request(0, 0, 4096, nil); e != 0 || !bytes.Equal(got, bytes.Repeat([]byte{0xAA}, 4096)) {
		t.Fatalf("read errno %d", e)
	}
	if e, _ := c.request(1, 2*mib, 4096, bytes.Repeat([]byte{1}, 4096)); e != 1 {
		t.Fatalf("write errno %d, want EPERM 1", e)
	}
	if onDisk, _ := os.ReadFile(p); !bytes.Equal(onDisk, bytes.Repeat([]byte{0xAA}, 4*mib)) {
		t.Fatal("a read-only drive was changed")
	}
}

func TestReadOnlyDriveIsOpenedWithoutWriteAccess(t *testing.T) {
	p := makeDrive(t, 4*mib, 0xAA)
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("root can open a read-only file for writing")
	}
	if _, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0"}}, noCheck); err == nil {
		t.Fatal("a drive that cannot be written was opened for writing")
	}
	if _, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0", ReadOnly: true}}, noCheck); err != nil {
		t.Fatal(err)
	}
}
