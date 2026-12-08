// Package guestpush puts the warm-move agent on a Classic server (spec 8.2, D262, D263). It builds the per-move agent file,
// copies it over SSH (Linux) or WinRM HTTPS (Windows) with the recorded password used once, runs its install, and later its
// uninstall. The password lives in memory only and is never in an error, a log line or a command line; the file carries the
// move's client key, so it too goes only over the encrypted channel's input, never on a command line.
package guestpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Params are what the per-move file is made from.
type Params struct {
	MoveID            string
	WorkerAddr        string
	WorkerFingerprint string
	Streams           int
	// Now and Valid give the client certificate its dates: it starts an hour before Now, for a guest whose clock is slow,
	// and ends Valid after Now.
	Now   time.Time
	Valid time.Duration
}

// File is a per-move agent file.
type File struct {
	// Data is the agent binary with the move's settings appended. It holds the move's client key: keep it owner-only.
	Data []byte
	// ClientFingerprint is what the worker pins to accept this agent and no other.
	ClientFingerprint string
}

// Build appends the move's settings to the agent binary, with a client key and certificate made for this move.
func Build(binary []byte, p Params) (File, error) {
	switch {
	case len(binary) == 0:
		return File{}, help.Errorf("agent-file-invalid", "the agent binary is empty")
	case p.MoveID == "" || p.WorkerAddr == "" || p.WorkerFingerprint == "":
		return File{}, help.Errorf("agent-file-invalid", "the move, the worker address and the worker certificate fingerprint are all needed")
	case p.Valid <= 0:
		return File{}, help.Errorf("agent-file-invalid", "the certificate needs a lifetime")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return File{}, help.Errorf("agent-file-invalid", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return File{}, help.Errorf("agent-file-invalid", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "v2v-guest " + p.MoveID},
		NotBefore:    p.Now.Add(-time.Hour),
		NotAfter:     p.Now.Add(p.Valid),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return File{}, help.Errorf("agent-file-invalid", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return File{}, help.Errorf("agent-file-invalid", err)
	}
	s := guestlink.Settings{
		MoveID:            p.MoveID,
		WorkerAddr:        p.WorkerAddr,
		WorkerFingerprint: p.WorkerFingerprint,
		ClientCertPEM:     string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		ClientKeyPEM:      string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})),
		Streams:           p.Streams,
	}
	return File{Data: guestlink.Append(binary, s), ClientFingerprint: guestlink.Fingerprint(der)}, nil
}
