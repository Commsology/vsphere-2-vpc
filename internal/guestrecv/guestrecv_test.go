package guestrecv

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

func agentCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "agent"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, guestlink.Fingerprint(der)
}

// receiverWorld runs a receiver on two files as its disks.
type receiverWorld struct {
	dir    string
	disks  []string
	client *Client
	ctx    context.Context
	done   chan error
	info   Info
}

func startReceiver(t *testing.T) *receiverWorld {
	t.Helper()
	// a unix socket's path is limited to about 100 bytes, which t.TempDir on macOS exceeds
	dir, err := os.MkdirTemp("/tmp", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	w := &receiverWorld{dir: dir, done: make(chan error, 1)}
	for _, n := range []string{"boot", "data"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, make([]byte, 4*guestlink.BlockSize), 0o600); err != nil {
			t.Fatal(err)
		}
		w.disks = append(w.disks, p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w.ctx = ctx
	job := Job{MoveID: "m-7", Addr: "127.0.0.1:0", Dir: filepath.Join(dir, "run"),
		Disks: []DiskJob{{Device: w.disks[0]}, {Device: w.disks[1], SkipZeros: true}}}
	go func() { w.done <- Run(ctx, job) }()
	w.client = NewClient(job.Dir)
	info, err := w.client.WaitUp(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	w.info = info
	return w
}

func (w *receiverWorld) settings() guestlink.Settings {
	return guestlink.Settings{MoveID: "m-7", WorkerAddr: w.info.Addr, WorkerFingerprint: w.info.Fingerprint}
}

func TestAnAllowedAgentCopiesThroughTheReceiverAndTheWorkerSeesItsProgress(t *testing.T) {
	w := startReceiver(t)
	cert, fp := agentCert(t)
	if err := w.client.Allow(w.ctx, fp); err != nil {
		t.Fatal(err)
	}
	ctl, err := guestlink.DialControl(w.ctx, w.settings(), cert)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	data, err := guestlink.DialData(w.ctx, w.settings(), cert)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	if err := w.client.Wait(w.ctx, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Start(w.ctx, guestlink.Command{Op: guestlink.OpFirstCopy, Planned: []uint64{1, 2}}); err != nil {
		t.Fatal(err)
	}
	_ = ctl.SetReadDeadline(time.Now().Add(3 * time.Second))
	f, err := guestlink.ReadFrame(ctl)
	var cmd guestlink.Command
	if err != nil || json.Unmarshal(f.Payload, &cmd) != nil || cmd.Op != guestlink.OpFirstCopy || len(cmd.Planned) != 2 {
		t.Fatalf("command %+v err %v", cmd, err)
	}
	block := bytes.Repeat([]byte{6}, guestlink.BlockSize)
	_ = guestlink.WriteFrame(data, guestlink.Frame{Type: guestlink.TData, Disk: 1, Offset: guestlink.BlockSize, Payload: block})
	_ = guestlink.WriteFrame(data, guestlink.Frame{Type: guestlink.TFlush, Offset: 1})
	_ = data.SetReadDeadline(time.Now().Add(3 * time.Second))
	if c, err := guestlink.ReadFrame(data); err != nil || c.Type != guestlink.TConfirm {
		t.Fatalf("%+v %v", c, err)
	}
	j, _ := json.Marshal(guestlink.Update{Done: true, Report: guestlink.Report{Pass: 1, Disks: []guestlink.DiskReport{{Disk: 1, Pass: 1, Tracker: guestlink.TrackerTracking}}}})
	_ = guestlink.WriteFrame(ctl, guestlink.Frame{Type: guestlink.TControl, Payload: j})
	var st guestlink.Status
	for deadline := time.Now().Add(3 * time.Second); ; {
		if st, err = w.client.Status(w.ctx); err != nil {
			t.Fatal(err)
		}
		if !st.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st.Report.Disks[0].BytesCopied != guestlink.BlockSize || st.Report.Disks[0].LastConfirmed.IsZero() {
		t.Fatalf("progress %+v", st.Report.Disks)
	}
	if err := w.client.Stop(w.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-w.done; err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(w.disks[1])
	if !bytes.Equal(got[guestlink.BlockSize:2*guestlink.BlockSize], block) {
		t.Fatal("the block is not on disk 1")
	}
	if fi, err := os.Stat(filepath.Join(w.dir, "run", "disk1.hashes")); err != nil || fi.Size() == 0 {
		t.Fatalf("no hash file for disk 1: %v", err)
	}
}

func TestAnAgentThatIsNotAllowedIsNotServed(t *testing.T) {
	w := startReceiver(t)
	cert, _ := agentCert(t)
	c, err := guestlink.DialControl(w.ctx, w.settings(), cert)
	if err == nil {
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		_, err = guestlink.ReadFrame(c)
	}
	if err == nil {
		t.Fatal("an agent nobody allowed was admitted")
	}
	if err := w.client.Wait(w.ctx, 300*time.Millisecond); err == nil {
		t.Fatal("the receiver says an agent connected")
	}
}

func TestADiskIsZeroedWhereTheBootVolumeMustBeAndSkippedWhereADataVolumeIsBlank(t *testing.T) {
	w := startReceiver(t)
	cert, fp := agentCert(t)
	_ = w.client.Allow(w.ctx, fp)
	data, err := guestlink.DialData(w.ctx, w.settings(), cert)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	for _, p := range w.disks {
		if err := os.WriteFile(p, bytes.Repeat([]byte{9}, 4*guestlink.BlockSize), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for d := uint8(0); d < 2; d++ {
		_ = guestlink.WriteFrame(data, guestlink.Frame{Type: guestlink.TZero, Disk: d, Length: guestlink.BlockSize})
	}
	_ = guestlink.WriteFrame(data, guestlink.Frame{Type: guestlink.TFlush, Offset: 1})
	_ = data.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := guestlink.ReadFrame(data); err != nil {
		t.Fatal(err)
	}
	boot, _ := os.ReadFile(w.disks[0])
	blank, _ := os.ReadFile(w.disks[1])
	if boot[0] != 0 {
		t.Fatal("the boot volume's zero range was not written")
	}
	if blank[0] != 9 {
		t.Fatal("the blank data volume was written")
	}
}

func TestACommandThroughTheCtlBridgeAnswersWithJSON(t *testing.T) {
	w := startReceiver(t)
	var out bytes.Buffer
	if err := Ctl(w.ctx, filepath.Join(w.dir, "run"), "info", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	var got Info
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Fingerprint != w.info.Fingerprint {
		t.Fatalf("%q %v", out.String(), err)
	}
	out.Reset()
	if err := Ctl(w.ctx, filepath.Join(w.dir, "run"), "allow", strings.NewReader(`{"fingerprint":"AA:BB"}`), &out); err != nil {
		t.Fatal(err)
	}
	if err := Ctl(w.ctx, filepath.Join(w.dir, "run"), "bogus", strings.NewReader(""), &out); err == nil {
		t.Fatal("an unknown verb was accepted")
	}
}

// A receiver on a new worker is given the volumes of a lost one. With Rehash it reads each volume to its size and keeps a hash of
// every block, and admits no agent before that is done.
func TestARehashingReceiverReadsTheVolumesBeforeItAdmitsTheAgentAndACompareFindsOnlyWhatChanged(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	const B = guestlink.BlockSize
	vol := filepath.Join(dir, "vol")
	content := make([]byte, 8*B) // the volume is bigger than the disk it holds: 6 blocks
	for i := 0; i < 6*B; i++ {
		content[i] = byte(i/B + 1)
	}
	if err := os.WriteFile(vol, content, 0o600); err != nil {
		t.Fatal(err)
	}
	// a hash file of an earlier receiver in the same folder must not be believed
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "disk0.hashes"), bytes.Repeat([]byte{0xAB}, 6*32), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	job := Job{MoveID: "m-8", Addr: "127.0.0.1:0", Dir: run, Rehash: true, Disks: []DiskJob{{Device: vol, Size: 6 * B}}}
	go func() { done <- Run(ctx, job) }()
	cl := NewClient(run)
	info, err := cl.WaitUp(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cert, fp := agentCert(t)
	if err := cl.Allow(ctx, fp); err != nil { // returns when the volumes have been read
		t.Fatal(err)
	}
	set := guestlink.Settings{MoveID: "m-8", WorkerAddr: info.Addr, WorkerFingerprint: info.Fingerprint}
	data, err := guestlink.DialData(ctx, set, cert)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	source := append([]byte(nil), content[:6*B]...)
	source[3*B] ^= 0xFF
	var batch []byte
	for i := 0; i < 6; i++ {
		sum := sha256.Sum256(source[i*B : (i+1)*B])
		batch = append(batch, sum[:]...)
	}
	_ = guestlink.WriteFrame(data, guestlink.Frame{Type: guestlink.THashBatch, Disk: 0, Offset: 0, Payload: batch})
	_ = data.SetReadDeadline(time.Now().Add(3 * time.Second))
	rep, err := guestlink.ReadFrame(data)
	if err != nil || rep.Type != guestlink.TDiff || len(rep.Payload) != 4 || binary.BigEndian.Uint32(rep.Payload) != 3 {
		t.Fatalf("reply %+v err %v: only block 3 changed", rep, err)
	}
	if err := cl.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(vol); !bytes.Equal(after, content) {
		t.Fatal("a receiver that only reads hashes changed the volume")
	}
}

func TestARehashThatCannotReadTheVolumeRefusesToAdmitTheAgent(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	vol := filepath.Join(dir, "vol")
	if err := os.WriteFile(vol, make([]byte, guestlink.BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	run := filepath.Join(dir, "run")
	job := Job{MoveID: "m-8", Addr: "127.0.0.1:0", Dir: run, Rehash: true, Disks: []DiskJob{{Device: vol, Size: 3 * guestlink.BlockSize}}}
	go func() { _ = Run(ctx, job) }()
	cl := NewClient(run)
	if _, err := cl.WaitUp(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	_, fp := agentCert(t)
	if err := cl.Allow(ctx, fp); err == nil || !strings.Contains(err.Error(), "rebuilt") {
		t.Fatalf("allow: %v", err)
	}
}
