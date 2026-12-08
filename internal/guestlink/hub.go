package guestlink

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"
)

// Update is what the agent sends on the control stream while a command runs: the latest report, and Done with an Error
// when the command ended. A report with Done unset is progress.
type Update struct {
	Report Report `json:"report"`
	Done   bool   `json:"done,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Status is what the worker knows of the command the agent is running: still running, or ended, with the agent's error text
// when it failed. Report is the agent's latest report with each disk's confirmed bytes and time filled in by the worker,
// which alone knows what is written and flushed.
type Status struct {
	Running bool
	Error   string
	Report  Report
}

// Hub is the worker's side of one move's link: it applies the data streams to the receiver and runs the one control stream.
type Hub struct {
	moveID string
	rcv    *Receiver

	rmu sync.Mutex // serialises frames onto the receiver

	mu      sync.Mutex
	ctrl    net.Conn
	cond    chan struct{} // closed and replaced when a control stream arrives
	running bool
	errText string
	report  Report
}

// NewHub returns a hub for the move that writes through rcv.
func NewHub(moveID string, rcv *Receiver) *Hub {
	return &Hub{moveID: moveID, rcv: rcv, cond: make(chan struct{})}
}

// Serve accepts agent connections on ln until ctx ends.
func (h *Hub) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go h.serveConn(c)
	}
}

func (h *Hub) serveConn(c net.Conn) {
	defer c.Close()
	f, err := ReadFrame(c)
	if err != nil || f.Type != TControl {
		return
	}
	var hi hello
	if json.Unmarshal(f.Payload, &hi) != nil || hi.MoveID != h.moveID {
		return
	}
	if hi.Control {
		h.serveControl(c)
		return
	}
	for {
		f, err := ReadFrame(c)
		if err != nil {
			return
		}
		h.rmu.Lock()
		rep, err := h.rcv.Handle(f)
		h.rmu.Unlock()
		if err != nil {
			return // an unconfirmed flush is resent by the agent; a bad frame ends the stream
		}
		if rep != nil && WriteFrame(c, *rep) != nil {
			return
		}
	}
}

func (h *Hub) serveControl(c net.Conn) {
	h.mu.Lock()
	if h.ctrl != nil {
		h.ctrl.Close() // a new agent link replaces the old one
	}
	h.ctrl = c
	close(h.cond)
	h.cond = make(chan struct{})
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.ctrl == c {
			h.ctrl = nil
			if h.running {
				h.running = false
				h.errText = "the agent's control link ended before the command did"
			}
		}
		h.mu.Unlock()
	}()
	for {
		f, err := ReadFrame(c)
		if err != nil {
			return
		}
		if f.Type != TControl {
			return
		}
		var u Update
		if json.Unmarshal(f.Payload, &u) != nil {
			return
		}
		h.mu.Lock()
		h.report = u.Report
		if u.Done {
			h.running = false
			h.errText = u.Error
		}
		h.mu.Unlock()
	}
}

// WaitConnected waits until an agent has opened its control stream.
func (h *Hub) WaitConnected(ctx context.Context, wait time.Duration) error {
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		h.mu.Lock()
		up, ch := h.ctrl != nil, h.cond
		h.mu.Unlock()
		if up {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return errors.New("the agent did not connect in time")
		}
	}
}

// Start sends cmd to the agent. One command runs at a time.
func (h *Hub) Start(cmd Command) error {
	j, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctrl == nil {
		return errors.New("the agent is not connected")
	}
	if h.running {
		return errors.New("the agent's last command is still running")
	}
	if err := WriteFrame(h.ctrl, Frame{Type: TControl, Payload: j}); err != nil {
		return err
	}
	h.running, h.errText, h.report = true, "", Report{}
	return nil
}

// Status is the state of the agent's command now.
func (h *Hub) Status() Status {
	h.mu.Lock()
	st := Status{Running: h.running, Error: h.errText, Report: h.report}
	st.Report.Disks = append([]DiskReport(nil), h.report.Disks...)
	h.mu.Unlock()
	h.rmu.Lock()
	prog := h.rcv.Progress()
	h.rmu.Unlock()
	for i := range st.Report.Disks {
		d := &st.Report.Disks[i]
		d.BytesCopied, d.LastConfirmed = 0, time.Time{}
		if d.Disk >= 0 && d.Disk < len(prog) {
			d.BytesCopied, d.LastConfirmed = prog[d.Disk].Confirmed, prog[d.Disk].LastConfirmed
		}
	}
	return st
}

// Flush syncs every device and hash file, as a flush frame from the agent does. The worker calls it before it closes them.
func (h *Hub) Flush() error {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	_, err := h.rcv.Handle(Frame{Type: TFlush})
	return err
}
