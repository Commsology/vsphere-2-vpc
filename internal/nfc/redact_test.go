package nfc

import (
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	if got := redactURL("https://admin:s3cr3t@vc.example.com/sdk"); strings.Contains(got, "s3cr3t") || strings.Contains(got, "admin") {
		t.Errorf("a parsed URL kept its credentials: %q", got)
	}
	// Each of these fails url.Parse (a control character or a bad port), and each holds a password that contains "/" and "@".
	for _, raw := range []string{
		"https://admin:q7/Zk@m2@vc.example.com/sdk\x7f",
		"https://admin:q7/Zk@m2@vc.example.com:port/sdk",
		"admin:q7/Zk@m2@vc.example.com:port",
	} {
		got := redactURL(raw)
		for _, leak := range []string{"q7", "Zk", "m2", "admin", "vc.example.com"} {
			if strings.Contains(got, leak) {
				t.Errorf("redactURL(%q) = %q, which contains %q", raw, got, leak)
			}
		}
	}
	if got := redactURL("https://a:b/c@d:port/x"); got != "https://[unparseable URL]" {
		t.Errorf("an unparseable URL with a scheme = %q", got)
	}
	if got := redactURL("a:b/c@d:port"); got != "[unparseable URL]" {
		t.Errorf("an unparseable URL without a scheme = %q", got)
	}
}

// These parse without error, yet the password lands outside the user information.
func TestRedactURLPasswordParsedElsewhere(t *testing.T) {
	for _, raw := range []string{
		"https://vc.example.com/q7/Zk@m2",
		"https://vc.example.com/sdk?p=q7@Zk",
		"https://vc.example.com/sdk#q7@Zk",
		"https://vc.example.com/q7?Zk@m2#frag",
		"mailto:admin:q7@Zk",
		"https://vc.example.com/sdk@q7",
	} {
		got := redactURL(raw)
		for _, leak := range []string{"q7", "Zk", "m2", "admin", "frag"} {
			if strings.Contains(got, leak) {
				t.Errorf("redactURL(%q) = %q, which contains %q", raw, got, leak)
			}
		}
	}
	if got := redactURL("https://vc.example.com/sdk"); got != "https://vc.example.com/sdk" {
		t.Errorf("a plain address changed: %q", got)
	}
	if got := redactURL("https://admin:s3cr3t@vc.example.com/sdk"); got != "https://xxxxx@vc.example.com/sdk" {
		t.Errorf("user information not replaced: %q", got)
	}
}
