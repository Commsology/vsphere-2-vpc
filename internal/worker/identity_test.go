// Copied from veeam-vpc-restore@14e0e58 internal/worker/identity_test.go; changed: import path.

package worker

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Fixture provenance. The raw run files do not hold a full BCD device blob, so every blob below is
// built here from the documented layout (type 6 at byte 16; GPT: partition GUID at 32 and disk GUID at 56,
// mixed-endian; MBR: partition offset as 8 bytes at 32 and disk signature as 4 bytes at 56, little-endian).
// The identities inside them are values recorded in the findings:
//   - GPT, ROVS Windows Server 2022 `vbr-win01` (P-03c, P-08): disk 780EDC12-..., ESP 41E06716-..., OS 6E8439C1-...,
//     WinRE DCEB96E7-.... The partition table is the sfdisk listing in P-08 (WinRE is partition 1, ESP 2, MSR 3, OS 4).
//     The written disk's GUIDs are recorded only as prefixes (9AF36920, 4B155C07, 1EA0C6D7, 62BD0C2C); their
//     tails are made up here.
//   - MBR, VPC Windows Server 2022 `vvr-p04-win` (P-04): BCD signature 0x835F6F8E, signature VBR presented
//     0xA6940758, data disk 0x233A5118. The partition offsets (1 MiB) and the MountedDevices values are constructed.
const (
	gptDisk   = "780EDC12-1448-45B4-B596-7D8A32148EAE"
	gptESP    = "41E06716-81F2-4765-B46A-C5CF6BAD1CE6"
	gptOS     = "6E8439C1-B0E4-44B9-8CEC-DF0B5F767916"
	gptWinRE  = "DCEB96E7-C698-45EF-B467-B58BF763FE9A"
	bootmgrID = "{9dea862c-5cdd-4e70-acc1-f32b344d4795}"

	writtenDisk  = "9AF36920-EE0D-49F0-95EE-FAC6F7D53307"
	writtenESP   = "4B155C07-0000-4000-8000-000000000002"
	writtenOS    = "1EA0C6D7-0000-4000-8000-000000000004"
	writtenWinRE = "62BD0C2C-0000-4000-8000-000000000001"

	mib = int64(1) << 20
)

func guidBytes(g string) []byte {
	h := strings.ReplaceAll(g, "-", "")
	var raw [16]byte
	for i := 0; i < 16; i++ {
		fmt.Sscanf(h[2*i:2*i+2], "%02x", &raw[i])
	}
	// text order is big-endian for the first three fields; on disk they are little-endian
	out := make([]byte, 16)
	out[0], out[1], out[2], out[3] = raw[3], raw[2], raw[1], raw[0]
	out[4], out[5] = raw[5], raw[4]
	out[6], out[7] = raw[7], raw[6]
	copy(out[8:], raw[8:])
	return out
}

func gptBlob(part, disk string) []byte {
	b := make([]byte, 88)
	binary.LittleEndian.PutUint32(b[16:], 6)
	copy(b[32:], guidBytes(part))
	copy(b[56:], guidBytes(disk))
	return b
}

func mbrBlob(sig uint32, offset int64) []byte {
	b := make([]byte, 88)
	binary.LittleEndian.PutUint32(b[16:], 6)
	binary.LittleEndian.PutUint64(b[32:], uint64(offset))
	binary.LittleEndian.PutUint32(b[56:], sig)
	return b
}

func regHex(b []byte) string {
	parts := make([]string, len(b))
	for i, c := range b {
		parts[i] = fmt.Sprintf("%02x", c)
	}
	// hivexregedit wraps long values; continuation lines start with two spaces
	var lines []string
	for len(parts) > 25 {
		lines = append(lines, strings.Join(parts[:25], ",")+",\\")
		parts = parts[25:]
	}
	lines = append(lines, strings.Join(parts, ","))
	return strings.Join(lines, "\n  ")
}

type bcdObject struct {
	id       string
	app, osd []byte // element 11000001 and 21000001, nil when absent
}

