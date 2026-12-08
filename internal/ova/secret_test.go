package ova

import (
	"strings"
	"testing"
)

const signed = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRETSIG123&X-Amz-Expires=3600&X-Amz-Credential=AKIA%2Fscope"

func TestRedactHidesTheQueryAndEachValueInAnyText(t *testing.T) {
	secrets := Secrets(signed)
	texts := []string{
		"curl: (22) The requested URL returned error: 403 for " + signed,
		"the query is " + signed[strings.Index(signed, "?")+1:],
		"query X-Amz-Signature=SECRETSIG123&X-Amz-Expires=3600 failed",
		"the value SECRETSIG123 alone",
		`{"error":"X-Amz-Signature=SECRETSIG123&X-Amz-Expires=3600"}`,
		"credential AKIA/scope and AKIA%2Fscope",
	}
	for _, text := range texts {
		got := Redact(text, secrets)
		for _, leak := range []string{"SECRETSIG123", "AKIA"} {
			if strings.Contains(got, leak) {
				t.Errorf("%q still shows %q: %q", text, leak, got)
			}
		}
		if !strings.Contains(got, "****") {
			t.Errorf("%q was not changed: %q", text, got)
		}
	}
	whole := Redact("for "+signed, secrets)
	if strings.Contains(whole, "X-Amz-Signature") {
		t.Errorf("the whole query must go as one: %q", whole)
	}
}

func TestRedactKeepsTheAddressWithoutItsQuery(t *testing.T) {
	got := Redact("could not read "+signed, Secrets(signed))
	if !strings.Contains(got, "https://s3.eu-de.example/bucket/web01.ova") {
		t.Fatalf("the address without its query should stay readable: %q", got)
	}
}

func TestSecretsOfAnAddressWithNoQueryOrALoginAreEmpty(t *testing.T) {
	if s := Secrets("https://web.example/a.ova"); len(s) != 0 {
		t.Fatalf("got %v", s)
	}
	if got := Redact("plain text 3600", nil); got != "plain text 3600" {
		t.Fatalf("got %q", got)
	}
}

func TestSecretsIncludeThePasswordOfALogin(t *testing.T) {
	s := Secrets("https://bob:hunter22pw@web.example/a.ova")
	if got := Redact("failed for bob:hunter22pw@web.example", s); strings.Contains(got, "hunter22pw") {
		t.Fatalf("got %q", got)
	}
}

func TestShortValuesAreNotHiddenOnTheirOwnButTheWholeQueryIs(t *testing.T) {
	s := Secrets("https://web.example/a.ova?v=1&n=2")
	got := Redact("version 1 of 12 items, query v=1&n=2", s)
	if !strings.Contains(got, "version 1 of 12 items") || strings.Contains(got, "v=1&n=2") {
		t.Fatalf("got %q", got)
	}
}
