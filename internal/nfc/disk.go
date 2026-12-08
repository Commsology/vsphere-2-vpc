package nfc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Ticket is vCenter's one-time permission to open NFC on one ESXi host: the
// HostServiceTicket that NfcGetVmFiles returns.
type Ticket struct {
	Host          string
	Port          int
	SessionID     string
	SSLThumbprint string // SHA-1 of the ESXi certificate, hex, colons allowed
	Service       string // "vpxa-nfc" through vCenter
}

// TicketSource returns a new ticket each time it is called. A ticket works for
// one connection only.
type TicketSource interface {
	Ticket(ctx context.Context) (Ticket, error)
}

// TicketFunc adapts a function to a TicketSource.
type TicketFunc func(ctx context.Context) (Ticket, error)

// Ticket calls f.
func (f TicketFunc) Ticket(ctx context.Context) (Ticket, error) { return f(ctx) }

// Config says which disk to open and how.
type Config struct {
	// Tickets supplies a ticket for each connection. Required.
	Tickets TicketSource
	// Path is the datastore path of the disk file, for example
	// "[datastore1] vm/vm-000001.vmdk". For a disk as it was at a snapshot,
	// it is the file the snapshot's own device list names.
	Path string
	// Size is the disk's capacity in bytes, from vSphere. VDDK can learn it
	// over NFC, but the public notes do not say how.
	Size int64
	// RequestSize is the most one NFC read asks for, in bytes. Default 1 MiB,
	// the size a probe measured with.
	RequestSize int
	// IOTimeout bounds one read request, and the set-up of a connection.
	// Default 2 minutes.
	IOTimeout time.Duration
	// PlainData sends disk bytes outside TLS, as VDDK's "nbd" mode does. The
	// default is VDDK's "nbdssl": a second TLS session carries the data.
	PlainData bool
	// Dial opens the TCP connection to ESXi. Default net.Dialer. The ticket
	// often names ESXi by a DNS name that resolves only inside the VMware
	// environment, so a caller may need to resolve or route it here.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// ErrConnectionLost means the NFC connection failed and the one retry, on a
// new connection with a new ticket, did not succeed.
var ErrConnectionLost = errors.New("nfc: connection to ESXi lost")

const (
	defaultBufferSize  = 64 << 10
	defaultBufferCount = 4
	defaultRequestSize = 1 << 20
	defaultIOTimeout   = 2 * time.Minute
	maxCloseTime       = 10 * time.Second
	// minSectorSize is the smallest sector a disk can have. OPEN_FILE gives
	// the real one, which a request size must also be a whole number of.
	minSectorSize = 512
)

// Disk is one open disk file on one NFC connection. Its methods are safe to
// call from several goroutines; reads on one Disk take turns, because one NFC
// connection carries one request at a time. To read in parallel, open several.
type Disk struct {
	cfg Config

	mu         sync.Mutex
	conn       net.Conn // nil after a failure, until the next read reconnects
	raw        net.Conn // the TCP connection under conn
	aio        *aioConn
	handle     uint64
	sectorSize int64
	scratch    []byte
}

// Open connects and opens the disk read-only.
func Open(ctx context.Context, cfg Config) (*Disk, error) {
	if cfg.Tickets == nil || cfg.Path == "" || cfg.Size <= 0 {
		return nil, errors.New("nfc: Config needs Tickets, Path and Size")
	}
	// Settings are checked before a ticket is spent: each one works once.
	if cfg.RequestSize < 0 || cfg.RequestSize%minSectorSize != 0 {
		return nil, fmt.Errorf("nfc: request size %d is not a positive number of %d-byte sectors", cfg.RequestSize, minSectorSize)
	}
	if cfg.IOTimeout < 0 {
		return nil, fmt.Errorf("nfc: negative IOTimeout %v", cfg.IOTimeout)
	}
	if cfg.RequestSize == 0 {
		cfg.RequestSize = defaultRequestSize
	}
	if cfg.IOTimeout == 0 {
		cfg.IOTimeout = defaultIOTimeout
	}
	d := &Disk{cfg: cfg}
	if err := d.connect(ctx); err != nil {
		return nil, err
	}
	if d.cfg.Size%d.sectorSize != 0 || int64(d.cfg.RequestSize)%d.sectorSize != 0 {
		d.drop()
		return nil, fmt.Errorf("nfc: size %d and request size %d must be whole %d-byte sectors", d.cfg.Size, d.cfg.RequestSize, d.sectorSize)
	}
	d.scratch = make([]byte, d.cfg.RequestSize)
	return d, nil
}

// Size is the disk's capacity in bytes.
func (d *Disk) Size() int64 { return d.cfg.Size }

// connect takes a new ticket and opens the file on a new connection
// (nfc_open.md: classic handshake, OPEN_SESSION, SET_SOCK_OPTS, SET_RES_POOL,
// OPEN_FILE read-only).
func (d *Disk) connect(ctx context.Context) error {
	t, err := d.cfg.Tickets.Ticket(ctx)
	if err != nil {
		return fmt.Errorf("nfc: get ticket: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.IOTimeout)
	defer cancel()
	dial := d.cfg.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, raw, err := dialAuthd(ctx, dial, t, d.cfg.PlainData)
	if err != nil {
		return err
	}
	stop := watch(ctx, conn)
	defer stop()
	fail := func(err error) error {
		_ = raw.Close()
		if ctx.Err() != nil {
			return fmt.Errorf("nfc: open %s: %w", d.cfg.Path, ctx.Err())
		}
		return err
	}
	if err := classicHandshakeTo(conn); err != nil {
		return fail(fmt.Errorf("nfc: handshake: %w", err))
	}
	a := &aioConn{rw: conn}

	os := make([]byte, 16)
	binary.LittleEndian.PutUint32(os[4:8], defaultBufferSize)
	binary.LittleEndian.PutUint32(os[8:12], defaultBufferCount)
	steps := []struct {
		name    string
		typ     uint32
		payload []byte
	}{
		{"OPEN_SESSION", aioOpenSession, os},
		{"SET_SOCK_OPTS", aioSetSockOpts, make([]byte, 12)},
		{"SET_RES_POOL", aioSetResPool, []byte{1, 0, 0, 0}},
	}
	for _, s := range steps {
		if _, err := a.call(s.name, s.typ, s.payload, nil); err != nil {
			return fail(fmt.Errorf("nfc: %s: %w", s.name, err))
		}
	}

	of := make([]byte, openFilePayload)
	binary.LittleEndian.PutUint32(of[0:4], uint32(len(d.cfg.Path)))
	binary.LittleEndian.PutUint32(of[16:20], nfcDisk)
	binary.LittleEndian.PutUint32(of[20:24], openReadOnly)
	r, err := a.call("OPEN_FILE "+d.cfg.Path, aioOpenFile, of, []byte(d.cfg.Path))
	if err != nil {
		return fail(fmt.Errorf("nfc: open %s: %w", d.cfg.Path, err))
	}
	if len(r) != openFilePayload {
		return fail(fmt.Errorf("%w: OPEN_FILE reply of %d bytes", ErrProtocol, len(r)))
	}
	ss := int64(binary.LittleEndian.Uint32(r[36:40]))
	if ss == 0 || ss&(ss-1) != 0 || (d.sectorSize != 0 && ss != d.sectorSize) {
		return fail(fmt.Errorf("%w: OPEN_FILE reports sector size %d", ErrProtocol, ss))
	}
	d.conn, d.raw, d.aio = conn, raw, a
	d.handle = binary.LittleEndian.Uint64(r[8:16])
	d.sectorSize = ss
	return nil
}

// watch makes conn fail as soon as ctx ends, and returns a function that
// stops watching and clears the deadline.
func watch(ctx context.Context, conn net.Conn) func() {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(aLongTimeAgo) })
	return func() {
		stop()
		_ = conn.SetDeadline(noDeadline)
	}
}

func (d *Disk) drop() {
	if d.conn != nil {
		// The TCP connection, not the TLS session: closing a TLS session
		// sends a goodbye that can block for seconds if ESXi stopped
		// reading, and a read-only session has nothing to say goodbye for.
		_ = d.raw.Close()
		d.conn, d.raw, d.aio = nil, nil, nil
	}
}

// ReadAt reads len(p) bytes from the disk at byte offset off. Any offset and
// length work; the reader widens each request to whole sectors, the only
// reads the public notes show, and copies out the bytes asked for. Reading past the end of
// the disk returns the bytes up to the end and io.EOF, as io.ReaderAt requires.
//
// If the connection fails, the request is tried once more on a new connection
// with a new ticket. An error reply from ESXi, or a reply this reader does not
// understand, is not retried.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	return d.readAt(context.Background(), p, off)
}

