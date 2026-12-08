package reader

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc/nfctest"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"
)

const (
	mib      = 1 << 20
	diskPath = "[datastore1] vm/vm.vmdk"
	token    = "move-token"
	esxName  = "esx.test"
)

type rig struct {
	t       *testing.T
	srv     *nfctest.Server
	tickets *httptest.Server
	disk    []byte
	job     Job
	devPath string
}

// newRig starts a fake ESXi holding a random disk of size bytes, a ticket
// endpoint that names the ESXi host "esx.test", and a Job that points at both.
func newRig(t *testing.T, size int) *rig {
	t.Helper()
	srv := nfctest.NewServer(t)
	disk := make([]byte, size)
	if _, err := rand.Read(disk); err != nil {
		t.Fatal(err)
	}
	srv.AddDisk(diskPath, disk)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		tk := srv.IssueTicket()
		json.NewEncoder(w).Encode(nfc.Ticket{Host: esxName, Port: tk.Port, SessionID: tk.SessionID,
			SSLThumbprint: tk.SSLThumbprint, Service: tk.Service})
	}))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	r := &rig{t: t, srv: srv, tickets: ts, disk: disk, devPath: filepath.Join(dir, "dev")}
	r.job = Job{Path: diskPath, Size: int64(size), Connections: 3, TicketURL: ts.URL, Token: token,
		StatusFile: filepath.Join(dir, "status.json"), ESXiHosts: map[string]string{esxName: "127.0.0.1"}}
	return r
}

// device makes a file of devSize bytes, filled with fill, and returns it.
func (r *rig) device(devSize int, fill byte) *os.File {
	r.t.Helper()
	f, err := os.OpenFile(r.devPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { f.Close() })
	if _, err := f.WriteAt(bytes.Repeat([]byte{fill}, devSize), 0); err != nil {
		r.t.Fatal(err)
	}
	return f
}

func (r *rig) contents(f *os.File) []byte {
	r.t.Helper()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *rig) status() Status {
	r.t.Helper()
	b, err := os.ReadFile(r.job.StatusFile)
	if err != nil {
		r.t.Fatal(err)
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func TestReaderWritesOnlyListedAreas(t *testing.T) {
	r := newRig(t, 64*mib)
	dev := r.device(64*mib, 0xAA)
	// Two areas: one across several 16 MiB pieces and not aligned, one small at the end.
	r.job.Areas = []vsphere.Area{{Offset: 3*mib + 512, Length: 40 * mib}, {Offset: 60 * mib, Length: 4 * mib}}
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0xAA}, 64*mib)
	for _, a := range r.job.Areas {
		copy(want[a.Offset:a.Offset+a.Length], r.disk[a.Offset:a.Offset+a.Length])
	}
	if !bytes.Equal(r.contents(dev), want) {
		t.Fatal("device differs from: listed areas copied, everything else untouched")
	}
	s := r.status()
	if !s.Done || s.Err != "" || s.BytesRead != 44*mib || s.BytesZeroed != 0 || s.Total != 44*mib {
		t.Fatalf("status %+v", s)
	}
}

func TestReaderZeroSkippedWritesZerosOutsideAreas(t *testing.T) {
	r := newRig(t, 64*mib)
	dev := r.device(64*mib, 0xAA)
	r.job.ZeroSkipped = true
	r.job.Areas = []vsphere.Area{{Offset: 5 * mib, Length: 20 * mib}, {Offset: 50 * mib, Length: mib}}
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 64*mib)
	for _, a := range r.job.Areas {
		copy(want[a.Offset:a.Offset+a.Length], r.disk[a.Offset:a.Offset+a.Length])
	}
	if !bytes.Equal(r.contents(dev), want) {
		t.Fatal("device differs from: areas copied, every other byte zero")
	}
	s := r.status()
	if s.BytesRead != 21*mib || s.BytesZeroed != 43*mib || s.Total != 64*mib || !s.Done {
		t.Fatalf("status %+v", s)
	}
}

func TestReaderWholeReadsEveryByte(t *testing.T) {
	r := newRig(t, 40*mib+512)
	dev := r.device(41*mib, 0xAA)
	r.job.Whole = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	if got := r.contents(dev); !bytes.Equal(got[:len(r.disk)], r.disk) {
		t.Fatal("device differs from the disk")
	}
}

func TestReaderResumesAfterDroppedConnection(t *testing.T) {
	r := newRig(t, 48*mib)
	dev := r.device(48*mib, 0)
	r.job.Whole = true
	// Cut the connection during the third read, part-way through a fragment,
	// and again on the retry that nfc.Disk makes at once, so the reader itself
	// must reconnect with a new ticket and carry on.
	r.srv.DropIO(3, 200000)
	r.srv.DropIO(4, 1000)
	r.srv.DropIO(20, 300000)
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.contents(dev), r.disk) {
		t.Fatal("device is not byte-identical after dropped connections")
	}
	if !r.status().Done {
		t.Fatal("not done")
	}
}

