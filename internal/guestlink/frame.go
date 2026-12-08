// Package guestlink is the link between the in-guest agent (cmd/v2v-guest) and the move's worker (spec
// docs/specs/2026-12-04-warm-agent.md, section 8.3). The agent dials out; the worker receives and writes the target volumes.
package guestlink

import (
	"encoding/binary"
	"fmt"
	"io"
)

// BlockSize is the unit the worker hashes and the agent tracks (spec 4.1: 64 KiB).
const BlockSize = 64 << 10

// MaxPayload bounds one frame so a bad peer cannot make the receiver allocate without limit.
const MaxPayload = 8 << 20

// Type is a frame type.
type Type byte

const (
	// TData carries bytes for a block-aligned offset.
	TData Type = iota + 1
	// TZero says Length bytes from Offset are zeros; it has no payload.
	TZero
	// THashBatch carries SHA-256 hashes of consecutive blocks, the first being block number Offset.
	THashBatch
	// TDiff answers a THashBatch with the big-endian uint32 numbers, relative to the batch, of blocks that differ.
	TDiff
	// TFlush asks the worker to sync every device; Offset is a sequence number echoed in the TConfirm.
	TFlush
	// TConfirm says everything sent before the matching TFlush is on the device.
	TConfirm
	// TControl carries a command or a progress report as JSON in Payload.
	TControl
)

// Frame is one message. The wire form is type (1), disk (1), offset (8), length (4), then Length payload bytes;
// for TZero the length is the range length and no payload follows.
type Frame struct {
	Type    Type
	Disk    uint8
	Offset  uint64
	Length  uint32
	Payload []byte
}

const headerLen = 14

// WriteFrame writes f to w in one call, so frames from one goroutine are never interleaved.
func WriteFrame(w io.Writer, f Frame) error {
	n := uint32(len(f.Payload))
	if f.Type == TZero {
		n = f.Length
	} else if n > MaxPayload {
		return fmt.Errorf("guestlink: payload too large (%d bytes)", n)
	}
	buf := make([]byte, headerLen, headerLen+len(f.Payload))
	buf[0] = byte(f.Type)
	buf[1] = f.Disk
	binary.BigEndian.PutUint64(buf[2:], f.Offset)
	binary.BigEndian.PutUint32(buf[10:], n)
	if f.Type != TZero {
		buf = append(buf, f.Payload...)
	}
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one frame. It refuses an unknown type and a payload over MaxPayload.
func ReadFrame(r io.Reader) (Frame, error) {
	var h [headerLen]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return Frame{}, err
	}
	f := Frame{Type: Type(h[0]), Disk: h[1], Offset: binary.BigEndian.Uint64(h[2:]), Length: binary.BigEndian.Uint32(h[10:])}
	if f.Type < TData || f.Type > TControl {
		return Frame{}, fmt.Errorf("guestlink: unknown frame type %d", h[0])
	}
	if f.Type == TZero {
		return f, nil
	}
	if f.Length > MaxPayload {
		return Frame{}, fmt.Errorf("guestlink: payload too large (%d bytes)", f.Length)
	}
	f.Payload = make([]byte, f.Length)
	if _, err := io.ReadFull(r, f.Payload); err != nil {
		return Frame{}, err
	}
	return f, nil
}
