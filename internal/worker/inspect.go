// Copied from veeam-vpc-restore@14e0e58 internal/worker/inspect.go; changed: none.

package worker

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// GuestOS is what virt-inspector reads from the presented disks about the guest's operating system.
type GuestOS struct {
	// Distro is virt-inspector's distribution name, such as rhel, sles, ubuntu or rocky.
	Distro  string
	Product string
	Major   int
	// Root is the guest's real root filesystem, set only when virt-inspector listed more than one root and exactly
	// one of them is not a btrfs snapshot. It is empty when the guest has a single root, which the tools find themselves.
	Root string
}

// LicenceFamily is "rhel" or "sles" for the two Linux distributions IBM VPC sells a licence for (spec 5.7),
// and "other" for every other distribution, including the free ones that are built from them.
func (g GuestOS) LicenceFamily() string {
	switch g.Distro {
	case "rhel":
		return "rhel"
	case "sles", "sled":
		return "sles"
	}
	return "other"
}

// rootRE is the only form of root the tool passes to a libguestfs tool: a device, or a btrfs subvolume on one. A
// subvolume name comes from the guest's disk, which is not trusted, so anything else is refused before it reaches a
// shell or an option list.
var rootRE = regexp.MustCompile(`^(/dev/[A-Za-z0-9._+/-]+|btrfsvol:/dev/[A-Za-z0-9._+/@-]+)$`)

// isSnapshotRoot says whether a root is a btrfs snapshot (snapper keeps them under /.snapshots), which libguestfs
// lists as an operating system of its own.
func isSnapshotRoot(root string) bool {
	return strings.HasPrefix(root, "btrfsvol:") && strings.Contains(root, "/.snapshots/")
}

// ParseInspector reads the guest's operating system from `virt-inspector` XML output. A btrfs snapshot of the root
// is not an operating system of its own, so it is skipped: with one real root next to snapshots, that root is read
// and returned in Root. Two or more real roots are a multi-boot guest, which the tool refuses (guest-multi-boot).
func ParseInspector(out string) (GuestOS, error) {
	var doc struct {
		OS []struct {
			Root    string `xml:"root"`
			Distro  string `xml:"distro"`
			Product string `xml:"product_name"`
			Major   int    `xml:"major_version"`
		} `xml:"operatingsystem"`
	}
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		return GuestOS{}, fmt.Errorf("the inspector's output could not be read: %w", err)
	}
	if len(doc.OS) == 0 {
		return GuestOS{}, errors.New("the inspector found no operating system on the disks")
	}
	pick, root := 0, ""
	if len(doc.OS) > 1 {
		var real []int
		for i, o := range doc.OS {
			if !isSnapshotRoot(strings.TrimSpace(o.Root)) {
				real = append(real, i)
			}
		}
		if len(real) != 1 {
			names := make([]string, 0, len(doc.OS))
			for _, i := range real {
				names = append(names, strings.TrimSpace(doc.OS[i].Root))
			}
			if len(real) == 0 {
				for _, o := range doc.OS {
					names = append(names, strings.TrimSpace(o.Root))
				}
			}
			return GuestOS{}, help.Errorf("guest-multi-boot", strings.Join(names, ", "))
		}
		pick, root = real[0], strings.TrimSpace(doc.OS[real[0]].Root)
		if !rootRE.MatchString(root) {
			return GuestOS{}, fmt.Errorf("the guest's root %q has a name the tool will not pass to a conversion tool", root)
		}
	}
	o := doc.OS[pick]
	return GuestOS{Distro: strings.TrimSpace(o.Distro), Product: strings.TrimSpace(o.Product), Major: o.Major, Root: root}, nil
}

// RootArgs is the --root option for a chosen root, and nothing when no root was chosen. The root must have the form
// the inspection returns; anything else is an error, because the options reach a root shell on the worker.
func RootArgs(root string) ([]string, error) {
	if root == "" {
		return nil, nil
	}
	if !rootRE.MatchString(root) {
		return nil, fmt.Errorf("unsafe root %q", root)
	}
	return []string{"--root", root}, nil
}

// InspectGuest reads the guest's operating system from the presented devices with virt-inspector, which only
// reads. It runs before anything is written (spec 5.7).
func (s *Session) InspectGuest(ctx context.Context, devs []string) (GuestOS, error) {
	out, err := s.run(ctx, "inspect.sh", map[string]string{"DEVS": devPaths(devs)})
	if err != nil {
		return GuestOS{}, fmt.Errorf("could not read the guest's distribution from its disks: %w", err)
	}
	return ParseInspector(out)
}

// ChooseRoot inspects the presented or written disks before they are converted and returns the root to give the
// conversion tools: empty when the guest has one root, and the one real root when snapshots add more. It refuses a
// guest with two or more real roots (guest-multi-boot). Like InspectGuest it only reads.
func (s *Session) ChooseRoot(ctx context.Context, devs []string) (string, error) {
	g, err := s.InspectGuest(ctx, devs)
	if err != nil {
		return "", err
	}
	return g.Root, nil
}