func TestReaderOddSizedDisk(t *testing.T) {
	// A disk that is not a whole number of MiB (the same shape as 10 GiB + 512 B),
	// on a device rounded up to whole MiB. The bytes past Size stay as they were.
	size := 10*mib + 512
	r := newRig(t, size)
	dev := r.device(11*mib, 0xAA)
	r.job.Whole = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	got := r.contents(dev)
	if !bytes.Equal(got[:size], r.disk) {
		t.Fatal("disk bytes differ")
	}
	if !bytes.Equal(got[size:], bytes.Repeat([]byte{0xAA}, 11*mib-size)) {
		t.Fatal("bytes past Size were changed")
	}
}

func TestReaderOddSizedDiskZeroSkippedStopsAtSize(t *testing.T) {
	size := 10*mib + 512
	r := newRig(t, size)
	dev := r.device(11*mib, 0xAA)
	r.job.ZeroSkipped = true
	r.job.Areas = []vsphere.Area{{Offset: 0, Length: mib}}
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	got := r.contents(dev)
	if !bytes.Equal(got[size:], bytes.Repeat([]byte{0xAA}, 11*mib-size)) {
		t.Fatal("zeros were written past Size")
	}
	if !bytes.Equal(got[mib:size], make([]byte, size-mib)) {
		t.Fatal("skipped bytes below Size are not zero")
	}
}

func TestReaderFailsAfterTicketSourceDown(t *testing.T) {
	r := newRig(t, 8*mib)
	dev := r.device(8*mib, 0xAA)
	r.tickets.Close()
	r.job.Whole = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err == nil {
		t.Fatal("Run returned nil with the ticket source down")
	}
	s := r.status()
	if s.Err == "" || s.Done {
		t.Fatalf("status %+v, want Err set and Done false", s)
	}
}

func TestReaderFailsOnBadToken(t *testing.T) {
	r := newRig(t, 8*mib)
	dev := r.device(8*mib, 0xAA)
	r.job.Whole = true
	r.job.Token = "wrong"
	if err := Run(context.Background(), r.job, nfc.Open, dev); err == nil {
		t.Fatal("Run returned nil with a wrong token")
	}
	if s := r.status(); s.Err == "" || s.Done {
		t.Fatalf("status %+v", s)
	}
}

func TestStatusFileUpdated(t *testing.T) {
	old := statusEvery
	statusEvery = 10 * time.Millisecond
	t.Cleanup(func() { statusEvery = old })

	r := newRig(t, 16*mib)
	dev := r.device(16*mib, 0)
	r.job.Whole = true
	// Slow the device so the copy lasts longer than a few status intervals.
	slow := slowWriter{dev, 15 * time.Millisecond}
	var seen []time.Time
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				if b, err := os.ReadFile(r.job.StatusFile); err == nil {
					var s Status
					if json.Unmarshal(b, &s) == nil && !s.Done && (len(seen) == 0 || !seen[len(seen)-1].Equal(s.Updated)) {
						seen = append(seen, s.Updated)
					}
				}
			}
		}
	}()
	err := Run(context.Background(), r.job, nfc.Open, slow)
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) < 2 {
		t.Fatalf("saw %d distinct Updated times before the end, want at least 2", len(seen))
	}
	s := r.status()
	if !s.Done || s.BytesRead != 16*mib || s.Total != 16*mib || s.Started.IsZero() {
		t.Fatalf("final status %+v", s)
	}
	if _, err := os.Stat(r.job.StatusFile + ".tmp"); err == nil {
		t.Fatal("temp status file left behind")
	}
}

type slowWriter struct {
	w *os.File
	d time.Duration
}

func (s slowWriter) WriteAt(p []byte, off int64) (int, error) {
	time.Sleep(s.d)
	return s.w.WriteAt(p, off)
}

// readOnlyDev is a device that can only be read. It has no WriteAt, so a
// compare run that tried to write would not compile against it.
type readOnlyDev struct{ f *os.File }

func (d readOnlyDev) ReadAt(p []byte, off int64) (int, error) { return d.f.ReadAt(p, off) }

// readOnlyDevice makes the device file as r.device does, and reopens it O_RDONLY.
func (r *rig) readOnlyDevice(content []byte) readOnlyDev {
	r.t.Helper()
	if err := os.WriteFile(r.devPath, content, 0o600); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.OpenFile(r.devPath, os.O_RDONLY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { f.Close() })
	return readOnlyDev{f}
}

