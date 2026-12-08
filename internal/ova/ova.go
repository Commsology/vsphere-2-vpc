// Package ova reads the descriptor of an OVA file held at an HTTPS URL: the tar headers and the .ovf member, by HTTP
// range requests, without downloading the disks (plan 2026-11-27-ova-source, Task 1).
//
// The URL's query string is a secret: a pre-signed object storage URL carries its signature there. Nothing in this
// package puts the query in an error; SafeURL is how every other package names a URL.
package ova

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	blockSize = 512
	// maxOVFBytes is the largest .ovf member read. A real descriptor is a few kilobytes.
	maxOVFBytes = 8 << 20
	// maxEntries is how many tar entries are walked, one request each, looking for the .ovf member. A real OVA has it
	// first.
	maxEntries = 16
)

// Disk is one disk of the OVA: the tar member that holds it and its sizes.
type Disk struct {
	// File is the name of the tar member (the OVF's File href).
	File string
	// CapacityBytes is the size the disk has as a virtual disk (the OVF's Disk capacity).
	CapacityBytes int64
	// FileSizeBytes is the size of the member, as the OVF's References say; 0 when they do not.
	FileSizeBytes int64
}

// Descriptor is what an OVA says about its machine.
type Descriptor struct {
	Disks []Disk
	// Firmware is "bios" or "efi".
	Firmware string
	// OSType is the OVF's vmw:osType, a vCenter guest id such as ubuntu64Guest; OSDescription is its Description.
	OSType, OSDescription string
	CPUs, MemoryMB, NICs  int
	// TotalFileBytes is the size of the whole OVA file.
	TotalFileBytes int64
	// FinalURL is the address the descriptor was read from after redirects, when that is not the address given. The
	// worker follows no redirect, so a plan names this one.
	FinalURL string
}

// LargestDiskFileBytes is the size of the largest disk file the descriptor gives; 0 when it gives none.
func (d Descriptor) LargestDiskFileBytes() int64 {
	var largest int64
	for _, dk := range d.Disks {
		if dk.FileSizeBytes > largest {
			largest = dk.FileSizeBytes
		}
	}
	return largest
}

// ScratchNeededBytes is the scratch space the worker needs for an OVA: the downloaded file, and beside it the disk file
// being written (each is taken out of the OVA, written, and removed in turn), and 10 per cent more.
func ScratchNeededBytes(totalFileBytes, largestDiskFileBytes int64) int64 {
	return (totalFileBytes + largestDiskFileBytes) * 11 / 10
}

// ScratchNeededGB is ScratchNeededBytes in GB, rounded up to a multiple of 10.
func ScratchNeededGB(totalFileBytes, largestDiskFileBytes int64) int {
	gb := (ScratchNeededBytes(totalFileBytes, largestDiskFileBytes) + (1 << 30) - 1) >> 30
	return int((gb + 9) / 10 * 10)
}

// OverScratch is the refusal of an OVA that does not fit the scratch space: it names the size needed and how to raise it.
func OverScratch(safeURL string, totalFileBytes, largestDiskFileBytes, haveBytes int64) error {
	return help.Errorf("plan-ova-over-scratch", safeURL, GiB(totalFileBytes), GiB(largestDiskFileBytes),
		GiB(ScratchNeededBytes(totalFileBytes, largestDiskFileBytes)), GiB(haveBytes), ScratchNeededGB(totalFileBytes, largestDiskFileBytes))
}

// SafeURL is the URL without its query, fragment or credentials, which is the only form of it that is shown to a person
// or written to a log or a record. A URL that cannot be read is not echoed.
func SafeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(an unreadable URL)"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
}

// CarriesCredentials is true for an address with a user name or password before the host, or a fragment: the tool takes
// no secret from either, because a pre-signed address keeps its signature in the query.
func CarriesCredentials(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.User != nil || strings.Contains(raw, "#"))
}

const (
	// describeTimeout bounds the whole reading of a descriptor, all its requests together.
	describeTimeout = 60 * time.Second
	maxRedirects    = 3
)

var (
	errBlockedAddress = errors.New("the address is not one the tool reads an OVA from")
	errBadRedirect    = errors.New("the server redirected to an address the tool does not follow")
	errNotResolved    = errors.New("the name does not resolve")
)

