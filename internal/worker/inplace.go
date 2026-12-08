package worker

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// dirtyText is what virt-v2v prints when it refuses an NTFS volume that was not shut down cleanly (P-10.3).
const dirtyText = "not cleanly unmounted"

// noVirtioText is what virt-v2v prints when it installed no virtio drivers. It still exits 0, and the
// guest would not boot on VPC (P-10.3b), so the run counts as failed.
const noVirtioText = "does not have virtio drivers installed"

// StartInPlace starts virt-v2v-in-place in the background on the worker, converting the guest on
// the written volumes devs (boot volume first). root is the guest's chosen root (see ChooseRoot), or empty.
func (s *Session) StartInPlace(ctx context.Context, domain string, devs []string, windows bool, root string) error {
	// These values reach a root shell and the libvirt XML on the worker, so only plain names pass.
	if !domainRE.MatchString(domain) {
		return fmt.Errorf("unsafe domain name %q", domain)
	}
	for _, d := range devs {
		if !deviceRE.MatchString(d) {
			return fmt.Errorf("unsafe device name %q", d)
		}
	}
	rootArgs, err := RootArgs(root)
	if err != nil {
		return err
	}
	_, err = s.run(ctx, "inplace-start.sh", map[string]string{
		"NAME":       domain,
		"DOMAIN_XML": LibvirtXML(domain, devs),
		"V2V_ARGS":   strings.Join(append(InPlaceArgs(windows), rootArgs...), " "),
		"VIRTIO_WIN": virtioWinISO,
	})
	if err != nil {
		return fmt.Errorf("could not start the conversion: %w", err)
	}
	return nil
}

var (
	domainRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	deviceRE = regexp.MustCompile(`^[a-z]+[0-9]*$`)
)

// ConvertStatus is how far virt-v2v got.
type ConvertStatus struct {
	Done      bool
	ExitCode  int
	Tail      string // the last progress or error lines
	Dirty     bool   // virt-v2v refused an NTFS volume that was not cleanly unmounted
	NoVirtio  bool   // virt-v2v installed no virtio drivers
	Presented bool   // the run read a presented backup (Session.ConvertStatus), not the vSphere in-place path
}

// Err is nil until the run is done and succeeded. A dirty NTFS volume is the help code ntfs-dirty:
// the move falls back and the tool never clears the flag (D16). A run that installed no virtio drivers
// is convert-no-virtio, even when virt-v2v exited 0.
func (c ConvertStatus) Err() error {
	switch {
	case !c.Done:
		return nil
	case c.Dirty:
		return help.Errorf("ntfs-dirty")
	case c.NoVirtio:
		return help.Errorf("convert-no-virtio")
	case c.ExitCode == 0:
		return nil
	case c.Presented:
		return help.Errorf("virt-v2v-failed", c.ExitCode, c.Tail)
	}
	return fmt.Errorf("virt-v2v-in-place failed with exit %d: %s", c.ExitCode, c.Tail)
}

// InPlaceStatus reads the state of the detached virt-v2v-in-place run.
func (s *Session) InPlaceStatus(ctx context.Context) (ConvertStatus, error) {
	out, err := s.run(ctx, "inplace-status.sh", nil)
	if err != nil {
		return ConvertStatus{}, err
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(out), "\n")
	st := ConvertStatus{Tail: causeOrTail(strings.TrimSpace(rest)), Dirty: strings.Contains(rest, dirtyText), NoVirtio: strings.Contains(rest, noVirtioText)}
	if first == "running" {
		return st, nil
	}
	if code, ok := strings.CutPrefix(first, "exit "); ok {
		n, err := strconv.Atoi(strings.TrimSpace(code))
		if err != nil {
			return st, fmt.Errorf("unreadable virt-v2v status %q", first)
		}
		st.Done, st.ExitCode = true, n
		return st, nil
	}
	return st, fmt.Errorf("unreadable virt-v2v status %q", first)
}

// ConversionLog reads the log of the virt-v2v-in-place run from the worker.
func (s *Session) ConversionLog(ctx context.Context) (string, error) {
	return s.run(ctx, "convert-log.sh", nil)
}

// causeRE matches the lines that say why a conversion failed: virt-v2v-in-place's own error, and libguestfs' "Original
// error:" line, which carries the message of the tool that failed (for a BitLocker volume, cryptsetup's).
var causeRE = regexp.MustCompile(`^(virt-v2v(-in-place)?: (error|could not)|Original error:|libguestfs: error)`)

// causeOrTail is the cause lines of the status text when it has any, so that kernel lines printed after them do not hide
// them (#293); otherwise the text itself.
func causeOrTail(tail string) string {
	var cause []string
	for _, l := range strings.Split(tail, "\n") {
		if causeRE.MatchString(l) {
			cause = append(cause, l)
		}
	}
	if len(cause) == 0 {
		return tail
	}
	return strings.Join(cause, "\n")
}
