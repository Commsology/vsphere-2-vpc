// Copied from veeam-vpc-restore@14e0e58 internal/worker/devices_test.go; changed: the MatchPresented tests are back; added TestMatchPresentedSameSizeByLUN and TestMatchTargetsSkipsPresentedDiskOfSameSize.

package worker

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const gib = int64(1) << 30

// lsblk -dn -b -P output of a worker with two presented disks, two target volumes and the
// extra cloud-init disks every VPC server shows (P-11, P-03c).
const workerLsblk = `NAME="vda" SIZE="53687091200" SERIAL="02d7-18ddc19b-41e0-4" VENDOR="" TRAN="" TYPE="disk"
NAME="vdb" SIZE="32212254720" SERIAL="02d7-bacb1ddf-1a2e-4" VENDOR="" TRAN="" TYPE="disk"
NAME="vdc" SIZE="10737418240" SERIAL="02d7-cc11aa22-5b6c-4" VENDOR="" TRAN="" TYPE="disk"
NAME="vdd" SIZE="376832" SERIAL="cloud-init-02d7_2f11" VENDOR="" TRAN="" TYPE="disk"
NAME="vde" SIZE="44032" SERIAL="cloud-init-" VENDOR="" TRAN="" TYPE="disk"
NAME="sda" SIZE="5368709120" SERIAL="VMf4g7OCi-00000000" VENDOR="VEEAM   " TRAN="iscsi" TYPE="disk"
NAME="sdb" SIZE="32212254720" SERIAL="VMf4g7OCi-00000001" VENDOR="VEEAM   " TRAN="iscsi" TYPE="disk"
NAME="loop0" SIZE="65536" SERIAL="" VENDOR="" TRAN="" TYPE="loop"
`

func TestParseDevices(t *testing.T) {
	devs, err := ParseDevices(workerLsblk)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 7 { // the loop device is not a disk
		t.Fatalf("got %d devices", len(devs))
	}
	var sdb Device
	for _, d := range devs {
		if d.Name == "sdb" {
			sdb = d
		}
	}
	if sdb.SizeBytes != 32212254720 || sdb.Vendor != "VEEAM" || sdb.Tran != "iscsi" || sdb.Serial != "VMf4g7OCi-00000001" {
		t.Fatalf("sdb = %+v", sdb)
	}
}

func TestParseDevicesRejectsGarbage(t *testing.T) {
	if _, err := ParseDevices("this is not lsblk output"); err == nil {
		t.Fatal("want error")
	}
}

func TestMatchTargetsBySerialNotOrder(t *testing.T) {
	devs, _ := ParseDevices(workerLsblk)
	// attachment ids as VPC returns them; the serial is the first 20 characters
	vols := []TargetVolume{
		{DiskName: "root", AttachmentID: "02d7-cc11aa22-5b6c-4e06-aaaa-111111111111", CapacityGB: 10}, // attached second but is vdc
		{DiskName: "data", AttachmentID: "02d7-bacb1ddf-1a2e-4e06-bbbb-222222222222", CapacityGB: 30},
	}
	got, err := MatchTargets(devs, vols)
	if err != nil {
		t.Fatal(err)
	}
	if got["root"].Name != "vdc" || got["data"].Name != "vdb" {
		t.Fatalf("matched %+v", got)
	}
}

