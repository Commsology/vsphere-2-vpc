package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
)

// Limits on what the worker reads back from a guest, whose disk is not trusted.
const (
	maxGuestFile  = 1 << 20  // one network file
	maxGuestTotal = 16 << 20 // all of them
	maxGuestFiles = 500
)

// ErrGuestNetLimit means the guest's network files are over the limits above. The move goes on without the rewrite.
var ErrGuestNetLimit = errors.New("the guest's network files are larger or more numerous than the limit")

// GuestFix is what FixGuest does to a converted Linux guest.
type GuestFix struct {
	ResetRegistration string // sles, or empty (spec 5.7)
	Root              string // the guest's chosen root (ChooseRoot), or empty when it has one root
	Net               guestnet.Result
	BareMetal         bool // the physical-server fixes of spec 3.7: ttyS1, GRUB menu on serial, fallback loader, network by name
	// Driver is the network card driver step of a bare metal move (spec 3.7), or nil when the guest's kernel has the driver.
	Driver *DriverInstall
}

// ReadGuestNet reads the converted boot volume's network files and the MAC address strings under /etc, with one
// read-only libguestfs launch. Nothing is written to the volume. root is the guest's chosen root (ChooseRoot) or empty.
func (s *Session) ReadGuestNet(ctx context.Context, bootDev, root string) (guestnet.Guest, error) {
	if _, err := RootArgs(root); err != nil {
		return guestnet.Guest{}, fmt.Errorf("could not read the guest's network settings: %w", err)
	}
	sel, err := scripts.ReadFile("scripts/guest-net-select.sh")
	if err != nil {
		return guestnet.Guest{}, err
	}
	out, err := s.run(ctx, "guest-net-read.sh", map[string]string{
		"BOOT_DEV": "/dev/" + bootDev, "SELECT_SCRIPT": string(sel), "PROBES": strings.Join(guestnet.CloudInitProbes, " "),
		"MASKS": strings.Join(guestnet.CloudInitMaskPaths, " "), "ROOT": root,
	})
	if err != nil {
		return guestnet.Guest{}, fmt.Errorf("could not read the guest's network settings: %w", err)
	}
	g, err := parseGuestNet(out)
	if err != nil {
		return guestnet.Guest{}, fmt.Errorf("could not read the guest's network settings: %w", err)
	}
	return g, nil
}

func parseGuestNet(out string) (guestnet.Guest, error) {
	var g guestnet.Guest
	lines := strings.Split(out, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		switch {
		case l == "cloud-init true":
			g.CloudInitInstalled = true
		case strings.HasPrefix(l, "link "):
			f := strings.Fields(l)
			if len(f) != 3 {
				return g, fmt.Errorf("unexpected line %q", l)
			}
			if f[2] == "true" {
				g.Links = append(g.Links, f[1])
			}
		case strings.HasPrefix(l, "masked "):
			g.Masked = append(g.Masked, strings.TrimPrefix(l, "masked "))
		case strings.HasPrefix(l, "mac "):
			f := strings.Fields(l)
			if len(f) < 3 {
				return g, fmt.Errorf("unexpected line %q", l)
			}
			g.Refs = append(g.Refs, guestnet.MACRef{Path: strings.Join(f[1:len(f)-1], " "), MAC: strings.ToLower(f[len(f)-1])})
		case l == "files":
			if i+1 < len(lines) {
				files, err := untarGuestFiles(strings.TrimSpace(lines[i+1]))
				if err != nil {
					return g, err
				}
				g.Files = files
			}
			return g, nil
		}
	}
	return g, fmt.Errorf("the worker's output has no files line: %q", out)
}

func untarGuestFiles(b64 string) ([]guestnet.File, error) {
	if b64 == "" {
		return nil, nil
	}
	if len(b64) > maxGuestTotal*2 {
		return nil, fmt.Errorf("%w: more than %d MiB of network files", ErrGuestNetLimit, maxGuestTotal>>20)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("the network files are not valid base64: %w", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("the network files are not a gzip file: %w", err)
	}
	tr := tar.NewReader(gz)
	var files []guestnet.File
	total := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, fmt.Errorf("the network files are not a tar file: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		p := "/" + strings.TrimPrefix(h.Name, "/")
		if !safeGuestPath(p) {
			return nil, fmt.Errorf("the worker returned an unexpected path %q", p)
		}
		if len(files) >= maxGuestFiles {
			return nil, fmt.Errorf("%w: more than %d files", ErrGuestNetLimit, maxGuestFiles)
		}
		if h.Size > maxGuestFile {
			return nil, fmt.Errorf("%w: %s is larger than %d MiB", ErrGuestNetLimit, p, maxGuestFile>>20)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxGuestFile+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxGuestFile {
			return nil, fmt.Errorf("%w: %s is larger than %d MiB", ErrGuestNetLimit, p, maxGuestFile>>20)
		}
		if total += len(data); total > maxGuestTotal {
			return nil, fmt.Errorf("%w: more than %d MiB of network files", ErrGuestNetLimit, maxGuestTotal>>20)
		}
		files = append(files, guestnet.File{Path: p, Mode: h.Mode & 0o7777, Data: data})
	}
}

// A path is a file under /etc or the backup folder. Spaces are allowed (NetworkManager names a keyfile
// "System eth0.nmconnection"); quotes, control characters and newlines are not. No component may be empty, "." or
// "..", so a path never names a folder and virt-customize --delete, which is recursive, only reaches a file.
var safePathRE = regexp.MustCompile(`^/(etc|var/lib/v2v/net-backup)/[A-Za-z0-9._ /-]+$`)

func safeGuestPath(p string) bool {
	if !safePathRE.MatchString(p) {
		return false
	}
	for _, c := range strings.Split(p[1:], "/") {
		if c == "" || c == "." || c == ".." || strings.TrimSpace(c) != c {
			return false
		}
	}
	return true
}

// netEnv checks every path and returns NET_TAR and NET_REMOVE for fix-guest.sh. Both are empty when there is
// nothing to write or remove.
func netEnv(r guestnet.Result) (netTar, netRemove string, err error) {
	files := append(append([]guestnet.File{}, r.Write...), r.Backup...)
	for _, f := range files {
		if !safeGuestPath(f.Path) {
			return "", "", fmt.Errorf("refusing to write %q: only files under /etc and %s with plain names are written", f.Path, guestnet.BackupDir)
		}
	}
	for _, p := range r.Remove {
		if !safeGuestPath(p) {
			return "", "", fmt.Errorf("refusing to remove %q: only files under /etc and %s with plain names are removed", p, guestnet.BackupDir)
		}
	}
	netRemove = strings.Join(r.Remove, "\n")
	if len(files) == 0 {
		return "", netRemove, nil
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		h := &tar.Header{Name: strings.TrimPrefix(f.Path, "/"), Mode: f.Mode, Size: int64(len(f.Data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			return "", "", err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return "", "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", "", err
	}
	if err := gz.Close(); err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), netRemove, nil
}
