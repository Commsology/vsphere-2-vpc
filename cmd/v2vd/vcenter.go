package main

import (
	"context"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

const vcenterDialTimeout = 10 * time.Second

// checkVCenter resolves the host in GOVC_URL and opens a connection to its port, as the first move would. The control
// VSI uses the VPC's resolver, which does not know a private lab name, so a failed lookup is the usual fault.
// GOVC_URL may carry a user name and password, so no message repeats it: only the host and port are shown.
func checkVCenter(ctx context.Context, govcURL string,
	lookup func(ctx context.Context, host string) ([]string, error),
	dial func(ctx context.Context, network, addr string) (net.Conn, error)) error {
	raw := govcURL
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return help.Errorf("vcenter-name-unresolvable", "GOVC_URL", "it is not an address")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	if _, err := lookup(ctx, host); err != nil {
		return help.Errorf("vcenter-name-unresolvable", host, err)
	}
	addr := net.JoinHostPort(host, port)
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return help.Errorf("vcenter-unreachable", addr, err)
	}
	return conn.Close()
}

// checkSource is the sources list's check of one source, made at its Address, which has no login: a vCenter is checked as at start; any other source's host is
// looked up and its port opened, the port of its address or the scheme's default. It never logs in, and its messages name only the host
// and port.
func checkSource(ctx context.Context, src sources.Source,
	lookup func(ctx context.Context, host string) ([]string, error),
	dial func(ctx context.Context, network, addr string) (net.Conn, error)) error {
	if src.Kind == sources.VCenter {
		return checkVCenter(ctx, src.Address, lookup, dial)
	}
	u, err := url.Parse(src.Address)
	if err != nil || u.Hostname() == "" {
		return help.Errorf("source-name-unresolvable", src.Name, "it is not an address")
	}
	host, port := u.Hostname(), u.Port()
	switch {
	case port != "":
	case u.Scheme == "http":
		port = "80"
	default:
		port = "443"
	}
	if _, err := lookup(ctx, host); err != nil {
		return help.Errorf("source-name-unresolvable", host, err)
	}
	addr := net.JoinHostPort(host, port)
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return help.Errorf("source-connect-failed", addr, err)
	}
	return conn.Close()
}
