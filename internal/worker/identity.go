// Copied from veeam-vpc-restore@14e0e58 internal/worker/identity.go; changed: import path; the messages say the tool, not the helper.

package worker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Disk identity. VBR presents each backup disk with a new MBR disk signature or new GPT disk and
// partition GUIDs. Windows' boot configuration (BCD) and the MountedDevices key of its SYSTEM hive name the
// originals, and without them the guest stops at Boot Manager error 0xc000000e (P-04, P-04b, P-03c, P-08).
// The worker reads the original identity (ReadWindowsIdentity), Go decides what to write where
// (ResolveIdentity), and the worker writes it (WriteWindowsIdentity).

const (
	guidMSR         = "E3C9E316-0B5C-4DB8-817D-F92DF00215AE"
	bootmgrObject   = "{9dea862c-5cdd-4e70-acc1-f32b344d4795}" // the well-known identifier of the boot manager
	bcdAppDevice    = "11000001"
	bcdOSDevice     = "21000001"
	bcdDeviceLen    = 0x40 // the shortest partition device blob that holds an MBR signature at 0x38
	bcdGPTDeviceLen = 0x48 // GPT: the disk GUID at 0x38 needs 16 more bytes
)

// DiskTable is the partition table of one volume on the worker, from `sfdisk --json`.
type DiskTable struct {
	Dev        string // device name, for example vdc
	Label      string // dos or gpt
	ID         string // dos: 0x followed by the signature; gpt: the disk GUID
	Partitions []TablePartition
}

// TablePartition is one partition of a DiskTable.
type TablePartition struct {
	Number     int
	StartBytes int64
	SizeBytes  int64
	Type       string
	GUID       string // gpt only
}

// IdentityDump is what the worker reads: the tables of the written volumes (boot first), where on the boot
// volume the BCD and the Windows directory were found, and the registry exports in .reg text.
type IdentityDump struct {
	Disks          []DiskTable
	BCDPartition   int // partition of the boot volume that holds the BCD, 0 if none
	OSPartition    int // partition of the boot volume that holds the SYSTEM hive, 0 if none
	BCD            string
	MountedDevices string
}

// IdentityWrite is what to write to one volume. DiskID is empty when the disk already has it.
// Partitions maps a GPT partition number to the GUID it must carry.
type IdentityWrite struct {
	Dev        string
	Label      string
	DiskID     string
	Partitions map[int]string
}

// IdentityResult is what ResolveIdentity decided, and what it left alone and why.
type IdentityResult struct {
	Writes []IdentityWrite
	Notes  []help.Message
}

// ReadWindowsIdentity reads the partition tables of the written volumes (boot volume first) and, from the
// boot volume, the BCD and the MountedDevices key. Nothing is written.
func (s *Session) ReadWindowsIdentity(ctx context.Context, devs []string) (IdentityDump, error) {
	out, err := s.run(ctx, "identity-read.sh", map[string]string{"DEVS": devPaths(devs)})
	if err != nil {
		return IdentityDump{}, fmt.Errorf("could not read the Windows disk identity from the written volumes: %w", err)
	}
	return ParseIdentityDump(out)
}

