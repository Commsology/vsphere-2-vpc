package guestlink

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hubWorld is a hub on a loopback TLS listener with one memory device.
type hubWorld struct {
	hub  *Hub
	dev  *memDev
	set  Settings
	cert tls.Certificate
	ctx  context.Context
}

func newHubWorld(t *testing.T) *hubWorld {
	t.Helper()
	wc, wfp := newCert(t)
	ac, afp := newCert(t)
	dev := &memDev{b: make([]byte, 4*BlockSize)}
	h, err := OpenHashFile(filepath.Join(t.TempDir(), "h"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	hub := NewHub("m-1", NewReceiver([]Target{{Dev: dev, Hashes: h}}))
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = hub.Serve(ctx, ln) }()
	return &hubWorld{hub: hub, dev: dev, cert: ac, ctx: ctx,
		set: Settings{MoveID: "m-1", WorkerAddr: ln.Addr().String(), WorkerFingerprint: wfp}}
}

func (w *hubWorld) control(t *testing.T) net.Conn {
	t.Helper()
	c, err := DialControl(w.ctx, w.set, w.cert)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := w.hub.WaitConnected(w.ctx, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	return c
}

func send(t *testing.T, c net.Conn, u Update) {
	t.Helper()
	j, _ := json.Marshal(u)
	if err := WriteFrame(c, Frame{Type: TControl, Payload: j}); err != nil {
		t.Fatal(err)
	}
}

func waitStatus(t *testing.T, h *Hub, ok func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := h.Status()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never became what the test waits for: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestACommandReachesTheAgentOnItsControlStream(t *testing.T) {
	w := newHubWorld(t)
	c := w.control(t)
	if err := w.hub.Start(Command{Op: OpPass}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	f, err := ReadFrame(c)
	if err != nil || f.Type != TControl {
		t.Fatalf("frame %+v err %v", f, err)
	}
	var cmd Command
	if err := json.Unmarshal(f.Payload, &cmd); err != nil || cmd.Op != OpPass {
		t.Fatalf("command %+v err %v", cmd, err)
	}
}

func TestACommandRunsUntilTheAgentSaysItIsDone(t *testing.T) {
	w := newHubWorld(t)
	c := w.control(t)
	if err := w.hub.Start(Command{Op: OpFirstCopy}); err != nil {
		t.Fatal(err)
	}
	if st := w.hub.Status(); !st.Running {
		t.Fatalf("not running: %+v", st)
	}
	send(t, c, Update{Report: Report{Pass: 1, Bytes: 10}})
	st := waitStatus(t, w.hub, func(s Status) bool { return s.Report.Bytes == 10 })
	if !st.Running {
		t.Fatal("a progress report ended the command")
	}
	send(t, c, Update{Report: Report{Pass: 1, Bytes: 99}, Done: true})
	st = waitStatus(t, w.hub, func(s Status) bool { return !s.Running })
	if st.Error != "" || st.Report.Bytes != 99 {
		t.Fatalf("status %+v", st)
	}
}

func TestAFailedCommandKeepsTheAgentsErrorText(t *testing.T) {
	w := newHubWorld(t)
	c := w.control(t)
	_ = w.hub.Start(Command{Op: OpPass})
	send(t, c, Update{Done: true, Error: "disk 1 is gone"})
	st := waitStatus(t, w.hub, func(s Status) bool { return !s.Running })
	if st.Error != "disk 1 is gone" {
		t.Fatalf("status %+v", st)
	}
}

func TestASecondCommandIsRefusedWhileOneRuns(t *testing.T) {
	w := newHubWorld(t)
	w.control(t)
	if err := w.hub.Start(Command{Op: OpPass}); err != nil {
		t.Fatal(err)
	}
	if err := w.hub.Start(Command{Op: OpPass}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err %v", err)
	}
}

func TestACommandNeedsAnAgentOnTheControlStream(t *testing.T) {
	w := newHubWorld(t)
	if err := w.hub.Start(Command{Op: OpPass}); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("err %v", err)
	}
}

func TestALostControlStreamEndsTheRunningCommandWithAnError(t *testing.T) {
	w := newHubWorld(t)
	c := w.control(t)
	_ = w.hub.Start(Command{Op: OpPass})
	send(t, c, Update{Report: Report{Final: true}})
	waitStatus(t, w.hub, func(s Status) bool { return s.Report.Final })
	c.Close()
	st := waitStatus(t, w.hub, func(s Status) bool { return !s.Running })
	if st.Error == "" {
		t.Fatalf("a lost link is not an error: %+v", st)
	}
	if !st.Report.Final {
		t.Fatal("the last report was lost with the link")
	}
}

func TestTheWorkerFillsInWhatItHasConfirmedPerDisk(t *testing.T) {
	w := newHubWorld(t)
	ctl := w.control(t)
	data, err := DialData(w.ctx, w.set, w.cert)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	_ = w.hub.Start(Command{Op: OpFirstCopy})
	_ = WriteFrame(data, Frame{Type: TData, Offset: 0, Payload: bytes.Repeat([]byte{1}, 2*BlockSize)})
	_ = WriteFrame(data, Frame{Type: TZero, Offset: 2 * BlockSize, Length: BlockSize})
	send(t, ctl, Update{Report: Report{Pass: 1, Disks: []DiskReport{{Disk: 0, BytesCopied: 7777, Pass: 1, Tracker: TrackerTracking}}}})
	st := waitStatus(t, w.hub, func(s Status) bool { return len(s.Report.Disks) == 1 })
	if st.Report.Disks[0].BytesCopied != 0 || !st.Report.Disks[0].LastConfirmed.IsZero() {
		t.Fatalf("nothing is confirmed before a flush: %+v", st.Report.Disks[0])
	}
	_ = WriteFrame(data, Frame{Type: TFlush, Offset: 1})
	_ = data.SetReadDeadline(time.Now().Add(3 * time.Second))
	if f, err := ReadFrame(data); err != nil || f.Type != TConfirm {
		t.Fatalf("%+v %v", f, err)
	}
	st = w.hub.Status()
	d := st.Report.Disks[0]
	if d.BytesCopied != 3*BlockSize || d.LastConfirmed.IsZero() || d.Tracker != TrackerTracking {
		t.Fatalf("disk %+v", d)
	}
}
