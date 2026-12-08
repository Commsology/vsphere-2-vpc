package vpc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/IBM/vpc-go-sdk/vpcv1"
	"github.com/gorilla/websocket"
)

// VNCType says how the VNC console types. Settle is how long the screen must stay unchanged before the text is typed:
// the Windows recovery screen is still apart from its blinking cursor, whose small updates do not count. Wait is the most time the whole call takes before it gives up, and KeyDelay
// the pause between key events. A zero field takes its default.
type VNCType struct {
	Settle, Wait, KeyDelay time.Duration
}

func (o VNCType) withDefaults() VNCType {
	if o.Settle == 0 {
		o.Settle = 4 * time.Second
	}
	if o.Wait == 0 {
		o.Wait = 150 * time.Second
	}
	if o.KeyDelay == 0 {
		o.KeyDelay = 25 * time.Millisecond
	}
	return o
}

// vncFlush is how long a call waits after the last key, so the server has taken it before the connection closes.
const vncFlush = 300 * time.Millisecond

// TypeAtVNC opens a VNC console session of the server, waits until the screen has stopped changing, and types text
// (digits only) and then the Enter key, as key presses. It is the confirm step's way of entering a BitLocker recovery
// key when no person is at the console. The text never appears in an error, a log or a request: it travels only inside
// the WebSocket to the console. VPC makes the session with the Operator role, as for the serial console.
func (c *SDKClient) TypeAtVNC(ctx context.Context, instanceID, text string) error {
	if err := checkDigits(text); err != nil {
		return err
	}
	tok, resp, err := c.api.CreateInstanceConsoleAccessTokenWithContext(ctx, &vpcv1.CreateInstanceConsoleAccessTokenOptions{
		InstanceID: &instanceID, ConsoleType: str("vnc"),
	})
	if err != nil {
		return apiErr("open the VNC console", err, resp)
	}
	if tok.Href == nil {
		return fmt.Errorf("open the VNC console: VPC returned no address")
	}
	return typeVNC(ctx, *tok.Href, text, c.vnc)
}

func checkDigits(text string) error {
	if text == "" {
		return errors.New("the text to type at the VNC console is empty")
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return fmt.Errorf("the text to type at the VNC console must be digits only (character %d is not a digit)", i+1)
		}
	}
	return nil
}

// wsStream reads the messages of a WebSocket as one byte stream, which is what RFB runs over.
type wsStream struct {
	conn *websocket.Conn
	cur  io.Reader
}

