package nfc_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc/nfctest"
)

const mib = 1 << 20

func TestReadPastTheEndReturnsWhatIsThereAndEOF(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(2*mib, 0x3333)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})

	got := make([]byte, 4096)
	n, err := d.ReadAt(got, int64(len(disk))-1000)
	if n != 1000 || !errors.Is(err, io.EOF) {
		t.Fatalf("ReadAt across the end: n=%d err=%v, want 1000 and io.EOF", n, err)
	}
	if !bytes.Equal(got[:n], disk[len(disk)-1000:]) {
		t.Fatalf("the last 1000 bytes are wrong")
	}
	if n, err := d.ReadAt(got, int64(len(disk))); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("ReadAt at the end: n=%d err=%v, want 0 and io.EOF", n, err)
	}
}

// An error reply in the middle of a read is an error, never data, and is not
// retried: ESXi said no, and asking again would get the same answer.
func TestServerErrorMidStreamIsReturnedAndNotRetried(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(4*mib, 0x4444)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})
	// Request 1 succeeds; request 2 sends three good fragments, then the error.
	s.FailIO(2, 3, []byte{0x0b, 0, 0, 0})

	got := make([]byte, 3*mib)
	n, err := d.ReadAt(got, 0)
	var se *nfc.ServerError
	if !errors.As(err, &se) {
		t.Fatalf("ReadAt: err=%v, want a *nfc.ServerError", err)
	}
	if !bytes.Equal(se.Payload, []byte{0x0b, 0, 0, 0}) {
		t.Fatalf("error payload %x was not kept", se.Payload)
	}
	if n != mib || !bytes.Equal(got[:n], disk[:n]) {
		t.Fatalf("n=%d; only the first request's bytes may be reported read", n)
	}
	if c := s.Connections(); c != 1 {
		t.Fatalf("%d connections; an error reply must not be retried", c)
	}

	// The disk is still usable afterwards.
	n, err = d.ReadAt(got[:4096], 2*mib)
	if err != nil || n != 4096 || !bytes.Equal(got[:4096], disk[2*mib:2*mib+4096]) {
		t.Fatalf("read after an error reply: n=%d err=%v", n, err)
	}
}

// A dropped connection is retried once, on a new connection with a new
// ticket, and the caller sees only the right bytes.
func TestDroppedConnectionIsRetriedWithANewTicket(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(4*mib, 0x5555)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})
	s.DropIO(2, 200000) // mid-way through the second request, inside a fragment

	got := make([]byte, 3*mib)
	n, err := d.ReadAt(got, 0)
	if err != nil || n != len(got) || !bytes.Equal(got, disk[:len(got)]) {
		t.Fatalf("ReadAt: n=%d err=%v, want the bytes after a reconnect", n, err)
	}
	if c := s.Connections(); c != 2 {
		t.Fatalf("%d connections, want 2", c)
	}
	ios := s.IOs()
	if last := ios[len(ios)-1]; last.Conn != 2 {
		t.Fatalf("the last request went on connection %d, want 2", last.Conn)
	}
}

// A fragment cut short is never handed back as data.
func TestShortFragmentIsAnErrorNotData(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(2*mib, 0x6666)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})
	s.DropIO(1, 1000) // first attempt
	s.DropIO(2, 1000) // the retry too

	got := make([]byte, 64<<10)
	n, err := d.ReadAt(got, 0)
	if !errors.Is(err, nfc.ErrConnectionLost) {
		t.Fatalf("err=%v, want nfc.ErrConnectionLost", err)
	}
	if n != 0 {
		t.Fatalf("n=%d; bytes from a short fragment were reported read", n)
	}
}

// A ticket works once. When the reader has to reconnect and vCenter hands it
// a spent or expired ticket, the read fails with ErrTicketRejected.
func TestSpentTicketOnReconnectIsRejected(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(2*mib, 0x7777)
	s.AddDisk(diskPath, disk)
	first := asTicket(s.IssueTicket())
	d := open(t, s, int64(len(disk)), nfc.Config{
		Tickets: nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return first, nil }),
	})
	s.DropIO(1, 1000)

	_, err := d.ReadAt(make([]byte, 4096), 0)
	if !errors.Is(err, nfc.ErrTicketRejected) {
		t.Fatalf("err=%v, want nfc.ErrTicketRejected", err)
	}
}

func TestOpenWithASpentTicketIsRejected(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(mib, 1))
	tk := asTicket(s.IssueTicket())
	open(t, s, mib, nfc.Config{Tickets: nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return tk, nil })})

	_, err := nfc.Open(context.Background(), nfc.Config{
		Tickets: nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return tk, nil }),
		Path:    diskPath, Size: mib,
	})
	if !errors.Is(err, nfc.ErrTicketRejected) {
		t.Fatalf("err=%v, want nfc.ErrTicketRejected", err)
	}
}

