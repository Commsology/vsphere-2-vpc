// Copied from veeam-vpc-restore@14e0e58 internal/vpc/console.go; changed: SerialConsoleTail, which keeps only the end of what it reads, takes no console from another session and types nothing unless asked to wake the console; a console in use is ErrConsoleInUse; the engine's SerialConsole is bounded at ConsoleKeepBytes; the read limit on one message applies to both reads; a wake waits for the console to attach before it types, then listens from the return.

package vpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/IBM/vpc-go-sdk/vpcv1"
	"github.com/gorilla/websocket"
)

// ConsoleKeepBytes is the most of a console's output the engine's read keeps: the last part of what it read.
const ConsoleKeepBytes = 256 * 1024

// ErrConsoleInUse says another session holds the server's serial console. VPC allows one serial console session per
// server, and a read that does not force refuses to take it.
var ErrConsoleInUse = errors.New("another session holds the serial console")

// ConsoleRead says how a console is read. Max keeps only the last Max bytes (all of it when 0). Wake sends a
// carriage return (the Enter key) once the console has attached, so a login prompt prints; it types into the guest. Force disconnects a
// session that holds the console.
type ConsoleRead struct {
	Max   int
	Wake  bool
	Force bool
}

// SerialConsole is the engine's read in the confirm step of a server the move has just made: it opens the console,
// taking it from any other session, sends a return so a login prompt prints, and reads for the given time. It keeps
// the last ConsoleKeepBytes of what it read, with terminal escape sequences left in.
func (c *SDKClient) SerialConsole(ctx context.Context, instanceID string, listen time.Duration) (string, error) {
	return c.SerialConsoleTail(ctx, instanceID, listen, ConsoleRead{Max: ConsoleKeepBytes, Wake: true, Force: true})
}

// SerialConsoleTail reads a server's serial console for the given time as opt says. The guest controls what its
// console prints, so the read never holds more than opt.Max bytes plus two messages, and a message is at most
// maxConsoleMessage bytes. A console another session holds is ErrConsoleInUse, unless opt.Force takes it.
func (c *SDKClient) SerialConsoleTail(ctx context.Context, instanceID string, listen time.Duration, opt ConsoleRead) (string, error) {
	tok, resp, err := c.api.CreateInstanceConsoleAccessTokenWithContext(ctx, &vpcv1.CreateInstanceConsoleAccessTokenOptions{
		InstanceID: &instanceID, ConsoleType: str("serial"), Force: boolp(opt.Force),
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return "", fmt.Errorf("open the serial console: %w", ErrConsoleInUse)
		}
		return "", apiErr("open the serial console", err, resp)
	}
	if tok.Href == nil {
		return "", fmt.Errorf("open the serial console: VPC returned no address")
	}
	return readSerial(ctx, *tok.Href, listen, opt)
}

// DropPartialHead removes the first line of console text when the read may have cut it, which is when the text is
// as long as the read keeps. A secret cut there is only part of itself, which a secret filter cannot match, so the
// line goes before the filter runs. Text with no line break is kept whole.
func DropPartialHead(text string, kept int) string {
	if len(text) < kept {
		return text
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[i+1:]
	}
	return text
}

// maxConsoleMessage is the largest WebSocket message a read accepts; a longer one ends the read.
const maxConsoleMessage = 64 * 1024

// tailBuffer keeps the last max bytes written to it; max 0 keeps everything.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) {
	t.buf = append(t.buf, p...)
	// trim only when the buffer is twice the limit, so the copying stays cheap; the buffer never holds more than 2*max+message
	if t.max > 0 && len(t.buf) > 2*t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
}

func (t *tailBuffer) String() string {
	b := t.buf
	if t.max > 0 && len(b) > t.max {
		b = b[len(b)-t.max:]
	}
	return string(b)
}

// Before a wake types its return, it waits for IBM's console to attach to the guest: the console prints a banner
// ("Connected to domain ... Escape character is ^]") once it has attached, and a key sent before then does not reach
// the guest. The return goes once the console has been quiet for wakeSettle after its first output, or at wakeAttach
// if it prints nothing. B-9 (#183) saw only that banner after a wake that typed straight after connecting.
var (
	wakeAttach = 3 * time.Second
	wakeSettle = time.Second
)

// readSerial reads the console at href. A plain read listens for listen; a wake first waits for the console to
// attach, sends one return, then listens for listen from the return, so a prompt the guest prints a few seconds
// later is read. The read ends early when ctx ends. It holds at most opt.Max bytes plus two messages.
func readSerial(ctx context.Context, href string, listen time.Duration, opt ConsoleRead) (string, error) {
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, href, nil)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return "", fmt.Errorf("connect to the serial console: %w", ErrConsoleInUse)
		}
		return "", fmt.Errorf("connect to the serial console: %w", err)
	}
	defer conn.Close()
	conn.SetReadLimit(maxConsoleMessage)
	// a read deadline that passes breaks a gorilla connection, so one goroutine reads and the phases below use timers;
	// closing the connection ends its read, and done ends a wait to hand over a message
	msgs := make(chan []byte)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(msgs)
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return // closed or a message over the limit: the read keeps what came before
			}
			select {
			case msgs <- msg:
			case <-done:
				return
			}
		}
	}()
	out := tailBuffer{max: opt.Max}
	// read until stop fires or quiet passes with no message (quiet 0: no limit); false when the read must end
	read := func(stop <-chan time.Time, quiet time.Duration) bool {
		for {
			var idle <-chan time.Time
			if quiet > 0 && len(out.buf) > 0 {
				idle = time.After(quiet)
			}
			select {
			case msg, ok := <-msgs:
				if !ok {
					return false
				}
				out.Write(msg)
			case <-idle:
				return true
			case <-stop:
				return true
			case <-ctx.Done():
				return false
			}
		}
	}
	if opt.Wake {
		attach := time.NewTimer(wakeAttach)
		defer attach.Stop()
		if !read(attach.C, wakeSettle) {
			return out.String(), nil
		}
		_ = conn.WriteMessage(websocket.BinaryMessage, []byte("\r"))
	}
	end := time.NewTimer(listen)
	defer end.Stop()
	read(end.C, 0)
	return out.String(), nil
}
