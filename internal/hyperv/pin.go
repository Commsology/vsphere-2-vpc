package hyperv

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"net/http"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/masterzen/winrm"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/tlsutil"
)

// ParsePin turns the text of HYPERV_CERT_SHA256 into 64 lower-case hex digits. Colons and spaces between the digits are
// allowed, because openssl prints colons.
func ParsePin(s string) (string, error) {
	pin := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(s)))
	if b, err := hex.DecodeString(pin); err != nil || len(b) != sha256.Size {
		return "", help.Errorf("hyperv-cert-pin-invalid")
	}
	return pin, nil
}

// pinnedTLS accepts exactly one certificate, the one whose SHA-256 is fingerprint, and only inside its validity dates.
// It skips Go's chain and name checks, because a Windows self-signed certificate has a Common Name and no Subject
// Alternative Name, which Go refuses. That is safe only because VerifyPeerCertificate replaces them with a stricter test,
// so the two settings are always set together, here.
func pinnedTLS(fingerprint string, now func() time.Time) (*tls.Config, error) {
	pin, err := ParsePin(fingerprint)
	if err != nil {
		return nil, err
	}
	want, _ := hex.DecodeString(pin)
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // replaced by VerifyPeerCertificate below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return help.Errorf("tls-no-certificate")
			}
			got := sha256.Sum256(raw[0])
			if subtle.ConstantTimeCompare(got[:], want) != 1 {
				return help.Errorf("hyperv-cert-pin-mismatch", tlsutil.Fingerprint(raw[0]))
			}
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return help.Errorf("hyperv-cert-pin-mismatch", tlsutil.Fingerprint(raw[0]))
			}
			if t := now(); t.Before(leaf.NotBefore) || t.After(leaf.NotAfter) {
				return help.Errorf("hyperv-cert-pin-dates", leaf.NotBefore.UTC().Format(time.RFC3339), leaf.NotAfter.UTC().Format(time.RFC3339))
			}
			return nil
		},
	}, nil
}

// pinnedTransport puts the pinned TLS settings on the HTTP transport that the WinRM library builds. The library gives no
// way to set them, so after it has built the transport this finds it and replaces its TLS settings. If the transport
// cannot be found, for example after a library change, it fails, and the connection is never made without the pin.
type pinnedTransport struct {
	winrm.Transporter
	cfg *tls.Config
}

func (p pinnedTransport) Transport(ep *winrm.Endpoint) error {
	if err := p.Transporter.Transport(ep); err != nil {
		return err
	}
	tr, err := httpTransportOf(p.Transporter)
	if err != nil {
		return err
	}
	tr.TLSClientConfig = p.cfg.Clone()
	return nil
}

// httpTransportOf finds the *http.Transport in the field "transport" of a library transporter, or of the request type it
// embeds.
func httpTransportOf(t winrm.Transporter) (*http.Transport, error) {
	v := reflect.ValueOf(t)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return nil, help.Errorf("hyperv-cert-pin-unusable", "the WinRM transport has an unexpected type")
	}
	s := v.Elem()
	f := s.FieldByName("transport")
	if !f.IsValid() {
		if e := s.FieldByName("clientRequest"); e.IsValid() {
			f = e.FieldByName("transport")
		}
	}
	if !f.IsValid() || !f.CanAddr() {
		return nil, help.Errorf("hyperv-cert-pin-unusable", "the WinRM library keeps its HTTP transport somewhere else than expected")
	}
	rt := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface()
	tr, ok := rt.(*http.Transport)
	if !ok || tr == nil {
		return nil, help.Errorf("hyperv-cert-pin-unusable", "the WinRM library has not made an HTTP transport")
	}
	return tr, nil
}

// PinnedParameters returns params whose every WinRM connection accepts only the certificate with the given SHA-256
// fingerprint, as pinnedTLS and withPin do for a Hyper-V host. Other packages that open WinRM HTTPS use it, so the
// certificate is never skipped without the pin.
func PinnedParameters(params *winrm.Parameters, fingerprint string) (*winrm.Parameters, error) {
	pin, err := pinnedTLS(fingerprint, time.Now)
	if err != nil {
		return nil, err
	}
	return withPin(params, pin), nil
}
