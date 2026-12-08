// Package reader copies one disk from ESXi over NFC to a block device. It is
// the library behind cmd/v2v-reader, the binary that runs on the worker VSI.
//
// The reader never holds the vCenter password. It gets one single-use NFC
// ticket for each connection from the control side, by an HTTP GET to
// Job.TicketURL (reached through an SSH tunnel) with the header
// "Authorization: Bearer <Job.Token>".
//
// Ticket wire format (the contract Task 5's TicketHandler must meet): status
// 200 and a JSON object that is exactly an encoded nfc.Ticket, with the Go
// field names as the JSON keys, because nfc.Ticket has no json tags:
//
//	{"Host":"esx001.example.com","Port":902,"SessionID":"52cd...",
//	 "SSLThumbprint":"AB:CD:...","Service":"vpxa-nfc"}
//
// Any other status is an error. Host is the name vCenter put in the ticket;
// Job.ESXiHosts maps it to an address, because ESXi names do not resolve in
// the VPC.
package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

const (
	pieceSize       = 16 << 20 // an area is split into pieces of this size
	chunkSize       = 1 << 20  // one NFC read, one device write
	zeroChunk       = 4 << 20  // one write of zeros
	defaultConns    = 8
	chunkAttempts   = 3
	ticketBodyLimit = 1 << 16
)

// Job says which disk to copy, where to, and how.
type Job struct {
	Path        string            // datastore path from DiskFile
	Size        int64             // disk size in bytes; nothing past it is written
	Areas       []vsphere.Area    // the areas to read; with Whole, ignored
	Whole       bool              // read every byte
	ZeroSkipped bool              // write zeros to every byte below Size that no area covers (spec 7, D15)
	Compare     bool              // read the areas and compare them with Device, writing nothing; ZeroSkipped is ignored
	Device      string            // /dev/vdX, opened by main
	Connections int               // default 8
	TicketURL   string            // ticket endpoint, through the SSH tunnel
	Token       string            // bearer token for TicketURL
	StatusFile  string            // JSON Status, rewritten at least every 5 s
	ESXiHosts   map[string]string // ESXi name in the ticket -> IP
	PassID      string            // the pass this job belongs to; the status names it so an old status is never taken for it
	// ClearTail zeroes what lies after Size on the device once the disk is written, because a new volume can hold what an
	// earlier user of its storage left, such as a backup GPT header in its last sector, and the conversion reads that in
	// preference to the disk (#579, #581). Set it on the pass that writes the whole disk, never on a repeat pass or a compare.
	ClearTail bool
}

// Status is the JSON written to Job.StatusFile.
type Status struct {
	Done        bool
	Err         string
	BytesRead   int64
	BytesZeroed int64
	Total       int64 // bytes to read plus bytes to zero; in compare mode, bytes to read
	Cleared     int64 // bytes zeroed after the disk when the job asked for ClearTail
	Differ      int64 // compare mode: bytes that differ from the device
	FirstDiffer int64 // compare mode: offset of the first differing byte, -1 if none
	Started     time.Time
	Updated     time.Time
	PassID      string // the job's PassID
}

// statusEvery is how often the status file is rewritten. A variable so a test can shorten it.
var statusEvery = 5 * time.Second

// HTTPTickets is an nfc.TicketSource that fetches tickets from the control side.
type HTTPTickets struct {
	URL    string
	Token  string
	Client *http.Client // default: one with a 30 s timeout
}

