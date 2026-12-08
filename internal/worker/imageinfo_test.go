package worker

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const goodInfo = `{"virtual-size": 1073741824, "filename": "/mnt/v2v-scratch/disks/web01-disk1.vmdk", "format": "vmdk",
 "format-specific": {"type": "vmdk", "data": {"cid": 1, "parent-cid": 4294967295, "create-type": "streamOptimized",
 "extents": [{"filename": "/mnt/v2v-scratch/disks/web01-disk1.vmdk", "format": "SPARSE", "virtual-size": 1073741824}]}}}`

func TestCheckImageInfoAcceptsAMonolithicStreamOptimizedVMDKWithItsOwnExtent(t *testing.T) {
	if err := CheckImageInfo([]byte(goodInfo), "/mnt/v2v-scratch/disks/web01-disk1.vmdk"); err != nil {
		t.Fatal(err)
	}
}

func TestCheckImageInfoRefusesBackingFilesAndForeignExtents(t *testing.T) {
	file := "/mnt/v2v-scratch/disks/web01-disk1.vmdk"
	cases := map[string]string{
		"backing":      strings.Replace(goodInfo, `"format": "vmdk",`, `"format": "vmdk", "backing-filename": "/etc/shadow",`, 1),
		"full backing": strings.Replace(goodInfo, `"format": "vmdk",`, `"format": "vmdk", "full-backing-filename": "/etc/shadow",`, 1),
		"foreign":      strings.Replace(goodInfo, `"extents": [{"filename": "/mnt/v2v-scratch/disks/web01-disk1.vmdk"`, `"extents": [{"filename": "/etc/shadow"`, 1),
		"two extents":  strings.Replace(goodInfo, `"format": "SPARSE", "virtual-size": 1073741824}]`, `"format": "SPARSE"}, {"filename": "/mnt/v2v-scratch/disks/web01-disk1.vmdk", "format": "FLAT"}]`, 1),
		"not vmdk":     strings.Replace(goodInfo, `"format": "vmdk",`, `"format": "qcow2",`, 1),
		"unreadable":   `not json`,
		"no extents":   `{"filename": "` + file + `", "format": "vmdk"}`,
	}
	for name, js := range cases {
		err := CheckImageInfo([]byte(js), file)
		if help.CodeOf(err) != "ova-member-unsafe" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Output as printed by qemu-img 6.2 and 8.2 for the same stream-optimised VMDK (an OVA disk from govc export.ovf), and for
// a VHDX, with the member file's own name in every place qemu-img puts it.
const (
	qemu6StreamOptimized = `{
    "virtual-size": 21474836480,
    "filename": "/mnt/v2v-scratch/disks/vm-disk1.vmdk",
    "cluster-size": 65536,
    "format": "vmdk",
    "actual-size": 1887436800,
    "format-specific": {
        "type": "vmdk",
        "data": {
            "cid": 3105395482,
            "parent-cid": 4294967295,
            "create-type": "streamOptimized",
            "extents": [
                {
                    "virtual-size": 21474836480,
                    "filename": "/mnt/v2v-scratch/disks/vm-disk1.vmdk",
                    "cluster-size": 65536,
                    "format": "SPARSE"
                }
            ]
        }
    },
    "dirty-flag": false
}`
	qemu8StreamOptimizedForeign = `{"virtual-size": 21474836480, "filename": "/mnt/v2v-scratch/disks/vm-disk1.vmdk", "cluster-size": 65536, "format": "vmdk",
 "actual-size": 1887436800, "format-specific": {"type": "vmdk", "data": {"cid": 3105395482, "parent-cid": 4294967295,
 "create-type": "monolithicFlat", "extents": [{"virtual-size": 21474836480, "filename": "/etc/shadow", "format": "FLAT"}]}}, "dirty-flag": false}`
	qemu8VHDX = `{"virtual-size": 53687091200, "filename": "/mnt/hv/vm.vhdx", "cluster-size": 33554432, "format": "vhdx", "actual-size": 9437184000,
 "format-specific": {"type": "vhdx", "data": {"log-size": 1048576, "block-size": 33554432}}, "dirty-flag": false}`
)

func TestCheckImageInfoAcceptsRealQemu6AndQemu8StreamOptimizedOutput(t *testing.T) {
	file := "/mnt/v2v-scratch/disks/vm-disk1.vmdk"
	if err := CheckImageInfo([]byte(qemu6StreamOptimized), file); err != nil {
		t.Fatal(err)
	}
	if err := CheckImageInfo([]byte(strings.ReplaceAll(qemu6StreamOptimized, "\n", "")), file); err != nil {
		t.Fatal(err)
	}
	if err := CheckDiskInfo([]byte(qemu6StreamOptimized), file, "vmdk"); err != nil {
		t.Fatal(err)
	}
}

func TestCheckImageInfoRefusesARealQemu8ImageWhoseExtentIsAnotherFile(t *testing.T) {
	err := CheckImageInfo([]byte(qemu8StreamOptimizedForeign), "/mnt/v2v-scratch/disks/vm-disk1.vmdk")
	if help.CodeOf(err) != "ova-member-unsafe" {
		t.Fatalf("got %v", err)
	}
}

func TestCheckDiskInfoAcceptsARealQemu8VHDXAndRefusesItAsAnotherFormatOrWithAForeignExtent(t *testing.T) {
	file := "/mnt/hv/vm.vhdx"
	if err := CheckDiskInfo([]byte(qemu8VHDX), file, "vhdx"); err != nil {
		t.Fatal(err)
	}
	if err := CheckDiskInfo([]byte(qemu8VHDX), file, "vpc"); err == nil {
		t.Error("a VHDX is not a VHD")
	}
	foreign := strings.Replace(qemu8VHDX, `"data": {`, `"data": {"extents": [{"filename": "/etc/shadow"}], `, 1)
	if help.CodeOf(CheckDiskInfo([]byte(foreign), file, "vhdx")) != "hyperv-disk-image-unsafe" {
		t.Error("a foreign extent must be refused")
	}
}