// blockedIP is an address the OVA reader refuses to connect to: loopback, link-local (which holds the metadata
// address 169.254.169.254), unspecified, multicast and IPv6 unique-local. Private RFC 1918 addresses are allowed,
// because an OVA is often served by an internal web server.
func blockedIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	return len(ip) == net.IPv6len && ip[0]&0xfe == 0xfc // fc00::/7, the IPv6 unique-local range
}

// NewClient is the HTTP client that reads an OVA from a URL a user gave: its own client with a timeout, no proxy, and a
// dialer that checks every address after DNS has answered, including the address of every redirect, and refuses the
// ones blockedIP names.
func NewClient() *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return errBlockedAddress
		}
		if ip := net.ParseIP(host); ip == nil || blockedIP(ip) {
			return errBlockedAddress
		}
		return nil
	}}
	return &http.Client{Timeout: describeTimeout, Transport: &http.Transport{Proxy: nil, DialContext: dialer.DialContext,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second}}
}

// Describe reads the OVA's descriptor. It asks only for the tar headers and the .ovf member, with HTTP range requests,
// and refuses a server that does not honour them. A scratchLimitBytes above zero refuses an OVA larger than it.
func Describe(ctx context.Context, client *http.Client, rawURL string, scratchLimitBytes int64) (Descriptor, error) {
	if u, err := url.Parse(rawURL); err != nil || u.Scheme != "https" || u.Host == "" || CarriesCredentials(rawURL) {
		return Descriptor{}, help.Errorf("ova-url-refused", SafeURL(rawURL))
	}
	if client == nil {
		client = NewClient()
	}
	ctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()
	// a copy, so that the redirect rule holds for any client
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects || req.URL.Scheme != "https" {
			return errBadRedirect
		}
		return nil
	}
	r := &ranger{ctx: ctx, client: &c, url: rawURL}
	ovfBytes, members, err := r.findOVF()
	if err != nil {
		return Descriptor{}, err
	}
	d, err := parseOVF(ovfBytes)
	if err != nil {
		return Descriptor{}, err
	}
	// the sizes that size the scratch space come from the tar headers, which the server of the file cannot choose
	// separately from the file. The descriptor's own File sizes are not used and not compared: govc export.ovf writes
	// values that differ from the archive.
	for i, dk := range d.Disks {
		size, ok := members[dk.File]
		if !ok {
			return Descriptor{}, help.Errorf("ova-size-mismatch", SafeURL(rawURL), fmt.Sprintf("the descriptor names disk file %s, which is not among the first %d members of the OVA", dk.File, maxEntries))
		}
		d.Disks[i].FileSizeBytes = size
	}
	d.TotalFileBytes = r.total
	if r.final != "" && r.final != rawURL {
		d.FinalURL = r.final
	}
	if scratchLimitBytes > 0 && ScratchNeededBytes(d.TotalFileBytes, d.LargestDiskFileBytes()) > scratchLimitBytes {
		return Descriptor{}, OverScratch(SafeURL(rawURL), d.TotalFileBytes, d.LargestDiskFileBytes(), scratchLimitBytes)
	}
	return d, nil
}

// GiB writes a size in gibibytes for a message, to one decimal place.
func GiB(b int64) string { return strconv.FormatFloat(float64(b)/float64(1<<30), 'f', 1, 64) + " GiB" }

// ranger reads parts of the file at a URL.
type ranger struct {
	final  string // the address the last answer came from, after redirects
	ctx    context.Context
	client *http.Client
	url    string
	total  int64
}

