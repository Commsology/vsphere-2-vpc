package nfctest

// These tests drive the fake with bytes written out by hand from Cloudbase's
// notes, not with pkg/nfc. They are what shows the fake follows the notes;
// pkg/nfc's own tests then show the reader agrees with the fake.

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
)

// recorder stands in for *testing.T so a test can see what the fake reports
// without failing itself.
type recorder struct {
	testing.TB
	errs     []string
	cleanups []func()
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Errorf(format string, a ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, a...))
}
func (r *recorder) Fatalf(format string, a ...any) { panic(fmt.Sprintf(format, a...)) }
func (r *recorder) finish() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

// handClient walks the handshake the notes captured, byte by byte.
type handClient struct {
	t  *testing.T
	c  net.Conn
	op uint32
}

func dialByHand(t *testing.T, s *Server, tk Ticket) *handClient {
	t.Helper()
	raw, err := net.Dial("tcp", net.JoinHostPort(tk.Host, strconv.Itoa(tk.Port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	line, err := readLine(raw)
	if err != nil || !strings.HasPrefix(line, "220 ") || !strings.Contains(line, "SSL Required") {
		t.Fatalf("plain banner: %q %v", line, err)
	}
	tc := tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
	send := func(s string) {
		if _, err := io.WriteString(tc, s); err != nil {
			t.Fatal(err)
		}
	}
	send("SESSION " + tk.SessionID + "\r\n")
	send("BANNER \r\n")
	if l, _ := readLine(tc); !strings.HasPrefix(l, "220 ") {
		t.Fatalf("BANNER reply %q", l)
	}
	send("THUMBPRINT_SHA2 PlainText\r\n")
	if l, _ := readLine(tc); !strings.HasPrefix(l, "200 ") {
		t.Fatalf("THUMBPRINT_SHA2 reply %q", l)
	}
	send("PROXY vpxa-nfc\r\n")
	if l, _ := readLine(tc); l != "200 Connect ha-nfc" {
		t.Fatalf("PROXY reply %q", l)
	}
	return &handClient{t: t, c: raw}
}

func (h *handClient) classicSend(typ uint32, body map[int]uint32, text string) {
	m := make([]byte, 264)
	binary.LittleEndian.PutUint32(m, typ)
	for off, v := range body {
		binary.LittleEndian.PutUint32(m[off:], v)
	}
	copy(m[4:], text)
	if _, err := h.c.Write(m); err != nil {
		h.t.Fatal(err)
	}
}

func (h *handClient) classicRecv(want uint32) []byte {
	m := make([]byte, 264)
	if _, err := io.ReadFull(h.c, m); err != nil {
		h.t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(m); got != want {
		h.t.Fatalf("classic reply type %d, want %d", got, want)
	}
	return m
}

func (h *handClient) handshake() {
	h.classicSend(43, nil, "PlainText")
	h.classicSend(33, nil, "")
	if r := h.classicRecv(36); binary.LittleEndian.Uint32(r[16:]) != 1 {
		h.t.Fatalf("type 36 without 1 at offset 16")
	}
	h.classicSend(51, map[int]uint32{4: 11}, "")
	if r := h.classicRecv(51); binary.LittleEndian.Uint32(r[4:]) != 11 {
		h.t.Fatalf("server version not 11")
	}
	h.classicSend(54, map[int]uint32{4: 4, 8: 7}, "")
	if _, err := h.c.Write([]byte("vddknbdmode")); err != nil {
		h.t.Fatal(err)
	}
	h.classicSend(55, map[int]uint32{4: 3}, "")
	h.classicSend(52, nil, "")
	h.classicRecv(52)
}

func (h *handClient) aio(typ uint32, payload []byte, extra []byte) {
	hd := make([]byte, 16)
	binary.LittleEndian.PutUint32(hd[0:], 0xA100DA7A)
	binary.LittleEndian.PutUint32(hd[4:], typ)
	binary.LittleEndian.PutUint32(hd[8:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(hd[12:], h.op)
	h.op++
	if _, err := h.c.Write(append(append(hd, payload...), extra...)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *handClient) recv() (typ, opID uint32, payload []byte) {
	hd := make([]byte, 16)
	if _, err := io.ReadFull(h.c, hd); err != nil {
		h.t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(hd) != 0xA100DA7A {
		h.t.Fatalf("reply magic %x", hd[:4])
	}
	payload = make([]byte, binary.LittleEndian.Uint32(hd[8:]))
	if _, err := io.ReadFull(h.c, payload); err != nil {
		h.t.Fatal(err)
	}
	return binary.LittleEndian.Uint32(hd[4:]), binary.LittleEndian.Uint32(hd[12:]), payload
}

func (h *handClient) openFile(path string) uint64 {
	os := make([]byte, 16)
	binary.LittleEndian.PutUint32(os[4:], 65536)
	binary.LittleEndian.PutUint32(os[8:], 4)
	h.aio(2, os, nil)
	if typ, _, _ := h.recv(); typ != 2 {
		h.t.Fatalf("OPEN_SESSION reply type %d", typ)
	}
	of := make([]byte, 60)
	binary.LittleEndian.PutUint32(of[0:], uint32(len(path)))
	binary.LittleEndian.PutUint32(of[16:], 2)
	binary.LittleEndian.PutUint32(of[20:], 0x1e)
	h.aio(4, of, []byte(path))
	typ, _, r := h.recv()
	if typ != 4 {
		h.t.Fatalf("OPEN_FILE reply type %d", typ)
	}
	if ss := binary.LittleEndian.Uint32(r[36:]); ss != 512 {
		h.t.Fatalf("sector size %d", ss)
	}
	return binary.LittleEndian.Uint64(r[8:])
}

// The notes' own example: a 129-sector read at 64 KiB comes back as two
// fragments, dest 0 carrying 65536 bytes and dest 65536 carrying 512.
func TestFakeAnswersThe129SectorReadAsTheNotesCaptured(t *testing.T) {
	s := NewServer(t)
	disk := make([]byte, 1<<20)
	for i := range disk {
		disk[i] = byte(i * 7)
	}
	s.AddDisk("[ds] vm/vm.vmdk", disk)
	h := dialByHand(t, s, s.IssueTicket())
	h.handshake()
	handle := h.openFile("[ds] vm/vm.vmdk")

	io7 := make([]byte, 44)
	binary.LittleEndian.PutUint64(io7[0:], handle)
	binary.LittleEndian.PutUint64(io7[8:], 1)
	binary.LittleEndian.PutUint64(io7[16:], 4096)
	binary.LittleEndian.PutUint64(io7[24:], 66048)
	binary.LittleEndian.PutUint32(io7[32:], 66048)
	binary.LittleEndian.PutUint32(io7[36:], 66048)
	h.aio(7, io7, nil)

	type got struct{ dest, n uint32 }
	var frags []got
	for _, want := range []got{{0, 65536}, {65536, 512}} {
		typ, opID, p := h.recv()
		if typ != 7 || opID != 2 {
			t.Fatalf("fragment type %d opId %d, want 7 and 2", typ, opID)
		}
		if binary.LittleEndian.Uint64(p[16:]) != 4096 || binary.LittleEndian.Uint32(p[24:]) != 66048 {
			t.Fatalf("fragment does not name the request: %x", p)
		}
		g := got{binary.LittleEndian.Uint32(p[28:]), binary.LittleEndian.Uint32(p[32:])}
		if g != want {
			t.Fatalf("fragment %+v, want %+v", g, want)
		}
		data := make([]byte, g.n)
		if _, err := io.ReadFull(h.c, data); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, disk[4096+int(g.dest):4096+int(g.dest)+int(g.n)]) {
			t.Fatalf("fragment at dest %d carries the wrong bytes", g.dest)
		}
		frags = append(frags, g)
	}
	if len(frags) != 2 {
		t.Fatalf("got %d fragments", len(frags))
	}
}

// A client that mis-frames must fail the test that owns the fake.
func TestFakeReportsAMisframedRead(t *testing.T) {
	cases := map[string]func(p []byte){
		"length fields disagree": func(p []byte) { binary.LittleEndian.PutUint32(p[36:], 1024) },
		"unaligned offset":       func(p []byte) { binary.LittleEndian.PutUint64(p[16:], 100) },
		"write opcode":           func(p []byte) { binary.LittleEndian.PutUint64(p[8:], 0) },
		"wrong handle":           func(p []byte) { binary.LittleEndian.PutUint64(p[0:], 99) },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{TB: t}
			s := NewServer(rec)
			s.AddDisk("[ds] d.vmdk", make([]byte, 1<<20))
			h := dialByHand(t, s, s.IssueTicket())
			h.handshake()
			handle := h.openFile("[ds] d.vmdk")
			p := make([]byte, 44)
			binary.LittleEndian.PutUint64(p[0:], handle)
			binary.LittleEndian.PutUint64(p[8:], 1)
			binary.LittleEndian.PutUint64(p[24:], 512)
			binary.LittleEndian.PutUint32(p[32:], 512)
			binary.LittleEndian.PutUint32(p[36:], 512)
			spoil(p)
			h.aio(7, p, nil)
			_, _ = io.ReadAll(h.c) // the fake hangs up
			rec.finish()
			if len(rec.errs) == 0 {
				t.Fatalf("fake accepted a read with %s", name)
			}
		})
	}
}

// Tickets are single-use: a second connection with the same session id is
// refused at PROXY.
func TestFakeRefusesAUsedTicket(t *testing.T) {
	s := NewServer(t)
	tk := s.IssueTicket()
	dialByHand(t, s, tk)

	raw, err := net.Dial("tcp", net.JoinHostPort(tk.Host, strconv.Itoa(tk.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := readLine(raw); err != nil {
		t.Fatal(err)
	}
	tc := tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
	_, _ = io.WriteString(tc, "SESSION "+tk.SessionID+"\r\nBANNER \r\n")
	_, _ = readLine(tc)
	_, _ = io.WriteString(tc, "THUMBPRINT_SHA2 PlainText\r\n")
	_, _ = readLine(tc)
	_, _ = io.WriteString(tc, "PROXY vpxa-nfc\r\n")
	if l, _ := readLine(tc); strings.HasPrefix(l, "200") {
		t.Fatalf("used ticket accepted: %q", l)
	}
}
