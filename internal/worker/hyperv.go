package worker

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// HyperVDisk is one disk of a Hyper-V VM and the worker device its volume is.
type HyperVDisk struct {
	// Device is the device name without /dev, such as vdb.
	Device string
	// Format is vhdx, or vpc for a VHD.
	Format string
	// Path is the disk file below the share, with forward slashes.
	Path string
}

// HyperVFetch is what the worker is asked to read: the host's SMB share, the login that reads it, and the disks.
type HyperVFetch struct {
	// ShareHost and ShareName make the share //ShareHost/ShareName; Path of each disk includes any folder below it.
	ShareHost, ShareName string
	// Username is the login, DOMAIN\user or a plain name; Password is its password. Both travel on standard input only.
	Username, Password string
	// NoEncryption mounts the share without SMB encryption. The default is encrypted.
	NoEncryption bool
	// KrbRealm and KrbConf, both set or both empty, make the mount use Kerberos: the realm in capitals and the text of a
	// krb5.conf (hyperv.Krb5Conf). Username is then the plain account name, and the share is mounted with signed Kerberos
	// (sec=krb5i) from a ticket the script gets with the password. Both are sent on standard input.
	KrbRealm, KrbConf string
	// HostAddr is the IP address the worker pins ShareHost to in /etc/hosts for a Kerberos fetch, because Kerberos needs the
	// name and the VPC's resolver may not know it. Empty sends no pin: the name must then resolve on the worker. It is only
	// for a Kerberos fetch.
	HostAddr string
	// Disks are the VM's disks in the order they are written, boot disk first.
	Disks []HyperVDisk
	// WholeDrive says each target is a bare metal drive that holds the stock image's data, so every byte up to the disk's
	// size is written, zeros too (qemu-img convert -S 0). A volume is new and zero, so it is written sparse.
	WholeDrive bool
}

var (
	hvHostRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	hvShareRE = regexp.MustCompile(`^[A-Za-z0-9$][A-Za-z0-9$ ._-]{0,79}$`)
	hvRealmRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
)

// CheckHyperVPath says whether the worker accepts a disk path below the share: relative, with no . or .. part, no
// control character, quote or backslash.
func CheckHyperVPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\"\\") ||
		strings.ContainsFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// check refuses a request the worker's scripts would refuse, before anything is sent. No error shows the password.
func (f HyperVFetch) check() error {
	if !hvHostRE.MatchString(f.ShareHost) || !hvShareRE.MatchString(f.ShareName) {
		return fmt.Errorf("the SMB share //%s/%s is not one the worker accepts", f.ShareHost, f.ShareName)
	}
	for what, v := range map[string]string{"user name": f.Username, "password": f.Password} {
		if v == "" || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("the Hyper-V %s is empty or holds a control character, which the worker does not accept", what)
		}
	}
	if err := f.checkKerberos(); err != nil {
		return err
	}
	if f.HostAddr != "" && (f.KrbRealm == "" || net.ParseIP(f.HostAddr) == nil) {
		return fmt.Errorf("the host address of the Hyper-V fetch is not one the worker accepts")
	}
	if len(f.Disks) == 0 {
		return fmt.Errorf("the Hyper-V fetch names no disks")
	}
	for _, d := range f.Disks {
		if !deviceRE.MatchString(d.Device) {
			return fmt.Errorf("unsafe device name %q", d.Device)
		}
		if d.Format != "vhdx" && d.Format != "vpc" {
			return fmt.Errorf("the disk format %q is not one the worker reads", d.Format)
		}
		if !CheckHyperVPath(d.Path) {
			return fmt.Errorf("the disk path %q is not one the worker accepts", d.Path)
		}
	}
	return nil
}

