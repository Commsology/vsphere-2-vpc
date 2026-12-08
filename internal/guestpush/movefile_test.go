package guestpush

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

func params(now time.Time) Params {
	return Params{MoveID: "m-1", WorkerAddr: "10.1.2.3:9443", WorkerFingerprint: "AA:BB", Streams: 2, Now: now, Valid: 48 * time.Hour}
}

func TestBuildAppendsTheMovesSettingsAndAKeyMadeForThisMove(t *testing.T) {
	now := time.Now()
	bin := []byte("\x7fELF pretend binary")
	f, err := Build(bin, params(now))
	if err != nil {
		t.Fatal(err)
	}
	s, base, err := guestlink.Extract(f.Data)
	if err != nil {
		t.Fatal(err)
	}
	if string(base) != string(bin) {
		t.Fatalf("binary changed")
	}
	if s.MoveID != "m-1" || s.WorkerAddr != "10.1.2.3:9443" || s.WorkerFingerprint != "AA:BB" || s.Streams != 2 {
		t.Fatalf("settings %v", s)
	}
	pair, err := tls.X509KeyPair([]byte(s.ClientCertPEM), []byte(s.ClientKeyPEM))
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	if got := guestlink.Fingerprint(pair.Certificate[0]); got != f.ClientFingerprint {
		t.Fatalf("fingerprint %s, file says %s", got, f.ClientFingerprint)
	}
	block, _ := pem.Decode([]byte(s.ClientCertPEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.NotAfter.After(now.Add(48*time.Hour+time.Minute)) || cert.NotAfter.Before(now.Add(47*time.Hour)) {
		t.Fatalf("expires %v", cert.NotAfter)
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("usage %v", cert.ExtKeyUsage)
	}
}

func TestEveryMoveGetsItsOwnKey(t *testing.T) {
	a, _ := Build([]byte("x"), params(time.Now()))
	b, _ := Build([]byte("x"), params(time.Now()))
	if a.ClientFingerprint == b.ClientFingerprint {
		t.Fatal("two moves share a client certificate")
	}
}

func TestBuildRefusesWhatCannotWork(t *testing.T) {
	for name, mut := range map[string]func(*Params){
		"no move":        func(p *Params) { p.MoveID = "" },
		"no worker":      func(p *Params) { p.WorkerAddr = "" },
		"no fingerprint": func(p *Params) { p.WorkerFingerprint = "" },
		"no lifetime":    func(p *Params) { p.Valid = 0 },
	} {
		p := params(time.Now())
		mut(&p)
		if _, err := Build([]byte("x"), p); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := Build(nil, params(time.Now())); err == nil || strings.Contains(err.Error(), "KEY") {
		t.Errorf("an empty binary must be refused: %v", err)
	}
}
