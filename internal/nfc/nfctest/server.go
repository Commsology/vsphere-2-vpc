// Package nfctest is an in-process ESXi NFC server for testing NFC clients, in
// the shape of net/http/httptest.
//
// It is written from Cloudbase's public NFC protocol notes, and from nothing
// else: nfc_auth.md, nfc_open.md and nfc_read.md in
// https://github.com/cloudbase/OpenVixDiskLib/tree/df7c773d60805a73a12e76a71d42a60fbe8f665f/docs It is not written
// from pkg/nfc: every magic number, message type and payload offset below is
// spelled out literally, so a client that agreed with itself on a wrong value
// cannot pass by symmetry.
//
// The server is strict. Anything a client sends that the notes do not describe
// — a wrong magic, a skipped opId, an unaligned read, two length fields that
// disagree, a write open — is recorded as a violation, and every violation
// fails the test that created the server when it is cleaned up.
//
// Where the notes are silent, the server has to do something, and what it does
// is an assumption. Each one is marked "Assumption:" below, so a reader can see
// which behaviour comes from the notes and which was chosen here. A client
// must not depend on an assumption for correctness; the tests only use them to
// make the client face a failure.
package nfctest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Ticket is what vCenter's NfcGetVmFiles returns (nfc_auth.md, "Return value:
// vim.HostServiceTicket"), pointed at this server.
type Ticket struct {
	Host          string
	Port          int
	SessionID     string
	SSLThumbprint string // SHA-1 of the server certificate, upper-case hex with colons
	Service       string // "vpxa-nfc"
}

// IO is one read request as the server received it.
type IO struct {
	Conn   int // which connection, counting from 1
	Offset int64
	Length int64
}

// Server is a running test server. Create it with NewServer.
type Server struct {
	t         testing.TB
	ln        net.Listener
	cert      tls.Certificate
	dataCert  *tls.Certificate // if set, the second TLS session presents this instead
	sha1Thumb string
	sha256Hex string

	mu         sync.Mutex
	disks      map[string][]byte
	tickets    map[string]bool // session id -> still unused
	violations []string
	ios        []IO
	conns      int
	services   []string // the PROXY argument of each accepted connection
	ioCount    int
	faults     map[int]fault // keyed by global IO number, counting from 1
	reverse    bool
	openConns  map[net.Conn]struct{}
	wg         sync.WaitGroup
}

type faultKind int

const (
	faultError faultKind = iota + 1
	faultDrop
	faultStall
	faultMangle
	faultDuplicate
	faultOverlap
)

type fault struct {
	kind      faultKind
	after     int // fragments (error) or data bytes (drop) sent before the fault
	payload   []byte
	stallDone chan struct{}
	mangle    func(fragment []byte)
}

// SectorSize is what the server reports in the OPEN_FILE reply. The notes saw
// 512 on their lab disk (nfc_open.md, OPEN_FILE reply offset 36).
const SectorSize = 512

// NewServer starts a server on 127.0.0.1 and stops it when the test ends. The
// test fails if the client broke the protocol at any point.
func NewServer(t testing.TB) *Server {
	t.Helper()
	cert, leaf := selfSigned(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("nfctest: listen: %v", err)
	}
	s1 := sha1.Sum(leaf.Raw)
	s256 := sha256.Sum256(leaf.Raw)
	s := &Server{
		t:         t,
		ln:        ln,
		cert:      cert,
		sha1Thumb: colonHex(s1[:]),
		sha256Hex: colonHex(s256[:]),
		disks:     map[string][]byte{},
		tickets:   map[string]bool{},
		faults:    map[int]fault{},
		openConns: map[net.Conn]struct{}{},
	}
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(s.close)
	return s
}

// AddDisk makes path openable. The path is the datastore path a client puts on
// OPEN_FILE, for example "[datastore1] vm/vm-000001.vmdk".
func (s *Server) AddDisk(path string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disks[path] = data
}

// IssueTicket returns a new single-use ticket, as vCenter does ("Tickets are
// single-use", nfc_auth.md).
func (s *Server) IssueTicket() Ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("52cdebc5-%04x-%04x", len(s.tickets)+1, time.Now().UnixNano()&0xffff)
	s.tickets[id] = true
	host, port, _ := net.SplitHostPort(s.ln.Addr().String())
	p, _ := strconv.Atoi(port)
	return Ticket{Host: host, Port: p, SessionID: id, SSLThumbprint: s.sha1Thumb, Service: "vpxa-nfc"}
}