// WriteWindowsIdentity writes what ResolveIdentity decided. With nothing to write it runs nothing.
func (s *Session) WriteWindowsIdentity(ctx context.Context, r IdentityResult) error {
	var lines []string
	for _, w := range r.Writes {
		switch w.Label {
		case "gpt":
			nums := make([]int, 0, len(w.Partitions))
			for n := range w.Partitions {
				nums = append(nums, n)
			}
			sort.Ints(nums)
			parts := make([]string, len(nums))
			for i, n := range nums {
				parts[i] = fmt.Sprintf("%d=%s", n, w.Partitions[n])
			}
			lines = append(lines, fmt.Sprintf("gpt|/dev/%s|%s|%s", w.Dev, w.DiskID, strings.Join(parts, " ")))
		case "dos":
			lines = append(lines, fmt.Sprintf("mbr|/dev/%s|%s|", w.Dev, w.DiskID))
		default:
			return fmt.Errorf("volume %s has the partition table type %q, which the tool cannot write an identity to", w.Dev, w.Label)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if _, err := s.run(ctx, "identity-write.sh", map[string]string{"WRITES": strings.Join(lines, "\n")}); err != nil {
		return fmt.Errorf("could not write the original disk identity to the written volumes: %w", err)
	}
	return nil
}

// ParseIdentityDump reads the output of identity-read.sh: sections that each start with a line "@@ <name>".
func ParseIdentityDump(out string) (IdentityDump, error) {
	var d IdentityDump
	var section, arg string
	var body []string
	ended := false
	flush := func() error {
		text := strings.Join(body, "\n")
		body = nil
		switch section {
		case "disk":
			t, err := parseSfdisk(arg, text)
			if err != nil {
				return err
			}
			d.Disks = append(d.Disks, t)
		case "parts":
			for _, f := range strings.Fields(arg) {
				k, v, _ := strings.Cut(f, "=")
				n, err := strconv.Atoi(v)
				if err != nil {
					return fmt.Errorf("unreadable partition number %q from the worker", f)
				}
				switch k {
				case "bcd":
					d.BCDPartition = n
				case "os":
					d.OSPartition = n
				}
			}
		case "bcd":
			d.BCD = text
		case "system":
			d.MountedDevices = text
		}
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "@@ "); ok {
			if err := flush(); err != nil {
				return IdentityDump{}, err
			}
			section, arg, _ = strings.Cut(rest, " ")
			if section == "end" {
				ended = true
				break
			}
			continue
		}
		body = append(body, line)
	}
	if !ended {
		return IdentityDump{}, errors.New("the worker's disk identity report stopped early")
	}
	return d, nil
}

var trailingDigitsRE = regexp.MustCompile(`(\d+)$`)

func parseSfdisk(dev, text string) (DiskTable, error) {
	var t struct {
		Table struct {
			Label      string `json:"label"`
			ID         string `json:"id"`
			SectorSize int64  `json:"sectorsize"`
			Partitions []struct {
				Node  string `json:"node"`
				Start int64  `json:"start"`
				Size  int64  `json:"size"`
				Type  string `json:"type"`
				UUID  string `json:"uuid"`
			} `json:"partitions"`
		} `json:"partitiontable"`
	}
	if err := json.Unmarshal([]byte(text), &t); err != nil {
		return DiskTable{}, fmt.Errorf("could not read the partition table of %s", dev)
	}
	sector := t.Table.SectorSize
	if sector == 0 {
		sector = 512
	}
	d := DiskTable{Dev: strings.TrimPrefix(dev, "/dev/"), Label: strings.ToLower(t.Table.Label), ID: t.Table.ID}
	for _, p := range t.Table.Partitions {
		m := trailingDigitsRE.FindString(p.Node)
		n, err := strconv.Atoi(m)
		if err != nil {
			return DiskTable{}, fmt.Errorf("could not read the partition number of %s", p.Node)
		}
		d.Partitions = append(d.Partitions, TablePartition{Number: n, StartBytes: p.Start * sector, SizeBytes: p.Size * sector, Type: p.Type, GUID: p.UUID})
	}
	return d, nil
}

// parseReg reads the .reg text hivexregedit writes. It returns the binary values by lower-cased key path,
// then value name. Values of other types are skipped.
func parseReg(text string) map[string]map[string][]byte {
	keys := map[string]map[string][]byte{}
	var key string
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			key = strings.ToLower(line[1 : len(line)-1])
			continue
		}
		if key == "" || !strings.HasPrefix(line, `"`) {
			continue
		}
		name, val, ok := splitRegValue(line)
		if !ok {
			continue
		}
		// hivexregedit prints a binary value as hex: or, as the BCD and SYSTEM hives store them, hex(3):.
		// Other types (hex(1) strings, hex(2), hex(7)) are not binary.
		hexText, isHex := strings.CutPrefix(val, "hex:")
		if !isHex {
			hexText, isHex = strings.CutPrefix(val, "hex(3):")
		}
		if !isHex {
			continue
		}
		for strings.HasSuffix(hexText, `\`) && i+1 < len(lines) {
			i++
			hexText = strings.TrimSuffix(hexText, `\`) + strings.TrimSpace(lines[i])
		}
		var b []byte
		for _, h := range strings.Split(hexText, ",") {
			h = strings.TrimSpace(h)
			if h == "" {
				continue
			}
			n, err := strconv.ParseUint(h, 16, 8)
			if err != nil {
				b = nil
				break
			}
			b = append(b, byte(n))
		}
		if keys[key] == nil {
			keys[key] = map[string][]byte{}
		}
		keys[key][name] = b
	}
	return keys
}

// splitRegValue splits `"name"=value`, unescaping the name.
func splitRegValue(line string) (name, val string, ok bool) {
	var b strings.Builder
	i := 1
	for ; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			b.WriteByte(line[i+1])
			i++
			continue
		}
		if line[i] == '"' {
			break
		}
		b.WriteByte(line[i])
	}
	if i+1 >= len(line) || line[i+1] != '=' {
		return "", "", false
	}
	return b.String(), line[i+2:], true
}

func guidString(b []byte) string {
	return strings.ToUpper(fmt.Sprintf("%08x-%04x-%04x-%x-%x",
		binary.LittleEndian.Uint32(b[0:]), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]), b[8:10], b[10:16]))
}

func zeroBytes(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// deviceRef is one partition device in the BCD.
type deviceRef struct {
	object, element string
	// gpt
	partGUID, diskGUID string
	// mbr
	signature uint32
}

var bcdElementRE = regexp.MustCompile(`(?i)^\\objects\\(\{[^}]+\})\\elements\\(11000001|21000001)$`)

// bcdDevices returns the partition devices of the BCD's elements 11000001 and 21000001 on a disk of the given
// style (gpt or dos). Blobs that are not partition devices (type 6 at byte 16) or are too short are skipped.
func bcdDevices(bcd, style string) []deviceRef {
	var refs []deviceRef
	for key, vals := range parseReg(bcd) {
		m := bcdElementRE.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		blob := vals["Element"]
		if len(blob) < bcdDeviceLen || binary.LittleEndian.Uint32(blob[16:]) != 6 {
			continue
		}
		r := deviceRef{object: strings.ToLower(m[1]), element: m[2]}
		switch style {
		case "gpt":
			if len(blob) < bcdGPTDeviceLen || zeroBytes(blob[56:72]) {
				continue
			}
			r.partGUID, r.diskGUID = guidString(blob[32:48]), guidString(blob[56:72])
		default:
			r.signature = binary.LittleEndian.Uint32(blob[56:])
		}
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].object != refs[j].object {
			return refs[i].object < refs[j].object
		}
		return refs[i].element < refs[j].element
	})
	return refs
}

var errNoBCD = errors.New("the worker could not read a Windows boot configuration (BCD) with a partition device from the boot volume, so it cannot tell which disk identity the guest expects")

// ResolveIdentity decides what to write to which written volume. The boot volume must be resolved or it
// returns an error. A data volume whose identity cannot be matched without guessing is left as written and
// named in the notes.
func ResolveIdentity(d IdentityDump) (IdentityResult, error) {
	if len(d.Disks) == 0 {
		return IdentityResult{}, errors.New("the worker reported no written volumes")
	}
	boot := d.Disks[0]
	var res IdentityResult
	var w IdentityWrite
	var err error
	switch boot.Label {
	case "gpt":
		w, err = resolveGPTBoot(d, boot, &res)
	case "dos":
		w, err = resolveMBRBoot(d, boot)
	default:
		return IdentityResult{}, fmt.Errorf("the boot volume has the partition table type %q, so the tool cannot put back its disk identity", boot.Label)
	}
	if err != nil {
		return IdentityResult{}, err
	}
	if w.DiskID != "" || len(w.Partitions) > 0 {
		res.Writes = append(res.Writes, w)
	}
	resolveDataDisks(d, &res)
	return res, nil
}

func sameID(a, b string) bool { return strings.EqualFold(a, b) }

func resolveMBRBoot(d IdentityDump, boot DiskTable) (IdentityWrite, error) {
	refs := bcdDevices(d.BCD, "dos")
	if len(refs) == 0 {
		return IdentityWrite{}, errNoBCD
	}
	for _, r := range refs {
		if r.signature != refs[0].signature {
			return IdentityWrite{}, errors.New("the boot configuration names more than one disk, so the tool cannot tell which identity the boot volume needs")
		}
	}
	want := fmt.Sprintf("0x%08X", refs[0].signature)
	w := IdentityWrite{Dev: boot.Dev, Label: "dos"}
	if !sameID(boot.ID, want) {
		w.DiskID = want
	}
	return w, nil
}

func resolveGPTBoot(d IdentityDump, boot DiskTable, res *IdentityResult) (IdentityWrite, error) {
	refs := bcdDevices(d.BCD, "gpt")
	if len(refs) == 0 {
		return IdentityWrite{}, errNoBCD
	}
	diskGUID := refs[0].diskGUID
	known := map[string]bool{}
	var esp string
	osLoader := map[string]bool{}
	for _, r := range refs {
		if r.diskGUID != diskGUID {
			return IdentityWrite{}, errors.New("the boot configuration names more than one disk, so the tool cannot tell which identity the boot volume needs")
		}
		known[r.partGUID] = true
		if r.object == bootmgrObject && r.element == bcdAppDevice {
			esp = r.partGUID
		}
		if r.element == bcdOSDevice {
			osLoader[r.partGUID] = true
		}
	}
	osGUID, err := osPartitionGUID(d, known, osLoader, esp)
	if err != nil {
		return IdentityWrite{}, err
	}

	want := map[int]string{}
	assign := func(part int, g, what string) error {
		if g == "" || part == 0 {
			return nil
		}
		if other, dup := want[part]; dup && !sameID(other, g) {
			return fmt.Errorf("the boot configuration gives the %s and another partition different GUIDs but both are on partition %d of the boot volume", what, part)
		}
		want[part] = g
		return nil
	}
	if err := assign(d.BCDPartition, esp, "boot manager partition"); err != nil {
		return IdentityWrite{}, err
	}
	if err := assign(d.OSPartition, osGUID, "Windows partition"); err != nil {
		return IdentityWrite{}, err
	}

	// what is left in the BCD (the recovery partition) goes to the one partition that is left, if there is exactly one
	var leftGUIDs []string
	for g := range known {
		if !sameID(g, esp) && !sameID(g, osGUID) {
			leftGUIDs = append(leftGUIDs, g)
		}
	}
	sort.Strings(leftGUIDs)
	var leftParts []TablePartition
	for _, p := range boot.Partitions {
		if p.Number == d.BCDPartition || p.Number == d.OSPartition || strings.EqualFold(p.Type, guidMSR) || strings.EqualFold(p.Type, guidBIOSBoot) {
			continue
		}
		leftParts = append(leftParts, p)
	}
	switch {
	case len(leftGUIDs) == 1 && len(leftParts) == 1:
		want[leftParts[0].Number] = leftGUIDs[0]
	case len(leftGUIDs) > 0:
		res.Notes = append(res.Notes, help.New("note-windows-boot-config-guids", strings.Join(leftGUIDs, ", "), len(leftParts)))
	}

	w := IdentityWrite{Dev: boot.Dev, Label: "gpt", Partitions: map[int]string{}}
	if !sameID(boot.ID, diskGUID) {
		w.DiskID = diskGUID
	}
	for _, p := range boot.Partitions {
		if g, ok := want[p.Number]; ok && !sameID(p.GUID, g) {
			w.Partitions[p.Number] = g
		}
	}
	return w, nil
}

// osPartitionGUID finds the GUID of the partition that holds Windows: the one the guest calls C: in
// MountedDevices, which must also be in the BCD; without it, the only partition the BCD's OS device names besides the boot manager's.
func osPartitionGUID(d IdentityDump, known, osLoader map[string]bool, esp string) (string, error) {
	if v := parseReg(d.MountedDevices)[`\mounteddevices`][`\DosDevices\C:`]; len(v) == 24 && string(v[:8]) == "DMIO:ID:" {
		g := guidString(v[8:])
		if !known[g] {
			return "", fmt.Errorf("the boot configuration and the registry disagree: the registry says Windows is on partition %s, which the boot configuration does not name", g)
		}
		return g, nil
	}
	var only []string
	for g := range osLoader {
		if !sameID(g, esp) {
			only = append(only, g)
		}
	}
	if len(only) == 1 {
		return only[0], nil
	}
	return "", errors.New("the tool cannot tell which partition holds Windows: the registry has no C: entry for a GPT partition and the boot configuration names more than one")
}

// resolveDataDisks matches MBR data disks by their partition offsets. MountedDevices holds, for each drive
// letter, the original disk signature and the partition's start offset in bytes. An identity is written only when
// exactly one data disk has partitions at all of that signature's offsets and no other signature fits the same disk.
func resolveDataDisks(d IdentityDump, res *IdentityResult) {
	data := d.Disks[1:]
	if len(data) == 0 {
		return
	}
	bootSig := ""
	if d.Disks[0].Label == "dos" {
		if refs := bcdDevices(d.BCD, "dos"); len(refs) > 0 {
			bootSig = fmt.Sprintf("0x%08X", refs[0].signature)
		}
	}
	offsets := map[string]map[int64]bool{} // signature -> partition offsets
	for name, v := range parseReg(d.MountedDevices)[`\mounteddevices`] {
		if len(v) != 12 || !strings.HasPrefix(name, `\DosDevices\`) {
			continue
		}
		sig := fmt.Sprintf("0x%08X", binary.LittleEndian.Uint32(v))
		if sig == bootSig {
			continue
		}
		if offsets[sig] == nil {
			offsets[sig] = map[int64]bool{}
		}
		offsets[sig][int64(binary.LittleEndian.Uint64(v[4:]))] = true
	}
	candidates := map[string][]DiskTable{} // signature -> disks that fit
	claims := map[string]int{}             // disk -> signatures that fit it
	for sig, offs := range offsets {
		for _, disk := range data {
			if disk.Label != "dos" {
				continue
			}
			fits := true
			for o := range offs {
				found := false
				for _, p := range disk.Partitions {
					found = found || p.StartBytes == o
				}
				fits = fits && found
			}
			if fits {
				candidates[sig] = append(candidates[sig], disk)
				claims[disk.Dev]++
			}
		}
	}
	matched := map[string]bool{}
	sigs := make([]string, 0, len(candidates))
	for sig := range candidates {
		sigs = append(sigs, sig)
	}
	sort.Strings(sigs)
	for _, sig := range sigs {
		c := candidates[sig]
		if len(c) != 1 || claims[c[0].Dev] != 1 {
			continue
		}
		matched[c[0].Dev] = true
		if !sameID(c[0].ID, sig) {
			res.Writes = append(res.Writes, IdentityWrite{Dev: c[0].Dev, Label: "dos", DiskID: sig})
		}
	}
	for _, disk := range data {
		if !matched[disk.Dev] {
			res.Notes = append(res.Notes, help.New("note-windows-data-volume-identity", disk.Dev))
		}
	}
}
