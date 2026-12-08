package vpc

import (
	"context"
	"encoding/json"
	"errors"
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

func TestTailBufferNeverHoldsMuchMoreThanItsLimit(t *testing.T) {
	tb := tailBuffer{max: 1000}
	peak := 0
	chunk := []byte(strings.Repeat("x", 700))
	for i := 0; i < 10000; i++ { // 7 MB fed in
		tb.Write(chunk)
		if len(tb.buf) > peak {
			peak = len(tb.buf)
		}
	}
	tb.Write([]byte("END"))
	if peak > 2*1000+len(chunk) {
		t.Fatalf("held %d bytes", peak)
	}
	if got := tb.String(); len(got) != 1000 || !strings.HasSuffix(got, "END") {
		t.Fatalf("kept %d bytes, ends %q", len(got), got[len(got)-5:])
	}
	all := tailBuffer{}
	all.Write([]byte("abc"))
	all.Write([]byte("def"))
	if all.String() != "abcdef" {
		t.Fatal(all.String())
	}
}

func consoleServer(t *testing.T, send func(*websocket.Conn)) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		send(c)
		time.Sleep(300 * time.Millisecond)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestSerialReadKeepsOnlyTheEndOfAFloodedConsole(t *testing.T) {
	href := consoleServer(t, func(c *websocket.Conn) {
		msg := []byte(strings.Repeat("y", 8*1024))
		for i := 0; i < 1280; i++ { // 10 MB
			if c.WriteMessage(websocket.TextMessage, msg) != nil {
				return
			}
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte("login: "))
	})
	got, err := readSerial(context.Background(), href, 2*time.Second, ConsoleRead{Max: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4096 || !strings.HasSuffix(got, "login: ") {
		t.Fatalf("kept %d bytes, ends %q", len(got), got[len(got)-10:])
	}
}

func TestSerialReadEndsOnAMessageOverTheLimit(t *testing.T) {
	href := consoleServer(t, func(c *websocket.Conn) {
		_ = c.WriteMessage(websocket.TextMessage, []byte("before "))
		_ = c.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("z", maxConsoleMessage+1)))
	})
	got, err := readSerial(context.Background(), href, 2*time.Second, ConsoleRead{})
	if err != nil || got != "before " {
		t.Fatalf("%q %v", got, err)
	}
}

// consoleAPI is a VPC API whose console token points at a console that records what it is sent. status, when set,
// is the answer to the token request; wsStatus, when set, refuses the WebSocket with that status.
type consoleAPI struct {
	mu       sync.Mutex
	force    []any
	received []string
	types    []int
}

func newConsoleAPI(t *testing.T, status, wsStatus int) (*SDKClient, *consoleAPI) {
	t.Helper()
	ca := &consoleAPI{}
	up := websocket.Upgrader{}
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wsStatus != 0 {
			http.Error(w, "in use", wsStatus)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte("boot output\n"))
		// long enough for a wake, which waits for the console to go quiet before it types (#183)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			typ, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			ca.mu.Lock()
			ca.types = append(ca.types, typ)
			ca.received = append(ca.received, string(msg))
			ca.mu.Unlock()
		}
	}))
	t.Cleanup(ws.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/instances/inst-1/console_access_token", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		ca.mu.Lock()
		ca.force = append(ca.force, m["force"])
		ca.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"errors":[{"code":"console_in_use","message":"the console is in use"}]}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "t", "console_type": "serial", "created_at": "2026-11-26T10:00:00Z",
			"expires_at": "2026-11-26T10:03:00Z", "force": m["force"], "href": "ws" + strings.TrimPrefix(ws.URL, "http")})
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	c, err := newSDKClientAt(api.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	return c, ca
}

// A read for a person neither takes the console from a session that holds it nor types into the guest (#161).
func TestConsoleReadForAPersonDoesNotForceOrType(t *testing.T) {
	c, ca := newConsoleAPI(t, 0, 0)
	got, err := c.SerialConsoleTail(context.Background(), "inst-1", 200*time.Millisecond, ConsoleRead{Max: 1024})
	if err != nil || got != "boot output\n" {
		t.Fatalf("%q %v", got, err)
	}
	time.Sleep(150 * time.Millisecond)
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if len(ca.force) != 1 || ca.force[0] != false {
		t.Fatalf("the token asked for force %v", ca.force)
	}
	if len(ca.received) != 0 {
		t.Fatalf("the read typed into the console: %q", ca.received)
	}
}