// ReverseFragments makes the server send each read's fragments last first. The
// notes say fragments "are not always delivered in order" (nfc_read.md, Reply).
func (s *Server) ReverseFragments() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reverse = true
}

// FailIO makes the n-th read request (counting from 1 across all connections)
// answer with an NFC_AIO_MSG_ERROR after sending afterFragments good fragments.
//
// Assumption: the notes name type 1 as NFC_AIO_MSG_ERROR (nfc_open.md, AIO
// framing) but do not give its payload layout, so the payload is whatever the
// test passes. A client must treat the message as an error without parsing it.
func (s *Server) FailIO(n, afterFragments int, payload []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultError, after: afterFragments, payload: payload}
}

// DropIO makes the server close the connection during the n-th read request,
// after sending afterBytes bytes of disk data. A value that falls inside a
// fragment leaves that fragment short on the wire.
func (s *Server) DropIO(n, afterBytes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultDrop, after: afterBytes}
}

// StallIO makes the server never answer the n-th read request. The connection
// stays open until the client gives up or the test ends.
func (s *Server) StallIO(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultStall, stallDone: make(chan struct{})}
}

// IOs returns every read request received so far.
func (s *Server) IOs() []IO {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]IO(nil), s.ios...)
}

// MangleIO lets a test spoil the 44-byte payload of the first reply fragment
// of the n-th read request, to see that a client checks what it is sent.
func (s *Server) MangleIO(n int, f func(fragment []byte)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultMangle, mangle: f}
}

// DuplicateFragment makes the n-th read request's second fragment a copy of
// its first, so the request's byte count adds up while half of it never came.
func (s *Server) DuplicateFragment(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultDuplicate}
}

// OverlapFragment makes the n-th read request's second fragment start one
// sector early, so it covers the end of the first and leaves the request's
// last sector unsent while the byte count still adds up.
func (s *Server) OverlapFragment(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[n] = fault{kind: faultOverlap}
}

// PresentOtherCertificateForData makes the second TLS session (vpxa-nfcssl,
// which carries disk data) present a certificate other than the one the
// ticket names. The notes do not say which certificate ESXi presents there.
func (s *Server) PresentOtherCertificateForData() {
	other, _ := selfSigned(s.t)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dataCert = &other
}

// Services returns the PROXY argument of each connection the server accepted:
// "vpxa-nfc" for NFC outside TLS, "vpxa-nfcssl" for NFC inside a second TLS
// session.
func (s *Server) Services() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.services...)
}

// Connections returns how many connections completed the authd handshake.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

// Violations returns what the client did that the notes do not allow.
func (s *Server) Violations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.violations...)
}

func (s *Server) violate(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.violations = append(s.violations, fmt.Sprintf(format, args...))
}