func TestCompareFindsNoDifference(t *testing.T) {
	r := newRig(t, 40*mib)
	dev := r.readOnlyDevice(r.disk)
	r.job.Compare = true
	r.job.ZeroSkipped = true // ignored in compare mode
	r.job.Areas = []vsphere.Area{{Offset: 3*mib + 512, Length: 30 * mib}}
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	s := r.status()
	if !s.Done || s.Err != "" || s.Differ != 0 || s.FirstDiffer != -1 ||
		s.BytesRead != 30*mib || s.Total != 30*mib || s.BytesZeroed != 0 {
		t.Fatalf("status %+v", s)
	}
}

func TestCompareCountsDifferences(t *testing.T) {
	r := newRig(t, 40*mib)
	target := bytes.Clone(r.disk)
	const at = 20*mib + 8192
	for i := 0; i < 4096; i++ {
		target[at+i] ^= 0xFF
	}
	dev := r.readOnlyDevice(target)
	r.job.Compare = true
	r.job.Whole = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	s := r.status()
	if !s.Done || s.Err != "" || s.Differ != 4096 || s.FirstDiffer != at || s.BytesRead != 40*mib {
		t.Fatalf("status %+v", s)
	}
}

func TestCompareNeverWrites(t *testing.T) {
	r := newRig(t, 20*mib)
	f := r.device(20*mib, 0xAA) // differs from the disk everywhere
	before := r.contents(f)
	f.Close()
	ro, err := os.OpenFile(r.devPath, os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	r.job.Compare = true
	r.job.Whole = true
	// *os.File has a WriteAt, but on an O_RDONLY file it fails, so a write
	// attempt would surface as an error from Run.
	if err := Run(context.Background(), r.job, nfc.Open, ro); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(r.devPath); !bytes.Equal(got, before) {
		t.Fatal("device changed in compare mode")
	}
	if s := r.status(); s.Differ == 0 || s.FirstDiffer != 0 {
		t.Fatalf("status %+v", s)
	}
}

// ReadAt lets slowWriter satisfy Run's io.ReaderAt parameter; it is never called outside compare mode.
func (s slowWriter) ReadAt(p []byte, off int64) (int, error) { return s.w.ReadAt(p, off) }

func TestStatusCarriesTheJobsPassID(t *testing.T) {
	r := newRig(t, 4*mib)
	dev := r.device(4*mib, 0xAA)
	r.job.Whole, r.job.PassID = true, "w1-7"
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	if s := r.status(); s.PassID != "w1-7" || !s.Done {
		t.Fatalf("the status must name the pass it belongs to: %+v", s)
	}
}

// A target volume is larger than the disk and holds what an earlier user of its storage left, among it a backup GPT header in
// its last sector. With ClearTail the reader zeroes what lies after the disk, never the disk's own bytes (#581).
func TestReaderClearTailZeroesWhatLiesAfterTheDisk(t *testing.T) {
	size := 10*mib + 512
	r := newRig(t, size)
	dev := r.device(12*mib, 0xAA)
	if _, err := dev.WriteAt([]byte("EFI PART"), 12*mib-512); err != nil {
		t.Fatal(err)
	}
	r.job.Whole = true
	r.job.ClearTail = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	got := r.contents(dev)
	if !bytes.Equal(got[:size], r.disk) {
		t.Fatal("disk bytes differ")
	}
	if !bytes.Equal(got[size:], make([]byte, 12*mib-size)) {
		t.Fatal("what lies after the disk was not zeroed")
	}
	if s := r.status(); !s.Done || s.Cleared != int64(12*mib-size) {
		t.Fatalf("status %+v: want %d bytes cleared", s, 12*mib-size)
	}
}

func TestReaderWithoutClearTailLeavesWhatLiesAfterTheDisk(t *testing.T) {
	size := 10*mib + 512
	r := newRig(t, size)
	dev := r.device(12*mib, 0xAA)
	r.job.Whole = true
	if err := Run(context.Background(), r.job, nfc.Open, dev); err != nil {
		t.Fatal(err)
	}
	got := r.contents(dev)
	if !bytes.Equal(got[size:], bytes.Repeat([]byte{0xAA}, 12*mib-size)) || r.status().Cleared != 0 {
		t.Fatal("a pass that did not ask for it cleared the tail")
	}
}

func TestReaderCompareNeverClearsTheTail(t *testing.T) {
	r := newRig(t, 4*mib)
	dev := r.device(6*mib, 0xAA)
	r.job.Whole, r.job.Compare, r.job.ClearTail = true, true, true
	ro, err := os.Open(dev.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := Run(context.Background(), r.job, nfc.Open, ro); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.contents(dev)[4*mib:], bytes.Repeat([]byte{0xAA}, 2*mib)) {
		t.Fatal("a compare wrote to the device")
	}
}
