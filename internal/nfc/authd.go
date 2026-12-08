package nfc

import (
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// ErrTicketRejected means ESXi refused the ticket: it was used already, it
// expired, or it was never valid. A ticket works once, so the cure is a new
// one, never a retry with the same one.
var ErrTicketRejected = errors.New("nfc: ESXi refused the NFC ticket")

// dialAuthd opens TCP to the ticket's host, completes the authd exchange, and
// returns the connection NFC messages travel on (nc) and the TCP connection
// under it (raw), which is what gets closed.
//
// The sequence is from nfc_auth.md, "Stage 3": a plain-text 220 banner, TLS,
// then SESSION <id>, "BANNER ", THUMBPRINT_SHA2 PlainText and PROXY <service>.
// SESSION has no reply. With plainData the NFC bytes then flow on the raw TCP
// connection, outside TLS (VDDK's "nbd"); otherwise the client proxies to the
// "ssl" form of the service and starts a second TLS session on the same TCP
// connection (VDDK's "nbdssl"), so disk data is encrypted.
func dialAuthd(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error), t Ticket, plainData bool) (net.Conn, net.Conn, error) {
	pin, err := parseThumbprint(t.SSLThumbprint)
	if err != nil {
		return nil, nil, err
	}
	raw, err := dial(ctx, "tcp", net.JoinHostPort(t.Host, strconv.Itoa(t.Port)))
	if err != nil {
		return nil, nil, fmt.Errorf("nfc: connect to ESXi %s:%d: %w", t.Host, t.Port, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = raw.Close()
		}
	}()
	if dl, has := ctx.Deadline(); has {
		_ = raw.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(aLongTimeAgo) })
	defer stop()

	line, err := readLine(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("nfc: authd banner: %w", err)
	}
	if !strings.HasPrefix(line, "220 ") {
		return nil, nil, fmt.Errorf("nfc: authd banner %q does not start with 220", line)
	}
	tc := tls.Client(raw, pinned(pin))
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, nil, fmt.Errorf("nfc: authd TLS: %w", err)
	}

	service := t.Service
	if !plainData {
		service += "ssl"
	}
	if err := writeLine(tc, "SESSION "+t.SessionID); err != nil {
		return nil, nil, err
	}
	if err := command(tc, "BANNER ", "220"); err != nil {
		return nil, nil, err
	}
	if err := command(tc, "THUMBPRINT_SHA2 PlainText", "200"); err != nil {
		return nil, nil, err
	}
	if err := writeLine(tc, "PROXY "+service); err != nil {
		return nil, nil, err
	}
	reply, err := readLine(tc)
	if err != nil {
		// The notes do not show how authd refuses a spent ticket. A hang-up
		// here, straight after PROXY, is treated as a refusal too.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, nil, fmt.Errorf("%w: connection closed after PROXY", ErrTicketRejected)
		}
		return nil, nil, fmt.Errorf("nfc: authd PROXY: %w", err)
	}
	if !strings.HasPrefix(reply, "200 ") {
		return nil, nil, fmt.Errorf("%w: PROXY %s answered %q", ErrTicketRejected, service, reply)
	}

	nc := raw
	if !plainData {
		t2 := tls.Client(raw, pinned(pin))
		if err := t2.HandshakeContext(ctx); err != nil {
			return nil, nil, fmt.Errorf("nfc: second TLS session for %s: %w", service, err)
		}
		nc = t2
	}
	_ = raw.SetDeadline(noDeadline)
	ok = true
	return nc, raw, nil
}

// pinned trusts exactly one certificate: the one whose SHA-1 the ticket names.
// ESXi certificates are usually self-signed, and vCenter's ticket is the only
// statement of which certificate is the right one, so chain checks are
// replaced by that pin rather than switched off.
func pinned(pin []byte) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // replaced by VerifyPeerCertificate below
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("nfc: ESXi presented no certificate")
			}
			got := sha1.Sum(rawCerts[0])
			if string(got[:]) != string(pin) {
				return fmt.Errorf("nfc: ESXi certificate SHA-1 %X is not the one vCenter named in the ticket", got)
			}
			return nil
		},
	}
}

func parseThumbprint(s string) ([]byte, error) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, ":", ""))
	if err != nil || len(b) != sha1.Size {
		return nil, fmt.Errorf("nfc: ticket thumbprint %q is not a SHA-1 digest", s)
	}
	return b, nil
}

func command(c io.ReadWriter, cmd, want string) error {
	if err := writeLine(c, cmd); err != nil {
		return err
	}
	reply, err := readLine(c)
	if err != nil {
		return fmt.Errorf("nfc: authd %q: %w", strings.TrimSpace(cmd), err)
	}
	if !strings.HasPrefix(reply, want+" ") {
		return fmt.Errorf("nfc: authd %q answered %q, want %s", strings.TrimSpace(cmd), reply, want)
	}
	return nil
}

func writeLine(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s+"\r\n"); err != nil {
		return fmt.Errorf("nfc: authd write: %w", err)
	}
	return nil
}

// readLine reads one line a byte at a time. After PROXY the client leaves the
// first TLS session, so nothing past the reply may be pulled out of it.
func readLine(r io.Reader) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < 1024 {
		if _, err := io.ReadFull(r, one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return strings.TrimSuffix(string(b), "\r"), nil
		}
		b = append(b, one[0])
	}
	return "", errors.New("nfc: authd line longer than 1024 bytes")
}

var (
	aLongTimeAgo = time.Unix(1, 0)
	noDeadline   time.Time
)