func (s *Server) close() {
	_ = s.ln.Close()
	s.mu.Lock()
	for c := range s.openConns {
		_ = c.Close()
	}
	for _, f := range s.faults {
		if f.stallDone != nil {
			select {
			case <-f.stallDone:
			default:
				close(f.stallDone)
			}
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
	for _, v := range s.Violations() {
		s.t.Errorf("nfctest: client broke the NFC protocol: %s", v)
	}
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.openConns[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.openConns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.serve(c)
		}()
	}
}

// ---- authd (nfc_auth.md, "Stage 3: authd handshake (TCP 902)") ----

const banner = "220 VMware Authentication Daemon Version 1.10: SSL Required, ServerDaemonProtocol:SOAP, MKSDisplayProtocol:VNC , VMXARGS supported, NFCSSL supported/t, SHA256 supported\r\n"

func (s *Server) serve(raw net.Conn) {
	// The banner is sent in plain text; "SSL is required. Sending commands
	// before wrap_socket closes the connection."
	if _, err := io.WriteString(raw, banner); err != nil {
		return
	}
	tc := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{s.cert}})
	if err := tc.Handshake(); err != nil {
		return
	}

	// Captured order: SESSION <id>, "BANNER ", THUMBPRINT_SHA2 PlainText,
	// PROXY <service>. SESSION gets no reply of its own.
	line, err := readLine(tc)
	if err != nil {
		return
	}
	id, ok := strings.CutPrefix(line, "SESSION ")
	if !ok || id == "" {
		s.violate("authd: first command was %q, want SESSION <sessionId>", line)
		return
	}
	if line, err = readLine(tc); err != nil {
		return
	}
	if line != "BANNER " {
		s.violate("authd: second command was %q, want %q (the trailing space is part of the token)", line, "BANNER ")
		return
	}
	if _, err := io.WriteString(tc, banner); err != nil {
		return
	}
	if line, err = readLine(tc); err != nil {
		return
	}
	if line != "THUMBPRINT_SHA2 PlainText" {
		s.violate("authd: third command was %q, want %q", line, "THUMBPRINT_SHA2 PlainText")
		_, _ = io.WriteString(tc, "501 Invalid arguments\r\n")
		return
	}
	if _, err := io.WriteString(tc, "200 "+s.sha256Hex+"\r\n"); err != nil {
		return
	}
	if line, err = readLine(tc); err != nil {
		return
	}
	svc, ok := strings.CutPrefix(line, "PROXY ")
	if !ok {
		s.violate("authd: fourth command was %q, want PROXY <service>", line)
		return
	}
	var nfcssl bool
	switch svc {
	case "vpxa-nfc":
	case "vpxa-nfcssl":
		nfcssl = true
	default:
		s.violate("authd: PROXY %q, want vpxa-nfc or vpxa-nfcssl", svc)
		return
	}

	// Assumption: the notes do not show what authd says to a session id it
	// does not know or has already consumed. This server answers with a 5xx
	// line, in the style of the other authd refusals the notes record
	// ("530 Login incorrect"), and closes.
	s.mu.Lock()
	fresh := s.tickets[id]
	if fresh {
		s.tickets[id] = false
	}
	s.mu.Unlock()
	if !fresh {
		_, _ = io.WriteString(tc, "530 Session ticket not valid\r\n")
		return
	}
	if nfcssl {
		_, err = io.WriteString(tc, "200 Connect ha-nfcssl\r\n")
	} else {
		_, err = io.WriteString(tc, "200 Connect ha-nfc\r\n")
	}
	if err != nil {
		return
	}
	s.mu.Lock()
	s.conns++
	s.services = append(s.services, svc)
	connNo := s.conns
	s.mu.Unlock()

	// NBD: "After 200 Connect, NBD speaks binary NFC on the raw fd." NBDSSL:
	// "ha-nfcssl expects a new ClientHello on the same TCP connection."
	// Assumption: the notes do not say which certificate the second TLS
	// session presents; this server presents the same one.
	nc := raw
	if nfcssl {
		cert := s.cert
		s.mu.Lock()
		if s.dataCert != nil {
			cert = *s.dataCert
		}
		s.mu.Unlock()
		t2 := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := t2.Handshake(); err != nil {
			// A client may refuse the certificate and hang up; that is
			// not a breach of the protocol.
			return
		}
		nc = t2
	}
	s.nfc(nc, connNo)
}

// readLine reads one CRLF-terminated line a byte at a time, so nothing past the
// line is consumed from the TLS session the client is about to abandon.
func readLine(r io.Reader) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < 4096 {
		if _, err := io.ReadFull(r, one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return strings.TrimSuffix(string(b), "\r"), nil
		}
		b = append(b, one[0])
	}
	return "", fmt.Errorf("line too long")
}

// ---- classic 264-byte messages (nfc_open.md, "Classic 264-byte messages") ----

func (s *Server) readClassic(r io.Reader, want uint32) ([]byte, bool) {
	m := make([]byte, 264)
	if _, err := io.ReadFull(r, m); err != nil {
		return nil, false
	}
	if got := binary.LittleEndian.Uint32(m[0:4]); got != want {
		s.violate("classic handshake: got message type %d, want %d", got, want)
		return nil, false
	}
	return m, true
}

func classic(typ uint32, fill func(m []byte)) []byte {
	m := make([]byte, 264)
	binary.LittleEndian.PutUint32(m[0:4], typ)
	if fill != nil {
		fill(m)
	}
	return m
}

