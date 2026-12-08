package nfc_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc/nfctest"
)

const diskPath = "[workload_share] vm-1/vm-1-000001.vmdk"

// patterned returns a disk whose every 8-byte word holds its own byte offset
// mixed with seed, so a read from the wrong offset, or the wrong disk, cannot
// return the right bytes.
func patterned(size int, seed uint64) []byte {
	b := make([]byte, size)
	for off := 0; off+8 <= size; off += 8 {
		binary.LittleEndian.PutUint64(b[off:], uint64(off)^seed)
	}
	return b
}

func asTicket(t nfctest.Ticket) nfc.Ticket {
	return nfc.Ticket{Host: t.Host, Port: t.Port, SessionID: t.SessionID, SSLThumbprint: t.SSLThumbprint, Service: t.Service}
}

// fresh hands out a new ticket from the fake on every call, as vCenter does.
func fresh(s *nfctest.Server) nfc.TicketSource {
	return nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return asTicket(s.IssueTicket()), nil })
}

func open(t *testing.T, s *nfctest.Server, size int64, cfg nfc.Config) *nfc.Disk {
	t.Helper()
	if cfg.Tickets == nil {
		cfg.Tickets = fresh(s)
	}
	cfg.Path = diskPath
	cfg.Size = size
	d, err := nfc.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestReadsTheStartOfADisk(t *testing.T) {
	s := nfctest.NewServer(t)
	disk := patterned(4<<20, 0x1111)
	s.AddDisk(diskPath, disk)
	d := open(t, s, int64(len(disk)), nfc.Config{})

	got := make([]byte, 4096)
	n, err := d.ReadAt(got, 0)
	if err != nil || n != len(got) {
		t.Fatalf("ReadAt: n=%d err=%v", n, err)
	}
	if !bytes.Equal(got, disk[:4096]) {
		t.Fatalf("first 4 KiB differ from the disk")
	}
}

func TestReadsAnyRangeAcrossSectorFragmentAndRequestBoundaries(t *testing.T) {
	const size = 5<<20 + 3*512 // not a whole number of requests
	disk := patterned(size, 0x2222)
	ranges := []struct{ off, n int64 }{
		{0, 1},
		{1, 1},
		{511, 2},             // across a sector
		{65535, 3},           // across a 64 KiB fragment
		{1<<20 - 100, 200},   // across a request
		{12345, 3<<20 + 777}, // several requests, both ends unaligned
		{size - 10, 10},      // the last bytes
		{0, size},            // all of it
	}
	for _, reqSize := range []int{1 << 20, 192 << 10} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("request=%d/reverse=%v", reqSize, reverse), func(t *testing.T) {
				s := nfctest.NewServer(t)
				s.AddDisk(diskPath, disk)
				if reverse {
					s.ReverseFragments()
				}
				d := open(t, s, size, nfc.Config{RequestSize: reqSize})
				for _, r := range ranges {
					got := make([]byte, r.n)
					n, err := d.ReadAt(got, r.off)
					if err != nil || int64(n) != r.n {
						t.Fatalf("ReadAt(%d, %d): n=%d err=%v", r.off, r.n, n, err)
					}
					if !bytes.Equal(got, disk[r.off:r.off+r.n]) {
						t.Fatalf("ReadAt(%d, %d) returned the wrong bytes", r.off, r.n)
					}
				}
				for _, io := range s.IOs() {
					if io.Length > int64(reqSize) {
						t.Errorf("a request of %d bytes is larger than RequestSize %d", io.Length, reqSize)
					}
				}
			})
		}
	}
}