func TestMatchTargetsErrors(t *testing.T) {
	devs, _ := ParseDevices(workerLsblk)
	t.Run("no device with the serial", func(t *testing.T) {
		_, err := MatchTargets(devs, []TargetVolume{{DiskName: "root", AttachmentID: "02d7-ffffffff-0000-0000-0000-000000000000", CapacityGB: 30}})
		if err == nil || !strings.Contains(err.Error(), "root") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("size differs from the volume", func(t *testing.T) {
		_, err := MatchTargets(devs, []TargetVolume{{DiskName: "root", AttachmentID: "02d7-bacb1ddf-1a2e-4e06-bbbb-222222222222", CapacityGB: 99}})
		if err == nil || !strings.Contains(err.Error(), "size") {
			t.Fatalf("err = %v", err)
		}
	})
}

// What a worker showed for the backup of vvr-src-vpc-ubuntu (B-66): three presented disks in the order the plan named
// them. VBR presents a GPT disk with a new GUID, so PTUUID is not the GUID in the disk's name. The kernel names are
// not in LUN order here (sdb is LUN 2); the LUN is the number at the end of the serial.
const equalSizeLsblk = `NAME="vda" SIZE="53687091200" SERIAL="02d7-18ddc19b-41e0-4" VENDOR="" TRAN="" TYPE="disk" PTUUID="aaaaaaaa-0000-0000-0000-000000000000"
NAME="sda" SIZE="107374182400" SERIAL="Vvb5aoNi8-00000000" VENDOR="VEEAM   " TRAN="iscsi" TYPE="disk" PTUUID="a319d67b-a4aa-4a4a-96b3-db4406adb55a"
NAME="sdb" SIZE="10737418240" SERIAL="Vvb5aoNi8-00000002" VENDOR="VEEAM   " TRAN="iscsi" TYPE="disk" PTUUID="be8ec791-99bb-4b32-a1d9-1e138b2536e6"
NAME="sdc" SIZE="10737418240" SERIAL="Vvb5aoNi8-00000001" VENDOR="VEEAM   " TRAN="iscsi" TYPE="disk" PTUUID=""
`

const (
	bootGUID  = "{67f4d30e-4904-4716-9a18-e4cadcc304dc}"
	data2GUID = "{dadc6457-df03-4f79-8fc0-24161bbeaf99}"
)

func TestParseDevicesReadsThePartitionTableID(t *testing.T) {
	devs, err := ParseDevices(equalSizeLsblk)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		if d.Name == "sdb" && d.PTUUID != "be8ec791-99bb-4b32-a1d9-1e138b2536e6" {
			t.Fatalf("sdb = %+v", d)
		}
	}
}

func TestMatchPresentedBySizeNeverByOrder(t *testing.T) {
	devs, _ := ParseDevices(workerLsblk)
	// the plan lists the 30 GiB boot disk first although VBR presented the 5 GiB disk first (P-03b)
	disks := []plan.Disk{{Name: "root", SizeBytes: 30 * gib}, {Name: "data", SizeBytes: 5 * gib}}
	got, err := MatchPresented(devs, disks, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got["root"].Name != "sdb" || got["data"].Name != "sda" {
		t.Fatalf("matched %+v", got)
	}
}

func TestMatchPresentedErrors(t *testing.T) {
	devs, _ := ParseDevices(workerLsblk)
	t.Run("missing size", func(t *testing.T) {
		_, err := MatchPresented(devs, []plan.Disk{{Name: "x", SizeBytes: 7 * gib}}, nil)
		if err == nil || !strings.Contains(err.Error(), "x") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("two presented disks of one size", func(t *testing.T) {
		two := append([]Device(nil), devs...)
		two = append(two, Device{Name: "sdc", SizeBytes: 30 * gib, Vendor: "VEEAM", Tran: "iscsi"})
		_, err := MatchPresented(two, []plan.Disk{{Name: "root", SizeBytes: 30 * gib}}, nil)
		if err == nil || !strings.Contains(err.Error(), "more than one") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a local disk of the same size is not a presented disk", func(t *testing.T) {
		// vdb is 30 GiB too but is a local volume; only the iSCSI disk may match
		got, err := MatchPresented(devs, []plan.Disk{{Name: "root", SizeBytes: 30 * gib}}, nil)
		if err != nil || got["root"].Name != "sdb" {
			t.Fatalf("%+v %v", got, err)
		}
	})
}

func TestMatchPresentedTellsEqualSizedDisksApartByVBRsOwnOrder(t *testing.T) {
	devs, _ := ParseDevices(equalSizeLsblk)
	// VBR's mount lists the disks in LUN order: boot, whole-disk vdb, partitioned data2. The plan may name them in any order.
	order := []string{bootGUID, "DEV__dev_vdb", data2GUID}
	for _, planOrder := range [][]string{{bootGUID, "DEV__dev_vdb", data2GUID}, {data2GUID, "DEV__dev_vdb", bootGUID}} {
		var disks []plan.Disk
		for _, n := range planOrder {
			size := 10 * gib
			if n == bootGUID {
				size = 100 * gib
			}
			disks = append(disks, plan.Disk{Name: n, SizeBytes: size})
		}
		got, err := MatchPresented(devs, disks, order)
		if err != nil {
			t.Fatal(err)
		}
		// LUN 1 holds vdb and LUN 2 holds data2, although the kernel called LUN 2 sdb
		if got[bootGUID].Name != "sda" || got["DEV__dev_vdb"].Name != "sdc" || got[data2GUID].Name != "sdb" {
			t.Fatalf("plan order %v: matched %+v", planOrder, got)
		}
	}
}

func TestMatchPresentedChecksVBRsOrderAgainstThePartitionTables(t *testing.T) {
	devs, _ := ParseDevices(equalSizeLsblk)
	// VBR's list puts the partitioned disk at LUN 1, but LUN 1 has no partition table
	order := []string{bootGUID, data2GUID, "DEV__dev_vdb"}
	_, err := MatchPresented(devs, []plan.Disk{
		{Name: bootGUID, SizeBytes: 100 * gib}, {Name: data2GUID, SizeBytes: 10 * gib}, {Name: "DEV__dev_vdb", SizeBytes: 10 * gib}}, order)
	if err == nil || !strings.Contains(err.Error(), "partition table") {
		t.Fatalf("err = %v", err)
	}
}

func TestMatchPresentedChecksVBRsOrderAgainstTheSizes(t *testing.T) {
	devs, _ := ParseDevices(equalSizeLsblk)
	// VBR's list says LUN 0 is a 10 GiB disk, but LUN 0 is 100 GiB
	order := []string{"DEV__dev_vdb", data2GUID, bootGUID}
	_, err := MatchPresented(devs, []plan.Disk{
		{Name: bootGUID, SizeBytes: 100 * gib}, {Name: "DEV__dev_vdb", SizeBytes: 10 * gib}, {Name: data2GUID, SizeBytes: 10 * gib}}, order)
	if err == nil || !strings.Contains(err.Error(), "cannot be told apart") {
		t.Fatalf("err = %v", err)
	}
}

func TestMatchPresentedWithoutVBRsOrderCannotTellEqualSizesApart(t *testing.T) {
	devs, _ := ParseDevices(equalSizeLsblk)
	_, err := MatchPresented(devs, []plan.Disk{
		{Name: bootGUID, SizeBytes: 100 * gib}, {Name: "DEV__dev_vdb", SizeBytes: 10 * gib}, {Name: data2GUID, SizeBytes: 10 * gib}}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot be told apart") || !strings.Contains(err.Error(), "sdb") {
		t.Fatalf("err = %v", err)
	}
}

func TestMatchPresentedUsesVBRsOrderForTwoWholeDisksOfOneSize(t *testing.T) {
	devs := []Device{
		{Name: "sdb", SizeBytes: 10 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: "Vx-00000001"},
		{Name: "sda", SizeBytes: 10 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: "Vx-00000000"},
	}
	got, err := MatchPresented(devs, []plan.Disk{{Name: "DEV__dev_vdc", SizeBytes: 10 * gib}, {Name: "DEV__dev_vdb", SizeBytes: 10 * gib}}, []string{"DEV__dev_vdb", "DEV__dev_vdc"})
	if err != nil || got["DEV__dev_vdb"].Name != "sda" || got["DEV__dev_vdc"].Name != "sdb" {
		t.Fatalf("%+v %v", got, err)
	}
}

// B-66: disks of one size are told apart by the LUN at the end of the serial, whatever order the kernel named them in.
func TestMatchPresentedSameSizeByLUN(t *testing.T) {
	devs := []Device{
		{Name: "sdc", SizeBytes: 10 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: "Vx-00000002"},
		{Name: "sda", SizeBytes: 10 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: "Vx-00000000"},
		{Name: "sdb", SizeBytes: 10 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: "Vx-00000001"},
	}
	disks := []plan.Disk{{Name: "DEV__c", SizeBytes: 10 * gib}, {Name: "DEV__a", SizeBytes: 10 * gib}, {Name: "DEV__b", SizeBytes: 10 * gib}}
	got, err := MatchPresented(devs, disks, []string{"DEV__a", "DEV__b", "DEV__c"})
	if err != nil || got["DEV__a"].Name != "sda" || got["DEV__b"].Name != "sdb" || got["DEV__c"].Name != "sdc" {
		t.Fatalf("%+v %v", got, err)
	}
}

// Review focus 1: a presented backup disk the same size as a target volume must never be taken for the volume,
// or virt-v2v could write onto the backup's device.
func TestMatchTargetsSkipsPresentedDiskOfSameSize(t *testing.T) {
	const attach = "02d7-bacb1ddf-1a2e-4a7b-9c11-0123456789ab"
	devs := []Device{
		{Name: "sda", SizeBytes: 100 * gib, Vendor: "VEEAM", Tran: "iscsi", Serial: vpc.SerialOf(attach)},
		{Name: "vdb", SizeBytes: 100 * gib, Serial: vpc.SerialOf(attach)},
	}
	got, err := MatchTargets(devs, []TargetVolume{{DiskName: "root", AttachmentID: attach, CapacityGB: 100}})
	if err != nil || got["root"].Name != "vdb" || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := MatchTargets(devs[:1], []TargetVolume{{DiskName: "root", AttachmentID: attach, CapacityGB: 100}}); err == nil {
		t.Fatal("a presented disk alone must not satisfy a target volume")
	}
}