// Ticket fetches one new ticket.
func (h *HTTPTickets) Ticket(ctx context.Context) (nfc.Ticket, error) {
	c := h.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL, nil)
	if err != nil {
		return nfc.Ticket{}, err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	resp, err := c.Do(req)
	if err != nil {
		return nfc.Ticket{}, fmt.Errorf("ticket source: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nfc.Ticket{}, fmt.Errorf("ticket source: %s", resp.Status)
	}
	var t nfc.Ticket
	if err := json.NewDecoder(io.LimitReader(resp.Body, ticketBodyLimit)).Decode(&t); err != nil {
		return nfc.Ticket{}, fmt.Errorf("ticket source: bad body: %w", err)
	}
	return t, nil
}

type task struct {
	off, length int64
	zero        bool
}

// plan turns the job into pieces: reads for the areas (or the whole disk),
// and, with ZeroSkipped, zeroing for every gap below Size.
func plan(j Job) (tasks []task, read, zero int64) {
	areas := j.Areas
	if j.Whole {
		areas = []vsphere.Area{{Offset: 0, Length: j.Size}}
	}
	var clipped []vsphere.Area
	for _, a := range areas {
		end := min(a.Offset+a.Length, j.Size)
		if a.Offset < 0 || a.Offset >= end {
			continue
		}
		clipped = append(clipped, vsphere.Area{Offset: a.Offset, Length: end - a.Offset})
	}
	sort.Slice(clipped, func(i, k int) bool { return clipped[i].Offset < clipped[k].Offset })
	split := func(off, n int64, z bool) {
		for n > 0 {
			l := min(n, pieceSize)
			tasks = append(tasks, task{off, l, z})
			off, n = off+l, n-l
		}
	}
	var pos int64
	for _, a := range clipped {
		if a.Offset > pos && j.ZeroSkipped {
			split(pos, a.Offset-pos, true)
			zero += a.Offset - pos
		}
		start := max(a.Offset, pos)
		if end := a.Offset + a.Length; end > start {
			split(start, end-start, false)
			read += end - start
			pos = end
		}
	}
	if pos < j.Size && j.ZeroSkipped {
		split(pos, j.Size-pos, true)
		zero += j.Size - pos
	}
	return tasks, read, zero
}

// Run copies the disk. It writes a status file as it goes and returns the
// first error. Done is set in the status only after every byte is written and
// the device is synced.
//
// With Job.Compare, dev is only read (it may be opened O_RDONLY) and nothing
// is written or synced. Otherwise dev must also be an io.WriterAt.
func Run(ctx context.Context, j Job, open func(context.Context, nfc.Config) (*nfc.Disk, error), dev io.ReaderAt) (err error) {
	if j.Compare {
		j.ZeroSkipped = false
	}
	tasks, read, zero := plan(j)
	st := &statusKeeper{file: j.StatusFile, s: Status{Total: read + zero, FirstDiffer: -1, Started: time.Now(), PassID: j.PassID}}
	st.firstDiffer.Store(-1)
	st.write()
	defer func() {
		if err != nil {
			st.fail(err)
		}
	}()
	if j.Size <= 0 || j.Path == "" {
		return errors.New("reader: job needs Path and Size")
	}
	var wdev io.WriterAt
	if !j.Compare {
		var ok bool
		if wdev, ok = dev.(io.WriterAt); !ok {
			return errors.New("reader: device cannot be written")
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tick := time.NewTicker(statusEvery)
	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				st.write()
			}
		}
	}()
	defer func() { cancel(); tick.Stop(); <-tickDone }()

	n := j.Connections
	if n <= 0 {
		n = defaultConns
	}
	n = min(n, max(len(tasks), 1))
	queue := make(chan task)
	var (
		wg     sync.WaitGroup
		once   sync.Once
		runErr error
	)
	setErr := func(e error) {
		once.Do(func() { runErr = e; cancel() })
	}
	tickets := &HTTPTickets{URL: j.TicketURL, Token: j.Token}
	cfg := nfc.Config{Tickets: tickets, Path: j.Path, Size: j.Size, Dial: dialer(j.ESXiHosts)}
	zeros := make([]byte, zeroChunk)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var disk *nfc.Disk
			defer func() {
				if disk != nil {
					disk.Close()
				}
			}()
			buf := make([]byte, chunkSize)
			var cmpBuf []byte
			if j.Compare {
				cmpBuf = make([]byte, chunkSize)
			}
			for t := range queue {
				if ctx.Err() != nil {
					continue
				}
				var e error
				if t.zero {
					e = writeZeros(wdev, t, zeros, &st.zeroed)
				} else {
					if disk == nil {
						if disk, e = open(ctx, cfg); e != nil {
							setErr(fmt.Errorf("open %s: %w", j.Path, e))
							continue
						}
					}
					if j.Compare {
						e = comparePiece(ctx, disk, dev, t, buf, cmpBuf, st)
					} else {
						e = copyPiece(ctx, disk, wdev, t, buf, &st.read)
					}
				}
				if e != nil {
					setErr(e)
				}
			}
		}()
	}