// Wake sends one carriage return, the Enter key, so a login prompt prints once, and still does not force.
func TestConsoleWakeSendsACarriageReturnWithoutForce(t *testing.T) {
	c, ca := newConsoleAPI(t, 0, 0)
	if _, err := c.SerialConsoleTail(context.Background(), "inst-1", 200*time.Millisecond, ConsoleRead{Max: 1024, Wake: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ca.force[0] != false || len(ca.received) != 1 || ca.received[0] != "\r" {
		t.Fatalf("force %v received %q", ca.force, ca.received)
	}
	// IBM's serial console takes keystrokes as binary frames: its guide connects websocat with --binary (B-8 gap 6)
	if ca.types[0] != websocket.BinaryMessage {
		t.Errorf("the return went as frame type %d, want binary (%d)", ca.types[0], websocket.BinaryMessage)
	}
}

// A console another session holds is reported as in use, whether VPC refuses the token or the connection.
func TestConsoleHeldByAnotherSessionIsInUse(t *testing.T) {
	for _, c := range []struct{ token, ws int }{{http.StatusConflict, 0}, {0, http.StatusConflict}} {
		cl, _ := newConsoleAPI(t, c.token, c.ws)
		_, err := cl.SerialConsoleTail(context.Background(), "inst-1", 200*time.Millisecond, ConsoleRead{Max: 1024})
		if !errors.Is(err, ErrConsoleInUse) {
			t.Errorf("token %d connection %d: %v", c.token, c.ws, err)
		}
	}
}

// The engine's read in the confirm step keeps its behaviour (force and a return) but is bounded, so a flooded
// console cannot fill the control server's memory.
func TestEngineConsoleReadIsBounded(t *testing.T) {
	href := consoleServer(t, func(c *websocket.Conn) {
		msg := []byte(strings.Repeat("y", 8*1024))
		for i := 0; i < 64; i++ {
			_ = c.WriteMessage(websocket.TextMessage, msg)
		}
	})
	got, err := readSerial(context.Background(), href, time.Second, ConsoleRead{Max: ConsoleKeepBytes / 4})
	if err != nil || len(got) != ConsoleKeepBytes/4 {
		t.Fatalf("%d %v", len(got), err)
	}
	if ConsoleKeepBytes != 256*1024 {
		t.Fatalf("ConsoleKeepBytes %d", ConsoleKeepBytes)
	}
}

// attachingConsole is a console like IBM's serial console proxy: it attaches to the guest attach after the WebSocket
// opens and only then prints its banner, so a key sent before the banner is lost. The guest answers a return with its
// login prompt delay after receiving it. It records the returns that reached the guest.
func attachingConsole(t *testing.T, banner bool, attach, delay time.Duration) (string, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		keys := make(chan string, 8)
		go func() {
			for {
				_, msg, err := c.ReadMessage()
				if err != nil {
					close(keys)
					return
				}
				keys <- string(msg)
			}
		}()
		attached := time.After(attach)
	before:
		for {
			select {
			case <-keys: // lost: the proxy has not attached to the guest
			case <-attached:
				break before
			}
		}
		if banner {
			_ = c.WriteMessage(websocket.BinaryMessage, []byte("Connected to domain 'guest'\r\nEscape character is ^]\r\n"))
		}
		for k := range keys {
			mu.Lock()
			got = append(got, k)
			mu.Unlock()
			if k == "\r" {
				time.Sleep(delay)
				_ = c.WriteMessage(websocket.BinaryMessage, []byte("\r\nguest login: "))
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), &got, &mu
}

// A wake waits for the console to attach before it sends the return, then listens long enough after it that a
// prompt printed a second later is read (#183: B-9 saw only the banner on the page, and the prompt in the CLI).
func TestWakeSendsTheReturnAfterTheConsoleAttachesAndReadsTheLatePrompt(t *testing.T) {
	href, got, mu := attachingConsole(t, true, 200*time.Millisecond, time.Second)
	text, err := readSerial(context.Background(), href, 2*time.Second, ConsoleRead{Max: 4096, Wake: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Escape character is ^]") || !strings.HasSuffix(text, "guest login: ") {
		t.Fatalf("read %q", text)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 1 || (*got)[0] != "\r" {
		t.Fatalf("the guest received %q, want one return", *got)
	}
}

// A console that prints no banner still receives the return once the attach wait ends.
func TestWakeSendsTheReturnWhenNoBannerComes(t *testing.T) {
	href, got, mu := attachingConsole(t, false, 0, 200*time.Millisecond)
	text, err := readSerial(context.Background(), href, time.Second, ConsoleRead{Max: 4096, Wake: true})
	if err != nil || !strings.HasSuffix(text, "guest login: ") {
		t.Fatalf("%q %v", text, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 1 {
		t.Fatalf("the guest received %q", *got)
	}
}

// A read that is not a wake ends when its time is up, and a cancelled request ends it early.
func TestSerialReadEndsWhenTheRequestIsCancelled(t *testing.T) {
	href, _, _ := attachingConsole(t, true, 0, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	text, err := readSerial(ctx, href, 5*time.Second, ConsoleRead{Max: 4096})
	if err != nil || !strings.Contains(text, "Escape character") {
		t.Fatalf("%q %v", text, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the read went on %v after its request was cancelled", d)
	}
}
