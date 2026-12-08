package guestlink

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
)

// Fingerprint is the SHA-256 of a DER certificate as colon-separated upper-case hex (the form tlsutil uses).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	p := make([]string, len(sum))
	for i, b := range sum {
		p[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(p, ":")
}

func pin(want string) func([][]byte, [][]*x509.Certificate) error {
	return func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return errors.New("the peer sent no certificate")
		}
		if subtle.ConstantTimeCompare([]byte(Fingerprint(raw[0])), []byte(strings.ToUpper(want))) != 1 {
			return errors.New("the peer's certificate is not the one pinned for this move")
		}
		return nil
	}
}

// ServerTLS is the worker side: TLS 1.3, and only the agent certificate whose fingerprint is agentFingerprint (spec 9).
func ServerTLS(cert tls.Certificate, agentFingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:            tls.VersionTLS13,
		Certificates:          []tls.Certificate{cert},
		ClientAuth:            tls.RequireAnyClientCert,
		VerifyPeerCertificate: pin(agentFingerprint),
	}
}

// ServerTLSAllow is ServerTLS for a worker that learns the agent's fingerprint after it listens: allowed is asked at each
// handshake and an empty answer admits no agent.
func ServerTLSAllow(cert tls.Certificate, allowed func() string) *tls.Config {
	c := ServerTLS(cert, "")
	c.VerifyPeerCertificate = func(raw [][]byte, chains [][]*x509.Certificate) error {
		want := allowed()
		if want == "" {
			return errors.New("no agent is allowed to connect yet")
		}
		return pin(want)(raw, chains)
	}
	return c
}

// ClientTLS is the agent side: TLS 1.3, and only the worker certificate whose fingerprint is workerFingerprint. The
// chain and name checks are replaced by the exact-certificate check, which is stricter.
func ClientTLS(cert tls.Certificate, workerFingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:            tls.VersionTLS13,
		Certificates:          []tls.Certificate{cert},
		InsecureSkipVerify:    true, //nolint:gosec // replaced by the pinned-certificate check below
		VerifyPeerCertificate: pin(workerFingerprint),
	}
}
