package nbdagent

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sendReq writes one request with the given handle and, for a write, its payload, without waiting for the reply.
func (c *client) sendReq(typ uint16, handle, off uint64, length uint32, payload []byte) {
	c.t.Helper()
	c.send(uint32(reqMagic), uint16(0), typ, handle, off, length)
	if payload != nil {
		c.send(payload)
	}
}

// readReply reads one simple reply; for a successful read it reads length bytes of data, which the caller gives
// by handle because replies may come in any order.
func (c *client) readReply(lengthOf func(handle uint64) (uint32, bool)) (handle uint64, errno uint32, data []byte) {
	c.t.Helper()
	if m := c.u32(); m != respMagic {
		c.t.Fatalf("reply magic %x", m)
	}
	errno = c.u32()
	handle = c.u64()
	if n, isRead := lengthOf(handle); isRead && errno == 0 {
		data = make([]byte, n)
		c.read(data)
	}
	return
}

// gatedReader holds the read at offset 0 until a read at any other offset has started, so a server that runs one
// request at a time never answers either.
type gatedReader struct {
	io.ReaderAt
	other chan struct{}
	once  sync.Once
}

func (g *gatedReader) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 {
		<-g.other
	} else {
		g.once.Do(func() { close(g.other) })
	}
	return g.ReaderAt.ReadAt(p, off)
}

func TestRequestsOnOneConnectionRunConcurrently(t *testing.T) {
	p := makeDrive(t, 4*mib, 0x11)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	addr := a.Addrs()[0]
	d := a.drives[0]
	d.f = &gatedReader{ReaderAt: d.f, other: make(chan struct{})}
	c := dial(t, addr, "d0")
	c.sendReq(cmdRead, 1, 0, 4096, nil)
	c.sendReq(cmdRead, 2, mib, 4096, nil)
	lengths := func(uint64) (uint32, bool) { return 4096, true }
	seen := map[uint64]bool{}
	for range 2 {
		h, e, data := c.readReply(lengths)
		if e != 0 || !bytes.Equal(data, bytes.Repeat([]byte{0x11}, 4096)) {
			t.Fatalf("handle %d: errno %d", h, e)
		}
		seen[h] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("handles %v", seen)
	}
}

// TestPipelinedRequestsKeepTheirHandles sends many reads and writes without waiting and checks every reply carries
// the handle of its request, each once, with the right data. Run with -race.
func TestPipelinedRequestsKeepTheirHandles(t *testing.T) {
	const n = 200
	const size = 8 * 1024
	p := makeDrive(t, 8*mib, 0)
	for i := 0; i < n; i++ { // the read area: block i holds byte i
		if err := writeAtFile(p, int64(4*mib+i*size), bytes.Repeat([]byte{byte(i)}, size)); err != nil {
			t.Fatal(err)
		}
	}
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c := dial(t, a.Addrs()[0], "d0")
	c.conn.SetDeadline(time.Now().Add(20 * time.Second))
	isRead := func(h uint64) bool { return h%2 == 0 }
	go func() {
		for h := uint64(0); h < 2*n; h++ {
			i := h / 2
			if isRead(h) {
				c.sendReq(cmdRead, h, uint64(4*mib+int(i)*size), size, nil)
			} else {
				c.sendReq(cmdWrite, h, i*size, size, bytes.Repeat([]byte{byte(i) ^ 0xFF}, size))
			}
		}
	}()
	seen := map[uint64]bool{}
	for range 2 * n {
		h, e, data := c.readReply(func(h uint64) (uint32, bool) { return size, isRead(h) })
		if e != 0 || h >= 2*n || seen[h] {
			t.Fatalf("handle %d errno %d seen %v", h, e, seen[h])
		}
		seen[h] = true
		if isRead(h) && !bytes.Equal(data, bytes.Repeat([]byte{byte(h / 2)}, size)) {
			t.Fatalf("read %d returned the wrong data", h)
		}
	}
	if e, _ := c.request(cmdFlush, 0, 0, nil); e != 0 {
		t.Fatalf("flush errno %d", e)
	}
	got := readFile(t, p)
	for i := 0; i < n; i++ {
		if !bytes.Equal(got[i*size:(i+1)*size], bytes.Repeat([]byte{byte(i) ^ 0xFF}, size)) {
			t.Fatalf("write %d did not land", i)
		}
	}
}

// slowWriter delays every write, so a flush that does not wait for earlier writes runs before they finish.
type slowWriter struct {
	io.WriterAt
	done atomic.Int32
}

func (s *slowWriter) WriteAt(p []byte, off int64) (int, error) {
	time.Sleep(50 * time.Millisecond)
	n, err := s.WriterAt.WriteAt(p, off)
	s.done.Add(1)
	return n, err
}

