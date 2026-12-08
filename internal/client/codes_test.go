// Copied from veeam-vpc-restore@14e0e58 internal/client/codes_test.go; changed: the import path and the helper's name, v2vd.

package client

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestAPIErrorKeepsTheCodeAndTheHelpPath(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		w.Write([]byte(`{"error":"the plan names no zone","next":"fix it","code":"plan-no-zone","help":"/docs/reference/errors/#plan-no-zone"}`))
	})
	_, err := c.Moves(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "plan-no-zone" || ae.Help != "/docs/reference/errors/#plan-no-zone" {
		t.Fatalf("%#v", err)
	}
	if help.CodeOf(err) != "plan-no-zone" {
		t.Fatalf("CodeOf = %q", help.CodeOf(err))
	}
}

func TestAnAnswerThatIsNotTheErrorShapeHasACode(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		w.Write([]byte("<html>bad gateway</html>"))
	})
	_, err := c.Moves(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "v2vd-http-error" || ae.Help != help.Link("v2vd-http-error") {
		t.Fatalf("%#v", err)
	}
}

func TestAnUnreachableServerHasACode(t *testing.T) {
	_, err := New(Config{BaseURL: "http://127.0.0.1:1", Token: "tok"}).Moves(context.Background())
	if help.CodeOf(err) != "v2vd-unreachable" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
}

func TestAnAnswerThatCannotBeReadHasACode(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("not json")) })
	_, err := c.Moves(context.Background())
	if help.CodeOf(err) != "v2vd-answer-unreadable" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
}

func TestTheBaseURLIsTheServersAddressWithoutATrailingSlash(t *testing.T) {
	if got := New(Config{BaseURL: "https://10.0.0.5:8443/"}).BaseURL(); got != "https://10.0.0.5:8443" {
		t.Fatalf("BaseURL = %q", got)
	}
}