func (s *Server) nfc(c net.Conn, connNo int) {
	// C: 43 PlainText, C: 33, S: 36, C: 51, S: 51, C: 54 + two raw strings,
	// C: 55, C: 52, S: 52.
	m, ok := s.readClassic(c, 43)
	if !ok {
		return
	}
	if !bytes.HasPrefix(m[4:], []byte("PlainText")) {
		s.violate("classic 43: body %q, want ASCII PlainText at offset 4", bytes.TrimRight(m[4:24], "\x00"))
		return
	}
	if _, ok := s.readClassic(c, 33); !ok {
		return
	}
	if _, err := c.Write(classic(36, func(m []byte) { binary.LittleEndian.PutUint32(m[16:20], 1) })); err != nil {
		return
	}
	m, ok = s.readClassic(c, 51)
	if !ok {
		return
	}
	// "VDDK logs that connection info requires version >= 3."
	if v := binary.LittleEndian.Uint32(m[4:8]); v < 3 {
		s.violate("classic 51: client version %d, connection data needs >= 3", v)
		return
	}
	if _, err := c.Write(classic(51, func(m []byte) { binary.LittleEndian.PutUint32(m[4:8], 11) })); err != nil {
		return
	}
	m, ok = s.readClassic(c, 54)
	if !ok {
		return
	}
	// Assumption: the notes list the two uint32s as "nameLen, opIdLen" and do
	// not give their offsets; they are taken to follow the type field.
	nameLen := binary.LittleEndian.Uint32(m[4:8])
	opLen := binary.LittleEndian.Uint32(m[8:12])
	if nameLen == 0 || nameLen > 64 || opLen == 0 || opLen > 64 {
		s.violate("classic 54: nameLen %d opIdLen %d", nameLen, opLen)
		return
	}
	names := make([]byte, nameLen+opLen)
	if _, err := io.ReadFull(c, names); err != nil {
		return
	}
	if _, ok := s.readClassic(c, 55); !ok {
		return
	}
	if _, ok := s.readClassic(c, 52); !ok {
		return
	}
	// Read live on 2026-10-18 against a real ESXi, which the notes do not
	// show: a client that names itself anything but "vddk" in message 54 is
	// answered at message 52 with a bare type 4 (session complete) and no
	// payload, and the session ends.
	if string(names[:nameLen]) != "vddk" {
		_, _ = c.Write(classic(4, nil))
		return
	}
	if _, err := c.Write(classic(52, nil)); err != nil {
		return
	}
	s.aio(c, connNo)
}

// ---- AIO (nfc_open.md, "AIO framing"; nfc_read.md) ----

const aioMagic = 0xA100DA7A

// Payload sizes from the AIO type table in nfc_open.md.
var aioSize = map[uint32]uint32{2: 16, 9: 12, 22: 4, 4: 60, 7: 44, 5: 8, 3: 4}

func aioHeader(typ, size, opID uint32) []byte {
	h := make([]byte, 16)
	binary.LittleEndian.PutUint32(h[0:4], aioMagic)
	binary.LittleEndian.PutUint32(h[4:8], typ)
	binary.LittleEndian.PutUint32(h[8:12], size)
	binary.LittleEndian.PutUint32(h[12:16], opID)
	return h
}

func (s *Server) sendError(c net.Conn, opID uint32, payload []byte) {
	_, _ = c.Write(append(aioHeader(1, uint32(len(payload)), opID), payload...))
}

