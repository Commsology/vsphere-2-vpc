package ova

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// ResolveChecked resolves the host of an OVA's address as ova.Describe's client does when it connects, and refuses an
// address that client refuses: loopback, link-local (which holds the metadata address 169.254.169.254), unspecified,
// multicast and IPv6 unique-local. It returns the address to pin the download to, so that a name that now answers
// differently (a DNS change after the plan was made) cannot send the worker somewhere else. A host that is an address
// literal is checked and pinned to itself. The host is normalised first (see NormaliseHost) and refused when it is not a
// plain host name or an address literal. No error shows the query.
func ResolveChecked(ctx context.Context, rawURL string) (ip string, err error) {
	_, _, ip, err = resolveChecked(ctx, func(ctx context.Context, host string) ([]net.IP, error) {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		ips := make([]net.IP, len(addrs))
		for i, a := range addrs {
			ips[i] = a.IP
		}
		return ips, err
	}, rawURL)
	return ip, err
}

// NormaliseHost returns the host of an OVA's address in one spelling: lower case, with one trailing dot removed. It
// accepts an IP literal (returned in its canonical form) or a plain host name of letters, digits and hyphens in labels of
// 1 to 63 characters, and refuses anything else (an underscore, a non-ASCII letter, a zone, an empty label), so that
// the address that was checked is the address of the name curl is given.
func NormaliseHost(host string) (string, bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if lit := net.ParseIP(host); lit != nil {
		return lit.String(), true
	}
	if host == "" || len(host) > 253 {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, c := range []byte(label) {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
	}
	return host, true
}

func resolveChecked(ctx context.Context, lookup func(context.Context, string) ([]net.IP, error), rawURL string) (host, port, ip string, err error) {
	u, perr := url.Parse(rawURL)
	if perr != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", "", "", help.Errorf("ova-url-refused", SafeURL(rawURL))
	}
	var ok bool
	if host, ok = NormaliseHost(u.Hostname()); !ok {
		return "", "", "", help.Errorf("ova-url-refused", SafeURL(rawURL))
	}
	port = u.Port()
	if port == "" {
		port = "443"
	}
	if lit := net.ParseIP(host); lit != nil {
		if blockedIP(lit) {
			return "", "", "", help.Errorf("ova-url-refused", SafeURL(rawURL))
		}
		return host, port, lit.String(), nil
	}
	ips, lerr := lookup(ctx, host)
	if lerr != nil || len(ips) == 0 {
		return "", "", "", help.Errorf("ova-unreachable", SafeURL(rawURL), errNotResolved)
	}
	for _, a := range ips {
		if blockedIP(a) {
			return "", "", "", help.Errorf("ova-url-refused", SafeURL(rawURL))
		}
	}
	return host, port, ips[0].String(), nil
}
