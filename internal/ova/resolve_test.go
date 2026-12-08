package ova

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func lookupOf(answers map[string][]string) func(context.Context, string) ([]net.IP, error) {
	return func(_ context.Context, host string) ([]net.IP, error) {
		a, ok := answers[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		var ips []net.IP
		for _, s := range a {
			ips = append(ips, net.ParseIP(s))
		}
		return ips, nil
	}
}

func TestResolveCheckedReturnsTheFirstAddressWhenEveryAnswerIsAllowed(t *testing.T) {
	look := lookupOf(map[string][]string{"s3.example": {"93.184.216.34", "10.1.2.3"}})
	host, port, ip, err := resolveChecked(context.Background(), look, "https://s3.example/b/a.ova?sig=SECRETSIG123")
	if err != nil || host != "s3.example" || port != "443" || ip != "93.184.216.34" {
		t.Fatalf("%s %s %s %v", host, port, ip, err)
	}
	if _, port, _, _ = resolveChecked(context.Background(), look, "https://s3.example:8443/a.ova"); port != "8443" {
		t.Fatalf("port %s", port)
	}
}

func TestResolveCheckedRefusesAHostThatNowResolvesToARefusedAddress(t *testing.T) {
	for name, ip := range map[string]string{"loopback": "127.0.0.1", "metadata": "169.254.169.254", "unspecified": "0.0.0.0",
		"multicast": "224.0.0.1", "unique local": "fc00::1", "link local v6": "fe80::1", "loopback v6": "::1"} {
		look := lookupOf(map[string][]string{"s3.example": {"93.184.216.34", ip}})
		_, _, _, err := resolveChecked(context.Background(), look, "https://s3.example/a.ova?sig=SECRETSIG123")
		if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRETSIG123") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResolveCheckedChecksAnAddressLiteralAndNeedsNoLookup(t *testing.T) {
	look := lookupOf(nil)
	if _, _, ip, err := resolveChecked(context.Background(), look, "https://93.184.216.34/a.ova"); err != nil || ip != "93.184.216.34" {
		t.Fatalf("a public literal is pinned to itself: %q %v", ip, err)
	}
	if host, _, ip, err := resolveChecked(context.Background(), look, "https://[2001:DB8::1]/a.ova"); err != nil || ip != "2001:db8::1" || host != "2001:db8::1" {
		t.Fatalf("an IPv6 literal is pinned to itself: %q %q %v", host, ip, err)
	}
	for _, u := range []string{"https://169.254.169.254/latest", "https://[::1]/a.ova", "https://127.0.0.1/a.ova"} {
		if _, _, _, err := resolveChecked(context.Background(), look, u); help.CodeOf(err) != "ova-url-refused" {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestResolveCheckedRefusesWhatDoesNotResolveOrIsNotHTTPS(t *testing.T) {
	look := lookupOf(nil)
	for _, u := range []string{"https://gone.example/a.ova?sig=SECRETSIG123", "http://s3.example/a.ova", "https://bob:pw123456@s3.example/a.ova", "%zz"} {
		_, _, _, err := resolveChecked(context.Background(), look, u)
		if err == nil || strings.Contains(err.Error(), "SECRETSIG123") || strings.Contains(err.Error(), "pw123456") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestResolveCheckedNormalisesTheHostBeforeResolvingAndReturnsIt(t *testing.T) {
	look := lookupOf(map[string][]string{"s3.example": {"93.184.216.34"}})
	for _, u := range []string{"https://S3.Example./a.ova", "https://s3.example/a.ova", "https://S3.EXAMPLE:8443/a.ova"} {
		host, _, ip, err := resolveChecked(context.Background(), look, u)
		if err != nil || host != "s3.example" || ip != "93.184.216.34" {
			t.Errorf("%s: %q %q %v", u, host, ip, err)
		}
	}
}

func TestResolveCheckedRefusesAHostThatIsNotAPlainHostNameOrAddress(t *testing.T) {
	look := lookupOf(map[string][]string{"bad_host.example": {"93.184.216.34"}, "s3.example..": {"93.184.216.34"}, "s3.example": {"93.184.216.34"}})
	for _, u := range []string{"https://bad_host.example/a.ova?sig=SECRETSIG123", "https://s3.example../a.ova", "https://-s3.example/a.ova",
		"https://s3-.example/a.ova", "https://s3.exa%6dple/a.ova", "https://b\u00fccher.example/a.ova", "https://[fe80::1%25eth0]/a.ova",
		"https://.example/a.ova", "https://s3.example:/a.ova"[:0] + "https://s3 .example/a.ova"} {
		_, _, _, err := resolveChecked(context.Background(), look, u)
		if help.CodeOf(err) != "ova-url-refused" || strings.Contains(err.Error(), "SECRETSIG123") {
			t.Errorf("%s: %v", u, err)
		}
	}
}
