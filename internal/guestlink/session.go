package guestlink

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"time"
)

type hello struct {
	MoveID string `json:"moveId"`
	// Control marks the one stream that carries the worker's commands and the agent's reports (TControl frames both ways);
	// every other stream carries data, hash batches and flushes.
	Control bool `json:"control,omitempty"`
}

// Dial connects the agent to the worker and says which move it belongs to. The worker's certificate must match the
// fingerprint in s; the agent presents cert. It is a data stream.
func Dial(ctx context.Context, s Settings, cert tls.Certificate) (net.Conn, error) {
	return dial(ctx, s, cert, false)
}

// DialData is Dial: a stream for data frames.
func DialData(ctx context.Context, s Settings, cert tls.Certificate) (net.Conn, error) {
	return dial(ctx, s, cert, false)
}

// DialControl connects the stream that carries commands from the worker and reports from the agent. The agent opens one.
func DialControl(ctx context.Context, s Settings, cert tls.Certificate) (net.Conn, error) {
	return dial(ctx, s, cert, true)
}

func dial(ctx context.Context, s Settings, cert tls.Certificate, control bool) (net.Conn, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 15 * time.Second}, Config: ClientTLS(cert, s.WorkerFingerprint)}
	c, err := d.DialContext(ctx, "tcp", s.WorkerAddr)
	if err != nil {
		return nil, err
	}
	j, _ := json.Marshal(hello{MoveID: s.MoveID, Control: control})
	if err := WriteFrame(c, Frame{Type: TControl, Payload: j}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Serve accepts agent connections on ln until ctx ends and applies their frames to rcv, answering each flush and hash
// batch. A connection whose hello names another move is closed without a reply. All streams of one move share rcv; Serve
// applies one frame at a time. It is a Hub that nobody commands.
func Serve(ctx context.Context, ln net.Listener, moveID string, rcv *Receiver) error {
	return NewHub(moveID, rcv).Serve(ctx, ln)
}
