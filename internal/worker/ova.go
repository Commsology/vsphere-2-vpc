package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classiccopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ova"
)

// OVADisk is one disk of the OVA and the worker device its volume is: the member of the tar file to write, and where.
type OVADisk struct {
	// Device is the device name without /dev, such as vdb.
	Device string
	// File is the tar member that holds the disk, the OVF's file name for it.
	File string
}

// OVAFetch is what the worker is asked to fetch.
type OVAFetch struct {
	// URL is the https address of the OVA. Its query holds a signature, so it travels on standard input only.
	URL string
	// SHA256 is the checksum the download must have; empty means none is checked.
	SHA256 string
	// TotalBytes is the size of the OVA file, for progress; 0 when it is not known.
	TotalBytes int64
	// IP is the address the control side checked for the URL's host; the download connects to it and to nothing else.
	// An address literal is its own checked address.
	IP string
	// ScratchBytes is the size of the scratch volume, which the worker finds by it.
	ScratchBytes int64
	// Disks are the OVA's disks in the order they are written, boot disk first.
	Disks []OVADisk
	// WholeDrive says each target is a bare metal drive that holds the stock image's data, so every byte up to the disk's
	// size is written, zeros too (qemu-img convert -S 0). A volume is new and zero, so it is written sparse.
	WholeDrive bool
}