func bcdExport(objs ...bcdObject) string {
	var b strings.Builder
	b.WriteString("[\\Objects]\n\n")
	for _, o := range objs {
		fmt.Fprintf(&b, "[\\Objects\\%s]\n\n[\\Objects\\%s\\Description]\n\"Type\"=dword:10200003\n\n", o.id, o.id)
		fmt.Fprintf(&b, "[\\Objects\\%s\\Elements]\n\n", o.id)
		if o.app != nil {
			fmt.Fprintf(&b, "[\\Objects\\%s\\Elements\\11000001]\n\"Element\"=hex:%s\n\n", o.id, regHex(o.app))
		}
		fmt.Fprintf(&b, "[\\Objects\\%s\\Elements\\12000002]\n\"Element\"=\"\\\\Windows\\\\system32\\\\winload.efi\"\n\n", o.id)
		if o.osd != nil {
			fmt.Fprintf(&b, "[\\Objects\\%s\\Elements\\21000001]\n\"Element\"=hex:%s\n\n", o.id, regHex(o.osd))
		}
	}
	return b.String()
}

func mountedExport(entries map[string][]byte) string {
	var b strings.Builder
	b.WriteString("[\\MountedDevices]\n")
	for name, v := range entries {
		fmt.Fprintf(&b, "\"%s\"=hex:%s\n", strings.ReplaceAll(name, `\`, `\\`), regHex(v))
	}
	return b.String()
}

func dmio(g string) []byte { return append([]byte("DMIO:ID:"), guidBytes(g)...) }

func mbrMounted(sig uint32, offset int64) []byte {
	b := make([]byte, 12)
	binary.LittleEndian.PutUint32(b, sig)
	binary.LittleEndian.PutUint64(b[4:], uint64(offset))
	return b
}

func gptTable(dev, diskID, esp, os, winre string) DiskTable {
	return DiskTable{Dev: dev, Label: "gpt", ID: diskID, Partitions: []TablePartition{
		{Number: 1, StartBytes: 2048 * 512, SizeBytes: 700 * mib, Type: "DE94BBA4-06D1-4D40-A16A-BFD50179D6AC", GUID: winre},
		{Number: 2, StartBytes: 1435648 * 512, SizeBytes: 100 * mib, Type: "C12A7328-F81F-11D2-BA4B-00A0C93EC93B", GUID: esp},
		{Number: 3, StartBytes: 1640448 * 512, SizeBytes: 128 * mib, Type: "E3C9E316-0B5C-4DB8-817D-F92DF00215AE", GUID: "AAAAAAAA-0000-4000-8000-000000000003"},
		{Number: 4, StartBytes: 1902592 * 512, SizeBytes: 19 * 1024 * mib, Type: "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", GUID: os},
	}}
}

func gptBCD() string {
	return bcdExport(
		bcdObject{id: bootmgrID, app: gptBlob(gptESP, gptDisk)},
		bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a1}", app: gptBlob(gptOS, gptDisk), osd: gptBlob(gptOS, gptDisk)},
		bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a2}", app: gptBlob(gptWinRE, gptDisk), osd: gptBlob(gptWinRE, gptDisk)},
	)
}

func gptDump(written DiskTable) IdentityDump {
	return IdentityDump{
		Disks: []DiskTable{written}, BCDPartition: 2, OSPartition: 4, BCD: gptBCD(),
		MountedDevices: mountedExport(map[string][]byte{`\DosDevices\C:`: dmio(gptOS)}),
	}
}

func TestResolveGPTBootDiskWritesDiskAndPartitionGUIDs(t *testing.T) {
	res, err := ResolveIdentity(gptDump(gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 1 {
		t.Fatalf("writes = %+v", res.Writes)
	}
	w := res.Writes[0]
	if w.Dev != "vdc" || w.Label != "gpt" || w.DiskID != gptDisk {
		t.Fatalf("write = %+v", w)
	}
	want := map[int]string{1: gptWinRE, 2: gptESP, 4: gptOS}
	if len(w.Partitions) != 3 {
		t.Fatalf("partitions = %v", w.Partitions)
	}
	for n, g := range want {
		if w.Partitions[n] != g {
			t.Errorf("partition %d = %s, want %s", n, w.Partitions[n], g)
		}
	}
}

func TestResolveGPTAlreadyMatchingWritesNothing(t *testing.T) {
	res, err := ResolveIdentity(gptDump(gptTable("vdc", strings.ToLower(gptDisk), gptESP, gptOS, gptWinRE)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 0 {
		t.Fatalf("nothing to write, got %+v", res.Writes)
	}
}

func TestResolveGPTWritesOnlyWhatDiffers(t *testing.T) {
	res, err := ResolveIdentity(gptDump(gptTable("vdc", gptDisk, gptESP, writtenOS, gptWinRE)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 1 || res.Writes[0].DiskID != "" || len(res.Writes[0].Partitions) != 1 || res.Writes[0].Partitions[4] != gptOS {
		t.Fatalf("writes = %+v", res.Writes)
	}
}

func TestResolveGPTWithoutDriveCForOSUsesTheOnlyOSLoaderGUID(t *testing.T) {
	d := gptDump(gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE))
	d.MountedDevices = ""
	d.BCD = bcdExport(
		bcdObject{id: bootmgrID, app: gptBlob(gptESP, gptDisk)},
		bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a1}", app: gptBlob(gptOS, gptDisk), osd: gptBlob(gptOS, gptDisk)},
	)
	res, err := ResolveIdentity(d)
	if err != nil {
		t.Fatal(err)
	}
	if res.Writes[0].Partitions[4] != gptOS || res.Writes[0].Partitions[2] != gptESP {
		t.Fatalf("writes = %+v", res.Writes)
	}
}

func TestResolveGPTCannotTellOSPartitionIsRefused(t *testing.T) {
	d := gptDump(gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE))
	d.MountedDevices = ""
	_, err := ResolveIdentity(d)
	if err == nil || !strings.Contains(err.Error(), "which partition holds Windows") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveGPTDriveCDisagreeingWithBCDIsRefused(t *testing.T) {
	d := gptDump(gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE))
	d.MountedDevices = mountedExport(map[string][]byte{`\DosDevices\C:`: dmio("11111111-2222-4333-8444-555555555555")})
	if _, err := ResolveIdentity(d); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveGPTExtraBCDPartitionWithTwoCandidatesIsLeftAndReported(t *testing.T) {
	tbl := gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE)
	tbl.Partitions = append(tbl.Partitions, TablePartition{Number: 5, StartBytes: 100 * 1024 * mib, SizeBytes: 500 * mib, Type: "DE94BBA4-06D1-4D40-A16A-BFD50179D6AC", GUID: "BBBBBBBB-0000-4000-8000-000000000005"})
	res, err := ResolveIdentity(gptDump(tbl))
	if err != nil {
		t.Fatal(err)
	}
	if _, set := res.Writes[0].Partitions[1]; set {
		t.Fatalf("two possible recovery partitions: must not guess: %+v", res.Writes[0].Partitions)
	}
	if len(res.Notes) == 0 || !strings.Contains(noteTexts(res.Notes), gptWinRE) {
		t.Fatalf("notes = %v", res.Notes)
	}
}

const (
	mbrBootSig  = uint32(0x835F6F8E)
	mbrDataSig  = uint32(0x233A5118)
	mbrWrittenB = "0xa6940758"
)

func mbrTable(dev, id string, offsets ...int64) DiskTable {
	t := DiskTable{Dev: dev, Label: "dos", ID: id}
	for i, o := range offsets {
		t.Partitions = append(t.Partitions, TablePartition{Number: i + 1, StartBytes: o, SizeBytes: 50 * 1024 * mib, Type: "7"})
	}
	return t
}

func mbrDump(disks ...DiskTable) IdentityDump {
	return IdentityDump{
		Disks: disks, BCDPartition: 1, OSPartition: 2,
		BCD: bcdExport(
			bcdObject{id: bootmgrID, app: mbrBlob(mbrBootSig, mib)},
			bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a1}", app: mbrBlob(mbrBootSig, 101*mib), osd: mbrBlob(mbrBootSig, 101*mib)},
		),
		MountedDevices: mountedExport(map[string][]byte{
			`\DosDevices\C:`: mbrMounted(mbrBootSig, 101*mib),
			`\DosDevices\D:`: mbrMounted(mbrDataSig, mib),
		}),
	}
}

func TestResolveMBRBootAndOneDataDisk(t *testing.T) {
	res, err := ResolveIdentity(mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib), mbrTable("vdd", "0x11111111", mib)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 2 {
		t.Fatalf("writes = %+v", res.Writes)
	}
	if res.Writes[0].Dev != "vdc" || res.Writes[0].Label != "dos" || res.Writes[0].DiskID != "0x835F6F8E" {
		t.Fatalf("boot write = %+v", res.Writes[0])
	}
	if res.Writes[1].Dev != "vdd" || res.Writes[1].DiskID != "0x233A5118" {
		t.Fatalf("data write = %+v", res.Writes[1])
	}
	if len(res.Notes) != 0 {
		t.Fatalf("notes = %v", res.Notes)
	}
}

func TestResolveMBRAlreadyMatchingWritesNothing(t *testing.T) {
	res, err := ResolveIdentity(mbrDump(mbrTable("vdc", "0x835f6f8e", mib, 101*mib), mbrTable("vdd", "0x233A5118", mib)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 0 {
		t.Fatalf("writes = %+v", res.Writes)
	}
}

func TestResolveMBRTwoDataDisksThatCannotBeToldApartAreLeftAndReported(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib), mbrTable("vdd", "0x11111111", mib), mbrTable("vde", "0x22222222", mib))
	res, err := ResolveIdentity(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 1 || res.Writes[0].Dev != "vdc" {
		t.Fatalf("only the boot disk may be written: %+v", res.Writes)
	}
	joined := noteTexts(res.Notes)
	if !strings.Contains(joined, "vdd") || !strings.Contains(joined, "vde") || !strings.Contains(joined, "left as written") {
		t.Fatalf("notes must name both disks: %v", res.Notes)
	}
}

func TestResolveMBRTwoSignaturesBothFittingOneDiskAreLeft(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib), mbrTable("vdd", "0x11111111", mib))
	d.MountedDevices = mountedExport(map[string][]byte{
		`\DosDevices\C:`: mbrMounted(mbrBootSig, 101*mib),
		`\DosDevices\D:`: mbrMounted(mbrDataSig, mib),
		`\DosDevices\E:`: mbrMounted(0x99999999, mib),
	})
	res, err := ResolveIdentity(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 1 || len(res.Notes) == 0 {
		t.Fatalf("writes %+v notes %v", res.Writes, res.Notes)
	}
}

func TestResolveMBRDataDiskWithNoMatchingPartitionOffsetIsLeft(t *testing.T) {
	res, err := ResolveIdentity(mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib), mbrTable("vdd", "0x11111111", 5*mib)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Writes) != 1 || len(res.Notes) != 1 || !strings.Contains(res.Notes[0].Message, "vdd") {
		t.Fatalf("writes %+v notes %v", res.Writes, res.Notes)
	}
}

func TestResolveWithoutBCDFailsInPlainWords(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib))
	d.BCD = ""
	_, err := ResolveIdentity(d)
	if err == nil || !strings.Contains(err.Error(), "boot configuration") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveBCDWithNoPartitionDeviceFails(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib))
	short := make([]byte, 24)
	d.BCD = bcdExport(bcdObject{id: bootmgrID, app: short})
	if _, err := ResolveIdentity(d); err == nil || !strings.Contains(err.Error(), "boot configuration") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveBCDNamingTwoDisksIsRefused(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib))
	d.BCD = bcdExport(
		bcdObject{id: bootmgrID, app: mbrBlob(mbrBootSig, mib)},
		bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a1}", osd: mbrBlob(0x12345678, mib)},
	)
	if _, err := ResolveIdentity(d); err == nil || !strings.Contains(err.Error(), "more than one disk") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveBCDStyleMustMatchTheBootDisk(t *testing.T) {
	d := gptDump(gptTable("vdc", writtenDisk, writtenESP, writtenOS, writtenWinRE))
	d.BCD = mbrDump().BCD
	if _, err := ResolveIdentity(d); err == nil {
		t.Fatal("an MBR boot configuration on a GPT volume must be refused")
	}
}

func TestResolveIgnoresBlobsThatAreNotPartitionDevices(t *testing.T) {
	d := mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib))
	ramdisk := mbrBlob(0xdeadbeef, mib)
	ramdisk[16] = 3 // not a partition device
	d.BCD = bcdExport(
		bcdObject{id: bootmgrID, app: mbrBlob(mbrBootSig, mib)},
		bcdObject{id: "{b3b2f0c1-0000-4000-8000-0000000000a3}", app: ramdisk},
	)
	res, err := ResolveIdentity(d)
	if err != nil || len(res.Writes) != 1 || res.Writes[0].DiskID != "0x835F6F8E" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestParseRegHandlesContinuationLinesAndEscapes(t *testing.T) {
	keys := parseReg("[\\MountedDevices]\n\"\\\\DosDevices\\\\C:\"=hex:01,02,\\\n  03,04\n\"txt\"=\"hello\"\n")
	v := keys[`\mounteddevices`][`\DosDevices\C:`]
	if len(v) != 4 || v[0] != 1 || v[3] != 4 {
		t.Fatalf("value = %v (%v)", v, keys)
	}
	if _, ok := keys[`\mounteddevices`]["txt"]; ok {
		t.Error("string values are not binary and must be skipped")
	}
}

// hivexregedit on the Windows Server 2022 BCD and SYSTEM hives (B-19 run, worker output) prints binary values
// as hex(3): and strings as hex(1):, never as hex:.
func TestParseRegReadsHexTypeThreeBinaryValues(t *testing.T) {
	bcd := "[\\Objects\\{337b601d-cbdc-11ec-a7f6-e1c772454792}\\Elements\\11000001]\n" +
		"\"Element\"=hex(3):00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,06,00,00,00,00,00,00,00,48,00,00,00,00,00,00,00,00,00,50,06,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,01,00,00,00,8e,6f,5f,83,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00\n\n" +
		"[\\Objects\\{337b601d-cbdc-11ec-a7f6-e1c772454792}\\Elements\\12000004]\n\"Element\"=hex(1):57,00,00,00\n\n" +
		"[\\MountedDevices]\n\"\\\\DosDevices\\\\C:\"=hex(3):8e,6f,5f,83,00,00,50,06,00,00,00,00\n"
	keys := parseReg(bcd)
	blob := keys[`\objects\{337b601d-cbdc-11ec-a7f6-e1c772454792}\elements\11000001`]["Element"]
	if len(blob) != 88 || blob[16] != 6 {
		t.Fatalf("device blob = %d bytes %v", len(blob), blob)
	}
	if _, ok := keys[`\objects\{337b601d-cbdc-11ec-a7f6-e1c772454792}\elements\12000004`]; ok {
		t.Error("a hex(1) string value is not binary and must be skipped")
	}
	if v := keys[`\mounteddevices`][`\DosDevices\C:`]; len(v) != 12 || v[0] != 0x8e {
		t.Errorf("MountedDevices C: = %v", v)
	}
	refs := bcdDevices(bcd, "dos")
	if len(refs) != 1 || refs[0].signature != 0x835f6f8e {
		t.Errorf("refs = %+v, want one device with signature 0x835F6F8E", refs)
	}
}

const sfdiskGPT = `{"partitiontable": {"label":"gpt","id":"780EDC12-1448-45B4-B596-7D8A32148EAE","device":"/dev/vdg","unit":"sectors","firstlba":34,"lastlba":209715166,"sectorsize":512,"partitions":[
{"node":"/dev/vdg1","start":2048,"size":1433600,"type":"DE94BBA4-06D1-4D40-A16A-BFD50179D6AC","uuid":"DCEB96E7-C698-45EF-B467-B58BF763FE9A","name":"Basic data partition"},
{"node":"/dev/vdg2","start":1435648,"size":204800,"type":"C12A7328-F81F-11D2-BA4B-00A0C93EC93B","uuid":"41E06716-81F2-4765-B46A-C5CF6BAD1CE6"}]}}`

const sfdiskDOS = `{"partitiontable": {"label":"dos","id":"0xa6940758","device":"/dev/nvme1n1","unit":"sectors","partitions":[{"node":"/dev/nvme1n1p1","start":2048,"size":100,"type":"7"}]}}`

func TestParseIdentityDump(t *testing.T) {
	out := "@@ disk /dev/vdg\n" + sfdiskGPT + "\n@@ disk /dev/vdh\n" + sfdiskDOS + "\n@@ parts bcd=2 os=4\n@@ bcd\n[\\Objects]\n@@ system\n[\\MountedDevices]\n@@ end\n"
	d, err := ParseIdentityDump(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Disks) != 2 || d.Disks[0].Dev != "vdg" || d.Disks[0].Label != "gpt" || d.Disks[0].ID != gptDisk {
		t.Fatalf("disks = %+v", d.Disks)
	}
	p := d.Disks[0].Partitions
	if len(p) != 2 || p[1].Number != 2 || p[1].StartBytes != 1435648*512 || p[1].GUID != gptESP {
		t.Fatalf("partitions = %+v", p)
	}
	if d.Disks[1].Label != "dos" || d.Disks[1].Partitions[0].Number != 1 || d.Disks[1].Partitions[0].StartBytes != 2048*512 {
		t.Fatalf("dos disk = %+v", d.Disks[1])
	}
	if d.BCDPartition != 2 || d.OSPartition != 4 || !strings.Contains(d.BCD, "Objects") || !strings.Contains(d.MountedDevices, "MountedDevices") {
		t.Fatalf("dump = %+v", d)
	}
}

func TestParseIdentityDumpWithoutEndMarkerIsAnError(t *testing.T) {
	if _, err := ParseIdentityDump("@@ disk /dev/vdg\n" + sfdiskGPT + "\n"); err == nil {
		t.Fatal("a dump that stops early must not be trusted")
	}
}

func TestSessionReadsAndWritesIdentity(t *testing.T) {
	var scriptsSeen []string
	s, r := newSession(func(script string) (string, error) {
		scriptsSeen = append(scriptsSeen, script)
		if strings.Contains(script, "@@ disk") {
			return "@@ disk /dev/vdc\n" + sfdiskDOS + "\n@@ parts bcd=0 os=0\n@@ end\n", nil
		}
		return "", nil
	})
	d, err := s.ReadWindowsIdentity(context.Background(), []string{"vdc", "vdd"})
	if err != nil || len(d.Disks) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if !strings.Contains(r.scripts[0], "DEVS='/dev/vdc /dev/vdd'") || !strings.Contains(r.scripts[0], "mount -o ro") || !strings.Contains(r.scripts[0], "hivexregedit --export") {
		t.Errorf("read script: %s", r.scripts[0])
	}
	if strings.Contains(r.scripts[0], "mount -o rw") || strings.Contains(r.scripts[0], "sgdisk") || strings.Contains(r.scripts[0], "--disk-id") {
		t.Error("reading must not write")
	}
	err = s.WriteWindowsIdentity(context.Background(), IdentityResult{Writes: []IdentityWrite{
		{Dev: "vdc", Label: "gpt", DiskID: gptDisk, Partitions: map[int]string{4: gptOS, 2: gptESP}},
		{Dev: "vdd", Label: "dos", DiskID: "0x233A5118"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	w := r.last()
	for _, want := range []string{"gpt|/dev/vdc|" + gptDisk + "|2=" + gptESP + " 4=" + gptOS, "mbr|/dev/vdd|0x233A5118|", "sgdisk -U", "sfdisk --disk-id"} {
		if !strings.Contains(w, want) {
			t.Errorf("write script lacks %q:\n%s", want, w)
		}
	}
}

func TestWriteWindowsIdentityWithNothingToWriteRunsNothing(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.WriteWindowsIdentity(context.Background(), IdentityResult{}); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 0 {
		t.Fatal("no script may run when nothing differs")
	}
}

func noteTexts(ms []help.Message) string {
	var texts []string
	for _, m := range ms {
		texts = append(texts, m.Message)
	}
	return strings.Join(texts, " ")
}

func TestIdentityNotesCarryTheirCodes(t *testing.T) {
	res, err := ResolveIdentity(mbrDump(mbrTable("vdc", mbrWrittenB, mib, 101*mib), mbrTable("vdd", "0x11111111", 5*mib)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || res.Notes[0].Code != "note-windows-data-volume-identity" || res.Notes[0].Help != help.Link(res.Notes[0].Code) {
		t.Fatalf("%+v", res.Notes)
	}
}