// fetch returns exactly the n bytes at off, or fewer when the file ends first.
func (r *ranger) fetch(off, n int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, help.Errorf("ova-unreachable", SafeURL(r.url), errors.New("the URL is not valid"))
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	resp, err := r.client.Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddress) || errors.Is(err, errBadRedirect) {
			return nil, help.Errorf("ova-url-refused", SafeURL(r.url))
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the url.Error text holds the whole URL, query included
		}
		return nil, help.Errorf("ova-unreachable", SafeURL(r.url), err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		return nil, help.Errorf("ova-range-unsupported", SafeURL(r.url))
	case http.StatusRequestedRangeNotSatisfiable:
		return nil, nil
	default:
		return nil, help.Errorf("ova-unreachable", SafeURL(r.url), fmt.Errorf("the server answered %s", resp.Status))
	}
	if resp.Request != nil && resp.Request.URL != nil {
		r.final = resp.Request.URL.String()
	}
	if _, after, ok := strings.Cut(resp.Header.Get("Content-Range"), "/"); ok {
		if total, err := strconv.ParseInt(after, 10, 64); err == nil {
			r.total = total
		}
	}
	if r.total == 0 {
		return nil, help.Errorf("ova-range-unsupported", SafeURL(r.url))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, n))
	if err != nil {
		return nil, help.Errorf("ova-unreachable", SafeURL(r.url), errors.New("the answer ended early"))
	}
	return b, nil
}

// findOVF walks the tar headers, one 512-byte block at a time, and returns the content of the first .ovf member and the
// size of every member whose header it read. The disk members' content is never requested.
func (r *ranger) findOVF() ([]byte, map[string]int64, error) {
	off := int64(0)
	var ovfBytes []byte
	members := map[string]int64{}
	for i := 0; i < maxEntries; i++ {
		buf, err := r.fetch(off, blockSize)
		if err != nil {
			return nil, nil, err
		}
		if i == 0 && len(buf) < blockSize {
			return nil, nil, help.Errorf("ova-not-tar", SafeURL(r.url))
		}
		if len(buf) < blockSize || allZero(buf) || off >= r.total {
			break
		}
		// a GNU long name or a pax header carries its data in the blocks after it; read them with the header they apply to
		for isExtension(buf[len(buf)-blockSize:]) {
			size, ok := octal(buf[len(buf)-blockSize+124 : len(buf)-blockSize+136])
			if !ok || size > 1<<20 {
				return nil, nil, help.Errorf("ova-not-tar", SafeURL(r.url))
			}
			more, err := r.fetch(off+int64(len(buf)), roundUp(size)+blockSize)
			if err != nil {
				return nil, nil, err
			}
			if int64(len(more)) < roundUp(size)+blockSize {
				return nil, nil, help.Errorf("ova-not-tar", SafeURL(r.url))
			}
			buf = append(buf, more...)
		}
		hdr, err := tar.NewReader(bytes.NewReader(buf)).Next()
		if err != nil {
			if ovfBytes != nil {
				break // the rest is not read; a disk the descriptor names that was not seen is refused by the caller
			}
			if i == 0 {
				return nil, nil, help.Errorf("ova-not-tar", SafeURL(r.url))
			}
			return nil, nil, help.Errorf("ova-no-ovf", SafeURL(r.url))
		}
		dataOff := off + int64(len(buf))
		if hdr.Typeflag == tar.TypeReg {
			members[hdr.Name] = hdr.Size
		}
		if ovfBytes == nil && hdr.Typeflag == tar.TypeReg && strings.HasSuffix(strings.ToLower(hdr.Name), ".ovf") {
			if hdr.Size > maxOVFBytes {
				return nil, nil, help.Errorf("ova-ovf-invalid", fmt.Errorf("the descriptor is %d bytes, more than the %d the tool reads", hdr.Size, maxOVFBytes))
			}
			b, err := r.fetch(dataOff, hdr.Size)
			if err != nil {
				return nil, nil, err
			}
			if int64(len(b)) < hdr.Size {
				return nil, nil, help.Errorf("ova-ovf-invalid", errors.New("the descriptor is cut short"))
			}
			ovfBytes = b
		}
		off = dataOff + roundUp(hdr.Size)
	}
	if ovfBytes == nil {
		return nil, nil, help.Errorf("ova-no-ovf", SafeURL(r.url))
	}
	return ovfBytes, members, nil
}

func roundUp(n int64) int64 { return (n + blockSize - 1) / blockSize * blockSize }

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// isExtension is true for a tar header that only carries data for the next one: a GNU long name or link, or a pax header.
func isExtension(block []byte) bool {
	switch block[156] {
	case 'L', 'K', 'x', 'g':
		return true
	}
	return false
}

func octal(field []byte) (int64, bool) {
	s := strings.Trim(string(field), "\x00 ")
	n, err := strconv.ParseInt(s, 8, 64)
	return n, err == nil
}
