package guestlink

import (
	"bytes"
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgentAndWorkerSendDataAndGetItConfirmed(t *testing.T) {
	wc, wfp := newCert(t)
	ac, afp := newCert(t)
	dev := &memDev{b: make([]byte, 2*BlockSize)}
	h, _ := OpenHashFile(filepath.Join(t.TempDir(), "h"))
	defer h.Close()
	rcv := NewReceiver([]Target{{Dev: dev, Hashes: h}})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, "m-1", rcv) }()

	c, err := Dial(ctx, Settings{MoveID: "m-1", WorkerAddr: ln.Addr().String(), WorkerFingerprint: wfp}, ac)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	data := bytes.Repeat([]byte{4}, BlockSize)
	if err := WriteFrame(c, Frame{Type: TData, Offset: BlockSize, Payload: data}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(c, Frame{Type: TFlush, Offset: 5}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	rep, err := ReadFrame(c)
	if err != nil || rep.Type != TConfirm || rep.Offset != 5 {
		t.Fatalf("reply %+v err %v", rep, err)
	}
	if !bytes.Equal(dev.b[BlockSize:], data) {
		t.Fatal("data not on the device")
	}
}

func TestWorkerRefusesAnAgentOfAnotherMove(t *testing.T) {
	wc, wfp := newCert(t)
	ac, afp := newCert(t)
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, "m-1", NewReceiver(nil)) }()
	c, err := Dial(ctx, Settings{MoveID: "m-OTHER", WorkerAddr: ln.Addr().String(), WorkerFingerprint: wfp}, ac)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = WriteFrame(c, Frame{Type: TFlush, Offset: 1})
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if rep, err := ReadFrame(c); err == nil {
		t.Fatalf("got a reply %+v", rep)
	}
}

func TestSourceDisksAreOpenedReadOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(p, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenSource(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("x"), 0); err == nil {
		t.Fatal("a source disk accepted a write")
	}
}
