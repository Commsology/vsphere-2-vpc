// Copied from veeam-vpc-restore@14e0e58 internal/worker/convert.go; changed: DomainName's comment says a move, not a restore; added InPlaceArgs for the vSphere path.

package worker

import (
	"fmt"
	"regexp"
	"strings"
)

var unsafeRE = regexp.MustCompile(`[^A-Za-z0-9]`)

// DomainName is the libvirt domain name, and so the prefix of virt-v2v's output files, for the id of a move that reads a backup.
func DomainName(moveID string) string { return "vvr" + unsafeRE.ReplaceAllString(moveID, "") }

func guestDev(i int) string { return fmt.Sprintf("sd%c", 'a'+i) }

func domainXML(domain string, disks []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<domain type='kvm'><name>%s</name><memory unit='KiB'>4194304</memory><vcpu>2</vcpu><os><type arch='x86_64'>hvm</type></os><devices>", domain)
	for _, d := range disks {
		b.WriteString(d)
	}
	b.WriteString("</devices></domain>")
	return b.String()
}

// LibvirtXML describes a guest whose disks are the given presented devices, boot disk first.
func LibvirtXML(domain string, sourceDevs []string) string {
	disks := make([]string, len(sourceDevs))
	for i, d := range sourceDevs {
		disks[i] = fmt.Sprintf("<disk type='block' device='disk'><driver name='qemu' type='raw'/><source dev='/dev/%s'/><target dev='%s' bus='scsi'/></disk>", d, guestDev(i))
	}
	return domainXML(domain, disks)
}

// LibvirtXMLFiles describes a guest whose disks are qcow2 overlay files, boot disk first.
func LibvirtXMLFiles(domain string, files []string) string {
	disks := make([]string, len(files))
	for i, f := range files {
		disks[i] = fmt.Sprintf("<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='%s'/><target dev='%s' bus='scsi'/></disk>", f, guestDev(i))
	}
	return domainXML(domain, disks)
}

// OutputLinks names the files virt-v2v will write and the target volume each one points at.
// The result is "<file>=<device> ..." for the start script.
func OutputLinks(domain string, targetDevs []string) string {
	parts := make([]string, len(targetDevs))
	for i, d := range targetDevs {
		parts[i] = fmt.Sprintf("%s-%s=/dev/%s", domain, guestDev(i), d)
	}
	return strings.Join(parts, " ")
}

// InPlaceArgs is every option of the virt-v2v-in-place run (P-10.3) except the libvirt XML file,
// which the start script appends. This is the one place the conversion options are set.
func InPlaceArgs(windows bool) []string {
	args := []string{"-v", "-x", "-i", "libvirtxml"}
	if windows {
		args = append(args, "--block-driver", "virtio-scsi")
	}
	return args
}