func (d *Disk) readAt(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("nfc: negative offset %d", off)
	}
	if off >= d.cfg.Size {
		return 0, io.EOF
	}
	var eof error
	if rest := d.cfg.Size - off; int64(len(p)) > rest {
		p, eof = p[:rest], io.EOF
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	ss := d.sectorSize
	start := off / ss * ss
	end := (off + int64(len(p)) + ss - 1) / ss * ss
	n := 0
	for pos := start; pos < end; pos += int64(d.cfg.RequestSize) {
		buf := d.scratch[:min(int64(d.cfg.RequestSize), end-pos)]
		if err := d.fill(ctx, buf, pos); err != nil {
			return n, err
		}
		// Copy the part of [pos, pos+len(buf)) that lies inside [off, off+len(p)).
		from := max(off, pos)
		to := min(off+int64(len(p)), pos+int64(len(buf)))
		n += copy(p[from-off:to-off], buf[from-pos:to-pos])
	}
	return n, eof
}

// CopyTo writes the whole disk to w, from the first byte to the last, one
// request at a time. It stops when ctx ends.
func (d *Disk) CopyTo(ctx context.Context, w io.Writer) (int64, error) {
	var done int64
	buf := make([]byte, d.cfg.RequestSize)
	for done < d.cfg.Size {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		n, err := d.readAt(ctx, buf, done)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return done, werr
			}
			done += int64(n)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return done, err
		}
	}
	return done, nil
}

