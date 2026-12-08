package worker

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
)

// OCPVDisk is one disk of an OpenShift Virtualization VM's export and the worker device its volume is.
type OCPVDisk struct {
	// Device is the device name without /dev, such as vdb.
	Device string
	// Format is gzip or raw: how the export serves the disk image.
	Format string
	// URL is the https address that serves the disk image.
	URL string
}

// OCPVFetch is what the worker is asked to read: the export's token and certificate, the checked address, and the disks.
type OCPVFetch struct {
	// Token is the export's token. It travels on standard input only.
	Token string
	// CA is the PEM certificate of the export's route; empty means the worker's own certificates are used.
	CA string
	// IP is the address the control side checked for the export's host; the download connects to it and to nothing else.
	IP string
	// Disks are the VM's disks in the order they are written, boot disk first. All are on one host.
	Disks []OCPVDisk
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// host is the normalised host and the port of the disks' address, all of which must be on one host.
func (f OCPVFetch) host() (host, port string, err error) {
	for _, d := range f.Disks {
		u, perr := url.Parse(d.URL)
		if perr != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(d.URL, " \t\r\n\"\\") || hasControl(d.URL) {
			return "", "", fmt.Errorf("the export's disk address %s is not one the worker accepts: it must be an https address with no spaces or quotes", safeAddress(u))
		}
		h, ok := ova.NormaliseHost(u.Hostname())
		if !ok {
			return "", "", help.Errorf("ocpv-export-address-refused", safeAddress(u), "the host name is not a plain name or address")
		}
		p := u.Port()
		if p == "" {
			p = "443"
		}
		if host != "" && (h != host || p != port) {
			return "", "", fmt.Errorf("the export's disks are not all on one host")
		}
		host, port = h, p
	}
	return host, port, nil
}

// check refuses a request the worker's scripts would refuse, before anything is sent. No error shows the token.
func (f OCPVFetch) check() error {
	if f.Token == "" || hasControl(f.Token) || strings.ContainsAny(f.Token, " \t") {
		return fmt.Errorf("the export's token is empty or holds a space or control character, which the worker does not accept")
	}
	if net.ParseIP(f.IP) == nil {
		return fmt.Errorf("the checked address %q is not an IP address", f.IP)
	}
	if len(f.Disks) == 0 {
		return fmt.Errorf("the OpenShift fetch names no disks")
	}
	if f.CA != "" && (!strings.Contains(f.CA, "-----BEGIN CERTIFICATE-----") || strings.ContainsFunc(f.CA, func(r rune) bool { return (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f || r > 0x7e })) {
		return help.Errorf("ocpv-ca-unusable")
	}
	for _, d := range f.Disks {
		if !deviceRE.MatchString(d.Device) {
			return fmt.Errorf("unsafe device name %q", d.Device)
		}
		if d.Format != "gzip" && d.Format != "raw" {
			return fmt.Errorf("the disk format %q is not one the worker reads", d.Format)
		}
	}
	_, _, err := f.host()
	return err
}

// StartOCPVFetch starts the detached fetch on the worker: each disk is downloaded from the export and written onto its
// target volume as it arrives. The token, the certificate, the checked address and the disk addresses go on standard
// input, each value as base64 where it could hold a newline; the script text, which is part of the command line, holds no
// secret.
func (s *Session) StartOCPVFetch(ctx context.Context, f OCPVFetch) error {
	if err := f.check(); err != nil {
		return err
	}
	body, err := fetchScript("ocpv-fetch.sh")
	if err != nil {
		return err
	}
	host, port, _ := f.host()
	enc := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	var in strings.Builder
	in.WriteString("TOKEN " + enc(f.Token) + "\n")
	in.WriteString("RESOLVE " + host + " " + port + " " + f.IP + "\n")
	if f.CA != "" {
		in.WriteString("CA " + enc(f.CA) + "\n")
	}
	devs := make([]string, len(f.Disks))
	for i, d := range f.Disks {
		devs[i] = d.Device
		in.WriteString("DISK " + d.Device + " " + d.Format + " " + enc(d.URL) + "\n")
	}
	env := envHeader(map[string]string{"TARGET_DEVS": strings.Join(devs, " ")})
	if _, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(in.String())); err != nil {
		return fmt.Errorf("could not start the OpenShift fetch: %w", err)
	}
	return nil
}

// OCPVStatus is how far the fetch got. It has the fields of an OVA fetch's status; only the meaning of the exit code differs.
type OCPVStatus struct{ OVAStatus }

// Err is nil until the fetch is done and succeeded. The worker's exit code says what failed: 3 a worker whose /run is not
// memory-backed, 4 a download that failed, 5 an address the worker could not read, 6 writing a disk, 7 a disk image that
// does not fit its volume, 8 a fetch that stopped without finishing, 9 an image the worker will not take, 10 a connection
// to an address other than the checked one, 11 a gzip stream that could not be decompressed.
func (c OCPVStatus) Err() error {
	if !c.Done || c.ExitCode == 0 {
		return nil
	}
	switch c.ExitCode {
	case 4, 5:
		return help.Errorf("ocpv-download-failed", lastLineOf(c.Tail))
	case 6:
		return help.Errorf("ocpv-disk-write-failed", c.Tail)
	case 7:
		return help.Errorf("ocpv-disk-too-large", lastLineOf(c.Tail))
	case 8:
		return help.Errorf("ocpv-fetch-stopped", c.Tail)
	case 9:
		return help.Errorf("ocpv-disk-image-unsafe", strings.TrimPrefix(lastLineOf(c.Tail), "the exported disk is not one the worker will take: "))
	case 10:
		return help.Errorf("ocpv-wrong-address", lastLineOf(c.Tail))
	case 11:
		return help.Errorf("ocpv-disk-decompress-failed", lastLineOf(c.Tail))
	}
	return help.Errorf("ocpv-fetch-failed", c.ExitCode, c.Tail)
}

// OCPVStatus reads the state of the detached fetch. It works from any Session on the same worker.
func (s *Session) OCPVStatus(ctx context.Context) (OCPVStatus, error) {
	st, err := s.fetchStatus(ctx, "ocpv-status.sh", "OpenShift")
	return OCPVStatus{st}, err
}

// RemoveOCPVFetch stops a fetch that is still running and removes the export's token file and certificate. It is safe to
// run on a worker that has none.
func (s *Session) RemoveOCPVFetch(ctx context.Context) error {
	if _, err := s.run(ctx, "ocpv-cleanup.sh", nil); err != nil {
		return fmt.Errorf("could not remove the export's token file from the worker: %w", err)
	}
	return nil
}
