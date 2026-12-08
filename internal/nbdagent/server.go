// Package nbdagent serves whole-disk block devices as network block devices on Unix domain sockets only. It is the
// server half of the copy path for a bare metal target (spec 3.1, D118): the worker reaches each socket with
// `ssh -L <local port>:<socket path>`, so the agent holds no secret and opens no network port at all. The socket sits in
// a directory only root can enter, has mode 0600, and the agent serves only peers whose user id is 0. The protocol is newstyle with fixed options, written with the
// standard library only.
package nbdagent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
)

// Drive is one device to serve.
type Drive struct {
	Path   string // device path
	Socket string // absolute path of the Unix socket to create; it must not exist
	Name   string // export name a client must ask for (an empty name asks for the only export)
	Boot   bool   // refuse writes below 1 MiB until Unlock
	// ReadOnly opens the device without write access, advertises it read-only and answers every write with EPERM.
	ReadOnly bool
}

type drive struct {
	Drive
	f    io.ReaderAt
	w    io.WriterAt
	sync func() error
	size uint64
	cl   io.Closer
}

// Agent serves its drives. Make one with New and run it with Serve.
type Agent struct {
	drives   []*drive
	unlocked atomic.Bool
	inFlight int // requests one connection may have running at once
	logf     func(format string, v ...any)
	ready    chan struct{}
	addrs    []string

	// ownerUID is the user that must own each socket's directory; peerUID reads a connection's user id. Both are
	// fields so tests can stand in for root.
	ownerUID uint32
	peerUID  func(net.Conn) (uint32, error)

	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

// New checks every drive is a whole-disk block device and opens it. It refuses a listen address that is not a
// socket path that is absolute.
func New(drives []Drive) (*Agent, error) { return newAgent(drives, CheckDevice) }

func newAgent(drives []Drive, check func(string) error) (*Agent, error) {
	if len(drives) == 0 {
		return nil, errors.New("no drive to serve")
	}
	a := &Agent{inFlight: maxInFlight, logf: log.Printf, ready: make(chan struct{}), conns: map[net.Conn]struct{}{}, ownerUID: 0, peerUID: peerUID}
	names := map[string]bool{}
	for _, d := range drives {
		if d.Name == "" {
			a.closeDrives()
			return nil, fmt.Errorf("drive %s has no export name", d.Path)
		}
		if names[d.Name] {
			a.closeDrives()
			return nil, fmt.Errorf("two drives are named %q", d.Name)
		}
		names[d.Name] = true
		if !filepath.IsAbs(d.Socket) || filepath.Clean(d.Socket) != d.Socket {
			a.closeDrives()
			return nil, fmt.Errorf("socket path %q is not a clean absolute path", d.Socket)
		}
		if err := check(d.Path); err != nil {
			a.closeDrives()
			return nil, err
		}
		dr, err := openDrive(d)
		if err != nil {
			a.closeDrives()
			return nil, err
		}
		a.drives = append(a.drives, dr)
	}
	return a, nil
}

// listenUnix creates the socket for one drive. It refuses a directory that is a link, is not owned by ownerUID or is
// open to anyone else, and a path that already exists (as a file, a link or anything); the umask makes the socket
// 0600 from the moment it exists, and the result is checked.
func (a *Agent) listenUnix(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	di, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !di.IsDir() {
		return nil, fmt.Errorf("%s is not a directory (a link is refused)", dir)
	}
	st, ok := di.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != a.ownerUID {
		return nil, fmt.Errorf("%s is not owned by user %d", dir, a.ownerUID)
	}
	if di.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %o; it must allow no one but its owner", dir, di.Mode().Perm())
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("%s already exists", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		l.Close()
		return nil, fmt.Errorf("%s was not created as a 0600 socket", path)
	}
	return l, nil
}

// Unlock lets writes reach the first MiB of every boot drive. The worker asks for it when conversion starts.
func (a *Agent) Unlock() { a.unlocked.Store(true) }

// Addrs returns the socket paths the drives are served on, in drive order, once Serve is listening.
func (a *Agent) Addrs() []string {
	<-a.ready
	return a.addrs
}

// Serve listens and serves until ctx ends, then closes every listener and connection, flushes and closes the
// drives and returns nil. It returns an error if a listener cannot be opened.
func (a *Agent) Serve(ctx context.Context) error {
	defer a.closeDrives()
	var lns []net.Listener
	closeAll := func() {
		for _, l := range lns {
			l.Close()
		}
	}
	for _, d := range a.drives {
		l, err := a.listenUnix(d.Socket)
		if err != nil {
			closeAll()
			close(a.ready)
			return err
		}
		lns = append(lns, l)
		a.addrs = append(a.addrs, l.Addr().String())
	}
	close(a.ready)

	var wg sync.WaitGroup
	for i, l := range lns {
		d := a.drives[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				if uid, err := a.peerUID(c); err != nil || uid != 0 {
					c.Close()
					continue
				}
				if !a.track(c) {
					c.Close()
					return
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer a.untrack(c)
					a.serveConn(c, d)
				}()
			}
		}()
	}
	<-ctx.Done()
	closeAll()
	a.mu.Lock()
	for c := range a.conns {
		c.Close()
	}
	a.conns = nil
	a.mu.Unlock()
	wg.Wait()
	return nil
}