func TestFlushWaitsForEveryEarlierRequest(t *testing.T) {
	p := makeDrive(t, 8*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	addr := a.Addrs()[0]
	d := a.drives[0]
	sw := &slowWriter{WriterAt: d.w}
	d.w = sw
	var atFlush atomic.Int32
	inner := d.sync
	d.sync = func() error { atFlush.Store(sw.done.Load()); return inner() }
	c := dial(t, addr, "d0")
	for h := uint64(1); h <= 4; h++ {
		c.sendReq(cmdWrite, h, h*mib, 512, make([]byte, 512))
	}
	c.sendReq(cmdFlush, 9, 0, 0, nil)
	var order []uint64
	for range 5 {
		h, e, _ := c.readReply(func(uint64) (uint32, bool) { return 0, false })
		if e != 0 {
			t.Fatalf("handle %d errno %d", h, e)
		}
		order = append(order, h)
	}
	if atFlush.Load() != 4 || order[4] != 9 {
		t.Fatalf("flush ran after %d of 4 writes; reply order %v", atFlush.Load(), order)
	}
}

func TestAdvertisesMultiConn(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	c1 := dial(t, a.Addrs()[0], "d0")
	if c1.flag&flagCanMultiConn == 0 {
		t.Fatalf("transmission flags %b: want multi-conn", c1.flag)
	}
	// A write on one connection and a flush on another: the flush covers the write, because every connection
	// shares one open file of the drive.
	c2 := dial(t, a.Addrs()[0], "d0")
	payload := bytes.Repeat([]byte{7}, 4096)
	if e, _ := c1.request(cmdWrite, mib, 4096, payload); e != 0 {
		t.Fatalf("write errno %d", e)
	}
	if e, _ := c2.request(cmdFlush, 0, 0, nil); e != 0 {
		t.Fatalf("flush errno %d", e)
	}
	if !bytes.Equal(readFile(t, p)[mib:mib+4096], payload) {
		t.Fatal("write not on the drive")
	}
}

// TestDisconnectWaitsForRequestsInFlight checks a write sent just before the disconnect still lands.
func TestDisconnectWaitsForRequestsInFlight(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	a, _, _ := start(t, Drive{Path: p, Socket: sock(t), Name: "d0"})
	addr := a.Addrs()[0]
	d := a.drives[0]
	sw := &slowWriter{WriterAt: d.w}
	d.w = sw
	c := dial(t, addr, "d0")
	c.sendReq(cmdWrite, 1, mib, 512, bytes.Repeat([]byte{5}, 512))
	c.sendReq(cmdDisc, 2, 0, 0, nil)
	h, e, _ := c.readReply(func(uint64) (uint32, bool) { return 0, false })
	if h != 1 || e != 0 {
		t.Fatalf("handle %d errno %d", h, e)
	}
	if _, err := c.conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection stayed open after the disconnect")
	}
	if sw.done.Load() != 1 {
		t.Fatal("the write did not finish")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeAtFile(path string, off int64, b []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteAt(b, off)
	return err
}

// TestLogsWhatEachConnectionAsked checks the line the agent logs when a connection ends: how many reads, writes,
// flushes and FUA writes it served, their sizes, and the most requests it had running at once. The lab reads it to
// see the worker's request pattern.
func TestLogsWhatEachConnectionAsked(t *testing.T) {
	p := makeDrive(t, 8*mib, 0)
	a, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0"}}, noCheck)
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 4)
	a.logf = func(format string, v ...any) { lines <- fmt.Sprintf(format, v...) }
	d := a.drives[0]
	d.f = &gatedReader{ReaderAt: d.f, other: make(chan struct{})}
	c1, c2 := net.Pipe()
	go func() { a.serveConn(c2, d); c2.Close() }()
	c := handshakeOn(t, c1, "d0")
	c.sendReq(cmdRead, 1, 0, 4096, nil)
	c.sendReq(cmdRead, 2, mib, 4096, nil)
	lengths := func(uint64) (uint32, bool) { return 4096, true }
	c.readReply(lengths)
	c.readReply(lengths)
	c.request(cmdWrite, 2*mib, mib, make([]byte, mib))
	c.send(uint32(reqMagic), uint16(cmdFlagFUA), uint16(cmdWrite), uint64(3), uint64(3*mib), uint32(2*mib))
	c.send(make([]byte, 2*mib))
	c.readReply(func(uint64) (uint32, bool) { return 0, false })
	c.request(cmdFlush, 0, 0, nil)
	c.sendReq(cmdDisc, 9, 0, 0, nil)
	select {
	case got := <-lines:
		want := "d0: connection ended: 2 reads 8192 bytes, 2 writes 3145728 bytes (average 1572864), 1 with FUA, 1 flushes, at most 2 requests at once"
		if got != want {
			t.Fatalf("logged\n%q\nwant\n%q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nothing logged")
	}
}
