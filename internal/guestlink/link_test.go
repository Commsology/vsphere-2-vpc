package guestlink

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "v2v"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, Fingerprint(der)
}

func TestPinnedMutualTLSCarriesAFrame(t *testing.T) {
	wc, wfp := newCert(t)
	ac, afp := newCert(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		f, err := ReadFrame(c)
		if err == nil {
			_ = WriteFrame(c, Frame{Type: TConfirm, Offset: f.Offset})
		}
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), ClientTLS(ac, wfp))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.ConnectionState().Version != tls.VersionTLS13 {
		t.Fatal("not TLS 1.3")
	}
	_ = WriteFrame(c, Frame{Type: TFlush, Offset: 9})
	got, err := ReadFrame(c)
	if err != nil || got.Offset != 9 {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestAWrongWorkerCertificateIsRefused(t *testing.T) {
	wc, _ := newCert(t)
	ac, afp := newCert(t)
	_, other := newCert(t)
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_ = c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), ClientTLS(ac, other))
	if err == nil {
		c.Close()
		t.Fatal("agent trusted the wrong worker")
	}
}

func TestAnUnknownAgentCertificateIsRefused(t *testing.T) {
	wc, wfp := newCert(t)
	_, afp := newCert(t)
	stranger, _ := newCert(t)
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(wc, afp))
	defer ln.Close()
	errc := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			errc <- err
			return
		}
		errc <- c.(*tls.Conn).Handshake()
		c.Close()
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), ClientTLS(stranger, wfp))
	if err == nil {
		// TLS 1.3: the client finishes first; the refusal shows on the first read.
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err = c.Read(make([]byte, 1))
		c.Close()
	}
	if err == nil || (<-errc) == nil {
		t.Fatal("worker accepted an unknown agent")
	}
	var _ net.Conn
}

func TestAnAgentIsAdmittedOnlyOnceItsFingerprintIsAllowed(t *testing.T) {
	wc, wfp := newCert(t)
	ac, afp := newCert(t)
	var allowed atomic.Value
	allowed.Store("")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLSAllow(wc, func() string { return allowed.Load().(string) }))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = ReadFrame(c) }()
		}
	}()
	try := func() error {
		c, err := tls.Dial("tcp", ln.Addr().String(), ClientTLS(ac, wfp))
		if err != nil {
			return err
		}
		defer c.Close()
		// TLS 1.3 reports a refused client certificate on the first read
		_ = WriteFrame(c, Frame{Type: TFlush})
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err = ReadFrame(c)
		if err != nil && strings.Contains(err.Error(), "bad certificate") {
			return err
		}
		return nil
	}
	if try() == nil {
		t.Fatal("an agent was admitted before any fingerprint was allowed")
	}
	allowed.Store(afp)
	if err := try(); err != nil {
		t.Fatalf("an allowed agent was refused: %v", err)
	}
}
