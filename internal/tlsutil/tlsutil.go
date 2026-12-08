// Copied from veeam-vpc-restore@14e0e58 internal/tlsutil/tlsutil.go; changed: import path; the V2V_ names, v2vd and v2v in the comments; the self-signed certificate's CommonName is v2vd, not vvrd.

// Package tlsutil makes and loads v2vd's certificate and builds the TLS settings v2v uses to trust it.
package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// File names of the self-signed certificate and key kept in the state directory.
const (
	CertFileName = "tls-cert.pem"
	KeyFileName  = "tls-key.pem"
)

const selfSignedLife = 10 * 365 * 24 * time.Hour

// Fingerprint is the SHA-256 of a DER certificate as colon-separated upper-case hex, the form openssl prints.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return formatFingerprint(sum[:])
}

func formatFingerprint(sum []byte) string {
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":")
}

// LoadOrCreate returns the certificate v2vd serves and its fingerprint. With certFile and keyFile set it
// loads them and writes nothing. With neither set it uses the self-signed certificate in dir, making it
// on first use. Setting only one of the two is an error.
func LoadOrCreate(dir, certFile, keyFile string) (tls.Certificate, string, error) {
	switch {
	case certFile != "" && keyFile == "":
		return tls.Certificate{}, "", help.Errorf("tls-cert-without-key")
	case certFile == "" && keyFile != "":
		return tls.Certificate{}, "", help.Errorf("tls-key-without-cert")
	}
	if certFile == "" {
		certFile, keyFile = filepath.Join(dir, CertFileName), filepath.Join(dir, KeyFileName)
		if _, err := os.Stat(certFile); errors.Is(err, os.ErrNotExist) {
			if err := createSelfSigned(dir, certFile, keyFile); err != nil {
				return tls.Certificate{}, "", err
			}
		}
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, "", help.Errorf("tls-keypair-unloadable", err)
	}
	return cert, Fingerprint(cert.Certificate[0]), nil
}

func createSelfSigned(dir, certFile, keyFile string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "v2vd"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(selfSignedLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLinkLocalUnicast() {
				tmpl.IPAddresses = append(tmpl.IPAddresses, ipn.IP)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// ClientConfig returns the TLS settings v2v uses to trust v2vd. With a CA file it trusts that file. With a
// fingerprint it trusts exactly the one certificate with that SHA-256, whatever its names; this is the only
// case where normal chain checking is replaced, and it replaces it with a stricter check. With neither it
// trusts the system's roots. Setting both is an error. There is no setting that skips verification.
func ClientConfig(caFile, fingerprint string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	fingerprint = strings.TrimSpace(fingerprint)
	switch {
	case caFile != "" && fingerprint != "":
		return nil, help.Errorf("cli-tls-both-settings")
	case caFile != "":
		pemBytes, err := os.ReadFile(caFile)
		if err != nil {
			return nil, help.Errorf("cli-ca-file-unreadable", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, help.Errorf("cli-ca-file-empty")
		}
		cfg.RootCAs = pool
	case fingerprint != "":
		want, err := hex.DecodeString(strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(fingerprint)))
		if err != nil || len(want) != sha256.Size {
			return nil, help.Errorf("cli-fingerprint-invalid")
		}
		cfg.InsecureSkipVerify = true // chain and name checks are replaced by the exact-certificate check below
		cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return help.Errorf("tls-no-certificate")
			}
			got := sha256.Sum256(raw[0])
			if subtle.ConstantTimeCompare(got[:], want) != 1 {
				return help.Errorf("tls-fingerprint-mismatch", Fingerprint(raw[0]), formatFingerprint(want))
			}
			return nil
		}
	}
	return cfg, nil
}
