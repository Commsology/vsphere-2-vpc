// Copied from veeam-vpc-restore@14e0e58 internal/worker/convert_test.go; changed: none.

package worker

import (
	"strings"
	"testing"
)

func TestLibvirtXMLNamesDisksBootFirst(t *testing.T) {
	x := LibvirtXML("vvrr1", []string{"sdb", "sda"})
	for _, want := range []string{
		"<name>vvrr1</name>",
		"<source dev='/dev/sdb'/><target dev='sda' bus='scsi'/>",
		"<source dev='/dev/sda'/><target dev='sdb' bus='scsi'/>",
		"<driver name='qemu' type='raw'/>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("xml lacks %q:\n%s", want, x)
		}
	}
	if strings.Index(x, "/dev/sdb") > strings.Index(x, "/dev/sda") {
		t.Error("the boot disk must be listed first")
	}
}

func TestOutputLinksPointGuestDisksAtTargetVolumes(t *testing.T) {
	got := OutputLinks("vvrr1", []string{"vdc", "vdb"})
	want := "vvrr1-sda=/dev/vdc vvrr1-sdb=/dev/vdb"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestDomainNameIsSafe(t *testing.T) {
	if got := DomainName("b16-0a1b2c3d"); got != "vvrb160a1b2c3d" {
		t.Fatalf("got %q", got)
	}
}