var (
	ovaFileRE   = regexp.MustCompile(`^[A-Za-z0-9_+][A-Za-z0-9._+ -]{0,254}$`)
	ovaSHA256RE = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// CheckOVAFileName says whether the worker accepts a disk file name from an OVA: a plain name, not a path, with no
// leading dot or dash.
func CheckOVAFileName(name string) bool { return ovaFileRE.MatchString(name) }

// check refuses a request the worker's scripts would refuse, before anything is sent. No error shows the query.
func (f OVAFetch) check() error {
	u, err := url.Parse(f.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.ContainsAny(f.URL, " \t\r\n\"\\") ||
		strings.ContainsFunc(f.URL, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("the OVA address %s is not one the worker accepts: it must be an https address with no spaces or quotes", safeAddress(u))
	}
	if net.ParseIP(f.IP) == nil {
		return fmt.Errorf("the checked address %q is not an IP address", f.IP)
	}
	if _, ok := ova.NormaliseHost(u.Hostname()); !ok {
		return help.Errorf("ova-url-refused", safeAddress(u))
	}
	if f.SHA256 != "" && !ovaSHA256RE.MatchString(f.SHA256) {
		return fmt.Errorf("the OVA checksum is not 64 hexadecimal characters")
	}
	if len(f.Disks) == 0 {
		return fmt.Errorf("the OVA fetch names no disks")
	}
	for _, d := range f.Disks {
		if !deviceRE.MatchString(d.Device) {
			return fmt.Errorf("unsafe device name %q", d.Device)
		}
		if !CheckOVAFileName(d.File) {
			return help.Errorf("ova-disk-name-unsafe", d.File)
		}
	}
	return nil
}

func safeAddress(u *url.URL) string {
	if u == nil || u.Host == "" {
		return "(an unreadable address)"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// StartOVAFetch starts the detached fetch on the worker: the OVA is downloaded to the scratch volume, checked, and each
// disk is written onto its target volume. The address and the file names go on standard input; the script text, which
// is part of the command line, holds no secret.
func (s *Session) StartOVAFetch(ctx context.Context, f OVAFetch) error {
	if err := f.check(); err != nil {
		return err
	}
	body, err := fetchScript("ova-fetch.sh")
	if err != nil {
		return err
	}
	var in strings.Builder
	in.WriteString("URL " + f.URL + "\n")
	u, _ := url.Parse(f.URL)
	host, _ := ova.NormaliseHost(u.Hostname())
	port := u.Port()
	if port == "" {
		port = "443"
	}
	in.WriteString("RESOLVE " + host + " " + port + " " + f.IP + "\n")
	devs := make([]string, len(f.Disks))
	for i, d := range f.Disks {
		devs[i] = d.Device
		in.WriteString("DISK " + d.Device + " " + base64.StdEncoding.EncodeToString([]byte(d.File)) + "\n")
	}
	wholeDrive := ""
	if f.WholeDrive {
		wholeDrive = "1"
	}
	env := envHeader(map[string]string{"SHA256": f.SHA256, "TOTAL_BYTES": strconv.FormatInt(f.TotalBytes, 10),
		"SCRATCH_BYTES": strconv.FormatInt(f.ScratchBytes, 10), "TARGET_DEVS": strings.Join(devs, " "), "WHOLE_DRIVE": wholeDrive})
	if _, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(in.String())); err != nil {
		return fmt.Errorf("could not start the OVA fetch: %w", err)
	}
	return nil
}

// OVADiskDone is a disk the fetch has written.
type OVADiskDone struct {
	Device string
	Bytes  int64
}

// OVAStatus is how far the fetch got.
type OVAStatus struct {
	Done     bool
	ExitCode int
	// Phase is download, verify, write or done; Bytes of Total is the progress of that phase (of the writing, the bytes
	// of the target volumes written so far).
	Phase        string
	Bytes, Total int64
	Disks        []OVADiskDone
	// Cleared is each disk whose volume had what lay after the written bytes zeroed; Bytes is how much was zeroed.
	Cleared []OVADiskDone
	// Reports is what a Classic fetch decided and did for each disk (the used-block list, or why the disk is read whole),
	// in disk order. The other fetches have none.
	Reports []classiccopy.DiskReport
	// Tail is the last lines of the worker's log.
	Tail string
}

var (
	sumMismatchRE = regexp.MustCompile(`sha256 mismatch: want (\S*) got (\S*)`)
	noDiskRE      = regexp.MustCompile(`the OVA holds no disk file named (.+)`)
)

// Err is nil until the fetch is done and succeeded. The worker's exit code says what failed: 3 the checksum, 4 the
// download, 5 a disk file in the OVA, 6 writing a disk, 8 a fetch that stopped without finishing, 9 a member or image that
// reaches outside itself, 10 a download that curl made to an address other than the checked one.
func (c OVAStatus) Err() error {
	if !c.Done || c.ExitCode == 0 {
		return nil
	}
	switch c.ExitCode {
	case 3:
		if m := sumMismatchRE.FindStringSubmatch(c.Tail); m != nil {
			return help.Errorf("ova-checksum-mismatch", m[1], m[2])
		}
		return help.Errorf("ova-checksum-mismatch", "(unreadable)", "(unreadable)")
	case 4:
		return help.Errorf("ova-download-failed", c.Tail)
	case 5:
		if m := noDiskRE.FindStringSubmatch(c.Tail); m != nil {
			return help.Errorf("ova-disk-missing", strings.TrimSpace(m[1]))
		}
		return help.Errorf("ova-disk-unreadable", c.Tail)
	case 6:
		return help.Errorf("ova-disk-write-failed", c.Tail)
	case 8:
		return help.Errorf("ova-fetch-stopped", c.Tail)
	case 9:
		return help.Errorf("ova-member-unsafe", lastLine(c.Tail))
	case 10:
		return help.Errorf("ova-fetch-address-changed", c.Tail)
	}
	return help.Errorf("ova-fetch-failed", c.ExitCode, c.Tail)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimPrefix(s, "the OVA holds a member the worker will not take: ")
}

// OVAStatus reads the state of the detached fetch. It works from any Session on the same worker.
func (s *Session) OVAStatus(ctx context.Context) (OVAStatus, error) {
	return s.fetchStatus(ctx, "ova-status.sh", "OVA")
}

// fetchStatus runs a status script of a detached fetch and reads its answer; what names the fetch in an error.
func (s *Session) fetchStatus(ctx context.Context, script, what string) (OVAStatus, error) {
	out, err := s.run(ctx, script, nil)
	if err != nil {
		return OVAStatus{}, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var st OVAStatus
	switch first := strings.TrimSpace(lines[0]); {
	case first == "running":
	case strings.HasPrefix(first, "exit "):
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(first, "exit ")))
		if err != nil {
			return st, fmt.Errorf("unreadable %s fetch status %q", what, first)
		}
		st.Done, st.ExitCode = true, n
	default:
		return st, fmt.Errorf("unreadable %s fetch status %q", what, first)
	}
	var tail []string
	for _, l := range lines[1:] {
		switch {
		case strings.HasPrefix(l, "progress "):
			f := strings.Fields(strings.TrimPrefix(l, "progress "))
			if len(f) == 3 {
				st.Phase = f[0]
				st.Bytes, _ = strconv.ParseInt(f[1], 10, 64)
				st.Total, _ = strconv.ParseInt(f[2], 10, 64)
			}
		case strings.HasPrefix(l, "disk "):
			f := strings.Fields(strings.TrimPrefix(l, "disk "))
			if len(f) == 2 {
				b, _ := strconv.ParseInt(f[1], 10, 64)
				st.Disks = append(st.Disks, OVADiskDone{Device: f[0], Bytes: b})
			}
		case strings.HasPrefix(l, "cleared "):
			f := strings.Fields(strings.TrimPrefix(l, "cleared "))
			if len(f) == 2 {
				b, _ := strconv.ParseInt(f[1], 10, 64)
				st.Cleared = append(st.Cleared, OVADiskDone{Device: f[0], Bytes: b})
			}
		case strings.HasPrefix(l, "report "):
			var rep classiccopy.DiskReport
			if json.Unmarshal([]byte(strings.TrimPrefix(l, "report ")), &rep) == nil {
				st.Reports = append(st.Reports, rep)
			}
		case strings.HasPrefix(l, "log "):
			tail = append(tail, strings.TrimPrefix(l, "log "))
		}
	}
	st.Tail = strings.Join(tail, "\n")
	return st, nil
}

// RemoveOVAScratch stops a fetch that is still running and removes the downloaded OVA, the extracted disks and the
// folder that holds the address. It is safe to run on a worker that has none.
func (s *Session) RemoveOVAScratch(ctx context.Context) error {
	if _, err := s.run(ctx, "ova-cleanup.sh", nil); err != nil {
		return fmt.Errorf("could not remove the OVA's scratch files: %w", err)
	}
	return nil
}
