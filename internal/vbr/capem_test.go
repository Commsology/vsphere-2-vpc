package vbr

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A source in the sources file gives its certificate inline (caPem). The client trusts exactly that certificate: a
// self-signed server is accepted with it and refused without it.
func TestAnInlineCAIsTrustedAndItsAbsenceIsNot(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	ctx := context.Background()

	with, err := New(Config{BaseURL: srv.URL, Username: "svc", Password: "pw", CAPEM: caPEM})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := with.VMs(ctx); err == nil || strings.Contains(err.Error(), "certificate") {
		t.Fatalf("with caPem the TLS handshake should pass and the login be refused: %v", err)
	}
	without, err := New(Config{BaseURL: srv.URL, Username: "svc", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := without.VMs(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("without caPem the self-signed server should be refused: %v", err)
	}
	if _, err := New(Config{BaseURL: srv.URL, CAPEM: "no certificate"}); err == nil {
		t.Fatal("a caPem with no certificate should be refused")
	}
}