feed:
	for _, t := range tasks {
		select {
		case queue <- t:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()

	if runErr != nil {
		return runErr
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if j.ClearTail && !j.Compare {
		n, e := clearTail(wdev, j.Size)
		if e != nil {
			return fmt.Errorf("clear what lies after the disk: %w", e)
		}
		st.cleared.Store(n)
	}
	if s, ok := dev.(interface{ Sync() error }); ok && !j.Compare {
		if e := s.Sync(); e != nil {
			return fmt.Errorf("sync device: %w", e)
		}
	}
	st.done()
	return nil
}

// clearTail zeroes what lies after the first size bytes of dev, whose own size is read from the device.
func clearTail(dev io.WriterAt, size int64) (int64, error) {
	sk, ok := dev.(io.Seeker)
	if !ok {
		return 0, errors.New("the size of the device cannot be read")
	}
	end, err := sk.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	return guestlink.ClearTail(dev, end, size)
}

// readChunk fills p from disk at off, reading again after a lost connection.
func readChunk(ctx context.Context, disk *nfc.Disk, p []byte, off int64) error {
	var err error
	for attempt := 0; attempt < chunkAttempts; attempt++ {
		var got int
		got, err = disk.ReadAt(p, off)
		if got == len(p) && (err == nil || errors.Is(err, io.EOF)) {
			return nil
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if ctx.Err() != nil || !errors.Is(err, nfc.ErrConnectionLost) {
			break
		}
	}
	return fmt.Errorf("read %d bytes at %d: %w", len(p), off, err)
}

// comparePiece reads t from disk in chunks and counts the bytes that differ
// from dev at the same offsets. It writes nothing.
func comparePiece(ctx context.Context, disk *nfc.Disk, dev io.ReaderAt, t task, buf, devBuf []byte, st *statusKeeper) error {
	for off, end := t.off, t.off+t.length; off < end; {
		p := buf[:min(int64(len(buf)), end-off)]
		if err := readChunk(ctx, disk, p, off); err != nil {
			return err
		}
		d := devBuf[:len(p)]
		if got, err := dev.ReadAt(d, off); got != len(d) {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("read device at %d: %w", off, err)
		}
		first := int64(-1)
		var n int64
		for i := range p {
			if p[i] != d[i] {
				if first < 0 {
					first = off + int64(i)
				}
				n++
			}
		}
		if n > 0 {
			st.differ.Add(n)
			for {
				cur := st.firstDiffer.Load()
				if cur >= 0 && cur <= first || st.firstDiffer.CompareAndSwap(cur, first) {
					break
				}
			}
		}
		st.read.Add(int64(len(p)))
		off += int64(len(p))
	}
	return nil
}

// copyPiece reads t from disk in chunks and writes each to dev. A chunk that
// fails because the connection was lost is read again: the Disk reconnects
// with a new ticket on its next read, so no earlier chunk is read twice.
func copyPiece(ctx context.Context, disk *nfc.Disk, dev io.WriterAt, t task, buf []byte, counter *atomic.Int64) error {
	for off, end := t.off, t.off+t.length; off < end; {
		p := buf[:min(int64(len(buf)), end-off)]
		var err error
		for attempt := 0; attempt < chunkAttempts; attempt++ {
			var got int
			got, err = disk.ReadAt(p, off)
			if got == len(p) && (err == nil || errors.Is(err, io.EOF)) {
				err = nil
				break
			}
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			if ctx.Err() != nil || !errors.Is(err, nfc.ErrConnectionLost) {
				break
			}
		}
		if err != nil {
			return fmt.Errorf("read %d bytes at %d: %w", len(p), off, err)
		}
		if _, err := dev.WriteAt(p, off); err != nil {
			return fmt.Errorf("write at %d: %w", off, err)
		}
		counter.Add(int64(len(p)))
		off += int64(len(p))
	}
	return nil
}

func writeZeros(dev io.WriterAt, t task, zeros []byte, counter *atomic.Int64) error {
	for off, end := t.off, t.off+t.length; off < end; {
		p := zeros[:min(int64(len(zeros)), end-off)]
		if _, err := dev.WriteAt(p, off); err != nil {
			return fmt.Errorf("write zeros at %d: %w", off, err)
		}
		counter.Add(int64(len(p)))
		off += int64(len(p))
	}
	return nil
}

// dialer maps the ESXi name in a ticket to its address.
func dialer(hosts map[string]string) func(context.Context, string, string) (net.Conn, error) {
	var d net.Dialer
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(addr); err == nil {
			if ip, ok := hosts[host]; ok {
				addr = net.JoinHostPort(ip, port)
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

type statusKeeper struct {
	file         string
	mu           sync.Mutex
	s            Status
	read, zeroed atomic.Int64
	cleared      atomic.Int64
	differ       atomic.Int64
	firstDiffer  atomic.Int64
}

func (k *statusKeeper) write() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.flush()
}

func (k *statusKeeper) flush() {
	if k.file == "" {
		return
	}
	k.s.BytesRead, k.s.BytesZeroed = k.read.Load(), k.zeroed.Load()
	k.s.Cleared = k.cleared.Load()
	k.s.Differ, k.s.FirstDiffer = k.differ.Load(), k.firstDiffer.Load()
	k.s.Updated = time.Now()
	b, _ := json.Marshal(k.s)
	tmp := k.file + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		if os.Rename(tmp, k.file) != nil {
			os.Remove(tmp)
		}
	}
}

func (k *statusKeeper) done() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.s.Done = true
	k.flush()
}

func (k *statusKeeper) fail(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.s.Err = err.Error()
	k.flush()
}
