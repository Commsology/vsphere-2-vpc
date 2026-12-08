package guestrecv

import (
	"bytes"
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

const sector = 512

// copyDisks runs the agent's first copy of the given source disks (disk n goes to volume n) through the receiver, stops the
// receiver as the engine does after the final pass, and returns what the volumes hold.
func copyDisks(t *testing.T, srcs [][]byte, vols [][]byte, jobs []DiskJob) [][]byte {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for i, v := range vols {
		p := filepath.Join(dir, "vol"+string(rune('0'+i)))
		if err := os.WriteFile(p, v, 0o600); err != nil {
			t.Fatal(err)
		}
		jobs[i].Device = p
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	run := filepath.Join(dir, "run")
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Job{MoveID: "m-9", Addr: "127.0.0.1:0", Dir: run, Disks: jobs}) }()
	cl := NewClient(run)
	info, err := cl.WaitUp(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cert, fp := agentCert(t)
	if err := cl.Allow(ctx, fp); err != nil {
		t.Fatal(err)
	}
	data, err := guestlink.DialData(ctx, guestlink.Settings{MoveID: "m-9", WorkerAddr: info.Addr, WorkerFingerprint: info.Fingerprint}, cert)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	s := guestcopy.NewSender(guestcopy.ConnLink{Conn: data, Timeout: 5 * time.Second}, guestcopy.Options{})
	for i, src := range srcs {
		size := uint64(len(src))
		if err := s.CopyDisk(ctx, bytes.NewReader(src), size, uint8(i), guestcopy.Align([]guestcopy.Extent{{Offset: 0, Length: size}}, size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, j := range jobs {
		b, err := os.ReadFile(j.Device)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func stale(n int) []byte {
	b := bytes.Repeat([]byte{0xAA}, n)
	copy(b[n-sector:], "EFI PART")
	return b
}

// The new boot volume is larger than the disk (VPC sizes are whole GB) and holds what an earlier user of its storage left,
// among it a backup GPT header in its last sector. The disk the agent copies is a few KiB larger than the plan says, and ends
// with its own backup GPT header, which is data and must stay.
func TestTheTailOfABootVolumeIsZeroedAfterTheCopyAndTheDisksOwnLastSectorStays(t *testing.T) {
	const B = guestlink.BlockSize
	planned := 40 * B
	real := planned + 24*1024
	src := make([]byte, real)
	rand.New(rand.NewSource(1)).Read(src)
	copy(src[real-sector:], "EFI PART")
	got := copyDisks(t, [][]byte{src}, [][]byte{stale(80 * B)}, []DiskJob{{Size: uint64(planned)}})[0]
	if !bytes.Equal(got[:real], src) {
		t.Fatal("the written bytes differ from the source disk")
	}
	if !bytes.Equal(got[real-sector:real-sector+8], []byte("EFI PART")) {
		t.Fatal("the disk's own last sector was cleared")
	}
	if !bytes.Equal(got[real:], make([]byte, len(got)-real)) {
		t.Fatal("what lies after the disk on the volume was not zeroed")
	}
}

// A blank data volume is not blank: its last sector can hold a stale backup GPT header. A zero range over a block the receiver
// never wrote is skipped (D284), so the stale header would stay inside the disk, where clearing the tail does not reach.
func TestAStaleHeaderInsideABlankDataVolumeIsZeroedWhereTheSourceHoldsZeros(t *testing.T) {
	const B = guestlink.BlockSize
	size := 40 * B
	src := make([]byte, size)
	rand.New(rand.NewSource(2)).Read(src[10*B : 20*B]) // a file system's used blocks; the start and the end are zeros
	vol := stale(size)
	copy(vol[sector:], "EFI PART") // the main header, at block 1
	got := copyDisks(t, [][]byte{src}, [][]byte{vol}, []DiskJob{{Size: uint64(size), SkipZeros: true}})[0]
	if !bytes.Equal(got[:sector*2], src[:sector*2]) || !bytes.Equal(got[size-sector:], src[size-sector:]) {
		t.Fatal("a stale partition table header is still in the first or last sector of the disk")
	}
}

// A receiver that replaces a lost one holds the volumes of confirmed data; its start must not zero any of it.
func TestAReceiverThatRehashesDoesNotZeroTheEndsOfTheVolumes(t *testing.T) {
	size := 3 << 20
	vol := bytes.Repeat([]byte{0x55}, size)
	dir, err := os.MkdirTemp("/tmp", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := filepath.Join(dir, "vol")
	if err := os.WriteFile(p, vol, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	run := filepath.Join(dir, "run")
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Job{MoveID: "m-9", Addr: "127.0.0.1:0", Dir: run, Rehash: true, Disks: []DiskJob{{Device: p, SkipZeros: true, Size: uint64(size)}}})
	}()
	cl := NewClient(run)
	if _, err := cl.WaitUp(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	_, fp := agentCert(t)
	if err := cl.Allow(ctx, fp); err != nil {
		t.Fatal(err)
	}
	cleared, err := cl.StopCleared(ctx)
	if err != nil || len(cleared) != 1 || cleared[0] != 0 {
		t.Fatalf("cleared %v, %v: the volume holds exactly the disk", cleared, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(p); !bytes.Equal(after, vol) {
		t.Fatal("the receiver zeroed data the lost worker had confirmed")
	}
}
