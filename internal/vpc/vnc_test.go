package vpc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/gorilla/websocket"
)

// fakeRFB is a VNC server for the console WebSocket: RFB 3.8, security type None, a 4x2 screen of 32 bits per pixel.
// frames lists the screens it sends: after the client's first update request it sends frames[0], then the next at
// each time offset. It records every KeyEvent the client sends.
type fakeRFB struct {
	mu        sync.Mutex
	keys      []string // "down:<keysym hex>" or "up:..." in order
	keyTimes  []time.Time
	stored    []byte // everything the client sent after the handshake, for a leak check
	secResult uint32
	frames    []fakeFrame
	started   time.Time
	w, h      uint16 // the screen size; zero means 4x2
}

type fakeFrame struct {
	at    time.Duration // from the first update request
	pixel byte          // every byte of the rectangle
	w, h  uint16        // the rectangle at the top left that changes; zero means the whole screen
}

func (f *fakeRFB) serve(t *testing.T) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		rd := &wsStream{conn: c}
		write := func(b []byte) { _ = c.WriteMessage(websocket.BinaryMessage, b) }
		write([]byte("RFB 003.008\n"))
		ver := make([]byte, 12)
		if _, err := io.ReadFull(rd, ver); err != nil || string(ver) != "RFB 003.008\n" {
			return
		}
		write([]byte{1, 1}) // one security type: None
		sel := make([]byte, 1)
		if _, err := io.ReadFull(rd, sel); err != nil || sel[0] != 1 {
			return
		}
		res := make([]byte, 4)
		binary.BigEndian.PutUint32(res, f.secResult)
		write(res)
		if f.secResult != 0 {
			reason := "denied"
			b := make([]byte, 4)
			binary.BigEndian.PutUint32(b, uint32(len(reason)))
			write(append(b, reason...))
			return
		}
		init := make([]byte, 1)
		if _, err := io.ReadFull(rd, init); err != nil {
			return
		}
		if f.w == 0 {
			f.w, f.h = 4, 2
		}
		si := make([]byte, 4+16+4+2)
		binary.BigEndian.PutUint16(si[0:], f.w)
		binary.BigEndian.PutUint16(si[2:], f.h)
		si[4] = 32 // bits per pixel
		binary.BigEndian.PutUint32(si[20:], 2)
		copy(si[24:], "vm")
		write(si)
		first := true
		var wmu sync.Mutex
		for {
			typ := make([]byte, 1)
			if _, err := io.ReadFull(rd, typ); err != nil {
				return
			}
			var body []byte
			switch typ[0] {
			case 0: // SetPixelFormat
				body = make([]byte, 19)
			case 2: // SetEncodings
				h := make([]byte, 3)
				if _, err := io.ReadFull(rd, h); err != nil {
					return
				}
				body = make([]byte, 4*int(binary.BigEndian.Uint16(h[1:])))
			case 3: // FramebufferUpdateRequest
				body = make([]byte, 9)
			case 4: // KeyEvent
				body = make([]byte, 7)
			default:
				return
			}
			if _, err := io.ReadFull(rd, body); err != nil {
				return
			}
			f.mu.Lock()
			f.stored = append(append(f.stored, typ...), body...)
			if typ[0] == 4 {
				dir := "up:"
				if body[0] == 1 {
					dir = "down:"
				}
				f.keys = append(f.keys, dir+hex32(body[3:7]))
				f.keyTimes = append(f.keyTimes, time.Now())
			}
			f.mu.Unlock()
			if typ[0] == 3 && first {
				first = false
				f.started = time.Now()
				go func() {
					for _, fr := range f.frames {
						time.Sleep(time.Until(f.started.Add(fr.at)))
						w, h := fr.w, fr.h
						if w == 0 {
							w, h = f.w, f.h
						}
						msg := make([]byte, 4+12+int(w)*int(h)*4)
						binary.BigEndian.PutUint16(msg[2:], 1)
						binary.BigEndian.PutUint16(msg[8:], w)
						binary.BigEndian.PutUint16(msg[10:], h)
						for i := 16; i < len(msg); i++ {
							msg[i] = fr.pixel
							if fr.pixel != 0 && i%2 == 0 {
								msg[i]++ // a screen with something on it is not one byte value
							}
						}
						wmu.Lock()
						_ = c.WriteMessage(websocket.BinaryMessage, msg)
						wmu.Unlock()
					}
				}()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func hex32(b []byte) string {
	const h = "0123456789abcdef"
	out := ""
	for _, x := range b {
		out += string([]byte{h[x>>4], h[x&15]})
	}
	return out
}

func (f *fakeRFB) keyList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.keys...)
}

var fastVNC = VNCType{Settle: 150 * time.Millisecond, Wait: 3 * time.Second, KeyDelay: time.Millisecond}

func TestVNCTypesTheTextAndEnterAfterTheScreenSettles(t *testing.T) {
	f := &fakeRFB{frames: []fakeFrame{{at: 0, pixel: 0x10}, {at: 50 * time.Millisecond, pixel: 0x20}, {at: 100 * time.Millisecond, pixel: 0x30}}}
	href := f.serve(t)
	if err := typeVNC(context.Background(), href, "0123456789", fastVNC); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range "0123456789" {
		want = append(want, "down:0000003"+string(c), "up:0000003"+string(c))
	}
	want = append(want, "down:0000ff0d", "up:0000ff0d")
	got := f.keyList()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys\n got %v\nwant %v", got, want)
	}
	// the last screen change is at 100 ms; typing starts one settle time after it
	if first := f.keyTimes[0].Sub(f.started); first < 100*time.Millisecond+fastVNC.Settle-30*time.Millisecond {
		t.Fatalf("typed %v after the first request, before the screen settled", first)
	}
}