func (a *Agent) track(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conns == nil {
		return false
	}
	a.conns[c] = struct{}{}
	return true
}

func (a *Agent) untrack(c net.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.conns, c)
	c.Close()
}

// serveConn runs one client: the handshake, then requests until the client leaves or sends something it must not.
// Any protocol violation ends the connection; nothing a client sends can read or write outside the drive.
func (a *Agent) serveConn(rw io.ReadWriter, d *drive) {
	bw := bufio.NewWriterSize(rw, 64<<10)
	if !a.handshake(rw, bw, d) {
		return
	}
	a.transmit(rw, bw, d)
}

func put16(b []byte, v uint16) []byte { return binary.BigEndian.AppendUint16(b, v) }
func put32(b []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(b, v) }
func put64(b []byte, v uint64) []byte { return binary.BigEndian.AppendUint64(b, v) }

// txFlags advertises flush, FUA and multi-conn. Multi-conn is safe because every connection to a drive shares one
// open file of it: a flush on any connection syncs the device, so it covers writes answered on every connection.
func (d *drive) txFlags() uint16 {
	if d.ReadOnly {
		return flagHasFlags | flagReadOnly | flagSendFlush | flagCanMultiConn
	}
	return flagHasFlags | flagSendFlush | flagSendFUA | flagCanMultiConn
}

func optReply(bw *bufio.Writer, opt, typ uint32, data []byte) error {
	b := put64(nil, replyMagic)
	b = put32(b, opt)
	b = put32(b, typ)
	b = put32(b, uint32(len(data)))
	b = append(b, data...)
	if _, err := bw.Write(b); err != nil {
		return err
	}
	return bw.Flush()
}

func (a *Agent) handshake(r io.Reader, bw *bufio.Writer, d *drive) bool {
	hello := append([]byte("NBDMAGIC"), put64(nil, optMagic)...)
	hello = put16(hello, handshakeFixedNewstyle|handshakeNoZeroes)
	if _, err := bw.Write(hello); err != nil || bw.Flush() != nil {
		return false
	}
	var cf [4]byte
	if _, err := io.ReadFull(r, cf[:]); err != nil {
		return false
	}
	flags := binary.BigEndian.Uint32(cf[:])
	if flags&clientFixedNewstyle == 0 || flags&^(clientFixedNewstyle|clientNoZeroes) != 0 {
		return false
	}
	noZeroes := flags&clientNoZeroes != 0
	for {
		var h [16]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return false
		}
		if binary.BigEndian.Uint64(h[0:8]) != optMagic {
			return false
		}
		opt := binary.BigEndian.Uint32(h[8:12])
		n := binary.BigEndian.Uint32(h[12:16])
		if n > maxOption {
			return false
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return false
		}
		switch opt {
		case optExportName:
			if !d.wants(string(data)) {
				return false
			}
			b := put64(nil, d.size)
			b = put16(b, d.txFlags())
			if !noZeroes {
				b = append(b, make([]byte, 124)...)
			}
			if _, err := bw.Write(b); err != nil || bw.Flush() != nil {
				return false
			}
			return true
		case optAbort:
			optReply(bw, opt, repAck, nil)
			return false
		case optList:
			name := []byte(d.Name)
			if optReply(bw, opt, repServer, append(put32(nil, uint32(len(name))), name...)) != nil ||
				optReply(bw, opt, repAck, nil) != nil {
				return false
			}
		case optInfo, optGo:
			name, ok := parseInfoRequest(data)
			if !ok {
				if optReply(bw, opt, repErrInvalid, nil) != nil {
					return false
				}
				continue
			}
			if !d.wants(name) {
				if optReply(bw, opt, repErrUnknown, nil) != nil {
					return false
				}
				continue
			}
			info := put16(nil, infoExport)
			info = put64(info, d.size)
			info = put16(info, d.txFlags())
			if optReply(bw, opt, repInfo, info) != nil || optReply(bw, opt, repAck, nil) != nil {
				return false
			}
			if opt == optGo {
				return true
			}
		default:
			if optReply(bw, opt, repErrUnsup, nil) != nil {
				return false
			}
		}
	}
}

func (d *drive) wants(name string) bool { return name == "" || name == d.Name }

// parseInfoRequest reads the data of INFO and GO: a name length, the name, a count and that many 16-bit requests.
func parseInfoRequest(data []byte) (string, bool) {
	if len(data) < 6 {
		return "", false
	}
	nl := binary.BigEndian.Uint32(data[0:4])
	if uint64(nl)+6 > uint64(len(data)) {
		return "", false
	}
	rest := data[4+nl:]
	nreq := binary.BigEndian.Uint16(rest[0:2])
	if len(rest) != 2+2*int(nreq) {
		return "", false
	}
	return string(data[4 : 4+nl]), true
}

