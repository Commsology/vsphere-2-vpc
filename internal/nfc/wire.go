package nfc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrProtocol means ESXi sent something this reader does not understand. The
// connection is closed and not retried: a second try would meet the same
// answer.
var ErrProtocol = errors.New("nfc: unexpected message from ESXi")

// ServerError is an NFC_AIO_MSG_ERROR reply. The public notes name the
// message but not its layout, so Payload is kept whole and not interpreted.
type ServerError struct {
	Op      string
	Payload []byte
}

func (e *ServerError) Error() string {
	return fmt.Sprintf("nfc: ESXi refused %s (error payload %x)", e.Op, e.Payload)
}

// Classic messages are 264 bytes, little-endian, type at offset 0
// (nfc_open.md, "Classic 264-byte messages").
const (
	classicLen             = 264
	classicHandshake       = 43
	classicSessionParams   = 33
	classicSessionParamsOK = 36
	classicVersion         = 51
	classicConnectionData  = 54
	classicFeatures        = 55
	classicAIOSessionOpen  = 52
	classicSessionComplete = 4
	clientVersion          = 11
)

// The two strings type 54 announces, the ones VDDK sends. ESXi checks the first:
// read live on 2026-10-18, a client that names itself anything else is answered
// at message 52 with a bare type 4 and the session ends. So this reader says
// "vddk" and does not name itself.
const (
	clientName = "vddk"
	clientOpID = "nbdmode"
)

// AIO messages (nfc_open.md, "AIO framing").
const (
	aioMagic        = 0xA100DA7A
	aioHeaderLen    = 16
	aioError        = 1
	aioOpenSession  = 2
	aioCloseSession = 3
	aioOpenFile     = 4
	aioCloseFile    = 5
	aioIO           = 7
	aioSetSockOpts  = 9
	aioSetResPool   = 22

	nfcDisk         = 2
	openReadOnly    = 0x1e
	ioRead          = 1
	ioPayloadLen    = 44
	openFilePayload = 60
	maxReplyPayload = 64 << 10
)

func classicMsg(typ uint32, fill func(m []byte)) []byte {
	m := make([]byte, classicLen)
	binary.LittleEndian.PutUint32(m[0:4], typ)
	if fill != nil {
		fill(m)
	}
	return m
}

func readClassic(r io.Reader, want uint32) ([]byte, error) {
	m := make([]byte, classicLen)
	if _, err := io.ReadFull(r, m); err != nil {
		return nil, err
	}
	if got := binary.LittleEndian.Uint32(m[0:4]); got != want {
		return nil, fmt.Errorf("%w: classic message type %d, want %d", ErrProtocol, got, want)
	}
	return m, nil
}

// classicHandshakeTo runs the exchange in nfc_open.md's "Handshake order".
func classicHandshakeTo(rw io.ReadWriter) error {
	send := func(b []byte) error { _, err := rw.Write(b); return err }
	if err := send(classicMsg(classicHandshake, func(m []byte) { copy(m[4:], "PlainText") })); err != nil {
		return err
	}
	if err := send(classicMsg(classicSessionParams, nil)); err != nil {
		return err
	}
	if _, err := readClassic(rw, classicSessionParamsOK); err != nil {
		return err
	}
	if err := send(classicMsg(classicVersion, func(m []byte) { binary.LittleEndian.PutUint32(m[4:8], clientVersion) })); err != nil {
		return err
	}
	if _, err := readClassic(rw, classicVersion); err != nil {
		return err
	}
	cd := classicMsg(classicConnectionData, func(m []byte) {
		binary.LittleEndian.PutUint32(m[4:8], uint32(len(clientName)))
		binary.LittleEndian.PutUint32(m[8:12], uint32(len(clientOpID)))
	})
	cd = append(cd, clientName+clientOpID...)
	if err := send(cd); err != nil {
		return err
	}
	if err := send(classicMsg(classicFeatures, func(m []byte) { binary.LittleEndian.PutUint32(m[4:8], 3) })); err != nil {
		return err
	}
	if err := send(classicMsg(classicAIOSessionOpen, nil)); err != nil {
		return err
	}
	_, err := readClassic(rw, classicAIOSessionOpen)
	return err
}

// aioConn frames AIO messages on one connection. opId starts at 0 and goes up
// by one per client message; replies carry the request's opId.
type aioConn struct {
	rw   io.ReadWriter
	next uint32
}

func (a *aioConn) send(typ uint32, payload, extra []byte) (uint32, error) {
	op := a.next
	a.next++
	m := make([]byte, aioHeaderLen, aioHeaderLen+len(payload)+len(extra))
	binary.LittleEndian.PutUint32(m[0:4], aioMagic)
	binary.LittleEndian.PutUint32(m[4:8], typ)
	binary.LittleEndian.PutUint32(m[8:12], uint32(len(payload)))
	binary.LittleEndian.PutUint32(m[12:16], op)
	m = append(append(m, payload...), extra...)
	_, err := a.rw.Write(m)
	return op, err
}

// recv reads one reply to request op of type typ. An error reply becomes a
// *ServerError; anything else unexpected is ErrProtocol.
func (a *aioConn) recv(name string, typ, op uint32) ([]byte, error) {
	h := make([]byte, aioHeaderLen)
	if _, err := io.ReadFull(a.rw, h); err != nil {
		return nil, err
	}
	if m := binary.LittleEndian.Uint32(h[0:4]); m != aioMagic {
		return nil, fmt.Errorf("%w: %s reply magic %#x", ErrProtocol, name, m)
	}
	gotType := binary.LittleEndian.Uint32(h[4:8])
	size := binary.LittleEndian.Uint32(h[8:12])
	gotOp := binary.LittleEndian.Uint32(h[12:16])
	if gotOp != op {
		return nil, fmt.Errorf("%w: %s reply for opId %d, want %d", ErrProtocol, name, gotOp, op)
	}
	if size > maxReplyPayload {
		return nil, fmt.Errorf("%w: %s reply payload of %d bytes", ErrProtocol, name, size)
	}
	p := make([]byte, size)
	if _, err := io.ReadFull(a.rw, p); err != nil {
		return nil, err
	}
	switch gotType {
	case typ:
		return p, nil
	case aioError:
		return nil, &ServerError{Op: name, Payload: p}
	default:
		return nil, fmt.Errorf("%w: %s reply type %d, want %d", ErrProtocol, name, gotType, typ)
	}
}

func (a *aioConn) call(name string, typ uint32, payload, extra []byte) ([]byte, error) {
	op, err := a.send(typ, payload, extra)
	if err != nil {
		return nil, err
	}
	return a.recv(name, typ, op)
}