func (s *Server) aio(c net.Conn, connNo int) {
	var (
		nextOp     uint32
		sessionBuf uint32 // 0 until OPEN_SESSION
		handle     uint64
		disk       []byte
	)
	for {
		h := make([]byte, 16)
		if _, err := io.ReadFull(c, h); err != nil {
			return
		}
		if mg := binary.LittleEndian.Uint32(h[0:4]); mg != aioMagic {
			s.violate("aio: magic %#x, want %#x", mg, aioMagic)
			return
		}
		typ := binary.LittleEndian.Uint32(h[4:8])
		size := binary.LittleEndian.Uint32(h[8:12])
		opID := binary.LittleEndian.Uint32(h[12:16])
		// "opId increases by one per client message", "starting at 0".
		if opID != nextOp {
			s.violate("aio: opId %d, want %d", opID, nextOp)
			return
		}
		nextOp++
		want, known := aioSize[typ]
		if !known {
			s.violate("aio: message type %d is not a read-path type", typ)
			return
		}
		if size != want {
			s.violate("aio: type %d with payload size %d, want %d", typ, size, want)
			return
		}
		p := make([]byte, size)
		if _, err := io.ReadFull(c, p); err != nil {
			return
		}
		if typ != 2 && sessionBuf == 0 {
			s.violate("aio: type %d before OPEN_SESSION", typ)
			return
		}
		switch typ {
		case 2: // OPEN_SESSION: buffer size in bytes at 4, count at 8.
			buf := binary.LittleEndian.Uint32(p[4:8])
			if buf == 0 || buf%65536 != 0 {
				s.violate("OPEN_SESSION: buffer size %d is not a multiple of 64 KiB", buf)
				return
			}
			// "accepted 2 MiB ... rejected 16 MiB and 32 MiB".
			if buf > 2<<20 {
				s.sendError(c, opID, []byte("buffer too large"))
				continue
			}
			sessionBuf = buf
			_, _ = c.Write(append(aioHeader(2, 16, opID), make([]byte, 16)...))
		case 9: // SET_SOCK_OPTS: server returns send/recv buffer sizes and a flag.
			r := make([]byte, 12)
			binary.LittleEndian.PutUint32(r[0:4], 1<<20)
			binary.LittleEndian.PutUint32(r[4:8], 1<<20)
			_, _ = c.Write(append(aioHeader(9, 12, opID), r...))
		case 22: // SET_RES_POOL. Assumption: reply is 4 zero bytes.
			_, _ = c.Write(append(aioHeader(22, 4, opID), make([]byte, 4)...))
		case 4: // OPEN_FILE
			n := binary.LittleEndian.Uint32(p[0:4])
			ft := binary.LittleEndian.Uint32(p[16:20])
			flags := binary.LittleEndian.Uint32(p[20:24])
			if n == 0 || n > 4096 {
				s.violate("OPEN_FILE: path length %d", n)
				return
			}
			path := make([]byte, n)
			if _, err := io.ReadFull(c, path); err != nil {
				return
			}
			if ft != 2 {
				s.violate("OPEN_FILE: file type %d, want 2 (NFC_DISK)", ft)
				return
			}
			if flags != 0x1e {
				// 0x1a is a read-write open; a reader must never ask for one.
				s.violate("OPEN_FILE: flags %#x, want 0x1e (read-only)", flags)
				return
			}
			s.mu.Lock()
			d, ok := s.disks[string(path)]
			s.mu.Unlock()
			if !ok {
				s.sendError(c, opID, []byte("file not found: "+string(path)))
				continue
			}
			disk = d
			handle = 0x5a5a000000000000 | uint64(connNo)<<16 | uint64(opID)
			r := make([]byte, 60)
			binary.LittleEndian.PutUint64(r[8:16], handle)
			binary.LittleEndian.PutUint32(r[16:20], 2)
			binary.LittleEndian.PutUint32(r[20:24], 0x1e)
			binary.LittleEndian.PutUint32(r[36:40], SectorSize)
			_, _ = c.Write(append(aioHeader(4, 60, opID), r...))
		case 7:
			if !s.io(c, connNo, opID, p, handle, disk, sessionBuf) {
				return
			}
		case 5:
			// CLOSE_FILE. Assumption: the notes do not show a reply, so this
			// server sends none.
			if h := binary.LittleEndian.Uint64(p[0:8]); h != handle {
				s.violate("CLOSE_FILE: handle %#x, want %#x", h, handle)
				return
			}
		case 3:
			// CLOSE_SESSION, "then classic type 4 NFC_SESSION_COMPLETE"
			// (nfc_open.md, Close). No reply is assumed to either.
			_, _ = s.readClassic(c, 4)
			return
		}
	}
}

