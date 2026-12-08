// Copied from veeam-vpc-restore@14e0e58 internal/client/connect_errors_test.go; changed: the import path, V2V_TOKEN and IC_API_KEY, Moves for VMs.

package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/tlsutil"
)

func tlsServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`[]`)) }))
	t.Cleanup(srv.Close)
	return srv
}

func TestAWrongFingerprintIsNotReportedAsAnUnreachableHelper(t *testing.T) {
	srv := tlsServer(t)
	cfg, err := tlsutil.ClientConfig("", tlsutil.Fingerprint([]byte("some other certificate")))
	if err != nil {
		t.Fatal(err)
	}
	c := New(Config{BaseURL: srv.URL, Token: "t", HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}})
	_, err = c.Moves(context.Background())
	if help.CodeOf(err) != "tls-fingerprint-mismatch" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
	sent := tlsutil.Fingerprint(srv.Certificate().Raw)
	want := tlsutil.Fingerprint([]byte("some other certificate"))
	if !strings.Contains(err.Error(), sent) || !strings.Contains(err.Error(), want) {
		t.Fatalf("the message must name both fingerprints: %v", err)
	}
}

func TestACertificateFromAnUnknownAuthorityIsNotReportedAsAnUnreachableHelper(t *testing.T) {
	srv := tlsServer(t)
	c := New(Config{BaseURL: srv.URL, Token: "t", HTTP: &http.Client{}})
	_, err := c.Moves(context.Background())
	if help.CodeOf(err) != "tls-certificate-untrusted" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
	if !strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("the message must name the address: %v", err)
	}
}

func TestAnUnauthorisedAnswerNamesAV2VTokenSetByTheUser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"the token has expired","next":"sign in again","code":"token-expired","help":"/x"}`))
	}))
	t.Cleanup(srv.Close)
	for _, fromUser := range []bool{true, false} {
		_, err := New(Config{BaseURL: srv.URL, Token: "t", TokenFromEnv: fromUser}).Moves(context.Background())
		ae, ok := err.(*APIError)
		if !ok {
			t.Fatalf("%v", err)
		}
		named := strings.Contains(ae.Next, "V2V_TOKEN") && strings.Contains(ae.Next, "IC_API_KEY")
		if named != fromUser {
			t.Errorf("TokenFromEnv=%v: Next = %q", fromUser, ae.Next)
		}
	}
}