// fill reads one request, reconnecting once if the connection fails.
func (d *Disk) fill(ctx context.Context, buf []byte, pos int64) error {
	var lost error
	for attempt := 0; attempt < 2; attempt++ {
		if d.conn == nil {
			if err := d.connect(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if lost != nil {
					return fmt.Errorf("%w: %w; reconnect: %w", ErrConnectionLost, lost, err)
				}
				return err
			}
		}
		err := d.request(ctx, buf, pos)
		if err == nil {
			return nil
		}
		// After any failure the connection's position in the stream is
		// unknown, so it is never used again.
		d.drop()
		var se *ServerError
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(err, &se), errors.Is(err, ErrProtocol):
			return err
		}
		lost = err
	}
	return fmt.Errorf("%w: %w", ErrConnectionLost, lost)
}

// request fills buf from disk offset off with one NFC_AIO_MSG_IO
// (nfc_read.md). ESXi answers with one or more fragments carrying the same
// opId; each names where in buf it belongs, and they may arrive in any order.
func (d *Disk) request(ctx context.Context, buf []byte, off int64) error {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.IOTimeout)
	defer cancel()
	stop := watch(ctx, d.conn)
	defer stop()

	pl := make([]byte, ioPayloadLen)
	binary.LittleEndian.PutUint64(pl[0:8], d.handle)
	binary.LittleEndian.PutUint64(pl[8:16], ioRead)
	binary.LittleEndian.PutUint64(pl[16:24], uint64(off))
	binary.LittleEndian.PutUint64(pl[24:32], uint64(len(buf)))
	binary.LittleEndian.PutUint32(pl[32:36], uint32(len(buf)))
	binary.LittleEndian.PutUint32(pl[36:40], uint32(len(buf)))
	op, err := d.aio.send(aioIO, pl, nil)
	if err != nil {
		return err
	}
	type span struct{ from, to uint32 }
	var got []span
	filled := 0
	for filled < len(buf) {
		r, err := d.aio.recv("read", aioIO, op)
		if err != nil {
			return err
		}
		if len(r) != ioPayloadLen {
			return fmt.Errorf("%w: read reply payload of %d bytes", ErrProtocol, len(r))
		}
		reqOff := binary.LittleEndian.Uint64(r[16:24])
		total := binary.LittleEndian.Uint32(r[24:28])
		dest := binary.LittleEndian.Uint32(r[28:32])
		n := binary.LittleEndian.Uint32(r[32:36])
		wire := binary.LittleEndian.Uint32(r[36:40])
		switch {
		case reqOff != uint64(off) || total != uint32(len(buf)):
			return fmt.Errorf("%w: fragment for offset %d length %d, asked for %d and %d", ErrProtocol, reqOff, total, off, len(buf))
		case n == 0 || wire != n:
			return fmt.Errorf("%w: fragment of %d bytes carrying %d on the wire", ErrProtocol, n, wire)
		case uint64(dest)+uint64(n) > uint64(len(buf)):
			return fmt.Errorf("%w: fragment at %d of %d bytes overruns a %d-byte read", ErrProtocol, dest, n, len(buf))
		}
		for _, s := range got {
			if dest < s.to && s.from < dest+n {
				return fmt.Errorf("%w: fragment at %d overlaps one already received", ErrProtocol, dest)
			}
		}
		got = append(got, span{dest, dest + n})
		if _, err := io.ReadFull(d.conn, buf[dest:dest+n]); err != nil {
			return err
		}
		filled += int(n)
	}
	return nil
}

// Close ends the connection. It does not wait for ESXi to acknowledge: the
// public notes show CLOSE_FILE and CLOSE_SESSION requests but no replies, and
// a read-only open leaves nothing to flush. If ESXi stops reading, Close gives
// up after IOTimeout, or 10 seconds if that is shorter.
func (d *Disk) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return nil
	}
	_ = d.conn.SetWriteDeadline(time.Now().Add(min(d.cfg.IOTimeout, maxCloseTime)))
	a := d.aio
	cf := make([]byte, 8)
	binary.LittleEndian.PutUint64(cf, d.handle)
	_, _ = a.send(aioCloseFile, cf, nil)
	_, _ = a.send(aioCloseSession, make([]byte, 4), nil)
	_, _ = d.conn.Write(classicMsg(classicSessionComplete, nil))
	d.drop()
	return nil
}