// The ticket names the ESXi certificate. Any other certificate is refused
// before the session id is sent.
func TestACertificateTheTicketDoesNotNameIsRefused(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(mib, 1))
	tk := asTicket(s.IssueTicket())
	tk.SSLThumbprint = strings.Repeat("AB:", 19) + "AB"

	_, err := nfc.Open(context.Background(), nfc.Config{
		Tickets: nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return tk, nil }),
		Path:    diskPath, Size: mib,
	})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err=%v, want a certificate refusal", err)
	}
	if c := s.Connections(); c != 0 {
		t.Fatalf("the reader went on to authenticate %d time(s) after a certificate mismatch", c)
	}
}

func TestUnknownPathIsAServerError(t *testing.T) {
	s := nfctest.NewServer(t)
	_, err := nfc.Open(context.Background(), nfc.Config{Tickets: fresh(s), Path: "[ds] missing.vmdk", Size: mib})
	var se *nfc.ServerError
	if !errors.As(err, &se) {
		t.Fatalf("err=%v, want a *nfc.ServerError", err)
	}
}

func TestAStalledServerTimesOut(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(mib, 1))
	d := open(t, s, mib, nfc.Config{IOTimeout: 200 * time.Millisecond})
	s.StallIO(1)
	s.StallIO(2)

	start := time.Now()
	_, err := d.ReadAt(make([]byte, 4096), 0)
	if !errors.Is(err, nfc.ErrConnectionLost) {
		t.Fatalf("err=%v, want nfc.ErrConnectionLost", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("gave up after %v; IOTimeout is 200ms", took)
	}
}

func TestAMisframedReplyIsAProtocolError(t *testing.T) {
	spoil := map[string]func(p []byte){
		"fragment past the request": func(p []byte) { binary.LittleEndian.PutUint32(p[28:32], 1<<20) },
		"wrong request offset":      func(p []byte) { binary.LittleEndian.PutUint64(p[16:24], 512) },
		"wrong request length":      func(p []byte) { binary.LittleEndian.PutUint32(p[24:28], 512) },
		"compressed length":         func(p []byte) { binary.LittleEndian.PutUint32(p[36:40], 7) },
		"empty fragment":            func(p []byte) { binary.LittleEndian.PutUint32(p[32:36], 0) },
	}
	for name, f := range spoil {
		t.Run(name, func(t *testing.T) {
			s := nfctest.NewServer(t)
			s.AddDisk(diskPath, patterned(2*mib, 1))
			d := open(t, s, 2*mib, nfc.Config{})
			s.MangleIO(1, f)
			_, err := d.ReadAt(make([]byte, 4096), 0)
			if !errors.Is(err, nfc.ErrProtocol) {
				t.Fatalf("err=%v, want nfc.ErrProtocol", err)
			}
			if c := s.Connections(); c != 1 {
				t.Fatalf("%d connections; a protocol error must not be retried", c)
			}
		})
	}
}

func TestCopiesTheWholeDiskInOrder(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(3*mib+512, 0x8888)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})

	var out bytes.Buffer
	n, err := d.CopyTo(context.Background(), &out)
	if err != nil || n != int64(len(disk)) || !bytes.Equal(out.Bytes(), disk) {
		t.Fatalf("CopyTo: n=%d err=%v, equal=%v", n, err, bytes.Equal(out.Bytes(), disk))
	}
	var next int64
	for _, io := range s.IOs() {
		if io.Offset != next {
			t.Fatalf("request at %d, want %d: not sequential", io.Offset, next)
		}
		next += io.Length
	}
}

func TestCopyStopsWhenTheContextIsCancelled(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(4*mib, 1))
	var mu sync.Mutex
	tickets := 0
	d := open(t, s, 4*mib, nfc.Config{Tickets: nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) {
		mu.Lock()
		defer mu.Unlock()
		tickets++
		return asTicket(s.IssueTicket()), nil
	})})
	s.StallIO(2)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(s.IOs()) < 2 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	_, err := d.CopyTo(ctx, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if tickets != 1 {
		t.Fatalf("%d tickets asked for; a cancelled copy must not ask vCenter for another", tickets)
	}
}

// Disk data is encrypted unless the caller asks otherwise.
func TestDataTravelsInsideTLSUnlessPlainDataIsAsked(t *testing.T) {
	for _, plain := range []bool{false, true} {
		s := nfctest.NewServer(t)
		disk := patterned(mib, 0x9999)
		s.AddDisk(diskPath, disk)
		d := open(t, s, mib, nfc.Config{PlainData: plain})
		got := make([]byte, mib)
		if _, err := d.ReadAt(got, 0); err != nil || !bytes.Equal(got, disk) {
			t.Fatalf("plain=%v: err=%v", plain, err)
		}
		want := "vpxa-nfcssl"
		if plain {
			want = "vpxa-nfc"
		}
		if svc := s.Services(); len(svc) != 1 || svc[0] != want {
			t.Fatalf("plain=%v: PROXY %v, want %s", plain, svc, want)
		}
	}
}