// io answers one NFC_AIO_MSG_IO read. It returns false when the connection
// must end.
func (s *Server) io(c net.Conn, connNo int, opID uint32, p []byte, handle uint64, disk []byte, buf uint32) bool {
	h := binary.LittleEndian.Uint64(p[0:8])
	op := binary.LittleEndian.Uint64(p[8:16])
	off := binary.LittleEndian.Uint64(p[16:24])
	ln := binary.LittleEndian.Uint64(p[24:32])
	l32 := binary.LittleEndian.Uint32(p[32:36])
	l36 := binary.LittleEndian.Uint32(p[36:40])
	z := binary.LittleEndian.Uint32(p[40:44])
	switch {
	case disk == nil:
		s.violate("IO before a successful OPEN_FILE")
		return false
	case h != handle:
		s.violate("IO: handle %#x, want %#x from OPEN_FILE", h, handle)
		return false
	case op != 1:
		// Low 32 bits: 1 = read. High 32 bits: compression, 0 = none.
		s.violate("IO: opcode %#x, want 1 (read, no compression)", op)
		return false
	case ln == 0 || ln > 0xffffffff:
		s.violate("IO: length %d", ln)
		return false
	case uint64(l32) != ln || uint64(l36) != ln:
		s.violate("IO: length fields disagree: %d, %d, %d", ln, l32, l36)
		return false
	case z != 0:
		s.violate("IO: payload offset 40 is %d, want 0", z)
		return false
	case off%SectorSize != 0 || ln%SectorSize != 0:
		// VixDiskLib_Read takes sectors; on the wire "offset = startSector *
		// sectorSize, length = numSectors * sectorSize".
		s.violate("IO: offset %d length %d are not whole sectors", off, ln)
		return false
	case off+ln > uint64(len(disk)):
		// Assumption: the notes do not say what ESXi does past the end of a
		// disk. A reader knows the size and must not ask.
		s.violate("IO: offset %d length %d runs past the end of a %d-byte disk", off, ln, len(disk))
		return false
	}

	s.mu.Lock()
	s.ioCount++
	n := s.ioCount
	s.ios = append(s.ios, IO{Conn: connNo, Offset: int64(off), Length: int64(ln)})
	f, faulted := s.faults[n]
	reverse := s.reverse
	s.mu.Unlock()

	if faulted && f.kind == faultStall {
		<-f.stallDone
		return false
	}

	type frag struct{ dest, n uint32 }
	var frags []frag
	for d := uint64(0); d < ln; d += uint64(buf) {
		frags = append(frags, frag{uint32(d), uint32(min(uint64(buf), ln-d))})
	}
	if reverse {
		for i, j := 0, len(frags)-1; i < j; i, j = i+1, j-1 {
			frags[i], frags[j] = frags[j], frags[i]
		}
	}
	sent := 0
	for i, fr := range frags {
		if faulted && f.kind == faultError && i == f.after {
			s.sendError(c, opID, f.payload)
			return true
		}
		pl := make([]byte, 44)
		binary.LittleEndian.PutUint64(pl[8:16], 1)
		binary.LittleEndian.PutUint64(pl[16:24], off)
		binary.LittleEndian.PutUint32(pl[24:28], uint32(ln))
		binary.LittleEndian.PutUint32(pl[28:32], fr.dest)
		binary.LittleEndian.PutUint32(pl[32:36], fr.n)
		binary.LittleEndian.PutUint32(pl[36:40], fr.n)
		data := disk[off+uint64(fr.dest) : off+uint64(fr.dest)+uint64(fr.n)]
		if faulted && i == 1 && (f.kind == faultDuplicate || f.kind == faultOverlap) {
			dest, n := frags[0].dest, frags[0].n
			if f.kind == faultOverlap {
				dest, n = fr.dest-SectorSize, fr.n
			}
			pl2 := make([]byte, 44)
			copy(pl2, pl)
			binary.LittleEndian.PutUint32(pl2[28:32], dest)
			binary.LittleEndian.PutUint32(pl2[32:36], n)
			binary.LittleEndian.PutUint32(pl2[36:40], n)
			_, _ = c.Write(append(append(aioHeader(7, 44, opID), pl2...), disk[off+uint64(dest):off+uint64(dest)+uint64(n)]...))
			sent += int(n)
			continue
		}
		if faulted && f.kind == faultMangle && i == 0 {
			f.mangle(pl)
			_, _ = c.Write(append(append(aioHeader(7, 44, opID), pl...), data...))
			return false
		}
		msg := append(append(aioHeader(7, 44, opID), pl...), data...)
		if faulted && f.kind == faultDrop && sent+int(fr.n) > f.after {
			// Headers go out whole; the data stops at the drop point.
			_, _ = c.Write(msg[:60+(f.after-sent)])
			return false
		}
		if _, err := c.Write(msg); err != nil {
			return false
		}
		sent += int(fr.n)
	}
	if faulted && f.kind == faultError && f.after >= len(frags) {
		s.sendError(c, opID, f.payload)
	}
	return true
}

// ---- helpers ----

func colonHex(b []byte) string {
	parts := make([]string, len(b))
	for i, x := range b {
		parts[i] = fmt.Sprintf("%02X", x)
	}
	return strings.Join(parts, ":")
}

func selfSigned(t testing.TB) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("nfctest: key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "nfctest-esxi"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("nfctest: certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("nfctest: parse certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf
}
