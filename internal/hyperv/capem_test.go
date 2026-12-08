package hyperv

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A source in the sources file gives its certificate inline (caPem). The client trusts exactly that certificate: a
// self-signed WinRM endpoint is accepted with it (the handshake passes and the login is refused) and refused without it.
func TestAnInlineCAIsTrustedAndItsAbsenceIsNot(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	url := srv.URL + "/wsman"
	ctx := context.Background()

	with, err := New(Config{URL: url, Username: "u", Password: "pw", CAPEM: caPEM})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := with.ListVMs(ctx); err == nil || strings.Contains(err.Error(), "certificate") {
		t.Fatalf("with caPem the TLS handshake should pass and the login be refused: %v", err)
	}
	without, err := New(Config{URL: url, Username: "u", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := without.ListVMs(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("without caPem the self-signed server should be refused: %v", err)
	}
	if _, err := New(Config{URL: url, CAPEM: "no certificate"}); err == nil {
		t.Fatal("a caPem with no certificate should be refused")
	}
}