// checkKerberos refuses Kerberos settings the worker's script would refuse: a realm without settings or the reverse, a
// realm that is not a domain name, settings with a control character other than a line end, and a user name that holds a
// realm or a domain.
func (f HyperVFetch) checkKerberos() error {
	if f.KrbRealm == "" && f.KrbConf == "" {
		return nil
	}
	if f.KrbRealm == "" || f.KrbConf == "" || !hvRealmRE.MatchString(f.KrbRealm) || strings.ContainsAny(f.Username, `@\`) ||
		strings.ContainsFunc(f.KrbConf, func(r rune) bool { return (r < 0x20 && r != '\n') || r == 0x7f }) {
		return fmt.Errorf("the Kerberos settings of the Hyper-V fetch are not ones the worker accepts")
	}
	return nil
}

// StartHyperVFetch starts the detached fetch on the worker: the share is mounted read-only and each disk is written onto
// its target volume. The share, the login and the disk paths go on standard input, each as base64; the script text,
// which is part of the command line, holds no secret. A share the worker could not mount is a refusal that says so.
func (s *Session) StartHyperVFetch(ctx context.Context, f HyperVFetch) error {
	if err := f.check(); err != nil {
		return err
	}
	body, err := fetchScript("hyperv-fetch.sh")
	if err != nil {
		return err
	}
	enc := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	var in strings.Builder
	in.WriteString("SHARE " + enc("//"+f.ShareHost+"/"+f.ShareName) + "\n")
	in.WriteString("USER " + enc(f.Username) + "\n")
	in.WriteString("PASS " + enc(f.Password) + "\n")
	if f.KrbRealm != "" {
		in.WriteString("KRBREALM " + enc(f.KrbRealm) + "\n")
		in.WriteString("KRBCONF " + enc(f.KrbConf) + "\n")
		if f.HostAddr != "" {
			in.WriteString("HOSTADDR " + enc(f.HostAddr) + "\n")
		}
	}
	devs := make([]string, len(f.Disks))
	for i, d := range f.Disks {
		devs[i] = d.Device
		in.WriteString("DISK " + d.Device + " " + d.Format + " " + enc(d.Path) + "\n")
	}
	noEnc := "0"
	if f.NoEncryption {
		noEnc = "1"
	}
	wholeDrive := ""
	if f.WholeDrive {
		wholeDrive = "1"
	}
	env := envHeader(map[string]string{"TARGET_DEVS": strings.Join(devs, " "), "NO_ENCRYPTION": noEnc, "WHOLE_DRIVE": wholeDrive})
	if _, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(in.String())); err != nil {
		if _, after, ok := strings.Cut(err.Error(), "the SMB share could not be mounted: "); ok {
			return help.Errorf("hyperv-share-mount-failed", strings.TrimSpace(after))
		}
		return fmt.Errorf("could not start the Hyper-V fetch: %w", err)
	}
	return nil
}

// HyperVStatus is how far the fetch got. It has the fields of an OVA fetch's status; only the meaning of the exit code
// differs.
type HyperVStatus struct{ OVAStatus }

// Err is nil until the fetch is done and succeeded. The worker's exit code says what failed: 3 the share could not be
// mounted, 5 a disk file that cannot be read, 6 writing a disk, 7 a disk larger than its volume, 8 a fetch that stopped
// without finishing, 9 an image that reaches outside its file, 10 reading a disk from the share while copying it.
func (c HyperVStatus) Err() error {
	if !c.Done || c.ExitCode == 0 {
		return nil
	}
	switch c.ExitCode {
	case 3:
		return help.Errorf("hyperv-share-mount-failed", c.Tail)
	case 5:
		return help.Errorf("hyperv-disk-file-missing", c.Tail)
	case 6:
		return help.Errorf("hyperv-disk-write-failed", c.Tail)
	case 10:
		return help.Errorf("hyperv-disk-read-failed", c.Tail)
	case 7:
		return help.Errorf("hyperv-disk-too-large", lastLineOf(c.Tail))
	case 8:
		return help.Errorf("hyperv-fetch-stopped", c.Tail)
	case 9:
		return help.Errorf("hyperv-disk-image-unsafe", strings.TrimPrefix(lastLineOf(c.Tail), "the disk image is not one the worker will take: "))
	}
	return help.Errorf("hyperv-fetch-failed", c.ExitCode, c.Tail)
}

func lastLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// HyperVStatus reads the state of the detached fetch. It works from any Session on the same worker.
func (s *Session) HyperVStatus(ctx context.Context) (HyperVStatus, error) {
	st, err := s.fetchStatus(ctx, "hyperv-status.sh", "Hyper-V")
	return HyperVStatus{st}, err
}

// RemoveHyperVFetch stops a fetch that is still running, removes the credentials file and unmounts the share. It is safe
// to run on a worker that has none.
func (s *Session) RemoveHyperVFetch(ctx context.Context) error {
	if _, err := s.run(ctx, "hyperv-cleanup.sh", nil); err != nil {
		return fmt.Errorf("could not remove the Hyper-V share's mount and credentials: %w", err)
	}
	return nil
}
