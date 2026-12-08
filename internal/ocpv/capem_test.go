package ocpv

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
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	ctx := context.Background()

	with, err := New(Config{URL: srv.URL, Token: "token-of-the-test", CAPEM: caPEM})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := with.ListVMs(ctx, "ns"); err != nil {
		t.Fatalf("with caPem the self-signed server should be accepted: %v", err)
	}
	without, err := New(Config{URL: srv.URL, Token: "token-of-the-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := without.ListVMs(ctx, "ns"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("without caPem the self-signed server should be refused: %v", err)
	}
	if _, err := New(Config{URL: srv.URL, Token: "token-of-the-test", CAPEM: "no certificate"}); err == nil {
		t.Fatal("a caPem with no certificate should be refused")
	}
}