func (s *wsStream) Read(p []byte) (int, error) {
	for {
		if s.cur == nil {
			_, r, err := s.conn.NextReader()
			if err != nil {
				return 0, err
			}
			s.cur = r
		}
		n, err := s.cur.Read(p)
		if err == io.EOF {
			s.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

// vncUpdate is one screen update: whether everything in it was one byte value, and how many pixels it covered.
type vncUpdate struct {
	blank  bool
	pixels int64
}

// smallUpdate says whether an update covers at most 1/64 of the screen, as a blinking cursor does (32x24 pixels on
// the 1024x768 BitLocker recovery screen). Such an update neither shows that a screen has come nor restarts the wait
// for the screen to settle; otherwise the cursor keeps the recovery screen from ever settling.
func smallUpdate(u vncUpdate, screen int64) bool {
	return u.pixels*64 <= screen
}

// typeVNC speaks RFB 3.8 (security type None, raw encoding) with the console at href.
func typeVNC(ctx context.Context, href, text string, opt VNCType) error {
	if err := checkDigits(text); err != nil {
		return err
	}
	opt = opt.withDefaults()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, href, nil)
	if err != nil {
		return fmt.Errorf("connect to the VNC console: %w", err)
	}
	defer conn.Close()
	in := &wsStream{conn: conn}
	var wmu sync.Mutex
	send := func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return conn.WriteMessage(websocket.BinaryMessage, b)
	}
	bpp, screen, err := rfbHandshake(in, send)
	if err != nil {
		return err
	}
	// raw encoding only, so every rectangle can be skipped by its size; then ask for the whole screen
	if err := send([]byte{2, 0, 0, 1, 0, 0, 0, 0}); err != nil {
		return fmt.Errorf("VNC console: %w", err)
	}
	if err := send(updateRequest(false)); err != nil {
		return fmt.Errorf("VNC console: %w", err)
	}
	updates := make(chan vncUpdate)
	done := make(chan struct{})
	defer close(done)
	readErr := make(chan error, 1)
	go func() {
		readErr <- rfbRead(in, bpp, func(u vncUpdate) error {
			select {
			case updates <- u:
			case <-done:
				return io.EOF
			}
			return send(updateRequest(true))
		})
		close(updates)
	}()

	giveUp := time.NewTimer(opt.Wait)
	defer giveUp.Stop()
	var settled <-chan time.Time
	var settle *time.Timer
	defer func() {
		if settle != nil {
			settle.Stop()
		}
	}()
	shown := false // a screen with something on it has come
	for {
		select {
		case u, ok := <-updates:
			if !ok {
				return fmt.Errorf("the VNC console closed before the screen settled")
			}
			if smallUpdate(u, screen) {
				continue
			}
			if !u.blank {
				shown = true
			}
			if shown {
				if settle == nil {
					settle = time.NewTimer(opt.Settle)
				} else {
					if !settle.Stop() {
						select {
						case <-settle.C:
						default:
						}
					}
					settle.Reset(opt.Settle)
				}
				settled = settle.C
			}
		case <-settled:
			return typeKeys(ctx, send, text, opt)
		case <-giveUp.C:
			return fmt.Errorf("the VNC console screen did not settle within %s", opt.Wait)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func updateRequest(incremental bool) []byte {
	b := []byte{3, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}
	if incremental {
		b[1] = 1
	}
	return b
}

// rfbHandshake runs the version, security and initialisation messages and returns the server's bytes per pixel and the
// screen's size in pixels.
func rfbHandshake(in io.Reader, send func([]byte) error) (int, int64, error) {
	ver := make([]byte, 12)
	if _, err := io.ReadFull(in, ver); err != nil {
		return 0, 0, fmt.Errorf("VNC console: no RFB greeting: %w", err)
	}
	if string(ver[:4]) != "RFB " {
		return 0, 0, errors.New("VNC console: the server did not speak RFB")
	}
	minor := int(ver[10]-'0')*1 + int(ver[9]-'0')*10 + int(ver[8]-'0')*100
	if minor < 7 {
		return 0, 0, errors.New("VNC console: the server speaks an RFB version older than 3.7")
	}
	reply := "RFB 003.008\n"
	if minor == 7 {
		reply = "RFB 003.007\n"
	}
	if err := send([]byte(reply)); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	n := make([]byte, 1)
	if _, err := io.ReadFull(in, n); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	if n[0] == 0 {
		return 0, 0, errors.New("VNC console: the server refused the connection")
	}
	types := make([]byte, n[0])
	if _, err := io.ReadFull(in, types); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	none := false
	for _, t := range types {
		none = none || t == 1
	}
	if !none {
		return 0, 0, errors.New("VNC console: the server wants a password, and the tool only speaks security type None")
	}
	if err := send([]byte{1}); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	if minor >= 8 {
		res := make([]byte, 4)
		if _, err := io.ReadFull(in, res); err != nil {
			return 0, 0, fmt.Errorf("VNC console: %w", err)
		}
		if binary.BigEndian.Uint32(res) != 0 {
			return 0, 0, errors.New("VNC console: the server refused the connection")
		}
	}
	if err := send([]byte{1}); err != nil { // ClientInit: share the screen
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	si := make([]byte, 24)
	if _, err := io.ReadFull(in, si); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	nameLen := binary.BigEndian.Uint32(si[20:])
	if nameLen > 1<<16 {
		return 0, 0, errors.New("VNC console: the server's name is too long")
	}
	if _, err := io.CopyN(io.Discard, in, int64(nameLen)); err != nil {
		return 0, 0, fmt.Errorf("VNC console: %w", err)
	}
	bpp := int(si[4])
	if bpp == 0 || bpp%8 != 0 {
		return 0, 0, errors.New("VNC console: the server's pixel format is not a whole number of bytes")
	}
	return bpp / 8, int64(binary.BigEndian.Uint16(si[0:])) * int64(binary.BigEndian.Uint16(si[2:])), nil
}

// rfbRead reads server messages until the stream ends, and calls update for each FramebufferUpdate with whether
// everything in it was one byte value (a blank screen) and how many pixels it covered.
func rfbRead(in io.Reader, bpp int, update func(vncUpdate) error) error {
	buf := make([]byte, 32*1024)
	for {
		var t [1]byte
		if _, err := io.ReadFull(in, t[:]); err != nil {
			return err
		}
		switch t[0] {
		case 0: // FramebufferUpdate
			var h [3]byte
			if _, err := io.ReadFull(in, h[:]); err != nil {
				return err
			}
			rects := int(binary.BigEndian.Uint16(h[1:]))
			blank, first := true, true
			var pixels int64
			var val byte
			for i := 0; i < rects; i++ {
				var r [12]byte
				if _, err := io.ReadFull(in, r[:]); err != nil {
					return err
				}
				if enc := int32(binary.BigEndian.Uint32(r[8:])); enc != 0 {
					return fmt.Errorf("VNC console: the server sent encoding %d, and only raw was asked for", enc)
				}
				area := int64(binary.BigEndian.Uint16(r[4:])) * int64(binary.BigEndian.Uint16(r[6:]))
				pixels += area
				left := area * int64(bpp)
				for left > 0 {
					chunk := buf
					if left < int64(len(chunk)) {
						chunk = chunk[:left]
					}
					if _, err := io.ReadFull(in, chunk); err != nil {
						return err
					}
					for _, b := range chunk {
						if first {
							val, first = b, false
						} else if b != val {
							blank = false
						}
					}
					left -= int64(len(chunk))
				}
			}
			if err := update(vncUpdate{blank: blank, pixels: pixels}); err != nil {
				return err
			}
		case 1: // SetColourMapEntries
			var h [5]byte
			if _, err := io.ReadFull(in, h[:]); err != nil {
				return err
			}
			if _, err := io.CopyN(io.Discard, in, 6*int64(binary.BigEndian.Uint16(h[3:]))); err != nil {
				return err
			}
		case 2: // Bell
		case 3: // ServerCutText
			var h [7]byte
			if _, err := io.ReadFull(in, h[:]); err != nil {
				return err
			}
			if _, err := io.CopyN(io.Discard, in, int64(binary.BigEndian.Uint32(h[3:]))); err != nil {
				return err
			}
		default:
			return fmt.Errorf("VNC console: unknown server message %d", t[0])
		}
	}
}

// keyEvent is the RFB KeyEvent message: type 4, the down flag, two padding bytes and the X keysym.
func keyEvent(down bool, keysym uint32) []byte {
	b := []byte{4, 0, 0, 0, 0, 0, 0, 0}
	if down {
		b[1] = 1
	}
	binary.BigEndian.PutUint32(b[4:], keysym)
	return b
}

func typeKeys(ctx context.Context, send func([]byte) error, text string, opt VNCType) error {
	syms := make([]uint32, 0, len(text)+1)
	for i := 0; i < len(text); i++ {
		syms = append(syms, uint32(text[i]))
	}
	syms = append(syms, 0xff0d) // Enter
	for _, k := range syms {
		for _, down := range []bool{true, false} {
			if err := send(keyEvent(down, k)); err != nil {
				return fmt.Errorf("type at the VNC console: %w", err)
			}
			select {
			case <-time.After(opt.KeyDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	select {
	case <-time.After(vncFlush):
	case <-ctx.Done():
	}
	return nil
}