func TestVNCWaitsPastABlankScreen(t *testing.T) {
	f := &fakeRFB{frames: []fakeFrame{{at: 0, pixel: 0}, {at: 600 * time.Millisecond, pixel: 0x44}}}
	href := f.serve(t)
	if err := typeVNC(context.Background(), href, "12", fastVNC); err != nil {
		t.Fatal(err)
	}
	if first := f.keyTimes[0].Sub(f.started); first < 600*time.Millisecond {
		t.Fatalf("typed into a blank screen, at %v", first)
	}
}

func TestVNCTypesNothingWhenTheScreenKeepsChanging(t *testing.T) {
	var frames []fakeFrame
	for i := 0; i < 40; i++ {
		frames = append(frames, fakeFrame{at: time.Duration(i) * 50 * time.Millisecond, pixel: byte(i + 1)})
	}
	f := &fakeRFB{frames: frames}
	href := f.serve(t)
	opt := fastVNC
	opt.Wait = 700 * time.Millisecond
	err := typeVNC(context.Background(), href, "12", opt)
	if err == nil || !strings.Contains(err.Error(), "did not settle") {
		t.Fatalf("err %v", err)
	}
	if len(f.keyList()) != 0 {
		t.Fatalf("typed %v", f.keyList())
	}
}

// cursorBlinks is a cursor of 2x2 pixels blinking every 50 ms from start to end, as on the BitLocker recovery screen.
func cursorBlinks(start, end time.Duration) []fakeFrame {
	var frames []fakeFrame
	for at, i := start, 0; at < end; at, i = at+50*time.Millisecond, i+1 {
		frames = append(frames, fakeFrame{at: at, pixel: byte(0x50 + i%2), w: 2, h: 2})
	}
	return frames
}

func TestVNCTypesWhileTheCursorBlinks(t *testing.T) {
	f := &fakeRFB{w: 64, h: 32, frames: append([]fakeFrame{{at: 0, pixel: 0x44}}, cursorBlinks(50*time.Millisecond, 2*time.Second)...)}
	href := f.serve(t)
	opt := fastVNC
	opt.Wait = time.Second
	if err := typeVNC(context.Background(), href, "12", opt); err != nil {
		t.Fatal(err)
	}
	if len(f.keyList()) == 0 {
		t.Fatal("typed nothing")
	}
}

func TestVNCACursorOnABlankScreenIsNotAScreen(t *testing.T) {
	frames := append([]fakeFrame{{at: 0, pixel: 0}}, cursorBlinks(50*time.Millisecond, 100*time.Millisecond)...)
	frames = append(frames, fakeFrame{at: 600 * time.Millisecond, pixel: 0x44})
	f := &fakeRFB{w: 64, h: 32, frames: frames}
	href := f.serve(t)
	if err := typeVNC(context.Background(), href, "12", fastVNC); err != nil {
		t.Fatal(err)
	}
	if first := f.keyTimes[0].Sub(f.started); first < 600*time.Millisecond {
		t.Fatalf("typed at %v, while only a cursor blinked on a blank screen", first)
	}
}

func TestVNCRefusedSecurityIsAnError(t *testing.T) {
	f := &fakeRFB{secResult: 1}
	href := f.serve(t)
	if err := typeVNC(context.Background(), href, "12", fastVNC); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v", err)
	}
}

func TestVNCRefusesATextThatIsNotDigitsWithoutEchoingIt(t *testing.T) {
	f := &fakeRFB{frames: []fakeFrame{{at: 0, pixel: 1}}}
	href := f.serve(t)
	err := typeVNC(context.Background(), href, "12a456", fastVNC)
	if err == nil || strings.Contains(err.Error(), "12a456") {
		t.Fatalf("err %v", err)
	}
	if len(f.keyList()) != 0 {
		t.Fatal("typed some of a bad text")
	}
}

func TestVNCStopsWhenTheContextEnds(t *testing.T) {
	f := &fakeRFB{}
	href := f.serve(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := typeVNC(ctx, href, "12", fastVNC); err == nil {
		t.Fatal("no error")
	}
}

// The SDK call asks VPC for a VNC console (not serial), takes any other VNC session, and types through its address.
func TestTypeAtVNCAsksForAVNCConsole(t *testing.T) {
	f := &fakeRFB{frames: []fakeFrame{{at: 0, pixel: 0x22}}}
	href := f.serve(t)
	var mu sync.Mutex
	var asked map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/instances/inst-1/console_access_token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		_ = json.NewDecoder(r.Body).Decode(&asked)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "t", "console_type": "vnc", "created_at": "2026-11-28T10:00:00Z",
			"expires_at": "2026-11-28T10:03:00Z", "force": false, "href": href})
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	c, err := newSDKClientAt(api.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.vnc = fastVNC
	if err := c.TypeAtVNC(context.Background(), "inst-1", "99"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked["console_type"] != "vnc" {
		t.Fatalf("asked %v", asked)
	}
	if len(f.keyList()) != 6 {
		t.Fatalf("keys %v", f.keyList())
	}
}