func TestConcurrentReadersGetTheirOwnBytes(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(4*mib, 0xaaaa)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			off := int64(i)*(mib/2) + int64(i)*13
			got := make([]byte, 300000)
			if _, err := d.ReadAt(got, off); err != nil || !bytes.Equal(got, disk[off:off+300000]) {
				t.Errorf("reader %d: err=%v", i, err)
			}
		}()
	}
	wg.Wait()
}

// The second TLS session carries the disk data. It is held to the same
// certificate the ticket names as the first.
func TestACertificateTheTicketDoesNotNameIsRefusedOnTheDataSession(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(mib, 1))
	s.PresentOtherCertificateForData()

	_, err := nfc.Open(context.Background(), nfc.Config{Tickets: fresh(s), Path: diskPath, Size: mib})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err=%v, want a certificate refusal on the data session", err)
	}
	if svc := s.Services(); len(svc) != 1 || svc[0] != "vpxa-nfcssl" {
		t.Fatalf("PROXY %v; the refusal must come from the second session", svc)
	}
}

// A fragment sent twice, or one that overlaps another, makes the byte count
// add up while part of the request never arrived. The reader must refuse it,
// not hand back whatever the missing part of its buffer held from before.
func TestADuplicatedOrOverlappingFragmentIsRefused(t *testing.T) {
	for name, spoil := range map[string]func(*nfctest.Server, int){
		"duplicated":  (*nfctest.Server).DuplicateFragment,
		"overlapping": (*nfctest.Server).OverlapFragment,
	} {
		t.Run(name, func(t *testing.T) {
			s := nfctest.NewServer(t)
			disk := patterned(2*mib, 0xcccc)
			s.AddDisk(diskPath, disk)
			d := open(t, s, int64(len(disk)), nfc.Config{RequestSize: 128 << 10})

			// Fill the reader's buffer with other bytes first.
			if _, err := d.ReadAt(make([]byte, 128<<10), 0); err != nil {
				t.Fatal(err)
			}
			spoil(s, 2)
			got := make([]byte, 128<<10)
			n, err := d.ReadAt(got, mib)
			if !errors.Is(err, nfc.ErrProtocol) || n != 0 {
				t.Fatalf("n=%d err=%v, want 0 and nfc.ErrProtocol", n, err)
			}
		})
	}
}

// A bad setting costs nothing: it is refused before vCenter is asked for a
// ticket, since each ticket is single-use.
func TestBadConfigIsRefusedBeforeATicketIsSpent(t *testing.T) {
	for name, cfg := range map[string]nfc.Config{
		"negative request size":       {RequestSize: -1024},
		"request size not whole 512s": {RequestSize: 1000},
		"negative timeout":            {IOTimeout: -time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			spent := 0
			cfg.Tickets = nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) {
				spent++
				return nfc.Ticket{}, errors.New("no ticket")
			})
			cfg.Path, cfg.Size = diskPath, mib
			if _, err := nfc.Open(context.Background(), cfg); err == nil {
				t.Fatalf("Open accepted %s", name)
			}
			if spent != 0 {
				t.Fatalf("%d ticket(s) spent before the setting was checked", spent)
			}
		})
	}
}

// stuckConn stops accepting writes when told to, until its write deadline
// passes, like a TCP connection whose peer has stopped reading.
type stuckConn struct {
	net.Conn
	mu       sync.Mutex
	stuck    bool
	deadline time.Time
}

func (c *stuckConn) Write(b []byte) (int, error) {
	for {
		c.mu.Lock()
		stuck, dl := c.stuck, c.deadline
		c.mu.Unlock()
		if !stuck {
			return c.Conn.Write(b)
		}
		if !dl.IsZero() && time.Now().After(dl) {
			return 0, os.ErrDeadlineExceeded
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (c *stuckConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *stuckConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *stuckConn) setStuck(v bool) {
	c.mu.Lock()
	c.stuck = v
	c.mu.Unlock()
}

// A peer that stops reading must not hold Close, and the Disk's lock, for
// ever.
func TestCloseHasATimeLimit(t *testing.T) {
	s := nfctest.NewServer(t)
	s.AddDisk(diskPath, patterned(mib, 1))
	var conn *stuckConn
	d := open(t, s, mib, nfc.Config{
		IOTimeout: 200 * time.Millisecond,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			conn = &stuckConn{Conn: c}
			return conn, nil
		},
	})
	t.Cleanup(func() { conn.setStuck(false) })
	conn.setStuck(true)

	done := make(chan struct{})
	go func() { _ = d.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Close still blocked after 5s with a peer that stopped reading; IOTimeout is 200ms")
	}
}