// transmit serves requests until the client disconnects or breaks the protocol. Reads and writes run concurrently,
// up to a.inFlight at a time, so a client that keeps several requests outstanding (qemu's NBD client keeps up to 16)
// is not held to one round trip per request; each reply carries its request's handle and is written whole under wmu.
// A flush first waits for every request received before it, so it covers all of them, not only those already
// answered. On the way out every request still running finishes and is answered first.
func (a *Agent) transmit(r io.Reader, bw *bufio.Writer, d *drive) {
	var (
		wmu    sync.Mutex
		broken atomic.Bool
		wg     sync.WaitGroup
	)
	var st connStats
	defer func() {
		wg.Wait()
		a.logf("%s: connection ended: %s", d.Name, st.String())
	}()
	slots := make(chan struct{}, a.inFlight)
	reply := func(handle []byte, errno uint32, data []byte) {
		wmu.Lock()
		defer wmu.Unlock()
		if broken.Load() {
			return
		}
		b := put32(nil, respMagic)
		b = put32(b, errno)
		b = append(b, handle...)
		if _, err := bw.Write(b); err != nil {
			broken.Store(true)
			return
		}
		if len(data) > 0 {
			if _, err := bw.Write(data); err != nil {
				broken.Store(true)
				return
			}
		}
		if bw.Flush() != nil {
			broken.Store(true)
		}
	}
	// run serves f on its own goroutine. The caller has already taken a slot (waiting while a.inFlight requests
	// run); f's end gives it back.
	run := func(f func()) {
		wg.Add(1)
		st.start()
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer st.running.Add(-1)
			f()
		}()
	}
	for !broken.Load() {
		var h [28]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return
		}
		if binary.BigEndian.Uint32(h[0:4]) != reqMagic {
			return
		}
		cflags := binary.BigEndian.Uint16(h[4:6])
		cmd := binary.BigEndian.Uint16(h[6:8])
		handle := append([]byte(nil), h[8:16]...)
		off := binary.BigEndian.Uint64(h[16:24])
		n := binary.BigEndian.Uint32(h[24:28])
		inRange := off <= d.size && uint64(n) <= d.size-off

		switch cmd {
		case cmdRead:
			if n > maxRequest {
				return
			}
			if cflags != 0 || n == 0 || !inRange {
				reply(handle, errInval, nil)
				continue
			}
			st.reads++
			st.readBytes += uint64(n)
			slots <- struct{}{}
			run(func() {
				buf := make([]byte, n)
				if _, err := d.f.ReadAt(buf, int64(off)); err != nil {
					reply(handle, errIO, nil)
					return
				}
				reply(handle, 0, buf)
			})
		case cmdWrite:
			if n > maxRequest {
				return
			}
			// The slot is taken before the body is read, so at most a.inFlight bodies are held at once.
			slots <- struct{}{}
			body := make([]byte, n)
			if _, err := io.ReadFull(r, body); err != nil {
				<-slots
				return
			}
			var errno uint32
			switch {
			case d.ReadOnly:
				errno = errPerm
			case cflags&^cmdFlagFUA != 0 || n == 0 || !inRange:
				errno = errInval
			case d.Boot && !a.unlocked.Load() && off < guardSize:
				errno = errPerm
			}
			if errno != 0 {
				<-slots
				reply(handle, errno, nil)
				continue
			}
			st.writes++
			st.writeBytes += uint64(n)
			if cflags&cmdFlagFUA != 0 {
				st.fua++
			}
			run(func() {
				switch _, err := d.w.WriteAt(body, int64(off)); {
				case err != nil:
					reply(handle, errIO, nil)
				case cflags&cmdFlagFUA != 0 && d.sync() != nil:
					reply(handle, errIO, nil)
				default:
					reply(handle, 0, nil)
				}
			})
		case cmdFlush:
			st.flushes++
			wg.Wait()
			if d.sync() != nil {
				reply(handle, errIO, nil)
			} else {
				reply(handle, 0, nil)
			}
		case cmdDisc:
			return
		default:
			reply(handle, errInval, nil)
		}
	}
}

// connStats counts what one connection asked for, so the agent's log shows the client's request pattern: how big its
// requests are, whether it flushes or sets FUA, and how many it keeps outstanding. Only the request loop writes the
// counts; running and peak are shared with the goroutines that serve requests.
type connStats struct {
	reads, writes, fua, flushes uint64
	readBytes, writeBytes       uint64
	running, peak               atomic.Int64
}

func (s *connStats) start() {
	n := s.running.Add(1)
	for p := s.peak.Load(); n > p && !s.peak.CompareAndSwap(p, n); p = s.peak.Load() {
	}
}

func (s *connStats) String() string {
	avg := uint64(0)
	if s.writes > 0 {
		avg = s.writeBytes / s.writes
	}
	return fmt.Sprintf("%d reads %d bytes, %d writes %d bytes (average %d), %d with FUA, %d flushes, at most %d requests at once",
		s.reads, s.readBytes, s.writes, s.writeBytes, avg, s.fua, s.flushes, s.peak.Load())
}

func (a *Agent) closeDrives() {
	for _, d := range a.drives {
		if d.cl != nil {
			d.sync()
			if err := d.cl.Close(); err != nil {
				log.Printf("close %s: %v", d.Path, err)
			}
			d.cl = nil
		}
	}
}
